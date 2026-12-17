package web

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/diegovogel/klog/internal/validate"
)

// readTimeout is the read deadline of a urlencoded or JSON body, and the
// longest a body waits for its budget (2.5).
const readTimeout = 30 * time.Second

type bodyKind uint8

const (
	otherBody bodyKind = iota
	formBody
	jsonBody
	multipartBody
)

// bodyKindOf is how PHP 8.5 and Laravel read a body (2.4). JSON when
// Content-Type contains /json or +json (Laravel's isJson), on any method:
// getInputSource reads json() first. Otherwise GET and HEAD read no body,
// and every other method is parsed as PHP parses a POST: Symfony's
// createFromGlobals runs request_parse_body for PUT, PATCH and DELETE on
// PHP 8.4 and later. The media type is the Content-Type lowercased and cut
// at the first ';', ',' or space, as PHP's SAPI reads it; anything else,
// no Content-Type included, is empty input (input_shape.json).
func bodyKindOf(r *http.Request) bodyKind {
	ct := r.Header.Get("Content-Type")
	if strings.Contains(ct, "/json") || strings.Contains(ct, "+json") {
		return jsonBody
	}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return otherBody
	}
	mt := strings.ToLower(ct)
	if i := strings.IndexAny(mt, ";, "); i >= 0 {
		mt = mt[:i]
	}
	switch mt {
	case "application/x-www-form-urlencoded":
		return formBody
	case "multipart/form-data":
		return multipartBody
	}
	return otherBody
}

var (
	// errTooLarge is ValidatePostSize's 413 for a body without
	// Content-Length that passed the limit while it was read.
	errTooLarge = errors.New("web: body over KLOG_MAX_REQUEST_SIZE")
	// errKeysTooLarge is TransformsRequest's PostTooLargeException: the
	// input's keys add up to more than 20 MiB.
	errKeysTooLarge = errors.New("web: input keys over 20 MiB")
	errBodyRead     = &HTTPError{Status: http.StatusBadRequest, Message: "Bad Request"}
	// errJSONTooLarge is a JSON body whose parsed values would cost more
	// than the whole memory budget: PHP's "Allowed memory size exhausted"
	// (D71).
	errJSONTooLarge = errors.New("web: JSON body has more values than KLOG_BODY_MEMORY_BUDGET allows")
)

// jsonValueCost is what one value of a JSON body costs in memory once it is
// parsed, cleaned, merged and validated as list items (measured about 1 KiB
// on memories.store), charged to the memory budget on top of the raw bytes
// (D71).
const jsonValueCost = 1024

// readBody reads a urlencoded or JSON body into memory within the memory
// budget and the 30 s read deadline, and parses and cleans it (TrimStrings
// and ConvertEmptyStringsToNull).
func (s *Server) readBody(rq *Request, kind bodyKind) (validate.Input, error) {
	st, r := rq.st, rq.R
	limit := s.d.Config.Uploads.MaxRequestSize
	n := r.ContentLength
	if n < 0 {
		n = limit
	}
	ctx, cancel := context.WithTimeout(r.Context(), readTimeout)
	defer cancel()
	rc := http.NewResponseController(st.raw)
	if dl, ok := ctx.Deadline(); ok {
		_ = rc.SetReadDeadline(dl)
		defer func() { _ = rc.SetReadDeadline(time.Time{}) }()
	}
	st.memHeld += s.memory.acquire(ctx, n)
	b, err := io.ReadAll(http.MaxBytesReader(st.raw, r.Body, limit))
	st.unread = false
	if err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			return validate.Input{}, errTooLarge
		}
		return validate.Input{}, errBodyRead
	}
	// Parsing copies the body into a string and builds strings no longer
	// than it, so while it parses a body costs up to three times its
	// bytes. That is reserved before the parse, so a request waiting for
	// budget holds no copy, and given back after: by then the raw bytes
	// are garbage and the parsed strings fit in what the bytes hold.
	bytesHeld := st.memHeld
	upper := bytesHeld + 2*int64(len(b))
	if kind == jsonBody {
		// A JSON body has no field limit (max_input_vars binds forms
		// only), and its parsed values cost far more than its bytes. PHP's
		// memory_limit bounds what one worker holds; here each value is
		// charged to the budget, and a body that could never fit is
		// refused while it is parsed (D71). JSONValuesAtMost bounds the
		// values from the bytes alone, and once the values are counted the
		// rest is given back.
		upper += int64(validate.JSONValuesAtMost(b)) * jsonValueCost
	}
	if upper = min(upper, s.memory.total); upper > st.memHeld {
		s.memory.grow(ctx, &st.memHeld, upper-st.memHeld)
	}
	if s.beforeBodyParse != nil {
		s.beforeBodyParse()
	}
	var in validate.Input
	charge := bytesHeld
	if kind == jsonBody {
		var values int
		var ok bool
		in, values, ok = validate.ParseJSONLimit(b, int(s.memory.total/jsonValueCost))
		if !ok {
			return validate.Input{}, errJSONTooLarge
		}
		charge = min(bytesHeld+int64(values)*jsonValueCost, s.memory.total)
	} else {
		// Fields past the 1,000th are dropped, as PHP drops them.
		in, _ = validate.ParseForm(b, validate.DefaultLimits)
	}
	if st.memHeld > charge {
		s.memory.release(st.memHeld - charge)
		st.memHeld = charge
	}
	return validate.Clean(in), nil
}

// query is the cleaned query string.
func query(r *http.Request) validate.Input {
	q, _ := validate.ParseQuery(r.URL.RawQuery, validate.DefaultLimits)
	return validate.Clean(q)
}

// stepBody builds rq.Input (2.4): the body with the query merged under
// it, as Laravel's input() merges getInputSource() over the query. A
// urlencoded or JSON body was read before routing (readEarly); GET and
// HEAD have only the query, unless the body is JSON. A multipart body is
// read up to the first file part after a _token text part here, the rest
// after the gates (2.5).
func (s *Server) stepBody(w http.ResponseWriter, rq *Request) error {
	q := query(rq.R)
	if bodyKindOf(rq.R) == multipartBody {
		in, err := s.readMultipartHead(rq, q)
		if err != nil {
			return err
		}
		rq.Input = in
		return nil
	}
	var body validate.Input
	if rq.st.form != nil {
		body = *rq.st.form
	}
	rq.Input = body.MergeUnder(q)
	return nil
}

// budget is a process-wide byte budget that a request waits on, as a
// request waits for a free PHP-FPM worker (2.5).
type budget struct {
	mu      sync.Mutex
	total   int64
	free    int64
	waiters []*waiter
}

type waiter struct {
	n     int64
	ready chan struct{}
}

func newBudget(total int64) *budget { return &budget{total: total, free: total} }

// acquire takes n bytes (at most the whole budget) and returns what it
// took. When ctx ends first, the connection is closed, as PHP-FPM's queue
// timeout would: the handler is aborted.
func (b *budget) acquire(ctx context.Context, n int64) int64 {
	n = min(max(n, 0), b.total)
	b.mu.Lock()
	if len(b.waiters) == 0 && b.free >= n {
		b.free -= n
		b.mu.Unlock()
		return n
	}
	w := &waiter{n: n, ready: make(chan struct{})}
	b.waiters = append(b.waiters, w)
	b.mu.Unlock()
	select {
	case <-w.ready:
		return n
	case <-ctx.Done():
		b.mu.Lock()
		for i, x := range b.waiters {
			if x == w {
				b.waiters = append(b.waiters[:i], b.waiters[i+1:]...)
				// The waiters behind this one queued only because it was
				// first: those that fit now must not wait for a release.
				b.grantLocked()
				b.mu.Unlock()
				panic(http.ErrAbortHandler)
			}
		}
		b.mu.Unlock()
		// Granted while ctx ended: give it back before aborting.
		b.release(n)
		panic(http.ErrAbortHandler)
	}
}

// grow adds n bytes to *held, what the request already holds of this
// budget, without ever waiting while it holds any: two multipart bodies
// that each hold some text and wait for more would wait on each other until
// the read deadline, and every body read queued behind them too. When the
// n bytes are not free at once, the holding is given back and the whole of
// it is waited for, so a waiting request holds nothing.
func (b *budget) grow(ctx context.Context, held *int64, n int64) {
	b.mu.Lock()
	if len(b.waiters) == 0 && b.free >= n {
		b.free -= n
		b.mu.Unlock()
		*held += n
		return
	}
	b.mu.Unlock()
	h := *held
	*held = 0
	b.release(h)
	*held = b.acquire(ctx, h+n)
}

func (b *budget) release(n int64) {
	if n <= 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.free += n
	b.grantLocked()
}

// grantLocked wakes the waiters at the head of the queue that fit, in
// order (FIFO: a waiter that does not fit holds back those behind it).
// b.mu is held.
func (b *budget) grantLocked() {
	for len(b.waiters) > 0 && b.free >= b.waiters[0].n {
		w := b.waiters[0]
		b.waiters = b.waiters[1:]
		b.free -= w.n
		close(w.ready)
	}
}

// available is the free part of the budget, for tests.
func (b *budget) available() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.free
}

// release undoes what the request held: its budgets and its spool folder.
func (s *Server) release(st *reqState) {
	s.removeSpool(st)
	s.memory.release(st.memHeld)
	st.memHeld = 0
	s.spool.release(st.spoolHeld)
	st.spoolHeld = 0
}
