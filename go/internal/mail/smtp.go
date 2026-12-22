package mail

import (
	"context"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/smtp"
	"strconv"
	"strings"
	"time"

	"github.com/diegovogel/klog/internal/secret"
)

// SMTPOptions configure the SMTP sender (architecture 9.8, the KLOG_SMTP_*
// and KLOG_MAIL_* settings).
type SMTPOptions struct {
	Host     string
	Port     int
	TLS      string // auto, starttls, implicit or none (KLOG_SMTP_TLS)
	Username string // empty: no AUTH
	Password secret.Value
	// From is the sender when a message has none.
	From Address
	// Hostname is the EHLO name: the host of KLOG_URL, as Laravel's
	// mail.mailers.smtp.local_domain. Empty: the domain of the sender's
	// address. The Message-ID takes the sender's domain, as Symfony's
	// Message::generateMessageId, and this host only when the sender has
	// none.
	Hostname string
	Now      func() time.Time // the Date header
	Rand     io.Reader        // the Message-ID
	// Dial opens the TCP connection. Nil: a net.Dialer with DialTimeout.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
	// TLSConfig is cloned for STARTTLS and implicit TLS, with ServerName set
	// to Host when empty. Nil: the system roots.
	TLSConfig   *tls.Config
	DialTimeout time.Duration // zero: 10 s
	Timeout     time.Duration // the whole conversation, dial included; zero: 30 s
}

// SMTP sends through an SMTP server. net/smtp has no timeouts or contexts,
// so the connection is dialed here and closed when the context ends or the
// conversation runs past its timeout, which unblocks any read or write.
type SMTP struct{ o SMTPOptions }

// NewSMTP returns the SMTP sender.
func NewSMTP(o SMTPOptions) *SMTP {
	if o.DialTimeout == 0 {
		o.DialTimeout = 10 * time.Second
	}
	if o.Timeout == 0 {
		o.Timeout = 30 * time.Second
	}
	if o.Dial == nil {
		d := &net.Dialer{Timeout: o.DialTimeout}
		o.Dial = d.DialContext
	}
	return &SMTP{o: o}
}

// Send delivers m in one SMTP conversation.
func (s *SMTP) Send(ctx context.Context, m Message) error {
	e, err := s.compose(m)
	if err != nil {
		return err
	}
	data, err := e.wire()
	if err != nil {
		return fmt.Errorf("mail: encoding the body: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, s.o.Timeout)
	defer cancel()
	if err := s.converse(ctx, e, data); err != nil {
		if cerr := ctx.Err(); cerr != nil {
			err = errors.Join(cerr, err)
		}
		return &SendError{fmt.Errorf("mail: smtp %s: %w", net.JoinHostPort(s.o.Host, strconv.Itoa(s.o.Port)), err)}
	}
	return nil
}

func (s *SMTP) compose(m Message) (envelope, error) {
	if s.o.Now == nil || s.o.Rand == nil {
		return envelope{}, errors.New("mail: the SMTP sender needs Now and Rand")
	}
	from := m.From
	if from.Email == "" {
		from = s.o.From
	}
	raw, err := secret.Bytes(s.o.Rand, 16)
	if err != nil {
		return envelope{}, err
	}
	id := "<" + hex.EncodeToString(raw) + "@" + idRight(s.idDomain(from)) + ">"
	return buildEnvelope(m, from, headerOptions{date: s.o.Now(), messageID: id})
}

// hostname is the configured host, else the sender's domain.
func (s *SMTP) hostname(from Address) string {
	if h := clean(s.o.Hostname); h != "" {
		return h
	}
	if d := senderDomain(from); d != "" {
		return d
	}
	return "localhost"
}

// idDomain is the right side of a Message-ID: the sender's domain, as
// Symfony appends strstr($sender, '@'), else the configured host.
func (s *SMTP) idDomain(from Address) string {
	if d := senderDomain(from); d != "" {
		return d
	}
	return s.hostname(from)
}

// senderDomain is what follows the last @ of the sender's address, or "".
func senderDomain(from Address) string {
	e := clean(from.Email)
	if i := strings.LastIndexByte(e, '@'); i >= 0 {
		return e[i+1:]
	}
	return ""
}

// idRight is a host as the right side of a Message-ID: an IP address as a
// bracketed literal, anything else as written.
func idRight(host string) string {
	if strings.Contains(host, ":") || net.ParseIP(host) != nil {
		return "[" + host + "]"
	}
	return host
}

// ehloName is a host as the EHLO argument: an IP address as an address
// literal (RFC 5321 4.1.3), anything else as written.
func ehloName(host string) string {
	ip := net.ParseIP(host)
	switch {
	case ip == nil:
		return host
	case ip.To4() != nil:
		return "[" + host + "]"
	}
	return "[IPv6:" + host + "]"
}

func (s *SMTP) tlsConfig() *tls.Config {
	c := &tls.Config{}
	if s.o.TLSConfig != nil {
		c = s.o.TLSConfig.Clone()
	}
	if c.ServerName == "" {
		c.ServerName = s.o.Host
	}
	if c.MinVersion == 0 {
		c.MinVersion = tls.VersionTLS12
	}
	return c
}

func (s *SMTP) converse(ctx context.Context, e envelope, data []byte) error {
	raw, err := s.o.Dial(ctx, "tcp", net.JoinHostPort(s.o.Host, strconv.Itoa(s.o.Port)))
	if err != nil {
		return err
	}
	defer raw.Close()
	stop := context.AfterFunc(ctx, func() { _ = raw.Close() })
	defer stop()

	conn := raw
	implicit := s.o.TLS == "implicit" || s.o.TLS == "auto" && s.o.Port == 465
	if implicit {
		tc := tls.Client(raw, s.tlsConfig())
		if err := tc.HandshakeContext(ctx); err != nil {
			return err
		}
		// smtp.NewClient detects TLS by asserting *tls.Conn, so it gets the
		// TLS connection itself, never a wrapper.
		conn = tc
	}
	c, err := smtp.NewClient(conn, s.o.Host)
	if err != nil {
		return err
	}
	defer c.Close()
	if err := c.Hello(ehloName(s.hostname(Address{Email: e.from.Address}))); err != nil {
		return err
	}
	if !implicit && s.o.TLS != "none" {
		if ok, _ := c.Extension("STARTTLS"); ok {
			if err := c.StartTLS(s.tlsConfig()); err != nil {
				return err
			}
		} else if s.o.TLS == "starttls" {
			return errors.New("the server does not offer STARTTLS")
		}
	}
	if s.o.Username != "" {
		if ok, _ := c.Extension("AUTH"); !ok {
			return errors.New("the server does not offer AUTH")
		}
		// PlainAuth refuses to send the password without TLS unless Host is
		// localhost, 127.0.0.1 or ::1 (configuration enforces the same).
		if err := c.Auth(smtp.PlainAuth("", s.o.Username, s.o.Password.Reveal(), s.o.Host)); err != nil {
			return err
		}
	}
	// Symfony refuses such a mailbox on a server without the extension;
	// net/smtp would send the raw bytes.
	if unicodeMailbox(e.from.Address) || unicodeMailbox(e.to.Address) {
		if ok, _ := c.Extension("SMTPUTF8"); !ok {
			return errors.New("the server does not offer SMTPUTF8, which a non-ASCII mailbox needs")
		}
	}
	if err := c.Mail(e.from.Address); err != nil {
		return err
	}
	if err := c.Rcpt(e.to.Address); err != nil {
		return err
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(data); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	// The server has accepted the message, so a failed QUIT is not a failed
	// send (Symfony's SmtpTransport::stop ignores it too). Reporting it would
	// make a caller undo an invite whose mail was delivered.
	_ = c.Quit()
	return nil
}
