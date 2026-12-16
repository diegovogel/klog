package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/diegovogel/klog/internal/sanitize"
)

// The memories_fts index (architecture 4.5). Its write statements live in
// memories.go, with the other writers the index depends on; this file runs
// them and recomputes what the index should hold.
//
// A memory's row (SearchIndexer::index): title or "", the content through
// sanitize.IndexText, the names of its live tags joined by one space, and
// the URLs of its live clippings joined by one space. The orders are what
// PHP's eager loads return under SQLite's plan, pinned by golden
// feed_order.json: tags by tag id (the pivot's unique (memory_id, tag_id)
// index), clippings by id.

const (
	memoryForIndexWithTrashedSQL = `SELECT title, content, deleted_at FROM memories WHERE id = ?`
	indexTagNamesSQL             = `SELECT tags.name FROM memory_tag JOIN tags ON tags.id = memory_tag.tag_id
WHERE memory_tag.memory_id = ? AND tags.deleted_at IS NULL ORDER BY tags.id`
	indexClippingURLsSQL = `SELECT url FROM web_clippings WHERE memory_id = ? AND deleted_at IS NULL ORDER BY id`

	// The same three reads for every live memory at once.
	liveMemoriesForIndexSQL = `SELECT id, title, content FROM memories WHERE deleted_at IS NULL ORDER BY id`
	allIndexTagNamesSQL     = `SELECT memory_tag.memory_id, tags.name FROM memory_tag JOIN tags ON tags.id = memory_tag.tag_id
WHERE tags.deleted_at IS NULL ORDER BY memory_tag.memory_id, tags.id`
	allIndexClippingURLsSQL = `SELECT memory_id, url FROM web_clippings WHERE deleted_at IS NULL ORDER BY memory_id, id`

	searchRowsSQL    = `SELECT rowid, title, content, tag_names, clipping_urls FROM memories_fts ORDER BY rowid`
	searchRowByIDSQL = `SELECT rowid, title, content, tag_names, clipping_urls FROM memories_fts WHERE rowid = ?`
)

// reindex replaces the memory's search row (SearchIndexer::index: DELETE
// then INSERT). A trashed or missing memory gets no row: nothing in Go
// indexes one, and CheckSearchIndex counts such a row as drift.
func reindex(ctx context.Context, tx *Tx, memoryID int64) error {
	var title, content, deleted Text
	err := tx.QueryRowContext(ctx, memoryForIndexWithTrashedSQL, memoryID).Scan(&title, &content, &deleted)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && deleted.Valid) {
		return unindex(ctx, tx, memoryID)
	}
	if err != nil {
		return fmt.Errorf("store: index memory %d: %w", memoryID, err)
	}
	tags, err := queryStrings(ctx, tx, indexTagNamesSQL, memoryID)
	if err != nil {
		return fmt.Errorf("store: index memory %d: tags: %w", memoryID, err)
	}
	urls, err := queryStrings(ctx, tx, indexClippingURLsSQL, memoryID)
	if err != nil {
		return fmt.Errorf("store: index memory %d: clippings: %w", memoryID, err)
	}
	row := searchRow(memoryID, title, content, tags, urls)
	if err := unindex(ctx, tx, memoryID); err != nil {
		return err
	}
	return insertSearchRow(ctx, tx, row)
}

// unindex removes the memory's search row, if it has one
// (SearchIndexer::remove).
func unindex(ctx context.Context, tx *Tx, memoryID int64) error {
	if _, err := tx.ExecContext(ctx, deleteSearchRowSQL, memoryID); err != nil {
		return fmt.Errorf("store: unindex memory %d: %w", memoryID, err)
	}
	return nil
}

func insertSearchRow(ctx context.Context, tx *Tx, r SearchRow) error {
	if _, err := tx.ExecContext(ctx, insertSearchRowSQL, r.MemoryID, r.Title, r.Content, r.TagNames, r.ClippingURLs); err != nil {
		return fmt.Errorf("store: index memory %d: %w", r.MemoryID, err)
	}
	return nil
}

// searchRow is the row SearchIndexer::index writes.
func searchRow(id int64, title, content Text, tags, urls []string) SearchRow {
	return SearchRow{
		MemoryID:     id,
		Title:        NewText(title.V),
		Content:      NewText(sanitize.IndexText(content.V)),
		TagNames:     NewText(strings.Join(tags, " ")),
		ClippingURLs: NewText(strings.Join(urls, " ")),
	}
}

// expectedSearchRows recomputes the row of every live memory, in id order,
// with three reads whatever the number of memories. It holds every row in
// memory at once (PHP's rebuild chunks 200 memories at a time): fine for a
// family archive, and the first thing to stream if one grows past that.
func expectedSearchRows(ctx context.Context, q Querier) ([]SearchRow, error) {
	type memo struct {
		id             int64
		title, content Text
	}
	rows, err := q.QueryContext(ctx, liveMemoriesForIndexSQL)
	if err != nil {
		return nil, fmt.Errorf("store: memories to index: %w", err)
	}
	var memos []memo
	for rows.Next() {
		var m memo
		if err := rows.Scan(&m.id, &m.title, &m.content); err != nil {
			rows.Close()
			return nil, fmt.Errorf("store: memories to index: %w", err)
		}
		memos = append(memos, m)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: memories to index: %w", err)
	}
	tags, err := stringsByID(ctx, q, allIndexTagNamesSQL)
	if err != nil {
		return nil, fmt.Errorf("store: tags to index: %w", err)
	}
	urls, err := stringsByID(ctx, q, allIndexClippingURLsSQL)
	if err != nil {
		return nil, fmt.Errorf("store: clippings to index: %w", err)
	}
	out := make([]SearchRow, len(memos))
	for i, m := range memos {
		out[i] = searchRow(m.id, m.title, m.content, tags[m.id], urls[m.id])
	}
	return out, nil
}

// stringsByID reads (id, text) rows into lists by id, in row order.
func stringsByID(ctx context.Context, q Querier, query string) (map[int64][]string, error) {
	rows, err := q.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64][]string{}
	for rows.Next() {
		var id int64
		var s string
		if err := rows.Scan(&id, &s); err != nil {
			return nil, err
		}
		out[id] = append(out[id], s)
	}
	return out, rows.Err()
}

// RebuildSearchIndex is SearchIndexer::rebuild (`klog search reindex`, the
// importer): it empties memories_fts and writes the row of every live
// memory, and returns how many it wrote.
func RebuildSearchIndex(ctx context.Context, tx *Tx) (int, error) {
	want, err := expectedSearchRows(ctx, tx)
	if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, clearSearchIndexSQL); err != nil {
		return 0, fmt.Errorf("store: clear the search index: %w", err)
	}
	for _, r := range want {
		if err := insertSearchRow(ctx, tx, r); err != nil {
			return 0, err
		}
	}
	return len(want), nil
}

// CheckSearchIndex recomputes the row of every live memory and compares
// memories_fts with it (architecture 4.5). A missing row, a row whose
// columns differ, and a row of a trashed or missing memory are each drift;
// the error names the lowest memory id that drifted and counts the rest.
func CheckSearchIndex(ctx context.Context, q Querier) error {
	want, err := expectedSearchRows(ctx, q)
	if err != nil {
		return err
	}
	have, err := searchRows(ctx, q)
	if err != nil {
		return err
	}
	var problems []string
	i, j := 0, 0
	for i < len(want) || j < len(have) {
		switch {
		case j == len(have) || (i < len(want) && want[i].MemoryID < have[j].MemoryID):
			problems = append(problems, fmt.Sprintf("memory %d has no search row", want[i].MemoryID))
			i++
		case i == len(want) || have[j].MemoryID < want[i].MemoryID:
			problems = append(problems, fmt.Sprintf("search row %d belongs to no live memory", have[j].MemoryID))
			j++
		default:
			if d := searchRowDiff(have[j], want[i]); d != "" {
				problems = append(problems, fmt.Sprintf("memory %d: %s", want[i].MemoryID, d))
			}
			i++
			j++
		}
	}
	switch len(problems) {
	case 0:
		return nil
	case 1:
		return fmt.Errorf("store: search index out of date: %s", problems[0])
	}
	return fmt.Errorf("store: search index out of date: %s (and %d more)", problems[0], len(problems)-1)
}

// searchRowDiff names the first column of have that differs from want.
func searchRowDiff(have, want SearchRow) string {
	for _, c := range []struct {
		name       string
		have, want Text
	}{
		{"title", have.Title, want.Title},
		{"content", have.Content, want.Content},
		{"tag_names", have.TagNames, want.TagNames},
		{"clipping_urls", have.ClippingURLs, want.ClippingURLs},
	} {
		if c.have != c.want {
			return fmt.Sprintf("%s is %s, want %q", c.name, showText(c.have), c.want.V)
		}
	}
	return ""
}

func showText(t Text) string {
	if !t.Valid {
		return "NULL"
	}
	return fmt.Sprintf("%q", t.V)
}

func searchRows(ctx context.Context, q Querier) ([]SearchRow, error) {
	rows, err := q.QueryContext(ctx, searchRowsSQL)
	if err != nil {
		return nil, fmt.Errorf("store: search rows: %w", err)
	}
	defer rows.Close()
	var out []SearchRow
	for rows.Next() {
		var r SearchRow
		if err := rows.Scan(&r.MemoryID, &r.Title, &r.Content, &r.TagNames, &r.ClippingURLs); err != nil {
			return nil, fmt.Errorf("store: search rows: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: search rows: %w", err)
	}
	return out, nil
}

// SearchRowByID reads the memories_fts row of one memory.
func SearchRowByID(ctx context.Context, q Querier, memoryID int64) (SearchRow, bool, error) {
	var r SearchRow
	err := q.QueryRowContext(ctx, searchRowByIDSQL, memoryID).Scan(&r.MemoryID, &r.Title, &r.Content, &r.TagNames, &r.ClippingURLs)
	if errors.Is(err, sql.ErrNoRows) {
		return SearchRow{}, false, nil
	}
	if err != nil {
		return SearchRow{}, false, fmt.Errorf("store: search row %d: %w", memoryID, err)
	}
	return r, true, nil
}
