package web

import (
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/diegovogel/klog/internal/memories"
	"github.com/diegovogel/klog/internal/sanitize"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/validate"
)

// CardView is components/memory-card for one memory (MemoryCard and
// memory-card.blade.php). CSRF is the page's token, for the delete form's
// @csrf.
type CardView struct {
	ID                 int64
	Title, Types       string
	HasContent         bool
	Content            sanitize.HTML
	Clippings          []ClippingView
	Audio, Images      []MediaView
	Videos             []MediaView
	DateISO, DateHuman string
	ShowAuthor         bool
	Author             string
	Children           []string
	Tags               string
	HasTags            bool
	CSRF               string
}

// ClippingView is one web clipping of a card. Link is the whole anchor,
// built by sanitize.Link as Blade prints it (D64); the text is the title,
// or the URL when the title is NULL. ScreenshotURL is "" without a
// screenshot.
type ClippingView struct {
	Link          sanitize.HTML
	ScreenshotURL string
	HasContent    bool
	Content       sanitize.HTML
	DialogTitle   sanitize.HTML
}

// MediaView is one media row of a card: its media.show URL and mime type,
// and whether it is still being processed (pending or processing) or its
// optimization failed.
type MediaView struct {
	URL, MimeType      string
	Processing, Failed bool
}

// msgStoredContentEscaped is the warning HtmlSanitizer::storedHtml logs for
// a row whose stored content failed the stored-content check (D26).
const msgStoredContentEscaped = "Stored content failed the stored-content check and was printed escaped"

// cardViews is cardView of each card, in order.
func (s *Server) cardViews(rq *Request, cards []memories.Card, csrf string) ([]CardView, error) {
	views := make([]CardView, 0, len(cards))
	for _, c := range cards {
		v, err := s.cardView(rq, c, csrf)
		if err != nil {
			return nil, err
		}
		views = append(views, v)
	}
	return views, nil
}

// cardView builds a card's view model. Stored content that fails the
// stored-content check is printed escaped, with one warning naming the row
// (never the content).
func (s *Server) cardView(rq *Request, c memories.Card, csrf string) (CardView, error) {
	m := c.Memory
	v := CardView{
		ID:         m.ID,
		Title:      m.Title.V,
		Types:      strings.Join(c.Types, ", "),
		DateISO:    phpDate(c.Date, false),
		DateHuman:  phpDate(c.Date, true),
		ShowAuthor: c.ShowAuthor,
		Author:     c.Author,
		CSRF:       csrf,
	}
	if store.Truthy(m.Content) {
		html, ok := sanitize.StoredMemory(m.Content.V)
		if !ok {
			s.storedContentEscaped(rq, "memory_id", m.ID)
		}
		v.HasContent, v.Content = true, html
	}
	for _, cc := range c.Clippings {
		clip := cc.Clipping
		text := clip.URL
		if clip.Title.Valid {
			text = clip.Title.V
		}
		heading := "Archived text"
		if clip.Title.Valid {
			heading = clip.Title.V
		}
		// A fetched title keeps the page's bytes, so it is printed as PHP
		// prints it: html/template reads a NUL and bad UTF-8 otherwise.
		cv := ClippingView{Link: sanitize.Link(clip.URL, text), DialogTitle: sanitize.Escape(heading)}
		if cc.Screenshot != nil {
			u, err := s.mediaURL(*cc.Screenshot)
			if err != nil {
				return CardView{}, err
			}
			cv.ScreenshotURL = u
		}
		if store.Truthy(clip.Content) {
			html, ok := sanitize.StoredClipping(clip.Content.V)
			if !ok {
				s.storedContentEscaped(rq, "web_clipping_id", clip.ID)
			}
			cv.HasContent, cv.Content = true, html
		}
		v.Clippings = append(v.Clippings, cv)
	}
	var err error
	if v.Audio, err = s.mediaViews(c.Audio); err != nil {
		return CardView{}, err
	}
	if v.Images, err = s.mediaViews(c.Images); err != nil {
		return CardView{}, err
	}
	if v.Videos, err = s.mediaViews(c.Videos); err != nil {
		return CardView{}, err
	}
	for _, ch := range c.Children {
		v.Children = append(v.Children, ch.Name)
	}
	names := make([]string, len(c.Tags))
	for i, t := range c.Tags {
		names[i] = t.Name
	}
	v.Tags, v.HasTags = strings.Join(names, ", "), len(c.Tags) > 0
	return v, nil
}

func (s *Server) storedContentEscaped(rq *Request, attr string, id int64) {
	s.d.Logger.LogAttrs(rq.R.Context(), slog.LevelWarn, msgStoredContentEscaped, slog.Int64(attr, id))
}

func (s *Server) mediaViews(rows []store.Media) ([]MediaView, error) {
	var out []MediaView
	for _, md := range rows {
		u, err := s.mediaURL(md)
		if err != nil {
			return nil, err
		}
		out = append(out, MediaView{
			URL: u, MimeType: md.MimeType,
			Processing: md.ProcessingStatus == store.ProcessingPending || md.ProcessingStatus == store.ProcessingProcessing,
			Failed:     md.ProcessingStatus == store.ProcessingFailed,
		})
	}
	return out, nil
}

// mediaURL is Media's url attribute, route('media.show', $filename).
func (s *Server) mediaURL(md store.Media) (string, error) {
	return s.routePath("media.show", md.Filename)
}

// phpDate is Carbon's toDateString() ("Y-m-d"), or format('M j, Y') when
// human, in the time's own zone. PHP's "Y" is at least four digits, with a
// "-" before a year BCE ("-0001").
func phpDate(t time.Time, human bool) string {
	year := validate.PHPYear(t)
	if human {
		return t.Format("Jan") + " " + strconv.Itoa(t.Day()) + ", " + year
	}
	return year + "-" + t.Format("01-02")
}
