package memories

import (
	"context"
	"fmt"
	"time"

	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/validate"
)

// PerPage is the feed's page size (paginate(10)).
const PerPage = 10

// Card is what one memory card shows (MemoryCard and memory-card.blade.php),
// before any HTML: the view model is web's.
type Card struct {
	Memory store.Memory
	// Date is the memory_date as asDateTime reads it
	// (validate.ParseStoredDateTime).
	Date time.Time
	// Author is the author's name; ShowAuthor is whether the card prints
	// it: more than one users row exists (User::multipleExist, every user
	// counted) and the author's row exists.
	Author     string
	ShowAuthor bool
	Types      []string // Memory::types
	// Images, Videos and Audio are the live media of each type, in the
	// card's order (by id).
	Images, Videos, Audio []store.Media
	Clippings             []ClippingCard // live clippings, by id
	Children              []store.Child  // live children, in the order they were attached
	Tags                  []store.Tag    // live tags, by tag id
}

// ClippingCard is one clipping of a card and its screenshot: the
// clipping's first live media row (morphOne), nil when it has none.
type ClippingCard struct {
	Clipping   store.WebClipping
	Screenshot *store.Media
}

// FeedPage is one page of GET / or of GET /search.
type FeedPage struct {
	Cards                []Card
	Total, Page, PerPage int
}

// Feed is GET /'s query, Memory::with('children', 'tags', 'user')
// ->latest('memory_date')->paginate(10), and every card's data, in a fixed
// number of statements: the count, the page (only when the count is above
// 0), and the seven of store.LoadCardData (none for an empty page). The
// order is memory_date DESC, then id DESC, the order PHP's plan gives
// (golden feed_order.json), NULL dates last.
//
// page is the current page, at least 1 (web resolves it as Laravel does).
// An offset past int64 with memories present is store.ErrFeedPageOverflow
// (D66, a 500). A memory on the page whose memory_date is NULL, or does not
// parse, is an error too, as the card's toDateString() fails in PHP (D63).
// now is the time a relative stored date is read against.
func Feed(ctx context.Context, q store.Querier, page int, now time.Time) (FeedPage, error) {
	rows, total, err := store.FeedPage(ctx, q, PerPage, page)
	if err != nil {
		return FeedPage{}, err
	}
	out := FeedPage{Total: total, Page: page, PerPage: PerPage}
	if out.Cards, err = cards(ctx, q, rows, now); err != nil {
		return FeedPage{}, err
	}
	return out, nil
}

// cards are the cards of a page's memories, in their order.
func cards(ctx context.Context, q store.Querier, rows []store.Memory, now time.Time) ([]Card, error) {
	if len(rows) == 0 {
		return nil, nil
	}
	data, err := store.LoadCardData(ctx, q, rows)
	if err != nil {
		return nil, err
	}
	out := make([]Card, 0, len(rows))
	for _, m := range rows {
		if !m.MemoryDate.Valid {
			return nil, fmt.Errorf("memories: memory %d has no memory_date: Call to a member function toDateString() on null", m.ID)
		}
		date, ok := validate.ParseStoredDateTime(m.MemoryDate.V, now)
		if !ok {
			return nil, fmt.Errorf("memories: memory %d: memory_date %q does not parse", m.ID, m.MemoryDate.V)
		}
		author, hasAuthor := data.AuthorNames[m.UserID]
		c := Card{
			Memory: m, Date: date, Author: author, ShowAuthor: data.MultipleUsers && hasAuthor,
			Types:    Types(m.Content, len(data.Clippings[m.ID]), data.Media[m.ID]),
			Children: data.Children[m.ID], Tags: data.Tags[m.ID],
		}
		for _, md := range data.Media[m.ID] {
			switch md.Type {
			case store.MediaImage:
				c.Images = append(c.Images, md)
			case store.MediaVideo:
				c.Videos = append(c.Videos, md)
			case store.MediaAudio:
				c.Audio = append(c.Audio, md)
			}
		}
		for _, clip := range data.Clippings[m.ID] {
			cc := ClippingCard{Clipping: clip}
			if shot, ok := data.Screenshots[clip.ID]; ok {
				cc.Screenshot = &shot
			}
			c.Clippings = append(c.Clippings, cc)
		}
		out = append(out, c)
	}
	return out, nil
}
