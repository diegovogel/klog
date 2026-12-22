package clippings

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"
)

// The Chrome DevTools Protocol over --remote-debugging-pipe: JSON messages,
// each ended by a NUL byte, with every target's session on the one
// connection (flatten).

// errBrowserGone is the connection ending while a capture still needs it.
var errBrowserGone = errors.New("the browser ended")

type cdpMessage struct {
	ID        int64           `json:"id,omitempty"`
	Method    string          `json:"method,omitempty"`
	SessionID string          `json:"sessionId,omitempty"`
	Params    json.RawMessage `json:"params,omitempty"`
	Result    json.RawMessage `json:"result,omitempty"`
	Error     *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
	size int
}

// cdpConn is used by one goroutine; its reader is another, which only
// queues. It so never blocks, and the browser never stalls on a full pipe.
type cdpConn struct {
	w io.Writer
	// event is told every message that is not a reply, in order. It may
	// post commands, but not call them. Its error ends the call or wait
	// that took the message.
	event       func(sessionID, method string, params json.RawMessage) error
	callTimeout time.Duration
	maxQueued   int

	lastID int64

	mu     sync.Mutex
	queue  []*cdpMessage
	queued int
	err    error         // why nothing more will be queued
	wake   chan struct{} // holds a token while there is news
}

// newCDP speaks the protocol: w is the browser's input and r its output. A
// message over maxMessage bytes ends the connection with ErrTooLarge.
func newCDP(r io.Reader, w io.Writer, maxMessage int, callTimeout time.Duration) *cdpConn {
	c := &cdpConn{w: w, callTimeout: callTimeout, maxQueued: maxMessage + 32<<20, wake: make(chan struct{}, 1)}
	go c.read(r, maxMessage)
	return c
}

func (c *cdpConn) read(r io.Reader, maxMessage int) {
	br := bufio.NewReaderSize(r, 64<<10)
	var buf []byte
	for {
		part, err := br.ReadSlice(0)
		// The NUL is not part of the message.
		if len(buf)+len(part) > maxMessage+1 {
			c.end(fmt.Errorf("%w: a message from the browser is over %d bytes", ErrTooLarge, maxMessage))
			return
		}
		buf = append(buf, part...)
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil {
			c.end(fmt.Errorf("%w: %w", errBrowserGone, err))
			return
		}
		m := &cdpMessage{size: len(buf)}
		if err := json.Unmarshal(buf[:len(buf)-1], m); err != nil {
			c.end(fmt.Errorf("the browser sent a message that is not JSON: %w", err))
			return
		}
		buf = nil
		if !c.push(m) {
			return
		}
	}
}

func (c *cdpConn) push(m *cdpMessage) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return false
	}
	if c.queued += m.size; c.queued > c.maxQueued {
		c.err = fmt.Errorf("%w: the browser sent messages faster than they could be handled", ErrTooLarge)
		c.queue = nil
	} else {
		c.queue = append(c.queue, m)
	}
	c.signal()
	return c.err == nil
}

func (c *cdpConn) end(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err == nil {
		c.err = err
	}
	c.signal()
}

func (c *cdpConn) signal() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// next is the next message, or ctx's or the connection's error.
func (c *cdpConn) next(ctx context.Context) (*cdpMessage, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		c.mu.Lock()
		if len(c.queue) > 0 {
			m := c.queue[0]
			c.queue[0] = nil
			c.queue = c.queue[1:]
			c.queued -= m.size
			c.mu.Unlock()
			return m, nil
		}
		err := c.err
		c.mu.Unlock()
		if err != nil {
			return nil, err
		}
		select {
		case <-c.wake:
		case <-ctx.Done():
		}
	}
}

// post sends a command without waiting for its reply and returns its id.
// session "" is the browser's own.
func (c *cdpConn) post(session, method string, params any) (int64, error) {
	c.lastID++
	cmd := struct {
		ID        int64  `json:"id"`
		Method    string `json:"method"`
		SessionID string `json:"sessionId,omitempty"`
		Params    any    `json:"params,omitempty"`
	}{c.lastID, method, session, params}
	b, err := json.Marshal(cmd)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", method, err)
	}
	if _, err := c.w.Write(append(b, 0)); err != nil {
		return 0, fmt.Errorf("%s: %w: %w", method, errBrowserGone, err)
	}
	return c.lastID, nil
}

func (c *cdpConn) handle(m *cdpMessage) error {
	if m.Method == "" || c.event == nil {
		return nil // a posted command's reply
	}
	return c.event(m.SessionID, m.Method, m.Params)
}

// call sends a command and waits for its reply, handling the events that
// arrive first. result may be nil.
func (c *cdpConn) call(ctx context.Context, session, method string, params, result any) error {
	ctx, cancel := context.WithTimeout(ctx, c.callTimeout)
	defer cancel()
	id, err := c.post(session, method, params)
	if err != nil {
		return err
	}
	for {
		m, err := c.next(ctx)
		if err != nil {
			return fmt.Errorf("%s: %w", method, err)
		}
		if m.Method == "" && m.ID == id {
			if m.Error != nil {
				return fmt.Errorf("%s: %s (%d)", method, m.Error.Message, m.Error.Code)
			}
			if result == nil {
				return nil
			}
			if err := json.Unmarshal(m.Result, result); err != nil {
				return fmt.Errorf("%s: its reply: %w", method, err)
			}
			return nil
		}
		if err := c.handle(m); err != nil {
			return err
		}
	}
}

// waitFor handles events until done reports true.
func (c *cdpConn) waitFor(ctx context.Context, done func() bool) error {
	for !done() {
		m, err := c.next(ctx)
		if err != nil {
			return err
		}
		if err := c.handle(m); err != nil {
			return err
		}
	}
	return nil
}

// sleep handles events for d.
func (c *cdpConn) sleep(ctx context.Context, d time.Duration) error {
	slept, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	err := c.waitFor(slept, func() bool { return false })
	if ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
		return nil
	}
	return err
}
