package mail

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/validate"
)

// The queue and the sender of ErrorHandler.

const (
	defaultCapacity = 100
	throttle        = 15 * time.Minute // one mail per message
	queryTimeout    = 5 * time.Second
	// marker starts the name of a file that says a message was mailed, under
	// the data folder's locks/.
	marker = "errormail-"
)

// queueFull is logged once when records stop being queued, until the queue
// has emptied.
const queueFull = "The error mail queue is full; records are in this log only"

type pendingMail struct {
	key    string
	report ErrorReport
}

// errorCore is what every handler made from one ErrorHandler shares.
type errorCore struct {
	o       ErrorOptions
	log     *slog.Logger // over o.Next alone
	secrets []string
	// ctx ends when close gives up on what is left.
	ctx    context.Context
	cancel context.CancelFunc

	mu      sync.Mutex
	root    *os.Root
	db      *store.DB
	queue   []pendingMail
	pending map[string]bool // keys queued or being sent
	changed chan struct{}   // closed and replaced when the sender finishes one
	running bool            // the sender goroutine
	full    bool            // queueFull was logged
	closed  bool
	memory  map[string]time.Time // key to the end of its window
}

func newErrorCore(o ErrorOptions) *errorCore {
	if o.Capacity <= 0 {
		o.Capacity = defaultCapacity
	}
	c := &errorCore{
		o: o, log: slog.New(o.Next),
		pending: map[string]bool{}, changed: make(chan struct{}), memory: map[string]time.Time{},
	}
	c.ctx, c.cancel = context.WithCancel(context.WithValue(context.Background(), ownRecord{}, true))
	for _, s := range o.Secrets {
		if len(s.Reveal()) >= 8 {
			c.secrets = append(c.secrets, s.Reveal())
		}
	}
	return c
}

// put queues m and never waits: a full queue leaves the record in the log
// only. A message already waiting is not queued twice.
func (c *errorCore) put(m pendingMail) {
	c.mu.Lock()
	warn := false
	switch {
	case c.closed || c.pending[m.key]:
	case len(c.queue) >= c.o.Capacity:
		warn, c.full = !c.full, true
	default:
		c.queue = append(c.queue, m)
		c.pending[m.key] = true
		if !c.running {
			c.running = true
			go c.run()
		}
	}
	c.mu.Unlock()
	if warn {
		c.log.WarnContext(c.ctx, queueFull)
	}
}

// run sends what is queued, and ends when nothing is.
func (c *errorCore) run() {
	for {
		c.mu.Lock()
		if len(c.queue) == 0 {
			c.running, c.full = false, false
			c.signal()
			c.mu.Unlock()
			return
		}
		m := c.queue[0]
		c.queue = c.queue[1:]
		c.mu.Unlock()

		c.send(m)

		c.mu.Lock()
		delete(c.pending, m.key)
		c.signal()
		c.mu.Unlock()
	}
}

// signal wakes every drain; the caller holds mu.
func (c *errorCore) signal() {
	close(c.changed)
	c.changed = make(chan struct{})
}

func (c *errorCore) drain(ctx context.Context) error {
	for {
		c.mu.Lock()
		idle, changed, left := !c.running, c.changed, len(c.pending)
		c.mu.Unlock()
		if idle {
			return nil
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return fmt.Errorf("mail: %d error mails not sent: %w", left, ctx.Err())
		}
	}
}

func (c *errorCore) close(ctx context.Context) error {
	err := c.drain(ctx)
	c.mu.Lock()
	c.closed = true
	for _, m := range c.queue {
		delete(c.pending, m.key)
	}
	c.queue = nil
	c.mu.Unlock()
	c.cancel()
	if err != nil {
		// The cancelled send ends at once; a sender deaf to it is left.
		wait, done := context.WithTimeout(context.Background(), time.Second)
		defer done()
		_ = c.drain(wait)
	}
	return err
}

// send mails m, unless it was mailed within the window. The window starts
// after the attempt, whether or not anyone got the mail, as PHP's cache key.
func (c *errorCore) send(m pendingMail) {
	defer func() {
		if v := recover(); v != nil {
			c.log.ErrorContext(c.ctx, fmt.Sprint("panic while sending an error email: ", v))
		}
	}()
	c.mu.Lock()
	db, root := c.db, c.root
	until, remembered := c.memory[m.key]
	c.mu.Unlock()
	if remembered && until.After(c.o.Now()) || c.mailed(db, root, m.key) {
		return
	}
	if c.deliver(db, m.report) && c.ctx.Err() == nil { // else close cut the attempt short
		c.remember(db, root, m.key)
	}
}

// mailed reports whether the database, or without one a marker file, says key
// was mailed. A database that cannot be read says no, as PHP's cache.
func (c *errorCore) mailed(db *store.DB, root *os.Root, key string) bool {
	if db != nil {
		ctx, cancel := context.WithTimeout(c.ctx, queryTimeout)
		defer cancel()
		_, found, err := store.GetKV(ctx, db.Read(), key, c.o.Now())
		return err == nil && found
	}
	return root != nil && c.marked(root, markerName(key))
}

// remember starts key's window: in the database, else in memory and, without
// a database at all, in a marker file.
func (c *errorCore) remember(db *store.DB, root *os.Root, key string) {
	now := c.o.Now()
	until := now.Add(throttle)
	if db != nil {
		ctx, cancel := context.WithTimeout(c.ctx, queryTimeout)
		defer cancel()
		if db.Write(ctx, func(tx *store.Tx) error { return store.PutKV(ctx, tx, key, "1", until) }) == nil {
			return
		}
	}
	c.mu.Lock()
	for k, end := range c.memory {
		if !end.After(now) {
			delete(c.memory, k)
		}
	}
	c.memory[key] = until
	c.mu.Unlock()
	if db == nil && root != nil {
		c.mark(root, markerName(key), until)
	}
}

func markerName(key string) string { return marker + key[strings.LastIndexByte(key, ':')+1:] }

// marked reports whether the marker file's window has not ended.
func (c *errorCore) marked(root *os.Root, name string) bool {
	raw, err := root.ReadFile("locks/" + name)
	if err != nil {
		return false
	}
	until, err := strconv.ParseInt(string(raw), 10, 64)
	return err == nil && until > c.o.Now().Unix()
}

// mark writes key's marker and removes those whose window has ended. A
// failure is ignored: the process still remembers.
func (c *errorCore) mark(root *os.Root, name string, until time.Time) {
	if err := root.MkdirAll("locks", 0o700); err != nil {
		return
	}
	_ = root.WriteFile("locks/"+name, []byte(strconv.FormatInt(until.Unix(), 10)), 0o600)
	entries, err := fs.ReadDir(root.FS(), "locks")
	if err != nil {
		return
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), marker) && !c.marked(root, e.Name()) {
			_ = root.Remove("locks/" + e.Name())
		}
	}
}

// deliver is EmailLogHandler::sendErrorEmail: the resolved maintainer, and
// when there is none or the send fails, each user in turn until one gets it.
// Every attempt is a mail of its own (D126). Without a database there is only
// the configured address. It reports false when an address ended the attempt
// (refused), which starts no window.
func (c *errorCore) deliver(db *store.DB, r ErrorReport) bool {
	ctx, cancel := context.WithTimeout(c.ctx, queryTimeout)
	defer cancel()
	to := c.o.Env
	if db != nil {
		to = Maintainer(ctx, db.Read(), c.o.Env)
	}
	if to != "" {
		if err := c.try(to, r); err == nil || refused(to, err) {
			return err == nil
		}
	}
	if db == nil {
		return true
	}
	// The attempt above may have outlived the first context.
	users, stop := context.WithTimeout(c.ctx, queryTimeout)
	defer stop()
	emails, err := store.ErrorMailRecipients(users, db.Read())
	if err != nil {
		return true
	}
	for _, email := range emails {
		if err := c.try(email, r); err != nil {
			if refused(email, err) {
				return false
			}
			continue
		}
		write, done := context.WithTimeout(c.ctx, queryTimeout)
		defer done()
		_ = db.Write(write, func(tx *store.Tx) error {
			return store.SetSetting(write, tx, DiscoveredMaintainerSetting, store.Text{V: email, Valid: true}, c.o.Now())
		})
		return true
	}
	return true
}

// refused reports an address PHP cannot build a mail for either. Its
// exception is not a transport's, so PHP tries no other address and caches
// nothing (D139). One that only this mailer refuses (D113) is not one.
func refused(to string, err error) bool {
	return errors.Is(err, ErrAddress) && !validate.Addressable(strings.TrimSpace(to))
}

// try sends one mail. Why it failed goes to the log alone.
func (c *errorCore) try(to string, r ErrorReport) error {
	if err := c.ctx.Err(); err != nil {
		return err
	}
	err := c.o.Sender.Send(c.ctx, ErrorOccurred(c.o.Site, Address{Email: to}, r))
	if err != nil && c.ctx.Err() == nil {
		c.log.WarnContext(c.ctx, "Klog could not send an error email: "+err.Error())
	}
	return err
}
