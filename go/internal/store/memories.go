package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"
)

// The writers of memories and of everything the search index reads
// (architecture 4.5). This is the only file whose constants write memories,
// memory_tag, child_memory, memories_fts, web_clippings (a new row, its url,
// its deleted_at, a delete) or tags.deleted_at and tags.name; the importer's
// import*SQL constants in imports.go are the one exception
// (TestArch_MemoryWritesOnlyInStoreMemories). Every mutator that changes what
// a memory's search row holds ends with reindex or unindex in the same
// transaction, so the index never needs Laravel's observer.

// ErrNoMemory is a write aimed at a memories row that does not exist.
var ErrNoMemory = errors.New("store: no such memory")

// NewMemory is what Memory::create writes, beside user_id and the
// timestamps.
type NewMemory struct {
	UserID     int64
	Title      Text // NULL when absent (ConvertEmptyStringsToNull); never ""
	Content    Text // already through sanitize.Memory; NULL when it returned false
	MemoryDate Text // the stored form (validate.StoredDateTime)
}

const (
	insertMemorySQL = `INSERT INTO memories (user_id, title, content, memory_date, created_at, updated_at)
VALUES (?1, ?2, ?3, ?4, ?5, ?5)`
	// Model::delete with SoftDeletes (runSoftDelete): where id = ?, so a
	// memory trashed meanwhile is stamped again, as PHP does.
	softDeleteMemorySQL = `UPDATE memories SET deleted_at = ?1, updated_at = ?1 WHERE id = ?2`
	// SoftDeletes::restore saves only a dirty model: a live memory keeps
	// its updated_at.
	restoreMemorySQL = `UPDATE memories SET deleted_at = NULL, updated_at = ?1 WHERE id = ?2 AND deleted_at IS NOT NULL`
	deleteMemorySQL  = `DELETE FROM memories WHERE id = ?`
	// A memories row, trashed or not.
	memoryExistsWithTrashedSQL = `SELECT count(*) FROM memories WHERE id = ?`

	// $memory->webClippings()->create(['url' => $url]).
	insertClippingSQL = `INSERT INTO web_clippings (memory_id, url, created_at, updated_at) VALUES (?1, ?2, ?3, ?3)`
	// $clipping->delete() (runSoftDelete).
	softDeleteClippingSQL = `UPDATE web_clippings SET deleted_at = ?1, updated_at = ?1 WHERE id = ?2 RETURNING memory_id`
	deleteClippingSQL     = `DELETE FROM web_clippings WHERE id = ?`

	// BelongsToMany::attach withTimestamps.
	insertMemoryTagSQL   = `INSERT INTO memory_tag (memory_id, tag_id, created_at, updated_at) VALUES (?1, ?2, ?3, ?3)`
	detachMemoryTagsSQL  = `DELETE FROM memory_tag WHERE memory_id = ? AND tag_id IN (?)`
	insertChildMemorySQL = `INSERT INTO child_memory (child_id, memory_id, created_at, updated_at) VALUES (?1, ?2, ?3, ?3)`

	// Tag::create and Child::create.
	insertTagSQL   = `INSERT INTO tags (name, slug, created_at, updated_at) VALUES (?1, ?2, ?3, ?3)`
	insertChildSQL = `INSERT INTO children (name, created_at, updated_at) VALUES (?1, ?2, ?2)`
	// restore() on a trashed row, delete() on a live one.
	restoreTagSQL      = `UPDATE tags SET deleted_at = NULL, updated_at = ?1 WHERE id = ?2 AND deleted_at IS NOT NULL`
	softDeleteTagSQL   = `UPDATE tags SET deleted_at = ?1, updated_at = ?1 WHERE id = ?2 AND deleted_at IS NULL`
	restoreChildSQL    = `UPDATE children SET deleted_at = NULL, updated_at = ?1 WHERE id = ?2 AND deleted_at IS NOT NULL`
	softDeleteChildSQL = `UPDATE children SET deleted_at = ?1, updated_at = ?1 WHERE id = ?2 AND deleted_at IS NULL`

	// $relation->delete() on a morphMany: a mass soft delete through
	// SoftDeletingScope, which stamps updated_at too.
	softDeleteMediaOfSQL = `UPDATE media SET deleted_at = ?1, updated_at = ?1
WHERE mediable_type = ?2 AND mediable_id = ?3 AND deleted_at IS NULL`
	liveClippingIDsSQL = `SELECT id FROM web_clippings WHERE memory_id = ? AND deleted_at IS NULL ORDER BY id`
	// $memory->media and $clipping->screenshot as forceDeleteWithRelations
	// loads them: live rows, in the order SQLite's index gives (id; golden
	// feed_order.json). The screenshot is the first of them (morphOne).
	liveMediaPathsOfSQL = `SELECT id, path FROM media WHERE mediable_type = ? AND mediable_id = ? AND deleted_at IS NULL ORDER BY id`
	deleteMediaSQL      = `DELETE FROM media WHERE id = ?`

	wipeMemoryTagsSQL    = `DELETE FROM memory_tag`
	wipeChildMemoriesSQL = `DELETE FROM child_memory`
	wipeClippingsSQL     = `DELETE FROM web_clippings`
	wipeTagsSQL          = `DELETE FROM tags`
	wipeMemoriesSQL      = `DELETE FROM memories`

	// SearchIndexer::index (DELETE then INSERT) and remove; rebuild's
	// wipe. Executed by search.go.
	deleteSearchRowSQL  = `DELETE FROM memories_fts WHERE rowid = ?`
	insertSearchRowSQL  = `INSERT INTO memories_fts (rowid, title, content, tag_names, clipping_urls) VALUES (?, ?, ?, ?, ?)`
	clearSearchIndexSQL = `DELETE FROM memories_fts`
)

// CreateMemory is Memory::create and indexes the new memory.
func CreateMemory(ctx context.Context, tx *Tx, m NewMemory, now time.Time) (int64, error) {
	res, err := tx.ExecContext(ctx, insertMemorySQL, m.UserID, m.Title, m.Content, m.MemoryDate, FormatTime(now))
	if err != nil {
		return 0, fmt.Errorf("store: insert memory: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("store: insert memory: %w", err)
	}
	return id, reindex(ctx, tx, id)
}

// AddClipping is $memory->webClippings()->create(['url' => $url]) and
// reindexes the memory. web_clippings has no foreign key, so it fails with
// ErrNoMemory itself when no memories row has the id (PHP always holds the
// model).
func AddClipping(ctx context.Context, tx *Tx, memoryID int64, url string, now time.Time) (int64, error) {
	if err := memoryExists(ctx, tx, memoryID, "add a web clipping"); err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(ctx, insertClippingSQL, memoryID, url, FormatTime(now))
	if err != nil {
		return 0, fmt.Errorf("store: insert web clipping of memory %d: %w", memoryID, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("store: insert web clipping of memory %d: %w", memoryID, err)
	}
	return id, reindex(ctx, tx, memoryID)
}

// AddClippings is AddClipping for each url in order, reindexing the
// memory once at the end rather than after every clipping: the row is
// recomputed from the final state, so it is the same, and a request with
// many clippings costs one reindex instead of one each.
func AddClippings(ctx context.Context, tx *Tx, memoryID int64, urls []string, now time.Time) error {
	if err := memoryExists(ctx, tx, memoryID, "add a web clipping"); err != nil {
		return err
	}
	stamp := FormatTime(now)
	for _, url := range urls {
		if _, err := tx.ExecContext(ctx, insertClippingSQL, memoryID, url, stamp); err != nil {
			return fmt.Errorf("store: insert web clipping of memory %d: %w", memoryID, err)
		}
	}
	return reindex(ctx, tx, memoryID)
}

// SoftDeleteClipping is $clipping->delete() and reindexes its memory. No
// route calls it; tests and the seed do.
func SoftDeleteClipping(ctx context.Context, tx *Tx, clippingID int64, now time.Time) error {
	var memoryID int64
	err := tx.QueryRowContext(ctx, softDeleteClippingSQL, FormatTime(now), clippingID).Scan(&memoryID)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("store: soft delete web clipping %d: no such web clipping", clippingID)
	}
	if err != nil {
		return fmt.Errorf("store: soft delete web clipping %d: %w", clippingID, err)
	}
	return reindex(ctx, tx, memoryID)
}

// AttachChildren is $memory->children()->attach($ids): one pivot row per id,
// in order. Child names are not indexed, so nothing is reindexed. A
// duplicate id fails on the pivot's unique index, as in PHP.
func AttachChildren(ctx context.Context, tx *Tx, memoryID int64, childIDs []int64, now time.Time) error {
	stamp := FormatTime(now)
	for _, id := range childIDs {
		if _, err := tx.ExecContext(ctx, insertChildMemorySQL, id, memoryID, stamp); err != nil {
			return fmt.Errorf("store: attach child %d to memory %d: %w", id, memoryID, err)
		}
	}
	return nil
}

// AttachTags is $memory->tags()->attach($ids), then reindexes the memory.
// A duplicate id fails on the pivot's unique index, as in PHP.
func AttachTags(ctx context.Context, tx *Tx, memoryID int64, tagIDs []int64, now time.Time) error {
	if err := insertMemoryTags(ctx, tx, memoryID, tagIDs, now); err != nil {
		return err
	}
	return reindex(ctx, tx, memoryID)
}

// AttachTagsWithoutDetaching is syncWithoutDetaching: the ids not attached
// yet are attached, in first-occurrence order; then the memory is
// reindexed.
func AttachTagsWithoutDetaching(ctx context.Context, tx *Tx, memoryID int64, tagIDs []int64, now time.Time) error {
	current, err := MemoryTagIDs(ctx, tx, memoryID)
	if err != nil {
		return err
	}
	if err := insertMemoryTags(ctx, tx, memoryID, newIDs(tagIDs, current), now); err != nil {
		return err
	}
	return reindex(ctx, tx, memoryID)
}

// SyncTags is BelongsToMany::sync: the pivot rows of tags not in tagIDs go,
// the ids not attached yet are attached in first-occurrence order, the rows
// that stay are untouched; then the memory is reindexed.
func SyncTags(ctx context.Context, tx *Tx, memoryID int64, tagIDs []int64, now time.Time) error {
	current, err := MemoryTagIDs(ctx, tx, memoryID)
	if err != nil {
		return err
	}
	var detach []int64
	for _, id := range current {
		if !slices.Contains(tagIDs, id) {
			detach = append(detach, id)
		}
	}
	if len(detach) > 0 {
		if _, err := tx.ExecContext(ctx, inList(detachMemoryTagsSQL, len(detach)), int64Args(detach, memoryID)...); err != nil {
			return fmt.Errorf("store: detach tags of memory %d: %w", memoryID, err)
		}
	}
	if err := insertMemoryTags(ctx, tx, memoryID, newIDs(tagIDs, current), now); err != nil {
		return err
	}
	return reindex(ctx, tx, memoryID)
}

// newIDs is ids without duplicates and without the ids in current, in
// first-occurrence order (formatRecordsList keys, then attachNew).
func newIDs(ids, current []int64) []int64 {
	var out []int64
	for _, id := range ids {
		if !slices.Contains(current, id) && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

func insertMemoryTags(ctx context.Context, tx *Tx, memoryID int64, tagIDs []int64, now time.Time) error {
	stamp := FormatTime(now)
	for _, id := range tagIDs {
		if _, err := tx.ExecContext(ctx, insertMemoryTagSQL, memoryID, id, stamp); err != nil {
			return fmt.Errorf("store: attach tag %d to memory %d: %w", id, memoryID, err)
		}
	}
	return nil
}

// CreateTag is Tag::create with the slug given (the caller computes
// Str::slug). A new tag is attached to nothing, so nothing is reindexed.
func CreateTag(ctx context.Context, tx *Tx, name, slug string, now time.Time) (Tag, error) {
	stamp := FormatTime(now)
	res, err := tx.ExecContext(ctx, insertTagSQL, name, slug, stamp)
	if err != nil {
		return Tag{}, fmt.Errorf("store: insert tag: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Tag{}, fmt.Errorf("store: insert tag: %w", err)
	}
	return Tag{ID: id, Name: name, Slug: slug, CreatedAt: NewText(stamp), UpdatedAt: NewText(stamp)}, nil
}

// RestoreTag is $tag->restore() on a trashed tag, with D21's restored hook:
// every live memory pivoted to the tag is reindexed, in id order. A live
// tag is left as it is (restore saves nothing), and its memories are still
// reindexed, as the hook fires either way.
func RestoreTag(ctx context.Context, tx *Tx, tagID int64, now time.Time) error {
	if _, err := tx.ExecContext(ctx, restoreTagSQL, FormatTime(now), tagID); err != nil {
		return fmt.Errorf("store: restore tag %d: %w", tagID, err)
	}
	return reindexTagMemories(ctx, tx, tagID)
}

// SoftDeleteTag is $tag->delete(). No route calls it (tests and the seed
// do); unlike PHP, which has no hook for it, it reindexes the tag's live
// memories, so the index never holds a trashed tag's name.
func SoftDeleteTag(ctx context.Context, tx *Tx, tagID int64, now time.Time) error {
	if _, err := tx.ExecContext(ctx, softDeleteTagSQL, FormatTime(now), tagID); err != nil {
		return fmt.Errorf("store: soft delete tag %d: %w", tagID, err)
	}
	return reindexTagMemories(ctx, tx, tagID)
}

func reindexTagMemories(ctx context.Context, tx *Tx, tagID int64) error {
	ids, err := TagMemoryIDs(ctx, tx, tagID)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := reindex(ctx, tx, id); err != nil {
			return err
		}
	}
	return nil
}

// CreateChild is Child::create.
func CreateChild(ctx context.Context, tx *Tx, name string, now time.Time) (Child, error) {
	stamp := FormatTime(now)
	res, err := tx.ExecContext(ctx, insertChildSQL, name, stamp)
	if err != nil {
		return Child{}, fmt.Errorf("store: insert child: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Child{}, fmt.Errorf("store: insert child: %w", err)
	}
	return Child{ID: id, Name: name, CreatedAt: NewText(stamp), UpdatedAt: NewText(stamp)}, nil
}

// RestoreChild is $child->restore() on a trashed child. Child names are
// not indexed, so nothing is reindexed.
func RestoreChild(ctx context.Context, tx *Tx, childID int64, now time.Time) error {
	if _, err := tx.ExecContext(ctx, restoreChildSQL, FormatTime(now), childID); err != nil {
		return fmt.Errorf("store: restore child %d: %w", childID, err)
	}
	return nil
}

// SoftDeleteChild is $child->delete(). Tests and the seed only.
func SoftDeleteChild(ctx context.Context, tx *Tx, childID int64, now time.Time) error {
	if _, err := tx.ExecContext(ctx, softDeleteChildSQL, FormatTime(now), childID); err != nil {
		return fmt.Errorf("store: soft delete child %d: %w", childID, err)
	}
	return nil
}

// SoftDeleteMemory is Memory::deleteWithRelations: the memory's live media
// in one mass soft delete; then, for each live clipping in id order, every
// live media row of the clipping (PHP's $clipping->screenshot()?->delete()
// deletes through the relation, so not only the first) and the clipping
// itself; then the memory; then its search row goes. It fails with
// ErrNoMemory when no memories row has the id.
func SoftDeleteMemory(ctx context.Context, tx *Tx, memoryID int64, now time.Time) error {
	stamp := FormatTime(now)
	if _, err := tx.ExecContext(ctx, softDeleteMediaOfSQL, stamp, string(MediableMemory), memoryID); err != nil {
		return fmt.Errorf("store: soft delete media of memory %d: %w", memoryID, err)
	}
	clippings, err := queryIDs(ctx, tx, "live web clippings of memory", liveClippingIDsSQL, memoryID)
	if err != nil {
		return err
	}
	for _, id := range clippings {
		if _, err := tx.ExecContext(ctx, softDeleteMediaOfSQL, stamp, string(MediableWebClipping), id); err != nil {
			return fmt.Errorf("store: soft delete media of web clipping %d: %w", id, err)
		}
		var owner int64
		if err := tx.QueryRowContext(ctx, softDeleteClippingSQL, stamp, id).Scan(&owner); err != nil {
			return fmt.Errorf("store: soft delete web clipping %d: %w", id, err)
		}
	}
	res, err := tx.ExecContext(ctx, softDeleteMemorySQL, stamp, memoryID)
	if err != nil {
		return fmt.Errorf("store: soft delete memory %d: %w", memoryID, err)
	}
	if err := oneRow(res, fmt.Sprintf("soft delete memory %d", memoryID)); err != nil {
		return err
	}
	return unindex(ctx, tx, memoryID)
}

// RestoreMemory is $memory->restore() (no caller in phase 5): the memory
// only, not its media or clippings, then the observer's reindex. A live
// memory keeps its updated_at. It fails with ErrNoMemory when no memories
// row has the id.
func RestoreMemory(ctx context.Context, tx *Tx, memoryID int64, now time.Time) error {
	if err := memoryExists(ctx, tx, memoryID, "restore"); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, restoreMemorySQL, FormatTime(now), memoryID); err != nil {
		return fmt.Errorf("store: restore memory %d: %w", memoryID, err)
	}
	return reindex(ctx, tx, memoryID)
}

// ForceDeleteMemory is Memory::forceDeleteWithRelations: every live media
// row of the memory, and of each live clipping (id order) only its first
// live media row (the screenshot), are deleted, then the clipping, then the
// memory (its tag and child pivots go by ON DELETE CASCADE) and its search
// row. Trashed media and clippings stay, as in PHP. It returns the deleted
// media's paths, relative to data/media, for the caller to remove after the
// commit. It fails with ErrNoMemory when no memories row has the id.
func ForceDeleteMemory(ctx context.Context, tx *Tx, memoryID int64) (paths []string, err error) {
	media, err := liveMediaPaths(ctx, tx, MediableMemory, memoryID)
	if err != nil {
		return nil, err
	}
	clippings, err := queryIDs(ctx, tx, "live web clippings of memory", liveClippingIDsSQL, memoryID)
	if err != nil {
		return nil, err
	}
	for _, m := range media {
		if err := deleteMedia(ctx, tx, m.id); err != nil {
			return nil, err
		}
		paths = append(paths, m.path)
	}
	for _, id := range clippings {
		shots, err := liveMediaPaths(ctx, tx, MediableWebClipping, id)
		if err != nil {
			return nil, err
		}
		if len(shots) > 0 {
			if err := deleteMedia(ctx, tx, shots[0].id); err != nil {
				return nil, err
			}
			paths = append(paths, shots[0].path)
		}
		if _, err := tx.ExecContext(ctx, deleteClippingSQL, id); err != nil {
			return nil, fmt.Errorf("store: delete web clipping %d: %w", id, err)
		}
	}
	res, err := tx.ExecContext(ctx, deleteMemorySQL, memoryID)
	if err != nil {
		return nil, fmt.Errorf("store: delete memory %d: %w", memoryID, err)
	}
	if err := oneRow(res, fmt.Sprintf("force delete of memory %d", memoryID)); err != nil {
		return nil, err
	}
	return paths, unindex(ctx, tx, memoryID)
}

type mediaPath struct {
	id   int64
	path string
}

func liveMediaPaths(ctx context.Context, tx *Tx, t MediableType, id int64) ([]mediaPath, error) {
	rows, err := tx.QueryContext(ctx, liveMediaPathsOfSQL, string(t), id)
	if err != nil {
		return nil, fmt.Errorf("store: media of %s %d: %w", t, id, err)
	}
	defer rows.Close()
	var out []mediaPath
	for rows.Next() {
		var m mediaPath
		if err := rows.Scan(&m.id, &m.path); err != nil {
			return nil, fmt.Errorf("store: media of %s %d: %w", t, id, err)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: media of %s %d: %w", t, id, err)
	}
	return out, nil
}

func deleteMedia(ctx context.Context, tx *Tx, id int64) error {
	if _, err := tx.ExecContext(ctx, deleteMediaSQL, id); err != nil {
		return fmt.Errorf("store: delete media %d: %w", id, err)
	}
	return nil
}

// memoryExists fails with ErrNoMemory when no memories row, trashed or
// not, has the id.
func memoryExists(ctx context.Context, tx *Tx, memoryID int64, what string) error {
	var n int
	if err := tx.QueryRowContext(ctx, memoryExistsWithTrashedSQL, memoryID).Scan(&n); err != nil {
		return fmt.Errorf("store: %s: memory %d: %w", what, memoryID, err)
	}
	if n == 0 {
		return fmt.Errorf("store: %s: memory %d: %w", what, memoryID, ErrNoMemory)
	}
	return nil
}

// oneRow fails with ErrNoMemory when the statement touched no row.
func oneRow(res sql.Result, what string) error {
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: %s: %w", what, err)
	}
	if n == 0 {
		return fmt.Errorf("store: %s: %w", what, ErrNoMemory)
	}
	return nil
}

// DeleteAllMemories empties every table this file alone writes: memories,
// their pivots, clippings, tags and the search index. It is the first half
// of a wipe (DeleteAllRecords).
func DeleteAllMemories(ctx context.Context, tx *Tx) error {
	// Evaluated left to right: the pivots before the rows they point at.
	return errors.Join(
		wipeTable(ctx, tx, clearSearchIndexSQL),
		wipeTable(ctx, tx, wipeMemoryTagsSQL),
		wipeTable(ctx, tx, wipeChildMemoriesSQL),
		wipeTable(ctx, tx, wipeClippingsSQL),
		wipeTable(ctx, tx, wipeTagsSQL),
		wipeTable(ctx, tx, wipeMemoriesSQL),
	)
}
