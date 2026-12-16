package app

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"log/slog"
	"net"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/auth"
	"github.com/diegovogel/klog/internal/config"
	"github.com/diegovogel/klog/internal/mail"
	"github.com/diegovogel/klog/internal/secret"
	"github.com/diegovogel/klog/internal/store"
)

type fixedClock struct{ t time.Time }

func (c fixedClock) Now() time.Time { return c.t }

func testConfig(t *testing.T, extra ...string) *config.Config {
	t.Helper()
	cfg, err := config.Load(append([]string{
		"KLOG_URL=http://127.0.0.1",
		"KLOG_DATA_DIR=" + t.TempDir(),
		"KLOG_SECRET=" + base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)),
		"KLOG_PREVIOUS_SECRETS=" + base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{8}, 32)),
		"KLOG_MAIL_TRANSPORT=log",
	}, extra...), "")
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestNew_OpensMigratedStore(t *testing.T) {
	cfg := testConfig(t)
	ctx := context.Background()
	at := time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)
	a, err := New(ctx, cfg, Options{Migrate: true, Clock: fixedClock{at}})
	if err != nil {
		t.Fatal(err)
	}
	v, err := store.SchemaVersion(ctx, cfg.DatabasePath(), a.Store.Driver())
	if err != nil || v != store.LatestVersion() {
		t.Fatalf("schema version %d, %v", v, err)
	}
	var applied int64
	if err := a.Store.Read().QueryRowContext(ctx, `SELECT applied_at FROM schema_versions`).Scan(&applied); err != nil || applied != at.Unix() {
		t.Fatalf("applied_at %d, %v; want the app clock", applied, err)
	}
	sealed, err := a.Box.Seal([]byte("x"), "users.two_factor_secret:1")
	if err != nil || !strings.HasPrefix(sealed, "k1:") {
		t.Fatalf("Seal: %q %v", sealed, err)
	}
	if err := a.Close(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestNew_RefusesUnmigratedWithoutMigrate(t *testing.T) {
	if _, err := New(context.Background(), testConfig(t), Options{}); err == nil {
		t.Fatal("opened a missing database without Migrate")
	}
}

// TestNew_UploadCapResolvesOnlyAnUnsetValue: an unset
// KLOG_UPLOAD_MAX_FILE_SIZE becomes config/klog.php's default, 500 MB, or
// 25 MB in demo mode; a set value is kept in demo mode too. The caller's
// config is not changed.
func TestNew_UploadCapResolvesOnlyAnUnsetValue(t *testing.T) {
	for _, c := range []struct {
		name string
		env  []string
		want int64
	}{
		{"unset, normal", nil, 524288000},
		{"unset, demo", []string{"KLOG_DEMO=true"}, 26214400},
		{"set, normal", []string{"KLOG_UPLOAD_MAX_FILE_SIZE=1048576"}, 1048576},
		{"set, demo", []string{"KLOG_DEMO=true", "KLOG_UPLOAD_MAX_FILE_SIZE=104857600"}, 104857600},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := testConfig(t, c.env...)
			before := cfg.Uploads.MaxFileSize
			a, err := New(context.Background(), cfg, Options{Migrate: true})
			if err != nil {
				t.Fatal(err)
			}
			defer a.Close(context.Background())
			if got := a.Config.Uploads.MaxFileSize; got != c.want {
				t.Errorf("app's MaxFileSize = %d, want %d", got, c.want)
			}
			if cfg.Uploads.MaxFileSize != before {
				t.Errorf("New changed the caller's MaxFileSize to %d, was %d", cfg.Uploads.MaxFileSize, before)
			}
			if a.Config == cfg {
				t.Error("the app shares the caller's *config.Config")
			}
			if got := Resolve(cfg).Uploads.MaxFileSize; got != c.want {
				t.Errorf("Resolve: %d, want %d", got, c.want)
			}
		})
	}
}

func TestLogger_Redacts(t *testing.T) {
	var buf bytes.Buffer
	l := NewLogger(&buf, slog.LevelDebug)
	l = l.With("token", "tok-1")
	l.Info("x", "password", "pw-1", "Authorization", "Bearer b-1", "key", secret.New("sv-1"),
		slog.Group("req", "cookie", "c-1", slog.Group("password", "inner", "g-1")), "user", 5)
	l.WithGroup("g").Info("y", "code", "123456")
	l.WithGroup("password").Info("z", "value", "wg-1", slog.Group("inner", "x", "wg-2"))
	l.WithGroup("Secret").With("value", "wg-3").WithGroup("deeper").Info("w", "plain", "wg-4")
	out := buf.String()
	for _, leak := range []string{"tok-1", "pw-1", "b-1", "sv-1", "c-1", "g-1", "123456", "wg-1", "wg-2", "wg-3", "wg-4"} {
		if strings.Contains(out, leak) {
			t.Errorf("log contains %q:\n%s", leak, out)
		}
	}
	if !strings.Contains(out, `"user":5`) {
		t.Errorf("ordinary attributes lost:\n%s", out)
	}
}

// TestApp_BuildsAuth: the auth service gets the app's store, sessions,
// box and mail sender, the remember subkeys of KLOG_SECRET and then of each
// KLOG_PREVIOUS_SECRETS value, the email-code subkey of KLOG_SECRET, a
// bcrypt semaphore of at least 2 and the configured cost unless
// Options.BcryptCost replaces it.
func TestApp_BuildsAuth(t *testing.T) {
	third := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{9}, 32))
	cfg := testConfig(t, "KLOG_PREVIOUS_SECRETS="+base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{8}, 32))+","+third)
	ctx := context.Background()
	a, err := New(ctx, cfg, Options{Migrate: true, Clock: fixedClock{time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)}})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	if a.Auth == nil || a.Mail == nil {
		t.Fatalf("Auth %v, Mail %v", a.Auth, a.Mail)
	}
	if _, ok := a.Mail.(*mail.Log); !ok {
		t.Errorf("KLOG_MAIL_TRANSPORT=log built %T", a.Mail)
	}

	o, err := a.authOptions(Options{})
	if err != nil {
		t.Fatal(err)
	}
	key := func(b byte) secret.Key {
		k, err := secret.ParseKey(secret.New(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{b}, 32))))
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	want := [][]byte{key(7).Subkey(secret.LabelRemember), key(8).Subkey(secret.LabelRemember), key(9).Subkey(secret.LabelRemember)}
	if len(o.RememberKeys) != len(want) {
		t.Fatalf("%d remember keys, want %d", len(o.RememberKeys), len(want))
	}
	for i := range want {
		if !bytes.Equal(o.RememberKeys[i], want[i]) {
			t.Errorf("remember key %d is not the right secret's subkey", i)
		}
	}
	if !bytes.Equal(o.EmailCodeKey, key(7).Subkey(secret.LabelEmailCode)) {
		t.Error("the email-code key is not KLOG_SECRET's subkey")
	}
	if o.BcryptSlots < 2 || o.BcryptSlots != BcryptSlots() {
		t.Errorf("BcryptSlots = %d", o.BcryptSlots)
	}
	if o.Cost != 12 || o.Box != a.Box || o.DB != a.Store || o.Sessions != a.Sessions || o.Mail != a.Mail || o.Sleep != nil {
		t.Errorf("options %+v (a nil Sleep is auth.New's time.Sleep)", o)
	}
	if o.DefaultRememberDays != 30 || o.DefaultRememberDays != cfg.TwoFactorRememberDays {
		t.Errorf("DefaultRememberDays %d, want KLOG_TWO_FACTOR_REMEMBER_DAYS (30)", o.DefaultRememberDays)
	}
	if o.Site.AppName != "Klog" || o.Site.URL.String() != "http://127.0.0.1" {
		t.Errorf("site %+v", o.Site)
	}
	if o, _ := a.authOptions(Options{BcryptCost: 4}); o.Cost != 4 {
		t.Errorf("Options.BcryptCost 4 gave cost %d", o.Cost)
	}

	// A cookie issued under the second previous secret is accepted, and
	// reported as needing a re-issue under the current one.
	u := store.User{ID: 3, Password: "$2y$04$hash", RememberToken: store.NewText("tok")}
	old := auth.New(auth.Options{Now: a.Clock.Now, Rand: a.Rand, RememberKeys: [][]byte{want[2]}})
	id, mac, ok := a.Auth.ParseRemember(old.RememberValue(u))
	if !ok || id != 3 {
		t.Fatalf("ParseRemember: %d, %v", id, ok)
	}
	if ok, previous := a.Auth.RememberMatches(u, mac); !ok || !previous {
		t.Errorf("a previous secret's cookie: ok %v, previous %v", ok, previous)
	}
	if _, mac, _ := a.Auth.ParseRemember(a.Auth.RememberValue(u)); mac == nil {
		t.Error("the current cookie does not parse")
	} else if ok, previous := a.Auth.RememberMatches(u, mac); !ok || previous {
		t.Errorf("a current cookie: ok %v, previous %v", ok, previous)
	}
}

// TestApp_SMTPSenderNamesItselfAfterKLOG_URL: with KLOG_MAIL_TRANSPORT=smtp
// the app sends through KLOG_SMTP_HOST and KLOG_SMTP_PORT as KLOG_MAIL_FROM,
// and names itself after KLOG_URL's host in EHLO (Laravel's local_domain).
// The Message-ID takes KLOG_MAIL_FROM's domain, as Symfony's does.
func TestApp_SMTPSenderNamesItselfAfterKLOG_URL(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	got := make(chan []string, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			got <- nil
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
		got <- smtpSink(conn)
	}()
	cfg := testConfig(t, "KLOG_URL=https://klog.example.test", "KLOG_MAIL_TRANSPORT=smtp", "KLOG_SMTP_HOST=127.0.0.1",
		"KLOG_SMTP_PORT="+strconv.Itoa(ln.Addr().(*net.TCPAddr).Port), "KLOG_SMTP_TLS=none",
		"KLOG_MAIL_FROM=noreply@example.test", "KLOG_MAIL_FROM_NAME=Klog Mail")
	ctx := context.Background()
	a, err := New(ctx, cfg, Options{Migrate: true})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	if _, ok := a.Mail.(*mail.SMTP); !ok {
		t.Fatalf("KLOG_MAIL_TRANSPORT=smtp built %T", a.Mail)
	}
	if err := a.Mail.Send(ctx, mail.Message{To: mail.Address{Email: "to@example.test"}, Subject: "s", HTML: "<p>x</p>"}); err != nil {
		t.Fatal(err)
	}
	lines := strings.Join(<-got, "\n")
	for _, want := range []string{"EHLO klog.example.test", "MAIL FROM:<noreply@example.test>", "RCPT TO:<to@example.test>",
		`From: "Klog Mail" <noreply@example.test>`} {
		if !strings.Contains(lines, want) {
			t.Errorf("the conversation lacks %q:\n%s", want, lines)
		}
	}
	if !regexp.MustCompile(`(?m)^Message-ID: <[0-9a-f]{32}@example\.test>$`).MatchString(lines) {
		t.Errorf("the Message-ID is not on KLOG_MAIL_FROM's domain:\n%s", lines)
	}
}

// smtpSink answers one SMTP conversation and returns the lines it read.
func smtpSink(conn net.Conn) []string {
	r := bufio.NewReader(conn)
	say := func(s string) { _, _ = conn.Write([]byte(s + "\r\n")) }
	var lines []string
	say("220 sink")
	inData := false
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return lines
		}
		line = strings.TrimRight(line, "\r\n")
		lines = append(lines, line)
		switch {
		case inData && line == ".":
			inData = false
			say("250 queued")
		case inData:
		case strings.HasPrefix(line, "EHLO"):
			say("250 sink")
		case line == "DATA":
			inData = true
			say("354 go on")
		case line == "QUIT":
			say("221 bye")
			return lines
		default:
			say("250 ok")
		}
	}
}
