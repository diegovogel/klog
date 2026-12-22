package web

import (
	"net/http"

	"github.com/diegovogel/klog/internal/memories"
	"github.com/diegovogel/klog/internal/sanitize"
)

// FeedPage is memory-feed: the cards of the page and its pagination, or
// the empty state when the page has no memories (none at all, or a page
// past the last).
type FeedPage struct {
	Page
	Cards      []CardView
	Pagination PaginationView
	Empty      bool
}

// feed is GET / (routes/web.php): Memory::with('children', 'tags',
// 'user')->latest('memory_date')->paginate(10) through memory-feed.blade.php.
// The page comes from "page" as Laravel resolves it. A page whose offset
// overflows while memories exist (D66), or a card whose memory_date is NULL
// or does not parse (D63), is a 500, as in PHP. The flash a store or delete
// left ("Memory saved.", "Memory deleted.") is consumed and not shown (D11):
// the layout prints no flash.
func (s *Server) feed(w http.ResponseWriter, rq *Request) error {
	fp, err := memories.Feed(rq.R.Context(), s.d.DB.Read(), currentPage(rq.Input), rq.Now)
	if err != nil {
		return err
	}
	// The layout's title is a component attribute there, title="Feed – {{
	// config('app.name') }}": Blade escapes the echo inside the attribute
	// (sanitizeComponentAttribute) and the layout's {{ $title }} escapes the
	// result again, so the app name is escaped twice.
	page := FeedPage{Page: s.page(rq, "Feed – "+sanitize.Escape(s.d.Config.AppName).String())}
	if len(fp.Cards) == 0 {
		page.Empty = true
		return s.render(w, rq, http.StatusOK, "memory-feed", page)
	}
	page.Cards = make([]CardView, 0, len(fp.Cards))
	for _, c := range fp.Cards {
		v, err := s.cardView(rq, c, page.CSRF)
		if err != nil {
			return err
		}
		page.Cards = append(page.Cards, v)
	}
	page.Pagination = paginationView(fp.Page, fp.PerPage, fp.Total, len(fp.Cards), feedURL)
	return s.render(w, rq, http.StatusOK, "memory-feed", page)
}

// memoriesDeps is the memories package's view of the server's Deps.
func (s *Server) memoriesDeps() memories.Deps {
	return memories.Deps{DB: s.d.DB, Data: s.d.Data, Now: s.d.Now, Rand: s.d.Rand, Logger: s.d.Logger, Removals: s.d.Removals}
}
