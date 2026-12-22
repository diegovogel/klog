package mail

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"errors"
	"io"
	"math/big"
	"mime"
	"mime/quotedprintable"
	"net"
	netmail "net/mail"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/secret"
)

// received is what the sink saw in one SMTP conversation.
type received struct {
	helo, auth, from string
	rcpt             []string
	data             string
	tls, utf8        bool
}

// sink is a minimal SMTP server on 127.0.0.1 for the sender's tests.
type sink struct {
	ln       net.Listener
	starttls *tls.Config // offer STARTTLS with this server config
	implicit *tls.Config // speak TLS from the first byte
	auth     bool        // offer AUTH PLAIN
	silent   bool        // accept and never answer
	dropQuit bool        // close the connection on QUIT without a reply
	utf8     bool        // offer SMTPUTF8

	mu  sync.Mutex
	got []received
}

func startSink(t *testing.T, s *sink) *sink {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s.ln = ln
	var wg sync.WaitGroup
	t.Cleanup(func() { ln.Close(); wg.Wait() })
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				s.serve(t, c)
			}()
		}
	}()
	return s
}

func (s *sink) port() int { return s.ln.Addr().(*net.TCPAddr).Port }

func (s *sink) conversations() []received {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]received(nil), s.got...)
}

func (s *sink) serve(t *testing.T, c net.Conn) {
	defer c.Close()
	if s.silent {
		_, _ = io.Copy(io.Discard, c) // until the client closes
		return
	}
	var r received
	defer func() {
		s.mu.Lock()
		s.got = append(s.got, r)
		s.mu.Unlock()
	}()
	if s.implicit != nil {
		tc := tls.Server(c, s.implicit)
		if err := tc.Handshake(); err != nil {
			return
		}
		c, r.tls = tc, true
	}
	br := bufio.NewReader(c)
	say := func(lines ...string) { _, _ = io.WriteString(c, strings.Join(lines, "\r\n")+"\r\n") }
	say("220 sink ESMTP")
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		verb, arg, _ := strings.Cut(line, " ")
		switch strings.ToUpper(verb) {
		case "EHLO", "HELO":
			r.helo = arg
			lines := []string{"250-sink"}
			if s.utf8 {
				lines = append(lines, "250-SMTPUTF8")
			}
			if s.starttls != nil && !r.tls {
				lines = append(lines, "250-STARTTLS")
			}
			if s.auth {
				lines = append(lines, "250-AUTH PLAIN")
			}
			say(append(lines, "250 8BITMIME")...)
		case "STARTTLS":
			say("220 go ahead")
			tc := tls.Server(c, s.starttls)
			if err := tc.Handshake(); err != nil {
				return
			}
			c, r.tls, br = tc, true, bufio.NewReader(tc)
		case "AUTH":
			_, b64, _ := strings.Cut(arg, " ")
			raw, _ := base64.StdEncoding.DecodeString(b64)
			r.auth = string(raw)
			say("235 ok")
		case "MAIL":
			r.from = between(arg, "<", ">")
			r.utf8 = strings.HasSuffix(arg, " SMTPUTF8")
			say("250 ok")
		case "RCPT":
			// The last ">": a quoted local part may hold one.
			r.rcpt = append(r.rcpt, arg[strings.IndexByte(arg, '<')+1:max(strings.LastIndexByte(arg, '>'), 0)])
			say("250 ok")
		case "DATA":
			say("354 go ahead")
			var b strings.Builder
			for {
				l, err := br.ReadString('\n')
				if err != nil {
					return
				}
				if l == ".\r\n" {
					break
				}
				b.WriteString(strings.TrimPrefix(l, "."))
			}
			r.data = b.String()
			say("250 queued")
		case "QUIT":
			if !s.dropQuit {
				say("221 bye")
			}
			return
		default:
			say("502 unknown")
		}
	}
}

func between(s, open, close string) string {
	_, rest, _ := strings.Cut(s, open)
	v, _, _ := strings.Cut(rest, close)
	return v
}

// testCert is a self-signed certificate for 127.0.0.1, and a client config
// that trusts it.
func testCert(t *testing.T) (server, client *tls.Config) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "sink"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1)},
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}},
		&tls.Config{RootCAs: pool}
}

var testNow = time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

func smtpOptions(s *sink, mode string) SMTPOptions {
	return SMTPOptions{
		Host: "127.0.0.1", Port: s.port(), TLS: mode,
		From:     Address{Name: "Klog", Email: "klog@example.com"},
		Hostname: "klog.example.com",
		Now:      func() time.Time { return testNow },
		Rand:     rand.Reader,
	}
}

func testMessage(t *testing.T) Message {
	t.Helper()
	m, err := TwoFactorCode(goldenSite(t), Address{Name: "Zoë O'Brien <b>", Email: "zoe@example.com"}, "987654", 10)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// only returns the single conversation the sink saw. The sink records a
// conversation after its last reply, which can be after Send returns, so it
// waits up to 2 s for the first one.
func only(t *testing.T, s *sink) received {
	t.Helper()
	got := s.conversations()
	for deadline := time.Now().Add(2 * time.Second); len(got) == 0 && time.Now().Before(deadline); got = s.conversations() {
		time.Sleep(5 * time.Millisecond)
	}
	if len(got) != 1 {
		t.Fatalf("sink saw %d conversations, want 1", len(got))
	}
	return got[0]
}

func decodeHeader(t *testing.T, v string) string {
	t.Helper()
	out, err := new(mime.WordDecoder).DecodeHeader(v)
	if err != nil {
		t.Fatalf("decoding %q: %v", v, err)
	}
	return out
}

func TestSMTP_AgainstSink(t *testing.T) {
	s := startSink(t, &sink{})
	m := testMessage(t)
	if err := NewSMTP(smtpOptions(s, "auto")).Send(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	r := only(t, s)
	if r.from != "klog@example.com" || len(r.rcpt) != 1 || r.rcpt[0] != "zoe@example.com" || r.tls || r.auth != "" {
		t.Fatalf("envelope %+v", r)
	}
	if r.helo != "klog.example.com" {
		t.Errorf("EHLO %q", r.helo)
	}
	if strings.Contains(strings.ReplaceAll(r.data, "\r\n", ""), "\n") {
		t.Error("a line does not end in CRLF")
	}
	msg, err := netmail.ReadMessage(strings.NewReader(r.data))
	if err != nil {
		t.Fatal(err)
	}
	from, err := netmail.ParseAddress(msg.Header.Get("From"))
	if err != nil || *from != (netmail.Address{Name: "Klog", Address: "klog@example.com"}) {
		t.Errorf("From %q: %+v %v", msg.Header.Get("From"), from, err)
	}
	to, err := netmail.ParseAddress(msg.Header.Get("To"))
	if err != nil || *to != (netmail.Address{Name: m.To.Name, Address: m.To.Email}) {
		t.Errorf("To %q: %+v %v", msg.Header.Get("To"), to, err)
	}
	if raw := msg.Header.Get("Subject"); !strings.HasPrefix(raw, "=?utf-8?q?") || decodeHeader(t, raw) != m.Subject {
		t.Errorf("Subject %q, want %q Q-encoded", raw, m.Subject)
	}
	if date, err := msg.Header.Date(); err != nil || !date.Equal(testNow) {
		t.Errorf("Date %q: %v", msg.Header.Get("Date"), err)
	}
	// The sender's domain, as Symfony's generateMessageId, not the EHLO host.
	if id := msg.Header.Get("Message-ID"); !regexp.MustCompile(`^<[0-9a-f]{32}@example\.com>$`).MatchString(id) {
		t.Errorf("Message-ID %q", id)
	}
	if msg.Header.Get("MIME-Version") != "1.0" || msg.Header.Get("Content-Type") != "text/html; charset=utf-8" ||
		msg.Header.Get("Content-Transfer-Encoding") != "quoted-printable" {
		t.Errorf("MIME headers %v", msg.Header)
	}
	body, err := io.ReadAll(quotedprintable.NewReader(msg.Body))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.ReplaceAll(string(body), "\r\n", "\n"); got != m.HTML {
		t.Errorf("body\n got %q\nwant %q", got, m.HTML)
	}
}

// TestSMTP_FailedQuitAfterDataIsSent: once the server has accepted the
// message, a QUIT without a 221 does not turn the send into a failure.
func TestSMTP_FailedQuitAfterDataIsSent(t *testing.T) {
	s := startSink(t, &sink{dropQuit: true})
	if err := NewSMTP(smtpOptions(s, "auto")).Send(context.Background(), testMessage(t)); err != nil {
		t.Fatalf("send after accepted DATA: %v", err)
	}
	if r := only(t, s); r.data == "" {
		t.Errorf("conversation %+v", r)
	}
}

func TestSMTP_StartTLSAndAuth(t *testing.T) {
	server, client := testCert(t)
	s := startSink(t, &sink{starttls: server, auth: true})
	o := smtpOptions(s, "starttls")
	o.TLSConfig, o.Username, o.Password = client, "user", secret.New("pass")
	if err := NewSMTP(o).Send(context.Background(), testMessage(t)); err != nil {
		t.Fatal(err)
	}
	if r := only(t, s); !r.tls || r.auth != "\x00user\x00pass" || r.from != "klog@example.com" {
		t.Errorf("conversation %+v", r)
	}
}

// TestSMTP_AutoUsesOfferedStartTLS: auto upgrades when the server offers
// STARTTLS.
func TestSMTP_AutoUsesOfferedStartTLS(t *testing.T) {
	server, client := testCert(t)
	s := startSink(t, &sink{starttls: server})
	o := smtpOptions(s, "auto")
	o.TLSConfig = client
	if err := NewSMTP(o).Send(context.Background(), testMessage(t)); err != nil {
		t.Fatal(err)
	}
	if r := only(t, s); !r.tls || r.data == "" {
		t.Errorf("conversation %+v", r)
	}
}

func TestSMTP_ImplicitTLS(t *testing.T) {
	server, client := testCert(t)
	s := startSink(t, &sink{implicit: server})
	o := smtpOptions(s, "implicit")
	o.TLSConfig = client
	if err := NewSMTP(o).Send(context.Background(), testMessage(t)); err != nil {
		t.Fatal(err)
	}
	if r := only(t, s); !r.tls || r.data == "" {
		t.Errorf("conversation %+v", r)
	}
}

// TestSMTP_StartTLSRequired: starttls refuses a server that does not offer
// it, before any address is sent.
func TestSMTP_StartTLSRequired(t *testing.T) {
	s := startSink(t, &sink{})
	err := NewSMTP(smtpOptions(s, "starttls")).Send(context.Background(), testMessage(t))
	if err == nil || !strings.Contains(err.Error(), "STARTTLS") {
		t.Fatalf("err = %v", err)
	}
	if r := only(t, s); r.from != "" || r.data != "" {
		t.Errorf("sent without TLS: %+v", r)
	}
}

// TestSMTP_NoneNeverUpgrades: none stays in plain text even when STARTTLS
// is offered.
func TestSMTP_NoneNeverUpgrades(t *testing.T) {
	server, _ := testCert(t)
	s := startSink(t, &sink{starttls: server})
	if err := NewSMTP(smtpOptions(s, "none")).Send(context.Background(), testMessage(t)); err != nil {
		t.Fatal(err)
	}
	if r := only(t, s); r.tls || r.data == "" {
		t.Errorf("conversation %+v", r)
	}
}

// TestSMTP_AuthNeedsTLSOffHost: net/smtp's PlainAuth refuses to send the
// password in plain text to a host other than localhost, 127.0.0.1 or ::1.
func TestSMTP_AuthNeedsTLSOffHost(t *testing.T) {
	s := startSink(t, &sink{auth: true})
	o := smtpOptions(s, "none")
	o.Username, o.Password = "user", secret.New("pass")
	o.Host = "localhost.test"
	o.Dial = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, network, s.ln.Addr().String())
	}
	if err := NewSMTP(o).Send(context.Background(), testMessage(t)); err == nil {
		t.Fatal("sent AUTH without TLS")
	}
	if r := only(t, s); r.auth != "" {
		t.Errorf("password sent: %q", r.auth)
	}
}

func TestSMTP_HeaderInjectionStripped(t *testing.T) {
	s := startSink(t, &sink{})
	o := smtpOptions(s, "auto")
	o.From.Name = "Klog\r\nX-From-Injected: 1"
	m := Message{
		To:      Address{Name: "Ada\r\nX-Injected: 1\r\nBcc: evil@example.com", Email: "ada@example.com"},
		Subject: "Hi\r\nBcc: evil@example.com\nX-Injected: 2",
		HTML:    "<p>x</p>",
	}
	if err := NewSMTP(o).Send(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	r := only(t, s)
	if len(r.rcpt) != 1 || r.rcpt[0] != "ada@example.com" {
		t.Errorf("recipients %v", r.rcpt)
	}
	msg, err := netmail.ReadMessage(strings.NewReader(r.data))
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{"Bcc", "X-Injected", "X-From-Injected"} {
		if v, ok := msg.Header[h]; ok {
			t.Errorf("injected header %s: %q", h, v)
		}
	}
	if got := decodeHeader(t, msg.Header.Get("Subject")); got != "HiBcc: evil@example.comX-Injected: 2" {
		t.Errorf("Subject %q", got)
	}

	// An address that would need a line break to inject is refused before
	// any connection.
	before := len(s.conversations())
	m.To = Address{Email: "ada@example.com\r\nRCPT TO:<evil@example.com>"}
	if err := NewSMTP(o).Send(context.Background(), m); !errors.Is(err, ErrAddress) {
		t.Errorf("err = %v, want ErrAddress", err)
	}
	m.To = Address{Email: "Evil <ada@example.com>"}
	if err := NewSMTP(o).Send(context.Background(), m); !errors.Is(err, ErrAddress) {
		t.Errorf("display name in the address: err = %v, want ErrAddress", err)
	}
	if after := len(s.conversations()); after != before {
		t.Errorf("connected for a refused address")
	}
}

// TestSMTP_DeadlineAndCancel: a server that never answers stops the send at
// the conversation timeout, and at once when the request's context ends.
func TestSMTP_DeadlineAndCancel(t *testing.T) {
	s := startSink(t, &sink{silent: true})

	o := smtpOptions(s, "auto")
	o.Timeout = 200 * time.Millisecond
	start := time.Now()
	err := NewSMTP(o).Send(context.Background(), testMessage(t))
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 5*time.Second {
		t.Errorf("timeout: err = %v after %v", err, time.Since(start))
	}

	o.Timeout = time.Minute
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	start = time.Now()
	err = NewSMTP(o).Send(ctx, testMessage(t))
	if !errors.Is(err, context.Canceled) || time.Since(start) > 5*time.Second {
		t.Errorf("cancel: err = %v after %v", err, time.Since(start))
	}
}

// TestEnvelope_FoldsEncodedWords: a long non-ASCII subject is split into
// encoded words on continuation lines, each line short, and decodes back.
func TestEnvelope_FoldsEncodedWords(t *testing.T) {
	subject := strings.Repeat("été ", 60)
	e, err := buildEnvelope(Message{To: Address{Email: "a@example.com"}, Subject: subject, HTML: "x"},
		Address{Email: "b@example.com"}, headerOptions{})
	if err != nil {
		t.Fatal(err)
	}
	data, err := e.wire()
	if err != nil {
		t.Fatal(err)
	}
	head, _, _ := bytes.Cut(data, []byte("\r\n\r\n"))
	for _, line := range strings.Split(string(head), "\r\n") {
		if len(line) > 78+len("Subject: ") {
			t.Errorf("long header line %q", line)
		}
	}
	msg, err := netmail.ReadMessage(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if got := decodeHeader(t, msg.Header.Get("Subject")); got != subject {
		t.Errorf("Subject %q, want %q", got, subject)
	}
}

func TestIDRightAndEHLO(t *testing.T) {
	for host, want := range map[string][2]string{
		"klog.example.com": {"klog.example.com", "klog.example.com"},
		"192.0.2.1":        {"[192.0.2.1]", "[192.0.2.1]"},
		"::1":              {"[::1]", "[IPv6:::1]"},
	} {
		if got := [2]string{idRight(host), ehloName(host)}; got != want {
			t.Errorf("%s: %q, want %q", host, got, want)
		}
	}
}

// An address is sent as typed, a quoted local part included, as PHP's
// Symfony sends it.
func TestSMTP_QuotedLocalPartIsSentAsTyped(t *testing.T) {
	for _, address := range []string{
		`"a b"@example.test`, `"a"@example.test`, `"a@b"@example.test`, `""@example.test`,
		`"a\"b"@example.test`, `"a\\b"@example.test`, `"a> x"@example.test`, `"a b"@[127.0.0.1]`,
	} {
		s := startSink(t, &sink{})
		m := testMessage(t)
		m.To = Address{Name: "Ana", Email: address}
		if err := NewSMTP(smtpOptions(s, "none")).Send(context.Background(), m); err != nil {
			t.Errorf("%s: %v", address, err)
			continue
		}
		got := only(t, s)
		if len(got.rcpt) != 1 || got.rcpt[0] != address {
			t.Errorf("%s: RCPT %q", address, got.rcpt)
		}
		if !strings.Contains(got.data, "To: \"Ana\" <"+address+">\r\n") {
			t.Errorf("%s: no To header in\n%s", address, got.data)
		}
	}
}

func TestSMTP_QuotedLocalPartStaysAStrictForm(t *testing.T) {
	for _, address := range []string{
		`"a@example.test`, `a"@example.test`, `"a"b"@example.test`, `"a\"@example.test`, "\"a\tb\"@example.test",
		"\"a\x00\"@example.test", `"a"@`, `"a"@b> NOTIFY=NEVER`, `"a" <b@example.test>`, `"a"@b.c (x)`,
	} {
		if _, err := (Address{Email: address}).parse(); !errors.Is(err, ErrAddress) {
			t.Errorf("%q: %v", address, err)
		}
	}
}

// A non-ASCII local part needs SMTPUTF8, as Symfony requires: net/smtp alone
// would send the raw bytes.
func TestSMTP_NonASCIILocalPartNeedsSMTPUTF8(t *testing.T) {
	m := testMessage(t)
	m.To = Address{Email: "\u00fc@example.test"}
	s := startSink(t, &sink{})
	if err := NewSMTP(smtpOptions(s, "none")).Send(context.Background(), m); err == nil || !strings.Contains(err.Error(), "SMTPUTF8") {
		t.Errorf("without the extension: %v", err)
	}
	s = startSink(t, &sink{utf8: true})
	if err := NewSMTP(smtpOptions(s, "none")).Send(context.Background(), m); err != nil {
		t.Fatalf("with the extension: %v", err)
	}
	if got := only(t, s); !got.utf8 || len(got.rcpt) != 1 || got.rcpt[0] != m.To.Email {
		t.Errorf("SMTPUTF8 %v RCPT %q", got.utf8, got.rcpt)
	}
}
