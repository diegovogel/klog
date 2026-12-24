package config

import (
	"encoding/base64"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

var testSecret = base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))

func minimal(t *testing.T) []string {
	return []string{
		"PATH=/usr/bin",
		"KLOG_URL=https://klog.example.com",
		"KLOG_DATA_DIR=" + t.TempDir(),
		"KLOG_SECRET=" + testSecret,
		"KLOG_MAIL_FROM=klog@example.com",
	}
}

func with(env []string, kv ...string) []string { return append(slices.Clone(env), kv...) }

func mustLoad(t *testing.T, env []string) *Config {
	t.Helper()
	c, err := Load(env, "")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return c
}

func TestLoad_Defaults(t *testing.T) {
	c := mustLoad(t, minimal(t))
	checks := map[string]bool{
		"URL":            c.URL.String() == "https://klog.example.com",
		"AppName":        c.AppName == "Klog",
		"Listen":         c.Listen == "127.0.0.1:8080",
		"Proxies":        fmt.Sprint(c.TrustedProxies) == "[127.0.0.1/32 ::1/128]",
		"Session":        c.SessionLifetime == 120*time.Minute && c.SecureCookie == Unset,
		"Bcrypt":         c.BcryptCost == 12,
		"LogLevel":       c.LogLevel == slog.LevelInfo,
		"Mail":           c.Mail.Transport == "smtp" && c.Mail.SMTPHost == "127.0.0.1" && c.Mail.SMTPPort == 2525 && c.Mail.SMTPTLS == "auto" && c.Mail.FromName == "Klog",
		"TwoFactor":      c.TwoFactorRememberDays == 30 && !c.HealthCheck,
		"Uploads":        c.Uploads == Uploads{ChunkSize: 2097152, SessionTTL: 24 * time.Hour, MaxRequestSize: 67108864, PartMaxSize: 67108864, SpoolDiskBudget: 1073741824, BodyMemoryBudget: 268435456},
		"Media":          c.Media == Media{ImageMaxDimension: 2048, ImageQuality: 85, VideoMaxDimension: 1080, VideoCRF: 23, VideoPreset: "ultrafast", FFmpegPath: "ffmpeg", FFprobePath: "ffprobe"},
		"Demo":           c.Demo == Demo{Email: "demo@example.com", Password: "demo1234", ResetCron: "0 */2 * * *"},
		"NginxBodySize":  c.NginxBodySize() == 67108864+1048576,
		"DatabasePath":   c.DatabasePath() == filepath.Join(c.DataDir, "klog.sqlite"),
		"NoWarnings":     len(c.Warnings) == 0,
		"NoPrevSecrets":  len(c.PreviousSecrets) == 0,
		"SecretRedacted": c.Secret.String() == "[redacted]",
	}
	for name, ok := range checks {
		if !ok {
			t.Errorf("default %s wrong: %+v", name, c)
		}
	}
	if len(c.Describe()) != len(Names) {
		t.Fatalf("Describe lists %d settings, Names %d", len(c.Describe()), len(Names))
	}
	for i, d := range c.Describe() {
		if d[0] != Names[i] {
			t.Errorf("Describe row %d is %s, want %s", i, d[0], Names[i])
		}
	}
}

// TestDescribe_RedactsSecretsAndShowsUnsetOnes: a set secret prints
// redacted, an unset one prints empty, so `config check` never claims a
// password that is not there.
func TestDescribe_RedactsSecretsAndShowsUnsetOnes(t *testing.T) {
	value := func(c *Config, name string) string {
		for _, d := range c.Describe() {
			if d[0] == name {
				return d[1]
			}
		}
		t.Fatalf("Describe has no %s", name)
		return ""
	}
	unset := mustLoad(t, minimal(t))
	if got := value(unset, "KLOG_SMTP_PASSWORD"); got != "" {
		t.Errorf("unset KLOG_SMTP_PASSWORD describes as %q, want empty", got)
	}
	set := mustLoad(t, with(minimal(t), "KLOG_SMTP_PASSWORD=hunter2"))
	if got := value(set, "KLOG_SMTP_PASSWORD"); got != "[redacted]" {
		t.Errorf("set KLOG_SMTP_PASSWORD describes as %q, want [redacted]", got)
	}
	if got := value(set, "KLOG_SECRET"); got != "[redacted]" {
		t.Errorf("KLOG_SECRET describes as %q, want [redacted]", got)
	}
}

func TestLoad_ReportsEveryErrorTogether(t *testing.T) {
	_, err := Load([]string{
		"KLOG_SESSION_LIFETIME=4", "KLOG_BCRYPT_COST=abc", "KLOG_BOGUS=1", "KLOG_HEALTH_CHECK=yes",
		"KLOG_SECRET=c2hvcnQ=", "KLOG_URL=https://x.example/path", "KLOG_DATA_DIR=relative",
	}, "")
	if err == nil {
		t.Fatal("Load accepted invalid settings")
	}
	for _, want := range []string{
		"KLOG_BOGUS: unknown setting", "KLOG_SESSION_LIFETIME", "KLOG_BCRYPT_COST", "KLOG_HEALTH_CHECK",
		"KLOG_SECRET", "KLOG_URL", "KLOG_DATA_DIR", "KLOG_MAIL_FROM: required",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error lacks %q:\n%v", want, err)
		}
	}
	if strings.Contains(err.Error(), "c2hvcnQ=") {
		t.Fatal("the error prints a secret value")
	}
}

func TestLoad_Bounds(t *testing.T) {
	cases := []struct {
		kv string
		ok bool
	}{
		{"KLOG_SESSION_LIFETIME=5", true}, {"KLOG_SESSION_LIFETIME=525601", false},
		{"KLOG_BCRYPT_COST=10", true}, {"KLOG_BCRYPT_COST=16", false},
		{"KLOG_TWO_FACTOR_REMEMBER_DAYS=365", true}, {"KLOG_TWO_FACTOR_REMEMBER_DAYS=0", false},
		{"KLOG_UPLOAD_MAX_FILE_SIZE=1048576", true}, {"KLOG_UPLOAD_MAX_FILE_SIZE=500", false},
		{"KLOG_UPLOAD_PART_MAX_SIZE=67108865", false},
		{"KLOG_SPOOL_DISK_BUDGET=1048576", false},
		{"KLOG_VIDEO_PRESET=medium", true}, {"KLOG_VIDEO_PRESET=-x", false},
		{"KLOG_LOG_LEVEL=warn", true}, {"KLOG_LOG_LEVEL=trace", false},
		{"KLOG_TRUSTED_PROXIES=10.0.0.0/8,fd00::/8", true}, {"KLOG_TRUSTED_PROXIES=0.0.0.0/0", false},
		{"KLOG_TRUSTED_PROXIES=::/0", false}, {"KLOG_TRUSTED_PROXIES=*", false},
		{"KLOG_SESSION_SECURE_COOKIE=true", true}, {"KLOG_SESSION_SECURE_COOKIE=1", false},
		{"KLOG_CHROMIUM_PATH=/usr/bin/chromium", true}, {"KLOG_CHROMIUM_PATH=chromium", false},
		{"KLOG_DEMO_PASSWORD=short", false}, {"KLOG_DEMO_EMAIL=Demo <d@example.com>", false},
		{"KLOG_DEMO_RESET_CRON=*/15 3-5 * 1,6 0", true}, {"KLOG_DEMO_RESET_CRON=60 * * * *", false},
		{"KLOG_DEMO_RESET_CRON=@daily", true}, {"KLOG_DEMO_RESET_CRON=5/15 * * * *", false},
		{"KLOG_DEMO_RESET_CRON=*/05 * * * *", false}, {"KLOG_DEMO_RESET_CRON=0 0 * * MON", false},
		{"KLOG_DEMO_RESET_CRON=0 0 * * 7-7", false},
		{"KLOG_MAIL_FROM_NAME=a\rb", false},
		{"KLOG_SMTP_TLS=none", true},
		{"KLOG_LISTEN=127.0.0.1:0", true}, {"KLOG_LISTEN=8080", false},
		{"KLOG_URL=http://127.0.0.1", true}, {"KLOG_URL=https://x.example/", true},
		{"KLOG_URL=ftp://x.example", false}, {"KLOG_URL=https://x.example?a=1", false},
		// Codex review: a URL with a port and no host name parsed as valid.
		{"KLOG_URL=https://:8080", false}, {"KLOG_URL=https://x.example:0", false},
		{"KLOG_URL=https://x.example:70000", false}, {"KLOG_URL=https://x.example:8443", true},
		{"KLOG_URL=http://[::1]:8080", true},
		{"KLOG_PREVIOUS_SECRETS=" + testSecret + "," + testSecret, true}, {"KLOG_PREVIOUS_SECRETS=nope", false},
	}
	for _, tc := range cases {
		_, err := Load(with(minimal(t), tc.kv), "")
		if (err == nil) != tc.ok {
			t.Errorf("%s: err = %v, want ok %v", tc.kv, err, tc.ok)
		}
	}
	_, err := Load(with(minimal(t), "KLOG_UPLOAD_MAX_FILE_SIZE=500"), "")
	if err == nil || !strings.Contains(err.Error(), "1048576") || !strings.Contains(err.Error(), "MB") {
		t.Errorf("the max file size error should explain PHP's MB: %v", err)
	}
}

func TestLoad_SMTPAuthWithoutTLSOnlyToLoopbackNames(t *testing.T) {
	base := with(minimal(t), "KLOG_SMTP_TLS=none", "KLOG_SMTP_USERNAME=u")
	if _, err := Load(with(base, "KLOG_SMTP_HOST=smtp.example.com"), ""); err == nil {
		t.Error("AUTH without TLS to a remote host accepted")
	}
	for _, h := range []string{"localhost", "127.0.0.1", "::1"} {
		if _, err := Load(with(base, "KLOG_SMTP_HOST="+h), ""); err != nil {
			t.Errorf("%s: %v", h, err)
		}
	}
}

func TestLoad_LogTransportNeedsNoFrom(t *testing.T) {
	env := slices.DeleteFunc(minimal(t), func(s string) bool { return strings.HasPrefix(s, "KLOG_MAIL_FROM=") })
	if _, err := Load(with(env, "KLOG_MAIL_TRANSPORT=log"), ""); err != nil {
		t.Fatal(err)
	}
}

func TestLoad_WarnsOnNonLoopbackListen(t *testing.T) {
	c := mustLoad(t, with(minimal(t), "KLOG_LISTEN=0.0.0.0:8080"))
	if len(c.Warnings) != 1 {
		t.Fatalf("warnings %v", c.Warnings)
	}
}

func TestLoad_DataDirMustNotBeGroupWritable(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o770); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(with(minimal(t), "KLOG_DATA_DIR="+dir), ""); err == nil {
		t.Fatal("a group-writable data folder accepted")
	}
	if _, err := Load(with(minimal(t), "KLOG_DATA_DIR="+filepath.Join(dir, "missing")), ""); err == nil {
		t.Fatal("a missing data folder accepted")
	}
}

func writeEnvFile(t *testing.T, content string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "klog.env")
	if err := os.WriteFile(p, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoad_EnvFile(t *testing.T) {
	dir := t.TempDir()
	file := writeEnvFile(t, strings.Join([]string{
		"# Klog",
		"",
		"KLOG_URL=https://file.example",
		`KLOG_APP_NAME="Family Klog"`,
		"KLOG_DATA_DIR=" + dir,
		"KLOG_SECRET=" + testSecret,
		"KLOG_MAIL_FROM=klog@example.com",
		"KLOG_LOG_LEVEL=debug",
	}, "\n"), 0o600)
	c, err := Load([]string{"KLOG_LOG_LEVEL=error", "HOME=/x"}, file)
	if err != nil {
		t.Fatal(err)
	}
	if c.URL.Host != "file.example" || c.AppName != "Family Klog" || c.DataDir != dir {
		t.Fatalf("file values not read: %+v", c)
	}
	if c.LogLevel != slog.LevelError {
		t.Fatal("the environment does not win over the file")
	}

	// The file is Klog's own: a name that is not a Klog setting is a
	// mistake (a pasted Laravel .env), refused like an unknown KLOG_* name.
	if _, err := Load(nil, writeEnvFile(t, "PATH=/usr/bin\nAPP_URL=https://x.example", 0o600)); err == nil ||
		!strings.Contains(err.Error(), "PATH: unknown setting") || !strings.Contains(err.Error(), "APP_URL: unknown setting") {
		t.Errorf("non-Klog names in the env file: %v", err)
	}

	for _, bad := range []string{"KLOG_URL", "KLOG_URL=\"x", "KLOG BAD=1", "KLOG_URL=a\nKLOG_URL=b"} {
		if _, err := Load(nil, writeEnvFile(t, bad, 0o600)); err == nil {
			t.Errorf("env file %q accepted", bad)
		}
	}
	if _, err := Load(nil, writeEnvFile(t, "KLOG_UNKNOWN=1", 0o600)); err == nil || !strings.Contains(err.Error(), "KLOG_UNKNOWN") {
		t.Errorf("unknown name in the file: %v", err)
	}
	if _, err := Load(minimal(t), writeEnvFile(t, "", 0o644)); err == nil {
		t.Error("a world-readable env file accepted")
	}
	if _, err := Load(minimal(t), filepath.Join(dir, "missing.env")); err == nil {
		t.Error("a missing env file accepted")
	}
}

func TestLoad_EmptyValueIsUnset(t *testing.T) {
	c := mustLoad(t, with(minimal(t), "KLOG_LISTEN=", "KLOG_UPLOAD_MAX_FILE_SIZE="))
	if c.Listen != "127.0.0.1:8080" || c.Uploads.MaxFileSize != 0 {
		t.Fatalf("empty values not treated as unset: %+v", c)
	}
}

func FuzzEnvFile(f *testing.F) {
	for _, s := range []string{
		"KLOG_URL=\"https://x\"\n# c\n",
		"KLOG_URL", "=x", "KLOG BAD=1", "KLOG_URL=\"x", `KLOG_APP_NAME="a"b"`, "KLOG_APP_NAME=\"",
		"KLOG_URL=a\nKLOG_URL=b", "KLOG_UNKNOWN=1\nPATH=/bin", "\ufeffKLOG_URL=x\r\n",
		"KLOG_APP_NAME= \"a # no comment\" \nKLOG_LISTEN=\n",
		"KLOG_SECRET=base64:!!\nKLOG_SESSION_LIFETIME=-1\nKLOG_UPLOAD_MAX_FILE_SIZE=99999999999999999999",
		"KLOG_TRUSTED_PROXIES=10.0.0.0/8,,::1/129\nKLOG_URL=http://[",
		"KLOG_APP_NAME=" + strings.Repeat("a", 1<<16), // past the line reader's limit
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		p := filepath.Join(t.TempDir(), "e")
		if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
		_, _ = Load(nil, p)
	})
}

// The deploy example names every setting and loads once the two values only
// an operator can supply are set.
func TestEnvExample_ListsEverySettingAndLoads(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "deploy", "klog.env.example"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range Names {
		if !strings.Contains(string(b), "\n"+name+"=") {
			t.Errorf("klog.env.example does not set %s", name)
		}
	}
	file := writeEnvFile(t, string(b), 0o600)
	c, err := Load([]string{"KLOG_DATA_DIR=" + t.TempDir(), "KLOG_SECRET=" + testSecret}, file)
	if err != nil {
		t.Fatal(err)
	}
	def := mustLoad(t, with(minimal(t), "KLOG_URL=https://klog.example.com"))
	got, want := c.Describe(), def.Describe()
	for i := range got {
		if got[i][0] != "KLOG_DATA_DIR" && got[i] != want[i] {
			t.Errorf("the example's %s is %q, the default %q", got[i][0], got[i][1], want[i][1])
		}
	}
}
