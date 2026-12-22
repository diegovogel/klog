// Package clippings archives the pages web clippings point to.
package clippings

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/diegovogel/klog/internal/netguard"
	"github.com/diegovogel/klog/internal/sanitize"
	"github.com/diegovogel/klog/internal/store"
)

// Fetcher fetches the text of web clippings (WebClippingContentService and
// FetchClippingContent).
type Fetcher struct {
	DB  *store.DB
	Net *netguard.Client
	Now func() time.Time
	Log *slog.Logger
}

// Text is the readable text of the page at url, and its title ("" for none).
// ok is false when there is none to keep: the address is not public, the
// page is over the size limit or answers other than 2xx, or has no text. err
// is a fetch that failed, which the caller reports.
func (f *Fetcher) Text(ctx context.Context, url string) (title string, content sanitize.HTML, ok bool, err error) {
	res, err := f.Net.Do(ctx, netguard.Request{
		Method: "GET", URL: url, UserAgent: "Klog/1.0 (personal archiver)",
		Timeout: 15 * time.Second, ConnectTimeout: 10 * time.Second, MaxBody: netguard.MaxBodyBytes,
	})
	switch {
	case errors.Is(err, netguard.ErrNotPublic) || errors.Is(err, netguard.ErrTooLarge):
		return "", content, false, nil
	case err != nil:
		return "", content, false, err
	case res.Status < 200 || res.Status >= 300:
		return "", content, false, nil
	}
	title, content, ok = sanitize.Extract(res.Body)
	return title, content, ok, nil
}

// Outcome is what became of one clipping.
type Outcome int

const (
	Fetched Outcome = iota
	NoContent
	Failed
)

// Progress is told what Run does, as it does it.
type Progress struct {
	Found func(n int) error
	// Item gets the error of a Failed clipping. An error either returns ends
	// the run.
	Item func(url string, o Outcome, err error) error
}

// Result counts a run.
type Result struct{ Total, Fetched, Remaining int }

// Run fetches up to limit clippings with no content (all when limit is not
// above 0). Each try is counted before it is made, and a clipping that fails
// is logged and does not stop the others. A canceled ctx does: what it
// interrupts is not a failed fetch.
func (f *Fetcher) Run(ctx context.Context, limit int64, p Progress) (Result, error) {
	var res Result
	list, err := store.ClippingsNeedingContent(ctx, f.DB.Read(), limit)
	if err != nil {
		return res, err
	}
	res.Total = len(list)
	if err := p.Found(res.Total); err != nil || res.Total == 0 {
		return res, err
	}
	for _, c := range list {
		if err := f.DB.Write(ctx, func(tx *store.Tx) error {
			return store.IncrementFetchAttempts(tx.Context(), tx, c.ID, f.Now())
		}); err != nil {
			return res, err
		}
		outcome, err := f.fetch(ctx, c)
		if err != nil {
			if ctx.Err() != nil {
				return res, ctx.Err()
			}
			f.Log.Error(fmt.Sprintf("Content fetch failed for WebClipping #%d", c.ID), "url", c.URL, "error", err.Error())
		}
		if outcome == Fetched {
			res.Fetched++
		}
		if err := p.Item(c.URL, outcome, err); err != nil {
			return res, err
		}
	}
	res.Remaining, err = store.CountClippingsNeedingContent(ctx, f.DB.Read())
	return res, err
}

func (f *Fetcher) fetch(ctx context.Context, c store.PendingClipping) (Outcome, error) {
	title, content, ok, err := f.Text(ctx, c.URL)
	switch {
	case err != nil:
		return Failed, err
	case !ok:
		return NoContent, nil
	}
	err = f.DB.Write(ctx, func(tx *store.Tx) error {
		return store.SetClippingContent(tx.Context(), tx, c.ID, store.Text{V: title, Valid: title != ""}, content.String(), f.Now())
	})
	if err != nil {
		return Failed, err
	}
	return Fetched, nil
}
