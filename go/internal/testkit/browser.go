package testkit

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/diegovogel/klog/internal/clippings"
)

// Browser stands in for Chromium. The zero value is a machine with none;
// NewBrowser is one that works. A capture asks the proxy it is given for the
// page, redirects included, and writes PNG: what the proxy refuses is refused
// as for a real browser. It speaks no TLS to the fake internet, so pages are
// plain http.
type Browser struct {
	// Program is what Path returns; "" is no browser installed.
	Program string
	// Capture, when set, takes the place of fetching the page.
	Capture func(ctx context.Context, s clippings.Shot) error

	mu    sync.Mutex
	shots []clippings.Shot
}

// NewBrowser is an installed browser.
func NewBrowser() *Browser { return &Browser{Program: "/usr/bin/chromium"} }

// PNG is the picture the fake takes, one pixel.
func PNG() []byte {
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewGray(image.Rect(0, 0, 1, 1))); err != nil {
		panic(err)
	}
	return b.Bytes()
}

// Shots are the captures asked for, in order.
func (b *Browser) Shots() []clippings.Shot {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.shots)
}

// Path implements clippings.Browser.
func (b *Browser) Path() (string, error) {
	if b.Program == "" {
		return "", clippings.ErrChromiumNotFound
	}
	return b.Program, nil
}

// Version implements clippings.Browser.
func (b *Browser) Version(context.Context, string) (string, error) {
	if _, err := b.Path(); err != nil {
		return "", err
	}
	return "Chromium 1.2.3", nil
}

// Screenshot implements clippings.Browser.
func (b *Browser) Screenshot(ctx context.Context, s clippings.Shot) error {
	if _, err := b.Path(); err != nil {
		return err
	}
	b.mu.Lock()
	b.shots = append(b.shots, s)
	b.mu.Unlock()
	if b.Capture != nil {
		return b.Capture(ctx, s)
	}
	// The check's page is in its URL.
	if strings.HasPrefix(s.URL, "data:") {
		_, err := s.Out.Write(PNG())
		return err
	}
	transport := &http.Transport{Proxy: http.ProxyURL(&url.URL{Scheme: "http", Host: s.Proxy}), DisableKeepAlives: true}
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.URL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/html")
	res, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("testkit: the page: %w", err)
	}
	defer res.Body.Close()
	if _, err := io.Copy(io.Discard, res.Body); err != nil {
		return fmt.Errorf("testkit: the page: %w", err)
	}
	if s.RefuseErrorPage && res.StatusCode >= 400 && res.StatusCode <= 599 {
		return fmt.Errorf("The given url `%s` responds with code %d", s.URL, res.StatusCode)
	}
	_, err = s.Out.Write(PNG())
	return err
}
