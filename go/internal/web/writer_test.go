package web

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type readFromRecorder struct {
	*httptest.ResponseRecorder
	readFrom int
}

func (r *readFromRecorder) ReadFrom(src io.Reader) (int64, error) {
	r.readFrom++
	return io.Copy(r.ResponseRecorder.Body, src)
}

func writers(inner http.ResponseWriter) (*logWriter, *commitWriter) {
	cw := &commitWriter{inner: inner, s: &Server{}, rq: &Request{st: &reqState{}}}
	return &logWriter{inner: cw}, cw
}

func TestResponseWriter_Unwrap(t *testing.T) {
	rec := httptest.NewRecorder()
	lw, cw := writers(rec)
	if lw.Unwrap() != cw || cw.Unwrap() != rec {
		t.Fatal("Unwrap does not return the wrapped writer")
	}
	rc := http.NewResponseController(lw)
	if err := rc.SetReadDeadline(time.Time{}); err == nil {
		t.Error("a deadline reached a recorder that has none")
	}
	if err := rc.Flush(); err != nil {
		t.Fatal(err)
	}
	if !rec.Flushed || !cw.hooked || !lw.wrote || lw.status != http.StatusOK {
		t.Errorf("flush: flushed %v, hooked %v, logged %v %d", rec.Flushed, cw.hooked, lw.wrote, lw.status)
	}
}

func TestResponseWriter_ReadFrom(t *testing.T) {
	inner := &readFromRecorder{ResponseRecorder: httptest.NewRecorder()}
	lw, cw := writers(inner)
	n, err := io.Copy(lw, struct{ io.Reader }{strings.NewReader("hello")})
	if err != nil || n != 5 {
		t.Fatal(n, err)
	}
	if inner.readFrom != 1 || inner.Body.String() != "hello" {
		t.Errorf("ReadFrom reached the inner writer %d times, body %q", inner.readFrom, inner.Body)
	}
	if !cw.hooked || lw.bytes != 5 || lw.status != http.StatusOK {
		t.Errorf("hooked %v, logged %d bytes, status %d", cw.hooked, lw.bytes, lw.status)
	}
	// An inner writer without ReadFrom still gets the bytes.
	rec := httptest.NewRecorder()
	lw, _ = writers(rec)
	if _, err := io.Copy(lw, bytes.NewReader([]byte("abc"))); err != nil || rec.Body.String() != "abc" {
		t.Errorf("copy without ReadFrom: %q %v", rec.Body, err)
	}
}

func TestBudget_GrantsInOrder(t *testing.T) {
	b := newBudget(10)
	if got := b.acquire(context.Background(), 8); got != 8 {
		t.Fatal(got)
	}
	done := make(chan int64)
	go func() { done <- b.acquire(context.Background(), 5) }()
	select {
	case <-done:
		t.Fatal("granted while short")
	case <-time.After(50 * time.Millisecond):
	}
	b.release(8)
	if got := <-done; got != 5 || b.available() != 5 {
		t.Errorf("granted %d, %d left", got, b.available())
	}
}

func TestBudget_AbortsWhenTheWaitEnds(t *testing.T) {
	b := newBudget(10)
	b.acquire(context.Background(), 10)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	func() {
		defer func() {
			if v := recover(); v != http.ErrAbortHandler {
				t.Errorf("recovered %v, want http.ErrAbortHandler", v)
			}
		}()
		b.acquire(ctx, 5)
	}()
	b.release(10)
	if b.available() != 10 || len(b.waiters) != 0 {
		t.Errorf("%d available, %d waiting", b.available(), len(b.waiters))
	}
}

func TestAcceptableContentTypes(t *testing.T) {
	for in, want := range map[string]string{
		"":                                  "",
		"text/html;q=0.5, application/json": "application/json,text/html",
		`a/b;x="1,2", c/d`:                  `a/b;x="1,2",c/d`,
		"a/b;q=0.1,a/b":                     "a/b",
	} {
		if got := strings.Join(acceptableContentTypes(in), ","); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
