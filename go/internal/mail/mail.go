// Package mail sends the app's mail (architecture 9.8): the Sender seam,
// the SMTP and log transports, the messages PHP's mailables render, and the
// Carbon date phrases the invite mail prints. Every header is built here,
// from values with CR and LF removed.
package mail

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"mime"
	"mime/quotedprintable"
	netmail "net/mail"
	"net/url"
	"strings"
	"time"
)

// Address is a mailbox: an optional display name and an email address.
type Address struct{ Name, Email string }

// Message is one HTML mail (PHP's mailables have no text part). From is
// set by the message constructors from Site.From; a sender falls back to
// its own configured From when it is empty.
type Message struct {
	From    Address
	To      Address
	Subject string
	HTML    string
}

// Sender delivers a message. The SMTP and log senders implement it, and
// testkit records messages through it.
type Sender interface {
	Send(ctx context.Context, m Message) error
}

// Site is what the templates print about the app: KLOG_APP_NAME, KLOG_URL
// and the sender (KLOG_MAIL_FROM, KLOG_MAIL_FROM_NAME).
type Site struct {
	AppName string
	URL     *url.URL
	From    Address
}

// ErrAddress is returned for an address net/mail cannot parse.
var ErrAddress = errors.New("mail: invalid address")

// clean removes CR and LF, so no value can end a header line and start
// another.
func clean(s string) string { return crlf.Replace(s) }

var crlf = strings.NewReplacer("\r", "", "\n", "")

// parse checks an address with net/mail.ParseAddress and returns it cleaned,
// with its display name cleaned too. The address must be a bare addr-spec:
// "Name <a@b>" in the Email field is refused.
func (a Address) parse() (netmail.Address, error) {
	email := clean(a.Email)
	p, err := netmail.ParseAddress(email)
	if err != nil || p.Address != email {
		return netmail.Address{}, fmt.Errorf("%w %q", ErrAddress, email)
	}
	return netmail.Address{Name: clean(a.Name), Address: email}, nil
}

// headerValue folds RFC 2047 encoded words onto continuation lines, so a
// long encoded subject or name never makes one long line. Unfolding gives
// back the single space mime put between the words.
func headerValue(v string) string {
	return strings.ReplaceAll(v, "?= =?", "?=\r\n =?")
}

// envelope is a message ready for a transport: the sender and recipient as
// parsed, and the header lines in order.
type envelope struct {
	from, to netmail.Address
	header   []string
	html     string
}

// headerOptions are the headers only a transport knows.
type headerOptions struct {
	date      time.Time // zero: no Date header
	messageID string    // "": no Message-ID header
	// fromOptional leaves the From header out when no sender is set (the
	// log transport: KLOG_MAIL_FROM is required only for SMTP).
	fromOptional bool
}

func buildEnvelope(m Message, fallbackFrom Address, o headerOptions) (envelope, error) {
	fromAddr := m.From
	if fromAddr.Email == "" {
		fromAddr = fallbackFrom
	}
	var h []string
	var from netmail.Address
	if fromAddr.Email != "" || !o.fromOptional {
		var err error
		if from, err = fromAddr.parse(); err != nil {
			return envelope{}, fmt.Errorf("mail: from: %w", err)
		}
		h = append(h, "From: "+headerValue(from.String()))
	}
	to, err := m.To.parse()
	if err != nil {
		return envelope{}, fmt.Errorf("mail: to: %w", err)
	}
	h = append(h,
		"To: "+headerValue(to.String()),
		"Subject: "+headerValue(mime.QEncoding.Encode("utf-8", clean(m.Subject))),
	)
	if !o.date.IsZero() {
		h = append(h, "Date: "+o.date.Format(time.RFC1123Z))
	}
	if o.messageID != "" {
		h = append(h, "Message-ID: "+o.messageID)
	}
	h = append(h, "MIME-Version: 1.0", "Content-Type: text/html; charset=utf-8")
	return envelope{from: from, to: to, header: h, html: m.HTML}, nil
}

// wire is the message as SMTP DATA: the headers, then the HTML body in
// quoted-printable, every line ending in CRLF.
func (e envelope) wire() ([]byte, error) {
	var b bytes.Buffer
	for _, line := range e.header {
		b.WriteString(line + "\r\n")
	}
	b.WriteString("Content-Transfer-Encoding: quoted-printable\r\n\r\n")
	w := quotedprintable.NewWriter(&b)
	if _, err := w.Write([]byte(e.html)); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// text is the message as the log transport writes it: the headers, then the
// body as written (Laravel's LogTransport decodes quoted-printable bodies
// the same way).
func (e envelope) text() string {
	return strings.Join(e.header, "\r\n") + "\r\n\r\n" + e.html
}
