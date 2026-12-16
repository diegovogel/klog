package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/config"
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
