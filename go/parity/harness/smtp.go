package harness

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Sink is a minimal SMTP server that keeps every message in memory. It
// advertises no extensions, so the client neither starts TLS nor authenticates.
type Sink struct {
	Port int

	ln      net.Listener
	refuse  atomic.Bool
	mu      sync.Mutex
	msgs    []Message
	changed chan struct{} // closed and replaced on every new message, so every waiter wakes
	// rejected are the recipients refused at RCPT, lower case.
	rejected map[string]bool
}

// Message is one received mail.
type Message struct {
	From    string   // envelope sender
	To      []string // envelope recipients
	Subject string
	Body    string // decoded text or HTML body
	Raw     []byte
}

// Text is the body as Response.Text reads a page: tags removed, entities
// decoded, whitespace collapsed.
func (m Message) Text() string { return htmlText(m.Body) }

// StartSink listens on a free port of 127.0.0.1.
func StartSink() (*Sink, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	s := &Sink{Port: ln.Addr().(*net.TCPAddr).Port, ln: ln, changed: make(chan struct{})}
	go s.serve()
	return s, nil
}

// Close stops listening. Messages already received stay readable.
func (s *Sink) Close() { s.ln.Close() }

// Refuse makes every later session fail at its greeting, as a mail server
// that is down does. The port stays held, so no other sink can take it.
func (s *Sink) Refuse() { s.refuse.Store(true) }

// RejectRecipient makes every later RCPT for addr fail, as a mail server
// that knows no such user does.
func (s *Sink) RejectRecipient(addr string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rejected == nil {
		s.rejected = map[string]bool{}
	}
	s.rejected[strings.ToLower(addr)] = true
}

func (s *Sink) rejects(addr string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rejected[strings.ToLower(addr)]
}

// WaitFor returns the newest message addressed to rcpt, waiting up to timeout.
// PHP sends mail inside the request, so it is already there; an app that sends
// from a background worker needs the wait.
func (s *Sink) WaitFor(rcpt string, timeout time.Duration) (Message, bool) {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		s.mu.Lock()
		msgs, changed := s.msgs, s.changed
		s.mu.Unlock()
		for i := len(msgs) - 1; i >= 0; i-- {
			for _, to := range msgs[i].To {
				if strings.EqualFold(to, rcpt) {
					return msgs[i], true
				}
			}
		}
		select {
		case <-changed:
		case <-deadline.C:
			return Message{}, false
		}
	}
}

// Count is the number of messages received so far.
func (s *Sink) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.msgs)
}

func (s *Sink) serve() {
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		go s.session(conn)
	}
}

func (s *Sink) session(conn net.Conn) {
	defer conn.Close()
	r := bufio.NewReader(conn)
	say := func(line string) { fmt.Fprintf(conn, "%s\r\n", line) }
	if s.refuse.Load() {
		say("554 klog-parity-sink is refusing mail")
		return
	}
	say("220 klog-parity-sink ESMTP")
	var msg Message
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		verb := strings.ToUpper(line)
		switch {
		case strings.HasPrefix(verb, "EHLO"), strings.HasPrefix(verb, "HELO"):
			say("250 klog-parity-sink")
		case strings.HasPrefix(verb, "MAIL FROM:"):
			msg = Message{From: address(line[len("MAIL FROM:"):])}
			say("250 OK")
		case strings.HasPrefix(verb, "RCPT TO:"):
			to := address(line[len("RCPT TO:"):])
			if s.rejects(to) {
				say("550 5.1.1 <" + to + ">: no such user here")
				break
			}
			msg.To = append(msg.To, to)
			say("250 OK")
		case verb == "DATA":
			say("354 End data with <CR><LF>.<CR><LF>")
			var data bytes.Buffer
			for {
				l, err := r.ReadString('\n')
				if err != nil {
					return
				}
				if l == ".\r\n" {
					break
				}
				data.WriteString(strings.TrimPrefix(l, ".")) // dot-stuffing
			}
			msg.Raw = data.Bytes()
			msg.Subject, msg.Body = parseMail(msg.Raw)
			s.mu.Lock()
			s.msgs = append(s.msgs, msg)
			close(s.changed)
			s.changed = make(chan struct{})
			s.mu.Unlock()
			say("250 OK")
		case verb == "RSET", verb == "NOOP":
			say("250 OK")
		case verb == "QUIT":
			say("221 Bye")
			return
		default:
			say("502 Command not implemented")
		}
	}
}

func address(arg string) string {
	arg = strings.TrimSpace(arg)
	if i := strings.Index(arg, ">"); i >= 0 {
		arg = arg[:i]
	}
	return strings.TrimPrefix(arg, "<")
}

// parseMail returns the decoded subject and the first text part's body.
func parseMail(raw []byte) (subject, body string) {
	m, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return "", string(raw)
	}
	subject, _ = new(mime.WordDecoder).DecodeHeader(m.Header.Get("Subject"))
	return subject, decodePart(m.Header.Get("Content-Type"), m.Header.Get("Content-Transfer-Encoding"), m.Body)
}

func decodePart(contentType, encoding string, r io.Reader) string {
	mediaType, params, _ := mime.ParseMediaType(contentType)
	if strings.HasPrefix(mediaType, "multipart/") {
		mr := multipart.NewReader(r, params["boundary"])
		for {
			p, err := mr.NextRawPart()
			if err != nil {
				return ""
			}
			if s := decodePart(p.Header.Get("Content-Type"), p.Header.Get("Content-Transfer-Encoding"), p); s != "" {
				return s
			}
		}
	}
	switch strings.ToLower(encoding) {
	case "quoted-printable":
		r = quotedprintable.NewReader(r)
	case "base64":
		r = base64.NewDecoder(base64.StdEncoding, r)
	}
	b, _ := io.ReadAll(r)
	return string(b)
}
