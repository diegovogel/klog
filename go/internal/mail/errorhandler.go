package mail

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"log/slog"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/diegovogel/klog/internal/secret"
	"github.com/diegovogel/klog/internal/store"
)

// ErrorOptions configure the error mail.
type ErrorOptions struct {
	// Next gets every record, mailed or not. The handler's own warnings go to
	// it alone, so a failing send is never mailed.
	Next   slog.Handler
	Sender Sender
	Site   Site
	Env    string // KLOG_MAINTAINER_EMAIL
	Now    func() time.Time
	// Secrets of 8 bytes or more are replaced wherever a mail would hold one.
	Secrets []secret.Value
	// Capacity is how many records may wait to be sent; 0 is 100.
	Capacity int
}

// ErrorHandler is PHP's EmailLogHandler: a slog.Handler that passes every
// record on and mails each one at error or above to the maintainer, once per
// message in 15 minutes. It sends after the call that logged, from a queue
// that never makes a caller wait.
//
// Only the message and a trace are mailed, never another attribute. The
// message is the "err" attribute's when there is one, as report($e) mails
// the exception's; the trace is the "stack" attribute without the arguments
// Go prints in it, else the errors "err" wraps.
type ErrorHandler struct {
	core *errorCore
	// next is core's Next with this handler's attributes and groups.
	next slog.Handler
	// err and stack are those attributes given to With; after WithGroup no
	// attribute is top level, so none is read.
	err     error
	stack   string
	grouped bool
}

// NewErrorHandler returns the handler. Until UseData and UseStore it keeps
// what it has mailed in memory and mails only o.Env.
func NewErrorHandler(o ErrorOptions) *ErrorHandler {
	return &ErrorHandler{core: newErrorCore(o), next: o.Next}
}

// UseData is the data folder, where a process without a database marks what
// it mailed, so that a restart loop does not mail on every start.
func (h *ErrorHandler) UseData(root *os.Root) {
	h.core.mu.Lock()
	defer h.core.mu.Unlock()
	h.core.root = root
}

// UseStore is the database: the users and settings that name recipients, and
// the record of what was mailed.
func (h *ErrorHandler) UseStore(db *store.DB) {
	h.core.mu.Lock()
	defer h.core.mu.Unlock()
	h.core.db = db
}

// Drain waits until nothing waits to be sent, or ctx ends.
func (h *ErrorHandler) Drain(ctx context.Context) error { return h.core.drain(ctx) }

// Close drains, then stops mailing: what ctx left unsent is dropped, and the
// send under way is cancelled. The database and the data folder may be closed
// after it.
func (h *ErrorHandler) Close(ctx context.Context) error { return h.core.close(ctx) }

// Pending is how many records wait to be sent or are being sent.
func (h *ErrorHandler) Pending() int {
	h.core.mu.Lock()
	defer h.core.mu.Unlock()
	return len(h.core.pending)
}

// Enabled is Next's, and true from error up whatever Next records.
func (h *ErrorHandler) Enabled(ctx context.Context, l slog.Level) bool {
	return l >= slog.LevelError || h.next.Enabled(ctx, l)
}

// ownRecord marks the context of the sender's own work, whose records are
// never mailed; mailOnly one whose records are mailed and not passed on.
type (
	ownRecord struct{}
	mailOnly  struct{}
)

// MailOnly is for a record the caller shows itself, as a command prints what
// PHP ends with an exception: it is mailed and not logged, so the command's
// output stays artisan's.
func MailOnly(ctx context.Context) context.Context { return context.WithValue(ctx, mailOnly{}, true) }

// Handle passes r on, and queues its mail.
func (h *ErrorHandler) Handle(ctx context.Context, r slog.Record) error {
	var err error
	if h.next.Enabled(ctx, r.Level) && (ctx.Value(mailOnly{}) == nil || r.Level < slog.LevelError) {
		err = h.next.Handle(ctx, r)
	}
	if r.Level >= slog.LevelError && ctx.Value(ownRecord{}) == nil {
		h.core.put(h.entry(r))
	}
	return err
}

// WithAttrs keeps the queue and reads "err" and "stack" from attrs.
func (h *ErrorHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	c := *h
	c.next = h.next.WithAttrs(attrs)
	for _, a := range attrs {
		c.read(a)
	}
	return &c
}

// WithGroup keeps the queue; attributes under a group are not read.
func (h *ErrorHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	c := *h
	c.next, c.grouped = h.next.WithGroup(name), true
	return &c
}

// read takes the first "err" that is an error and the first "stack" string.
func (h *ErrorHandler) read(a slog.Attr) {
	if h.grouped {
		return
	}
	v := a.Value.Resolve()
	switch a.Key {
	case "err":
		if err, ok := v.Any().(error); ok && h.err == nil {
			h.err = err
		}
	case "stack":
		if v.Kind() == slog.KindString && h.stack == "" {
			h.stack = v.String()
		}
	}
}

// entry is r's mail, built now: no error outlives the call that logged it.
func (h *ErrorHandler) entry(r slog.Record) pendingMail {
	c := *h
	r.Attrs(func(a slog.Attr) bool { c.read(a); return true })

	message, trace := r.Message, ""
	if c.err != nil {
		message = c.err.Error()
	}
	switch {
	case c.stack != "":
		trace = withoutArguments(c.stack)
	case c.err != nil:
		trace = chain(c.err)
	}
	message = h.core.scrub(withoutRefused(message, c.err))
	trace = h.core.scrub(withoutRefused(trace, c.err))

	key := md5.Sum([]byte(localPort.ReplaceAllString(message, "$1$2 ")))
	return pendingMail{
		key: "error_email:" + hex.EncodeToString(key[:]),
		report: ErrorReport{
			Level: levelName(r.Level), Message: cut(message), Trace: cut(trace), At: h.core.o.Now(),
		},
	}
}

// localPort is the near end of a network error, "tcp 127.0.0.1:50211->", a
// new port each time: without it one stalled server is one message.
var localPort = regexp.MustCompile(`(tcp|udp)([46]?) \S+->`)

// levelName is Monolog's name of the level.
func levelName(l slog.Level) string {
	switch {
	case l < slog.LevelError+4:
		return "Error"
	case l < slog.LevelError+8:
		return "Critical"
	case l < slog.LevelError+12:
		return "Alert"
	}
	return "Emergency"
}

// maxChain bounds a walk of wrapped errors: a chain can loop back on itself.
const maxChain = 50

// walk calls visit for err and the errors it wraps, depth first, and does
// not go below one that visit answers false for.
func walk(err error, visit func(error) bool) {
	left := maxChain
	var down func(error)
	down = func(e error) {
		if e == nil || left == 0 {
			return
		}
		left--
		if !visit(e) {
			return
		}
		switch x := e.(type) {
		case interface{ Unwrap() error }:
			down(x.Unwrap())
		case interface{ Unwrap() []error }:
			for _, inner := range x.Unwrap() {
				down(inner)
			}
		}
	}
	down(err)
}

// withoutRefused puts the mailed form in place of each error of err's chain
// that has one, wherever a wrapper's text repeats it.
func withoutRefused(text string, err error) string {
	walk(err, func(e error) bool {
		m, ok := e.(mailedForm)
		if ok {
			text = strings.ReplaceAll(text, e.Error(), m.Mailed())
		}
		return !ok
	})
	return text
}

// chain is err and what it wraps, a line each. Below an error with a mailed
// form nothing is listed: its parts hold what the form leaves out.
func chain(err error) string {
	var lines []string
	walk(err, func(e error) bool {
		lines = append(lines, e.Error())
		_, ok := e.(mailedForm)
		return !ok
	})
	return strings.Join(lines, "\n")
}

// arguments is what a stack's call line holds between its last parentheses.
var arguments = regexp.MustCompile(`(?m)^([^\t\n].*)\([^()\n]*\)$`)

// withoutArguments is a goroutine's stack (runtime/debug.Stack) without the
// argument words it prints, which can be parts of a password or a token.
func withoutArguments(stack string) string { return arguments.ReplaceAllString(stack, "$1()") }

// scrub replaces the configured secrets.
func (c *errorCore) scrub(s string) string {
	for _, v := range c.secrets {
		s = strings.ReplaceAll(s, v, secret.Redacted)
	}
	return s
}

// maxMailed bounds the message and the trace a mail carries.
const maxMailed = 64 << 10

func cut(s string) string {
	if len(s) <= maxMailed {
		return s
	}
	n := maxMailed
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "\n[cut]"
}
