package memories

import (
	"context"
	"time"

	"github.com/diegovogel/klog/internal/store"
)

// SearchFilters are SearchRequest::filters(): a zero field filters nothing.
type SearchFilters struct {
	Types    []string // MemoryType values
	From, To *time.Time
	Children []int64
	UserID   *int64
}

// Search is GET /search's query (SearchService::search) and every card's
// data, ten to a page: the memories that match query, best first, or every
// memory newest first when query has nothing searchable, narrowed by f. The
// statements are the count, the page (only when the count is above 0) and
// the seven of store.LoadCardData (none for an empty page).
//
// page and now are as Feed takes them, and the errors are the same: an
// offset past int64 with matches present (D66) and a card whose memory_date
// is NULL or does not parse (D63).
func Search(ctx context.Context, q store.Querier, query string, f SearchFilters, page int, now time.Time) (FeedPage, error) {
	sf := store.SearchFilters{Match: MatchQuery(query), Types: f.Types, Children: f.Children, UserID: f.UserID}
	// From the start of the first day to the end of the last, each in the
	// offset its date was written in.
	if f.From != nil {
		sf.From = f.From.Format(time.DateOnly) + " 00:00:00"
	}
	if f.To != nil {
		sf.To = f.To.Format(time.DateOnly) + " 23:59:59"
	}
	rows, total, err := store.SearchPage(ctx, q, sf, PerPage, page)
	if err != nil {
		return FeedPage{}, err
	}
	out := FeedPage{Total: total, Page: page, PerPage: PerPage}
	if out.Cards, err = cards(ctx, q, rows, now); err != nil {
		return FeedPage{}, err
	}
	return out, nil
}
