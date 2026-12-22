package store

import (
	"context"
	"fmt"
	"strings"
)

// GET /search (SearchService::search): a count and one page of the live
// memories, in rank order when there is text and by date otherwise, narrowed
// by the filters. searchSQL assembles the statements from the constants
// here; the four base constants are whole statements on their own.
//
// The orders are what PHP's plans give for its "ORDER BY rank" and "ORDER BY
// memory_date DESC": equal ranks by id ascending, equal dates by id
// descending, as the feed.

const (
	searchCountSQL = `SELECT count(*) FROM memories WHERE memories.deleted_at IS NULL`
	searchListSQL  = `SELECT memories.id, memories.title, memories.content, memories.created_at, memories.updated_at,
memories.deleted_at, memories.memory_date, memories.user_id FROM memories WHERE memories.deleted_at IS NULL`
	searchMatchCountSQL = `SELECT count(*) FROM memories JOIN memories_fts ON memories_fts.rowid = memories.id
WHERE memories_fts MATCH ? AND memories.deleted_at IS NULL`
	searchMatchListSQL = `SELECT memories.id, memories.title, memories.content, memories.created_at, memories.updated_at,
memories.deleted_at, memories.memory_date, memories.user_id FROM memories
JOIN memories_fts ON memories_fts.rowid = memories.id
WHERE memories_fts MATCH ? AND memories.deleted_at IS NULL`

	// One condition of the type filter each; the chosen ones are joined by OR
	// (Memory::scopeFilterByTypes).
	searchTypeText = `(memories.content IS NOT NULL AND memories.content != '')`
	// A list, not PHP's correlated EXISTS: web_clippings has no index on
	// memory_id, so that one scans the table once for every memory it tests.
	// Both match the same rows.
	searchTypeWebclip = `memories.id IN (SELECT web_clippings.memory_id FROM web_clippings
WHERE web_clippings.deleted_at IS NULL)`
	searchTypePhoto = `EXISTS (SELECT 1 FROM media WHERE media.mediable_id = memories.id AND media.mediable_type = 'memory'
AND media.type = 'image' AND media.deleted_at IS NULL)`
	searchTypeVideo = `EXISTS (SELECT 1 FROM media WHERE media.mediable_id = memories.id AND media.mediable_type = 'memory'
AND media.type = 'video' AND media.deleted_at IS NULL)`
	searchTypeAudio = `EXISTS (SELECT 1 FROM media WHERE media.mediable_id = memories.id AND media.mediable_type = 'memory'
AND media.type = 'audio' AND media.deleted_at IS NULL)`

	searchFrom     = ` AND memories.memory_date >= ?`
	searchTo       = ` AND memories.memory_date <= ?`
	searchChildren = ` AND EXISTS (SELECT 1 FROM children JOIN child_memory ON child_memory.child_id = children.id
WHERE child_memory.memory_id = memories.id AND children.id IN (?) AND children.deleted_at IS NULL)`
	searchUser = ` AND memories.user_id = ?`

	searchByDate = ` ORDER BY memories.memory_date DESC, memories.id DESC LIMIT ? OFFSET ?`
	searchByRank = ` ORDER BY memories_fts.rank, memories.id LIMIT ? OFFSET ?`
)

// SearchFilters narrow a search. A zero field filters nothing.
type SearchFilters struct {
	Match    string   // the FTS5 MATCH expression; "" orders by date
	Types    []string // MemoryType values, any of which matches
	From, To string   // stored datetimes, both inclusive
	Children []int64  // any of these live children
	UserID   *int64
}

// searchSQL is the count statement of f, or its page statement.
func searchSQL(f SearchFilters, count bool) string {
	var b strings.Builder
	switch {
	case f.Match != "" && count:
		b.WriteString(searchMatchCountSQL)
	case f.Match != "":
		b.WriteString(searchMatchListSQL)
	case count:
		b.WriteString(searchCountSQL)
	default:
		b.WriteString(searchListSQL)
	}
	// A repeated type repeats its condition, as PHP's query does.
	var types []string
	for _, t := range f.Types {
		switch t {
		case "text":
			types = append(types, searchTypeText)
		case "webclip":
			types = append(types, searchTypeWebclip)
		case "photo":
			types = append(types, searchTypePhoto)
		case "video":
			types = append(types, searchTypeVideo)
		case "audio":
			types = append(types, searchTypeAudio)
		}
	}
	if len(types) > 0 {
		b.WriteString(" AND (" + strings.Join(types, " OR ") + ")")
	}
	if f.From != "" {
		b.WriteString(searchFrom)
	}
	if f.To != "" {
		b.WriteString(searchTo)
	}
	if len(f.Children) > 0 {
		b.WriteString(inList(searchChildren, len(f.Children)))
	}
	if f.UserID != nil {
		b.WriteString(searchUser)
	}
	switch {
	case count:
	case f.Match != "":
		b.WriteString(searchByRank)
	default:
		b.WriteString(searchByDate)
	}
	return b.String()
}

// searchArgs are the arguments of searchSQL's placeholders, but for the page
// statement's limit and offset.
func searchArgs(f SearchFilters) []any {
	var args []any
	if f.Match != "" {
		args = append(args, f.Match)
	}
	if f.From != "" {
		args = append(args, f.From)
	}
	if f.To != "" {
		args = append(args, f.To)
	}
	args = append(args, int64Args(f.Children)...)
	if f.UserID != nil {
		args = append(args, *f.UserID)
	}
	return args
}

// SearchPage is the count of the memories f matches, then, only when it is
// above 0, the rows of the page, as paginate() runs them. page is at least 1;
// an offset that overflows with matches present is ErrPageOverflow (D66).
func SearchPage(ctx context.Context, q Querier, f SearchFilters, perPage, page int) (rows []Memory, total int, err error) {
	if perPage < 1 || page < 1 {
		return nil, 0, fmt.Errorf("store: search page %d of %d per page", page, perPage)
	}
	args := searchArgs(f)
	if err := q.QueryRowContext(ctx, searchSQL(f, true), args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("store: count search results: %w", err)
	}
	if total == 0 {
		return nil, 0, nil
	}
	offset, err := pageOffset(perPage, page)
	if err != nil {
		return nil, total, err
	}
	rows, err = queryRows(ctx, q, "search page", searchSQL(f, false), scanMemory, append(args, perPage, offset)...)
	return rows, total, err
}
