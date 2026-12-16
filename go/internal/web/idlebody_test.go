package web

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// deadlineRecorder is a ResponseWriter whose connection read deadline a
// test can see.
type deadlineRecorder struct {
	*httptest.ResponseRecorder
	deadline time.Time
}

func (d *deadlineRecorder) SetReadDeadline(t time.Time) error {
	d.deadline = t
	return nil
}

// TestIdleBody_StaleCallbackLeavesTheNextReadAlone: a Read that returns as
// the idle timer expires leaves that timer's callback started but waiting
// for the lock (Stop reports false). When it runs after the next Read
// armed, it must not end that Read: an active upload would be cut early.
func TestIdleBody_StaleCallbackLeavesTheNextReadAlone(t *testing.T) {
	const body = "the rest of the upload"
	rw := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	b := &idleBody{ReadCloser: io.NopCloser(strings.NewReader(body)), rc: http.NewResponseController(rw), timeout: time.Hour}

	b.arm()
	stale := b.arming
	// The expiry, without waiting an hour: from here Stop reports false,
	// as it does once the callback has started.
	b.timer.Stop()
	b.disarm()
	b.arm()
	stale.fire()
	b.disarm()

	if !rw.deadline.IsZero() {
		t.Fatalf("the stale callback set a read deadline: %v", rw.deadline)
	}
	got, err := io.ReadAll(b)
	if err != nil || string(got) != body {
		t.Fatalf("the read after a stale callback: %q, %v", got, err)
	}
	if b.timedOut() {
		t.Error("the body counts as timed out")
	}
}
