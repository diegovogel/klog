package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"slices"
)

// Readers of memories and what a memory card shows. Orders that PHP leaves
// to SQLite's plan are written out, each equal to the plan's order on PHP's
// schema (golden feed_order.json): the feed by memory_date DESC, id DESC;
// inside a card media, clippings and a clipping's screenshot by id, tags by
// tag id, children by child_memory row (the order they were attached in).

// rowScanner is a *sql.Row or a *sql.Rows.
type rowScanner interface {
	Scan(dest ...any) error
}

const (
	memoryByIDWithTrashedSQL = `SELECT id, title, content, created_at, updated_at, deleted_at, memory_date, user_id
FROM memories WHERE id = ?`
	countLiveMemoriesSQL = `SELECT count(*) FROM memories WHERE deleted_at IS NULL`
	// Memory::latest('memory_date')->paginate(): PHP's query has no
	// tie-break; SQLite walks memories_memory_date_index backwards, which
	// gives equal dates in id DESC order (NULLs last).
	feedPageSQL = `SELECT id, title, content, created_at, updated_at, deleted_at, memory_date, user_id
FROM memories WHERE deleted_at IS NULL ORDER BY memory_date DESC, id DESC LIMIT ? OFFSET ?`
	latestMemoryDateSQL = `SELECT max(memory_date) FROM memories WHERE deleted_at IS NULL`

	cardMediaSQL = `SELECT id, mediable_type, mediable_id, filename, original_filename, mime_type, size, path, type, metadata,
"order", created_at, updated_at, deleted_at, captured_at, processing_status
FROM media WHERE mediable_type = ? AND deleted_at IS NULL AND mediable_id IN (?) ORDER BY mediable_id, id`
	cardClippingsSQL = `SELECT id, memory_id, url, created_at, updated_at, deleted_at, title, content, fetch_attempts,
screenshot_attempts FROM web_clippings WHERE deleted_at IS NULL AND memory_id IN (?) ORDER BY memory_id, id`
	// Every live media row of the memories' live clippings; the first of
	// each clipping is its screenshot (morphOne, limit 1).
	cardScreenshotsSQL = `SELECT media.id, media.mediable_type, media.mediable_id, media.filename, media.original_filename,
media.mime_type, media.size, media.path, media.type, media.metadata, media."order", media.created_at, media.updated_at,
media.deleted_at, media.captured_at, media.processing_status FROM media
WHERE media.mediable_type = ? AND media.deleted_at IS NULL AND media.mediable_id IN (SELECT web_clippings.id
FROM web_clippings WHERE web_clippings.deleted_at IS NULL AND web_clippings.memory_id IN (?))
ORDER BY media.mediable_id, media.id`
	cardTagsSQL = `SELECT memory_tag.memory_id, tags.id, tags.name, tags.slug, tags.created_at, tags.updated_at, tags.deleted_at
FROM memory_tag JOIN tags ON tags.id = memory_tag.tag_id
WHERE tags.deleted_at IS NULL AND memory_tag.memory_id IN (?) ORDER BY memory_tag.memory_id, tags.id`
	cardChildrenSQL = `SELECT child_memory.memory_id, children.id, children.name, children.created_at, children.updated_at,
children.deleted_at FROM child_memory JOIN children ON children.id = child_memory.child_id
WHERE children.deleted_at IS NULL AND child_memory.memory_id IN (?) ORDER BY child_memory.memory_id, child_memory.id`
	// Only the name: the card prints nothing else, and the hashes and
	// secrets of the other columns have no reason to be read here.
	cardUsersSQL = `SELECT id, name FROM users WHERE id IN (?)`

	childrenByNameSQL = `SELECT id, name, created_at, updated_at, deleted_at FROM children WHERE deleted_at IS NULL ORDER BY name, id`
	tagsByNameSQL     = `SELECT id, name, slug, created_at, updated_at, deleted_at FROM tags WHERE deleted_at IS NULL ORDER BY name, id`
	// exists:children,id (trashed rows included) and
	// exists:tags,id,deleted_at,NULL.
	childExistsWithTrashedSQL = `SELECT count(*) FROM children WHERE id = ?`
	tagExistsSQL              = `SELECT count(*) FROM tags WHERE id = ? AND deleted_at IS NULL`
	// exists:users,id (deactivated users count).
	userExistsSQL             = `SELECT count(*) FROM users WHERE id = ?`
	tagBySlugWithTrashedSQL   = `SELECT id, name, slug, created_at, updated_at, deleted_at FROM tags WHERE slug = ? LIMIT 1`
	childByNameWithTrashedSQL = `SELECT id, name, created_at, updated_at, deleted_at FROM children WHERE name = ? LIMIT 1`
	completedUploadSQL        = `SELECT id, user_id, original_filename, mime_type, total_size, total_chunks, received_chunks,
received_chunk_indices, path, completed_at, created_at, updated_at
FROM upload_sessions WHERE id = ? AND user_id = ? AND completed_at IS NOT NULL LIMIT 1`
	completedUploadsSQL = `SELECT id, user_id, original_filename, mime_type, total_size, total_chunks, received_chunks,
received_chunk_indices, path, completed_at, created_at, updated_at
FROM upload_sessions WHERE user_id = ? AND completed_at IS NOT NULL`

	memoriesForDeleteSQL = `SELECT id, title, content, created_at, updated_at, deleted_at, memory_date, user_id
FROM memories WHERE deleted_at IS NULL ORDER BY id`
	memoriesBeforeSQL = `SELECT id, title, content, created_at, updated_at, deleted_at, memory_date, user_id
FROM memories WHERE deleted_at IS NULL AND memory_date < ? ORDER BY id`

	// The pivot rows, trashed tags included (sync reads the pivot alone).
	memoryTagIDsSQL = `SELECT tag_id FROM memory_tag WHERE memory_id = ? ORDER BY tag_id`
	tagMemoryIDsSQL = `SELECT memories.id FROM memory_tag JOIN memories ON memories.id = memory_tag.memory_id
WHERE memory_tag.tag_id = ? AND memories.deleted_at IS NULL ORDER BY memories.id`
	childMemoryIDsSQL = `SELECT memories.id FROM child_memory JOIN memories ON memories.id = child_memory.memory_id
WHERE child_memory.child_id = ? AND memories.deleted_at IS NULL ORDER BY memories.id`

	mediaByIDWithTrashedSQL = `SELECT id, mediable_type, mediable_id, filename, original_filename, mime_type, size, path, type,
metadata, "order", created_at, updated_at, deleted_at, captured_at, processing_status FROM media WHERE id = ?`
	// MediaController::show: Media::where('filename', $f)->firstOrFail().
	// PHP's query has no order and SQLite scans by rowid, so the lowest
	// id wins among duplicates (two attaches of one upload before D9).
	mediaByFilenameSQL = `SELECT id, mediable_type, mediable_id, filename, original_filename, mime_type, size, path, type,
metadata, "order", created_at, updated_at, deleted_at, captured_at, processing_status FROM media
WHERE filename = ? AND deleted_at IS NULL ORDER BY id LIMIT 1`
	webClippingByIDWithTrashedSQL = `SELECT id, memory_id, url, created_at, updated_at, deleted_at, title, content, fetch_attempts,
screenshot_attempts FROM web_clippings WHERE id = ?`
)

func scanMemory(r rowScanner) (Memory, error) {
	var m Memory
	err := r.Scan(&m.ID, &m.Title, &m.Content, &m.CreatedAt, &m.UpdatedAt, &m.DeletedAt, &m.MemoryDate, &m.UserID)
	return m, err
}

func scanMedia(r rowScanner) (Media, error) {
	var m Media
	var mediable, typ, status string
	if err := r.Scan(&m.ID, &mediable, &m.MediableID, &m.Filename, &m.OriginalFilename, &m.MimeType, &m.Size, &m.Path,
		&typ, &m.Metadata, &m.Order, &m.CreatedAt, &m.UpdatedAt, &m.DeletedAt, &m.CapturedAt, &status); err != nil {
		return Media{}, err
	}
	switch t := MediableType(mediable); t {
	case MediableMemory, MediableWebClipping:
		m.MediableType = t
	default:
		return Media{}, fmt.Errorf("media %d: unknown mediable type %q", m.ID, mediable)
	}
	var err error
	if m.Type, err = ParseMediaType(typ); err != nil {
		return Media{}, fmt.Errorf("media %d: %w", m.ID, err)
	}
	if m.ProcessingStatus, err = ParseProcessingStatus(status); err != nil {
		return Media{}, fmt.Errorf("media %d: %w", m.ID, err)
	}
	return m, nil
}

func scanClipping(r rowScanner) (WebClipping, error) {
	var c WebClipping
	err := r.Scan(&c.ID, &c.MemoryID, &c.URL, &c.CreatedAt, &c.UpdatedAt, &c.DeletedAt, &c.Title, &c.Content,
		&c.FetchAttempts, &c.ScreenshotAttempts)
	return c, err
}

func scanTag(r rowScanner, lead ...any) (Tag, error) {
	var t Tag
	err := r.Scan(append(lead, &t.ID, &t.Name, &t.Slug, &t.CreatedAt, &t.UpdatedAt, &t.DeletedAt)...)
	return t, err
}

func scanChild(r rowScanner, lead ...any) (Child, error) {
	var c Child
	err := r.Scan(append(lead, &c.ID, &c.Name, &c.CreatedAt, &c.UpdatedAt, &c.DeletedAt)...)
	return c, err
}

// queryRows runs query and scans each row with scan; the rows are closed
// before it returns (architecture 4.1).
func queryRows[T any](ctx context.Context, q Querier, what, query string, scan func(rowScanner) (T, error), args ...any) ([]T, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: %s: %w", what, err)
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, fmt.Errorf("store: %s: %w", what, err)
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: %s: %w", what, err)
	}
	return out, nil
}

func queryIDs(ctx context.Context, q Querier, what, query string, args ...any) ([]int64, error) {
	return queryRows(ctx, q, what, query, func(r rowScanner) (id int64, err error) {
		err = r.Scan(&id)
		return id, err
	}, args...)
}

func queryStrings(ctx context.Context, q Querier, query string, args ...any) ([]string, error) {
	return queryRows(ctx, q, "strings", query, func(r rowScanner) (s string, err error) {
		err = r.Scan(&s)
		return s, err
	}, args...)
}

// ErrPageOverflow is a feed or search page whose offset,
// (page-1)*perPage, does not fit in an int64 while there are memories to
// page: PHP's forPage computes it as a float and offset()'s int cast fails,
// a 500 (D66).
var ErrPageOverflow = errors.New("store: the page's offset overflows")

// pageOffset is the offset of page, both arguments at least 1.
func pageOffset(perPage, page int) (int64, error) {
	if int64(page-1) > math.MaxInt64/int64(perPage) {
		return 0, fmt.Errorf("%w (page %d, %d per page)", ErrPageOverflow, page, perPage)
	}
	return int64(page-1) * int64(perPage), nil
}

// FeedPage is Memory::latest('memory_date')->paginate(perPage) on page:
// the live memory count, then, only when it is above 0, the page's rows.
// page is at least 1 and may be as large as math.MaxInt64; an offset that
// overflows with memories present is ErrPageOverflow, before the page
// query runs (D66).
func FeedPage(ctx context.Context, q Querier, perPage, page int) (rows []Memory, total int, err error) {
	if perPage < 1 || page < 1 {
		return nil, 0, fmt.Errorf("store: feed page %d of %d per page", page, perPage)
	}
	if err := q.QueryRowContext(ctx, countLiveMemoriesSQL).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("store: count memories: %w", err)
	}
	if total == 0 {
		return nil, 0, nil
	}
	offset, err := pageOffset(perPage, page)
	if err != nil {
		return nil, total, err
	}
	rows, err = queryRows(ctx, q, "feed page", feedPageSQL, scanMemory,
		perPage, offset)
	return rows, total, err
}

// CardData is everything the memory cards of a page show besides the
// memories themselves, loaded in a fixed number of statements.
type CardData struct {
	Media         map[int64][]Media       // by memory id: live media, by id
	Clippings     map[int64][]WebClipping // by memory id: live clippings, by id
	Screenshots   map[int64]Media         // by clipping id: its first live media row, by id
	Tags          map[int64][]Tag         // by memory id: live tags, by tag id
	Children      map[int64][]Child       // by memory id: live children, in the order they were attached
	AuthorNames   map[int64]string        // authors' names, by user id
	MultipleUsers bool                    // more than one users row (User::multipleExist: every user counts)
}

// LoadCardData loads the card data of memories in exactly seven statements
// for any number of memories above 0, and none for 0: media, clippings,
// screenshots, tags, children, authors and the user count. It replaces
// PHP's eager loads (with('children', 'tags', 'user')) and the lazy loads
// of each card (getMedia, getWebClippings, screenshot, types).
func LoadCardData(ctx context.Context, q Querier, memories []Memory) (CardData, error) {
	d := CardData{
		Media: map[int64][]Media{}, Clippings: map[int64][]WebClipping{}, Screenshots: map[int64]Media{},
		Tags: map[int64][]Tag{}, Children: map[int64][]Child{}, AuthorNames: map[int64]string{},
	}
	if len(memories) == 0 {
		return d, nil
	}
	ids := make([]int64, 0, len(memories))
	var userIDs []int64
	for _, m := range memories {
		if !slices.Contains(ids, m.ID) {
			ids = append(ids, m.ID)
		}
		if !slices.Contains(userIDs, m.UserID) {
			userIDs = append(userIDs, m.UserID)
		}
	}
	slices.Sort(ids)
	slices.Sort(userIDs)

	media, err := queryRows(ctx, q, "card media", inList(cardMediaSQL, len(ids)), scanMedia,
		int64Args(ids, string(MediableMemory))...)
	if err != nil {
		return CardData{}, err
	}
	for _, m := range media {
		d.Media[m.MediableID] = append(d.Media[m.MediableID], m)
	}
	clippings, err := queryRows(ctx, q, "card clippings", inList(cardClippingsSQL, len(ids)),
		scanClipping, int64Args(ids)...)
	if err != nil {
		return CardData{}, err
	}
	for _, c := range clippings {
		d.Clippings[c.MemoryID] = append(d.Clippings[c.MemoryID], c)
	}
	shots, err := queryRows(ctx, q, "card screenshots", inList(cardScreenshotsSQL, len(ids)), scanMedia,
		int64Args(ids, string(MediableWebClipping))...)
	if err != nil {
		return CardData{}, err
	}
	for _, m := range shots {
		if _, ok := d.Screenshots[m.MediableID]; !ok {
			d.Screenshots[m.MediableID] = m
		}
	}
	type owned[T any] struct {
		memoryID int64
		v        T
	}
	tags, err := queryRows(ctx, q, "card tags", inList(cardTagsSQL, len(ids)), func(r rowScanner) (o owned[Tag], err error) {
		o.v, err = scanTag(r, &o.memoryID)
		return o, err
	}, int64Args(ids)...)
	if err != nil {
		return CardData{}, err
	}
	for _, t := range tags {
		d.Tags[t.memoryID] = append(d.Tags[t.memoryID], t.v)
	}
	children, err := queryRows(ctx, q, "card children", inList(cardChildrenSQL, len(ids)), func(r rowScanner) (o owned[Child], err error) {
		o.v, err = scanChild(r, &o.memoryID)
		return o, err
	}, int64Args(ids)...)
	if err != nil {
		return CardData{}, err
	}
	for _, c := range children {
		d.Children[c.memoryID] = append(d.Children[c.memoryID], c.v)
	}
	type author struct {
		id   int64
		name string
	}
	authors, err := queryRows(ctx, q, "card authors", inList(cardUsersSQL, len(userIDs)), func(r rowScanner) (author, error) {
		var a author
		return a, r.Scan(&a.id, &a.name)
	}, int64Args(userIDs)...)
	if err != nil {
		return CardData{}, err
	}
	for _, a := range authors {
		d.AuthorNames[a.id] = a.name
	}
	var n int
	if err := q.QueryRowContext(ctx, countUsersSQL).Scan(&n); err != nil {
		return CardData{}, fmt.Errorf("store: count users: %w", err)
	}
	d.MultipleUsers = n > 1
	return d, nil
}

// LatestMemoryDate is Memory::max('memory_date'): the stored text of the
// latest live memory_date, NULL when there is none.
func LatestMemoryDate(ctx context.Context, q Querier) (Text, error) {
	var t Text
	if err := q.QueryRowContext(ctx, latestMemoryDateSQL).Scan(&t); err != nil {
		return Text{}, fmt.Errorf("store: latest memory date: %w", err)
	}
	return t, nil
}

// ChildrenByName lists the live children, ORDER BY name, id (architecture
// 4.2; names are unique, so id never decides today).
func ChildrenByName(ctx context.Context, q Querier) ([]Child, error) {
	return queryRows(ctx, q, "children by name", childrenByNameSQL, func(r rowScanner) (Child, error) { return scanChild(r) })
}

// TagsByName lists the live tags, ORDER BY name, id.
func TagsByName(ctx context.Context, q Querier) ([]Tag, error) {
	return queryRows(ctx, q, "tags by name", tagsByNameSQL, func(r rowScanner) (Tag, error) { return scanTag(r) })
}

// existsArg binds a validated value as Laravel's Connection::bindValues
// does: an int as INTEGER, a bool as the int prepareBindings casts it to, a
// string as TEXT (a float comes as its PHP (string) form, the caller's
// job). SQLite's affinity on the INTEGER id column then gives PHP's answer
// for " 1", "+2" and "1.0".
func existsArg(raw any) (any, error) {
	switch v := raw.(type) {
	case string:
		return v, nil
	case int:
		return int64(v), nil
	case int64:
		return v, nil
	case bool:
		if v {
			return int64(1), nil
		}
		return int64(0), nil
	}
	return nil, fmt.Errorf("store: cannot bind %T as a validated value", raw)
}

func countExists(ctx context.Context, q Querier, what, query string, raw any) (bool, error) {
	arg, err := existsArg(raw)
	if err != nil {
		return false, err
	}
	var n int64
	if err := q.QueryRowContext(ctx, query, arg).Scan(&n); err != nil {
		return false, fmt.Errorf("store: %s exists: %w", what, err)
	}
	return n > 0, nil
}

// ChildExistsWithTrashed is the rule exists:children,id: trashed children
// count.
func ChildExistsWithTrashed(ctx context.Context, q Querier, raw any) (bool, error) {
	return countExists(ctx, q, "child", childExistsWithTrashedSQL, raw)
}

// UserExists is the rule exists:users,id.
func UserExists(ctx context.Context, q Querier, raw any) (bool, error) {
	return countExists(ctx, q, "user", userExistsSQL, raw)
}

// TagExists is the rule exists:tags,id,deleted_at,NULL.
func TagExists(ctx context.Context, q Querier, raw any) (bool, error) {
	return countExists(ctx, q, "tag", tagExistsSQL, raw)
}

// TagBySlugWithTrashed is Tag::withTrashed()->where('slug', $slug)->first().
func TagBySlugWithTrashed(ctx context.Context, q Querier, slug string) (Tag, bool, error) {
	t, err := scanTag(q.QueryRowContext(ctx, tagBySlugWithTrashedSQL, slug))
	if errors.Is(err, sql.ErrNoRows) {
		return Tag{}, false, nil
	}
	if err != nil {
		return Tag{}, false, fmt.Errorf("store: tag by slug: %w", err)
	}
	return t, true, nil
}

// ChildByNameWithTrashed is Child::withTrashed()->where('name', $name)
// ->first(): an exact, case-sensitive match.
func ChildByNameWithTrashed(ctx context.Context, q Querier, name string) (Child, bool, error) {
	c, err := scanChild(q.QueryRowContext(ctx, childByNameWithTrashedSQL, name))
	if errors.Is(err, sql.ErrNoRows) {
		return Child{}, false, nil
	}
	if err != nil {
		return Child{}, false, fmt.Errorf("store: child by name: %w", err)
	}
	return c, true, nil
}

// CompletedUploadForUser is attachUploadSessions' lookup: the session with
// exactly this id, owned by userID, completed. Another user's session, an
// incomplete one and a case variant of the id are all misses.
func CompletedUploadForUser(ctx context.Context, q Querier, id string, userID int64) (UploadSession, bool, error) {
	u, err := scanUploadSession(q.QueryRowContext(ctx, completedUploadSQL, id, userID))
	if errors.Is(err, sql.ErrNoRows) {
		return UploadSession{}, false, nil
	}
	if err != nil {
		return UploadSession{}, false, fmt.Errorf("store: completed upload session: %w", err)
	}
	return u, true, nil
}

// CompletedUploadsForUser is every completed session userID owns, for the
// create form to find its old upload ids in (D147).
func CompletedUploadsForUser(ctx context.Context, q Querier, userID int64) ([]UploadSession, error) {
	rows, err := q.QueryContext(ctx, completedUploadsSQL, userID)
	if err != nil {
		return nil, fmt.Errorf("store: completed upload sessions: %w", err)
	}
	defer rows.Close()
	var out []UploadSession
	for rows.Next() {
		u, err := scanUploadSession(rows)
		if err != nil {
			return nil, fmt.Errorf("store: completed upload sessions: %w", err)
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// MemoriesForDelete is memory:delete's query: every live memory, or with
// before those whose memory_date is below it as text, in id order.
//
// Laravel declared memory_date `date`, so on PHP's database the column has
// NUMERIC affinity and SQLite turns a bound text that reads as a number
// into one before comparing; a number sorts below every text, so such a
// before matches nothing (D65). The Go column is TEXT, so the rule is
// applied here: a before that is a SQLite numeric literal returns no rows.
func MemoriesForDelete(ctx context.Context, q Querier, before *string) ([]Memory, error) {
	if before == nil {
		return queryRows(ctx, q, "memories to delete", memoriesForDeleteSQL, scanMemory)
	}
	if sqliteNumeric(*before) {
		return nil, nil
	}
	return queryRows(ctx, q, "memories to delete", memoriesBeforeSQL, scanMemory, *before)
}

// sqliteNumeric reports whether SQLite's numeric affinity turns s into a
// number (sqlite3AtoF accepting the whole text): optional whitespace
// (space, \t, \n, \v, \f, \r), an optional sign, digits with an optional
// fraction or a fraction alone, an optional exponent with at least one
// digit, optional whitespace. Hexadecimal is not numeric.
func sqliteNumeric(s string) bool {
	space := func(c byte) bool { return c == ' ' || (c >= '\t' && c <= '\r') }
	digit := func(c byte) bool { return c >= '0' && c <= '9' }
	i, n := 0, len(s)
	for i < n && space(s[i]) {
		i++
	}
	for n > i && space(s[n-1]) {
		n--
	}
	if i < n && (s[i] == '+' || s[i] == '-') {
		i++
	}
	digits := 0
	for i < n && digit(s[i]) {
		i, digits = i+1, digits+1
	}
	if i < n && s[i] == '.' {
		i++
		for i < n && digit(s[i]) {
			i, digits = i+1, digits+1
		}
	}
	if digits == 0 {
		return false
	}
	if i < n && (s[i] == 'e' || s[i] == 'E') {
		i++
		if i < n && (s[i] == '+' || s[i] == '-') {
			i++
		}
		exp := 0
		for i < n && digit(s[i]) {
			i, exp = i+1, exp+1
		}
		if exp == 0 {
			return false
		}
	}
	return i == n
}

// MemoryTagIDs lists the tag ids pivoted to a memory, trashed tags
// included, in tag id order.
func MemoryTagIDs(ctx context.Context, q Querier, memoryID int64) ([]int64, error) {
	return queryIDs(ctx, q, "tags of memory", memoryTagIDsSQL, memoryID)
}

// TagMemoryIDs lists the live memories pivoted to a tag, in id order
// ($tag->memories).
func TagMemoryIDs(ctx context.Context, q Querier, tagID int64) ([]int64, error) {
	return queryIDs(ctx, q, "memories of tag", tagMemoryIDsSQL, tagID)
}

// ChildMemoryIDs lists the live memories pivoted to a child, in id order
// ($child->memories).
func ChildMemoryIDs(ctx context.Context, q Querier, childID int64) ([]int64, error) {
	return queryIDs(ctx, q, "memories of child", childMemoryIDsSQL, childID)
}

// MemoryByIDWithTrashed reads a memories row, trashed or not.
func MemoryByIDWithTrashed(ctx context.Context, q Querier, id int64) (Memory, bool, error) {
	m, err := scanMemory(q.QueryRowContext(ctx, memoryByIDWithTrashedSQL, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Memory{}, false, nil
	}
	if err != nil {
		return Memory{}, false, fmt.Errorf("store: memory %d: %w", id, err)
	}
	return m, true, nil
}

// MediaByIDWithTrashed reads a media row, trashed or not.
func MediaByIDWithTrashed(ctx context.Context, q Querier, id int64) (Media, bool, error) {
	m, err := scanMedia(q.QueryRowContext(ctx, mediaByIDWithTrashedSQL, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Media{}, false, nil
	}
	if err != nil {
		return Media{}, false, fmt.Errorf("store: media %d: %w", id, err)
	}
	return m, true, nil
}

// MediaByFilename is the live media row with this filename, the lowest id
// when several share it.
func MediaByFilename(ctx context.Context, q Querier, filename string) (Media, bool, error) {
	m, err := scanMedia(q.QueryRowContext(ctx, mediaByFilenameSQL, filename))
	if errors.Is(err, sql.ErrNoRows) {
		return Media{}, false, nil
	}
	if err != nil {
		return Media{}, false, fmt.Errorf("store: media by filename: %w", err)
	}
	return m, true, nil
}

// WebClippingByIDWithTrashed reads a web_clippings row, trashed or not.
func WebClippingByIDWithTrashed(ctx context.Context, q Querier, id int64) (WebClipping, bool, error) {
	c, err := scanClipping(q.QueryRowContext(ctx, webClippingByIDWithTrashedSQL, id))
	if errors.Is(err, sql.ErrNoRows) {
		return WebClipping{}, false, nil
	}
	if err != nil {
		return WebClipping{}, false, fmt.Errorf("store: web clipping %d: %w", id, err)
	}
	return c, true, nil
}
