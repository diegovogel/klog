package testkit_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/diegovogel/klog/internal/clippings"
	"github.com/diegovogel/klog/internal/testkit"
)

func TestBrowser_NoneIsInstalledUnlessATestSaysSo(t *testing.T) {
	a := testkit.New(t)
	if _, err := a.Browser.Path(); !errors.Is(err, clippings.ErrChromiumNotFound) {
		t.Errorf("the default browser: %v", err)
	}
	b := testkit.NewBrowser()
	if got := testkit.New(t, testkit.WithBrowser(b)).Browser; got != b {
		t.Errorf("the app's browser is %T", got)
	}
}

func TestBrowser_AsksItsProxyForThePage(t *testing.T) {
	var asked []string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.String())
		if r.URL.Path == "/gone" {
			w.WriteHeader(http.StatusGone)
		}
	}))
	defer proxy.Close()
	b := testkit.NewBrowser()
	var out bytes.Buffer
	shot := clippings.Shot{URL: "http://public.example/", Proxy: proxy.Listener.Addr().String(), Out: &out}
	if err := b.Screenshot(context.Background(), shot); err != nil || !bytes.Equal(out.Bytes(), testkit.PNG()) {
		t.Errorf("a capture: %v, %d bytes", err, out.Len())
	}
	out.Reset()
	shot.URL, shot.RefuseErrorPage = "http://public.example/gone", true
	if err := b.Screenshot(context.Background(), shot); err == nil || !strings.Contains(err.Error(), "responds with code 410") || out.Len() != 0 {
		t.Errorf("an error page: %v, %d bytes", err, out.Len())
	}
	if len(asked) != 2 || asked[0] != "http://public.example/" || len(b.Shots()) != 2 {
		t.Errorf("asked %q, %d shots", asked, len(b.Shots()))
	}
}
