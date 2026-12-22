package netguard

import (
	"context"
	"net/http"
	"time"
)

// Probe is UrlCheckController::probe: the status at the end of url's redirects,
// or an error when there is none.
func (c *Client) Probe(ctx context.Context, url string) (int, error) {
	r := Request{
		Method: http.MethodHead, URL: url, UserAgent: "Klog/1.0 (URL check)",
		Timeout: 5 * time.Second, ConnectTimeout: 3 * time.Second,
	}
	res, err := c.Do(ctx, r)
	if err != nil {
		return 0, err
	}
	if res.Status != http.StatusMethodNotAllowed && res.Status != http.StatusNotImplemented {
		return res.Status, nil
	}
	// Some servers refuse HEAD: ask for one byte and read only the status.
	r.Method, r.Range, r.StatusOnly = http.MethodGet, "bytes=0-0", true
	res, err = c.Do(ctx, r)
	if err != nil {
		return 0, err
	}
	return res.Status, nil
}
