// Package config reads Klog's settings once, from the process environment
// and an optional env file, and validates them as a whole (architecture 7).
// Every error is reported together. The result is plain structs passed down;
// nothing else reads the environment.
package config

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/mail"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/diegovogel/klog/internal/secret"
)

// Tri is a setting with an unset state (KLOG_SESSION_SECURE_COOKIE).
type Tri int

const (
	Unset Tri = iota
	True
	False
)

func (t Tri) String() string {
	switch t {
	case True:
		return "true"
	case False:
		return "false"
	}
	return "unset"
}

// Config is every setting, validated.
type Config struct {
	URL             *url.URL
	AppName         string
	Listen          string
	DataDir         string
	Secret          secret.Value
	PreviousSecrets []secret.Value
	TrustedProxies  []netip.Prefix
	SessionLifetime time.Duration
	SecureCookie    Tri
	BcryptCost      int
	LogLevel        slog.Level
	HealthCheck     bool
	// TwoFactorRememberDays is the default; app_settings.two_factor_remember_days
	// overrides it at run time (TwoFactorConfigService).
	TwoFactorRememberDays int
	Mail                  Mail
	Uploads               Uploads
	Media                 Media
	Demo                  Demo
	// Warnings are accepted values worth a log line at start.
	Warnings []string
}

// Mail is the outgoing mail settings (architecture 9.8).
type Mail struct {
	Transport       string // smtp or log
	SMTPHost        string
	SMTPPort        int
	SMTPTLS         string // auto, starttls, implicit or none
	SMTPUsername    string
	SMTPPassword    secret.Value
	From            string
	FromName        string
	MaintainerEmail string
}

// Uploads is the request and upload size settings (architecture 2.5, 9.3).
type Uploads struct {
	ChunkSize int64
	// MaxFileSize is 0 when KLOG_UPLOAD_MAX_FILE_SIZE is unset: app.Resolve
	// then uses demo.Policy.MaxUploadSize, as PHP's config falls back.
	MaxFileSize      int64
	SessionTTL       time.Duration
	MaxRequestSize   int64
	PartMaxSize      int64
	SpoolDiskBudget  int64
	BodyMemoryBudget int64
}

// Media is the conversion and screenshot settings (architecture 9.5, 9.7).
type Media struct {
	ImageMaxDimension int
	ImageQuality      int
	VideoMaxDimension int
	VideoCRF          int
	VideoPreset       string
	// FFmpegPath and FFprobePath are as configured; proc resolves them to
	// absolute paths at start.
	FFmpegPath  string
	FFprobePath string
	// ChromiumPath is "" for auto-detect.
	ChromiumPath      string
	ChromiumNoSandbox bool
}

// Demo is what demo.New takes (architecture 15).
type Demo struct {
	Enabled   bool
	Email     string
	Password  string // public by design, not a secret
	ResetCron string
}

// NginxBodySize is the client_max_body_size nginx must use: the request
// limit plus 1 MiB, so the app answers every oversized body itself
// (architecture 2.7).
func (c *Config) NginxBodySize() int64 { return c.Uploads.MaxRequestSize + 1<<20 }

// DatabasePath is the SQLite file in the data folder (architecture 9.2).
func (c *Config) DatabasePath() string { return filepath.Join(c.DataDir, "klog.sqlite") }

// x264Presets are the values KLOG_VIDEO_PRESET may take: it becomes an
// ffmpeg argument.
var x264Presets = []string{"ultrafast", "superfast", "veryfast", "faster", "fast", "medium", "slow", "slower", "veryslow", "placebo"}

// Names is every KLOG_* setting, in the order of architecture 7.
var Names = []string{
	"KLOG_URL", "KLOG_APP_NAME", "KLOG_LISTEN", "KLOG_DATA_DIR", "KLOG_SECRET", "KLOG_PREVIOUS_SECRETS",
	"KLOG_TRUSTED_PROXIES", "KLOG_SESSION_LIFETIME", "KLOG_SESSION_SECURE_COOKIE", "KLOG_BCRYPT_COST",
	"KLOG_LOG_LEVEL", "KLOG_MAIL_TRANSPORT", "KLOG_SMTP_HOST", "KLOG_SMTP_PORT", "KLOG_SMTP_TLS",
	"KLOG_SMTP_USERNAME", "KLOG_SMTP_PASSWORD", "KLOG_MAIL_FROM", "KLOG_MAIL_FROM_NAME", "KLOG_MAINTAINER_EMAIL",
	"KLOG_HEALTH_CHECK", "KLOG_TWO_FACTOR_REMEMBER_DAYS", "KLOG_UPLOAD_CHUNK_SIZE", "KLOG_UPLOAD_MAX_FILE_SIZE",
	"KLOG_UPLOAD_SESSION_TTL", "KLOG_MAX_REQUEST_SIZE", "KLOG_UPLOAD_PART_MAX_SIZE", "KLOG_SPOOL_DISK_BUDGET",
	"KLOG_BODY_MEMORY_BUDGET", "KLOG_IMAGE_MAX_DIMENSION", "KLOG_IMAGE_QUALITY", "KLOG_VIDEO_MAX_DIMENSION",
	"KLOG_VIDEO_CRF", "KLOG_VIDEO_PRESET", "KLOG_FFMPEG_PATH", "KLOG_FFPROBE_PATH", "KLOG_CHROMIUM_PATH",
	"KLOG_CHROMIUM_NO_SANDBOX", "KLOG_DEMO", "KLOG_DEMO_EMAIL", "KLOG_DEMO_PASSWORD", "KLOG_DEMO_RESET_CRON",
}

// Load reads the settings. environ is the process environment (os.Environ);
// envFile, when not empty, is the file named by --env-file. The environment
// wins over the file. An empty value counts as unset.
func Load(environ []string, envFile string) (*Config, error) {
	vars := map[string]string{}
	var errs []error
	if envFile != "" {
		fileVars, err := readEnvFile(envFile)
		if err != nil {
			return nil, err
		}
		for k, v := range fileVars {
			vars[k] = v
		}
	}
	for _, kv := range environ {
		k, v, ok := strings.Cut(kv, "=")
		if ok && strings.HasPrefix(k, "KLOG_") {
			vars[k] = v
		}
	}
	for k := range vars {
		if !slices.Contains(Names, k) {
			errs = append(errs, fmt.Errorf("%s: unknown setting", k))
		}
	}
	slices.SortFunc(errs, func(a, b error) int { return strings.Compare(a.Error(), b.Error()) })

	r := &reader{vars: vars}
	c := r.parse()
	errs = append(errs, r.errs...)
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return c, nil
}

type reader struct {
	vars map[string]string
	errs []error
}

func (r *reader) fail(name, format string, args ...any) {
	r.errs = append(r.errs, fmt.Errorf("%s: "+format, append([]any{name}, args...)...))
}

func (r *reader) get(name string) (string, bool) {
	v := r.vars[name]
	return v, v != ""
}

func (r *reader) str(name, def string) string {
	if v, ok := r.get(name); ok {
		return v
	}
	return def
}

func (r *reader) integer(name string, def, lo, hi int64) int64 {
	v, ok := r.get(name)
	if !ok {
		return def
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < lo || n > hi {
		r.fail(name, "want a whole number from %d to %d, got %q", lo, hi, v)
		return def
	}
	return n
}

func (r *reader) boolean(name string, def bool) bool {
	v, ok := r.get(name)
	if !ok {
		return def
	}
	switch v {
	case "true":
		return true
	case "false":
		return false
	}
	r.fail(name, "want true or false, got %q", v)
	return def
}

func (r *reader) oneOf(name, def string, values ...string) string {
	v := r.str(name, def)
	if !slices.Contains(values, v) {
		r.fail(name, "want one of %s, got %q", strings.Join(values, ", "), v)
		return def
	}
	return v
}

func (r *reader) address(name, def string) string {
	v := r.str(name, def)
	if v != "" && !isAddress(v) {
		r.fail(name, "want one email address, got %q", v)
	}
	return v
}

func isAddress(v string) bool {
	a, err := mail.ParseAddress(v)
	return err == nil && a.Name == "" && a.Address == v
}

func (r *reader) key(name string, v string) secret.Value {
	s := secret.New(v)
	if _, err := secret.ParseKey(s); err != nil {
		r.fail(name, "want the base64 of exactly 32 bytes (for example: openssl rand -base64 32)")
	}
	return s
}

func (r *reader) parse() *Config {
	c := &Config{}

	if v, ok := r.get("KLOG_URL"); !ok {
		r.fail("KLOG_URL", "required")
	} else if u, err := parseBaseURL(v); err != nil {
		r.fail("KLOG_URL", "%v", err)
	} else {
		c.URL = u
	}

	c.AppName = r.str("KLOG_APP_NAME", "Klog")
	if n := utf8.RuneCountInString(c.AppName); n > 60 || strings.ContainsFunc(c.AppName, unicode.IsControl) || !utf8.ValidString(c.AppName) {
		r.fail("KLOG_APP_NAME", "want 1 to 60 characters without control characters")
	}

	c.Listen = r.str("KLOG_LISTEN", "127.0.0.1:8080")
	if host, port, err := net.SplitHostPort(c.Listen); err != nil {
		r.fail("KLOG_LISTEN", "want host:port, got %q", c.Listen)
	} else if p, err := strconv.Atoi(port); err != nil || p < 0 || p > 65535 {
		r.fail("KLOG_LISTEN", "want a port from 0 to 65535, got %q", port)
	} else if ip, err := netip.ParseAddr(host); host != "localhost" && (err != nil || !ip.IsLoopback()) {
		c.Warnings = append(c.Warnings, fmt.Sprintf("KLOG_LISTEN %s is not a loopback address: Klog expects nginx in front of it", c.Listen))
	}

	if v, ok := r.get("KLOG_DATA_DIR"); !ok {
		r.fail("KLOG_DATA_DIR", "required")
	} else if err := CheckDataDir(v); err != nil {
		r.fail("KLOG_DATA_DIR", "%v", err)
	} else {
		c.DataDir = v
	}

	if v, ok := r.get("KLOG_SECRET"); !ok {
		r.fail("KLOG_SECRET", "required (for example: openssl rand -base64 32)")
	} else {
		c.Secret = r.key("KLOG_SECRET", v)
	}
	if v, ok := r.get("KLOG_PREVIOUS_SECRETS"); ok {
		for p := range strings.SplitSeq(v, ",") {
			c.PreviousSecrets = append(c.PreviousSecrets, r.key("KLOG_PREVIOUS_SECRETS", strings.TrimSpace(p)))
		}
	}

	for p := range strings.SplitSeq(r.str("KLOG_TRUSTED_PROXIES", "127.0.0.1/32,::1/128"), ",") {
		p = strings.TrimSpace(p)
		prefix, err := netip.ParsePrefix(p)
		if err != nil {
			r.fail("KLOG_TRUSTED_PROXIES", "%q is not a CIDR prefix", p)
			continue
		}
		if prefix.Bits() == 0 {
			r.fail("KLOG_TRUSTED_PROXIES", "%q trusts every address", p)
			continue
		}
		c.TrustedProxies = append(c.TrustedProxies, prefix.Masked())
	}

	c.SessionLifetime = time.Duration(r.integer("KLOG_SESSION_LIFETIME", 120, 5, 525600)) * time.Minute
	switch v, _ := r.get("KLOG_SESSION_SECURE_COOKIE"); v {
	case "":
		c.SecureCookie = Unset
	case "true":
		c.SecureCookie = True
	case "false":
		c.SecureCookie = False
	default:
		r.fail("KLOG_SESSION_SECURE_COOKIE", "want true, false or unset, got %q", v)
	}
	c.BcryptCost = int(r.integer("KLOG_BCRYPT_COST", 12, 10, 15))
	switch r.oneOf("KLOG_LOG_LEVEL", "info", "debug", "info", "warn", "error") {
	case "debug":
		c.LogLevel = slog.LevelDebug
	case "warn":
		c.LogLevel = slog.LevelWarn
	case "error":
		c.LogLevel = slog.LevelError
	default:
		c.LogLevel = slog.LevelInfo
	}
	c.HealthCheck = r.boolean("KLOG_HEALTH_CHECK", false)
	// TwoFactorConfigService::MIN_DAYS and MAX_DAYS.
	c.TwoFactorRememberDays = int(r.integer("KLOG_TWO_FACTOR_REMEMBER_DAYS", 30, 1, 365))

	c.Mail = r.parseMail(c.AppName)
	c.Uploads = r.parseUploads()
	c.Media = r.parseMedia()

	c.Demo = Demo{
		Enabled:   r.boolean("KLOG_DEMO", false),
		Email:     r.address("KLOG_DEMO_EMAIL", "demo@example.com"),
		Password:  r.str("KLOG_DEMO_PASSWORD", "demo1234"),
		ResetCron: r.str("KLOG_DEMO_RESET_CRON", "0 */2 * * *"),
	}
	if utf8.RuneCountInString(c.Demo.Password) < 8 {
		r.fail("KLOG_DEMO_PASSWORD", "want at least 8 characters")
	}
	if err := checkCron(c.Demo.ResetCron); err != nil {
		r.fail("KLOG_DEMO_RESET_CRON", "%v", err)
	}
	return c
}

func (r *reader) parseMail(appName string) Mail {
	m := Mail{
		Transport:       r.oneOf("KLOG_MAIL_TRANSPORT", "smtp", "smtp", "log"),
		SMTPHost:        r.str("KLOG_SMTP_HOST", "127.0.0.1"),
		SMTPPort:        int(r.integer("KLOG_SMTP_PORT", 2525, 1, 65535)),
		SMTPTLS:         r.oneOf("KLOG_SMTP_TLS", "auto", "auto", "starttls", "implicit", "none"),
		SMTPUsername:    r.str("KLOG_SMTP_USERNAME", ""),
		SMTPPassword:    secret.New(r.str("KLOG_SMTP_PASSWORD", "")),
		From:            r.address("KLOG_MAIL_FROM", ""),
		FromName:        r.str("KLOG_MAIL_FROM_NAME", appName),
		MaintainerEmail: r.address("KLOG_MAINTAINER_EMAIL", ""),
	}
	if strings.ContainsFunc(m.SMTPHost, unicode.IsSpace) || strings.ContainsAny(m.SMTPHost, "/:@") && !isIP(m.SMTPHost) {
		r.fail("KLOG_SMTP_HOST", "want a host name or IP address, got %q", m.SMTPHost)
	}
	if m.Transport == "smtp" && m.From == "" {
		r.fail("KLOG_MAIL_FROM", "required when KLOG_MAIL_TRANSPORT is smtp")
	}
	if strings.ContainsAny(m.FromName, "\r\n") {
		r.fail("KLOG_MAIL_FROM_NAME", "must not contain a line break")
	}
	// net/smtp sends AUTH without TLS only to these names.
	if m.SMTPTLS == "none" && m.SMTPUsername != "" && !slices.Contains([]string{"localhost", "127.0.0.1", "::1"}, m.SMTPHost) {
		r.fail("KLOG_SMTP_TLS", "none with KLOG_SMTP_USERNAME needs KLOG_SMTP_HOST localhost, 127.0.0.1 or ::1")
	}
	return m
}

func isIP(s string) bool {
	_, err := netip.ParseAddr(s)
	return err == nil
}

func (r *reader) parseUploads() Uploads {
	u := Uploads{
		ChunkSize:        r.integer("KLOG_UPLOAD_CHUNK_SIZE", 2097152, 65536, 16777216),
		SessionTTL:       time.Duration(r.integer("KLOG_UPLOAD_SESSION_TTL", 24, 1, 720)) * time.Hour,
		MaxRequestSize:   r.integer("KLOG_MAX_REQUEST_SIZE", 67108864, 1048576, 2147483648),
		SpoolDiskBudget:  r.integer("KLOG_SPOOL_DISK_BUDGET", 1073741824, 1, 1<<50),
		BodyMemoryBudget: r.integer("KLOG_BODY_MEMORY_BUDGET", 268435456, 1, 1<<50),
	}
	if v, ok := r.get("KLOG_UPLOAD_MAX_FILE_SIZE"); ok {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 1048576 || n > 5368709120 {
			r.fail("KLOG_UPLOAD_MAX_FILE_SIZE", "want bytes from 1048576 to 5368709120, got %q (PHP's UPLOAD_MAX_FILE_SIZE is in MB: multiply it by 1048576)", v)
		} else {
			u.MaxFileSize = n
		}
	}
	u.PartMaxSize = r.integer("KLOG_UPLOAD_PART_MAX_SIZE", 67108864, 1, 2147483648)
	if u.PartMaxSize > u.MaxRequestSize {
		r.fail("KLOG_UPLOAD_PART_MAX_SIZE", "%d is more than KLOG_MAX_REQUEST_SIZE (%d)", u.PartMaxSize, u.MaxRequestSize)
	}
	if u.SpoolDiskBudget < u.MaxRequestSize {
		r.fail("KLOG_SPOOL_DISK_BUDGET", "%d is less than KLOG_MAX_REQUEST_SIZE (%d)", u.SpoolDiskBudget, u.MaxRequestSize)
	}
	if u.BodyMemoryBudget < u.MaxRequestSize {
		r.fail("KLOG_BODY_MEMORY_BUDGET", "%d is less than KLOG_MAX_REQUEST_SIZE (%d)", u.BodyMemoryBudget, u.MaxRequestSize)
	}
	return u
}

func (r *reader) parseMedia() Media {
	m := Media{
		ImageMaxDimension: int(r.integer("KLOG_IMAGE_MAX_DIMENSION", 2048, 256, 8192)),
		ImageQuality:      int(r.integer("KLOG_IMAGE_QUALITY", 85, 1, 100)),
		VideoMaxDimension: int(r.integer("KLOG_VIDEO_MAX_DIMENSION", 1080, 240, 4320)),
		VideoCRF:          int(r.integer("KLOG_VIDEO_CRF", 23, 0, 51)),
		VideoPreset:       r.oneOf("KLOG_VIDEO_PRESET", "ultrafast", x264Presets...),
		FFmpegPath:        r.str("KLOG_FFMPEG_PATH", "ffmpeg"),
		FFprobePath:       r.str("KLOG_FFPROBE_PATH", "ffprobe"),
		ChromiumNoSandbox: r.boolean("KLOG_CHROMIUM_NO_SANDBOX", false),
	}
	if v := r.str("KLOG_CHROMIUM_PATH", "auto"); v != "auto" {
		if !filepath.IsAbs(v) {
			r.fail("KLOG_CHROMIUM_PATH", "want an absolute path or auto, got %q", v)
		}
		m.ChromiumPath = v
	}
	return m
}

func parseBaseURL(v string) (*url.URL, error) {
	u, err := url.Parse(v)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Opaque != "" {
		return nil, fmt.Errorf("want an absolute http or https URL, got %q", v)
	}
	if (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.User != nil {
		return nil, fmt.Errorf("want a URL without user, path, query or fragment, got %q", v)
	}
	if u.Hostname() == "" {
		return nil, fmt.Errorf("want a URL with a host name, got %q", v)
	}
	if p := u.Port(); p != "" {
		if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 {
			return nil, fmt.Errorf("want a port from 1 to 65535, got %q", v)
		}
	}
	u.Path = ""
	return u, nil
}

// CheckDataDir requires an existing directory owned by the process user
// that group and others cannot write (KLOG_DATA_DIR, and the importer's
// target, which becomes it).
func CheckDataDir(dir string) error {
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("want an absolute path, got %q", dir)
	}
	st, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	if sys, ok := st.Sys().(*syscall.Stat_t); ok && int(sys.Uid) != os.Getuid() {
		return fmt.Errorf("%s is owned by uid %d, not by the process user (uid %d)", dir, sys.Uid, os.Getuid())
	}
	if st.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s is writable by group or others (mode %v): chmod 700 it", dir, st.Mode().Perm())
	}
	return nil
}

// readEnvFile reads KEY=VALUE lines. # starts a comment line; a value may
// be wrapped in double quotes, which are removed; nothing is interpolated.
func readEnvFile(path string) (map[string]string, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("--env-file: %w", err)
	}
	if st.Mode().Perm()&0o066 != 0 {
		return nil, fmt.Errorf("--env-file: %s is readable or writable by group or others (mode %v): chmod 600 it", path, st.Mode().Perm())
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("--env-file: %w", err)
	}
	vars := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		k = strings.TrimSpace(k)
		if !ok || k == "" || strings.ContainsFunc(k, unicode.IsSpace) {
			return nil, fmt.Errorf("--env-file: %s line %d: want KEY=VALUE", path, n)
		}
		v = strings.TrimSpace(v)
		if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
			v = v[1 : len(v)-1]
		} else if strings.Contains(v, `"`) {
			return nil, fmt.Errorf("--env-file: %s line %d: a quoted value must start and end with a double quote", path, n)
		}
		if _, dup := vars[k]; dup {
			return nil, fmt.Errorf("--env-file: %s line %d: %s is set twice", path, n, k)
		}
		vars[k] = v
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("--env-file: %w", err)
	}
	return vars, nil
}

// checkCron accepts five fields of numbers, *, ranges, lists and steps
// within each field's bounds. The scheduler's parser (jobs, section 8.2)
// is the full check; config cannot import it.
func checkCron(v string) error {
	fields := strings.Fields(v)
	if len(fields) != 5 {
		return fmt.Errorf("want five fields, got %q", v)
	}
	bounds := [5][2]int{{0, 59}, {0, 23}, {1, 31}, {1, 12}, {0, 7}}
	for i, f := range fields {
		for part := range strings.SplitSeq(f, ",") {
			rng, step, hasStep := strings.Cut(part, "/")
			if hasStep {
				if n, err := strconv.Atoi(step); err != nil || n < 1 {
					return fmt.Errorf("field %d: bad step in %q", i+1, part)
				}
			}
			if rng == "*" {
				continue
			}
			lo, hi, isRange := strings.Cut(rng, "-")
			if !isRange {
				hi = lo
			}
			a, errA := strconv.Atoi(lo)
			b, errB := strconv.Atoi(hi)
			if errA != nil || errB != nil || a > b || a < bounds[i][0] || b > bounds[i][1] {
				return fmt.Errorf("field %d: %q is outside %d-%d", i+1, part, bounds[i][0], bounds[i][1])
			}
		}
	}
	return nil
}

// redacted is a secret's config check value: empty when unset, so an
// operator can tell a missing password from a set one.
func redacted(v secret.Value) string {
	if v.IsZero() {
		return ""
	}
	return v.String()
}

// Describe is the effective configuration as name and value lines, secrets
// redacted (`klog config check`).
func (c *Config) Describe() [][2]string {
	prev := make([]string, len(c.PreviousSecrets))
	for i, p := range c.PreviousSecrets {
		prev[i] = p.String()
	}
	proxies := make([]string, len(c.TrustedProxies))
	for i, p := range c.TrustedProxies {
		proxies[i] = p.String()
	}
	optional := func(n int64) string {
		if n == 0 {
			return "unset"
		}
		return strconv.FormatInt(n, 10)
	}
	chromium := c.Media.ChromiumPath
	if chromium == "" {
		chromium = "auto"
	}
	return [][2]string{
		{"KLOG_URL", c.URL.String()},
		{"KLOG_APP_NAME", c.AppName},
		{"KLOG_LISTEN", c.Listen},
		{"KLOG_DATA_DIR", c.DataDir},
		{"KLOG_SECRET", c.Secret.String()},
		{"KLOG_PREVIOUS_SECRETS", strings.Join(prev, ",")},
		{"KLOG_TRUSTED_PROXIES", strings.Join(proxies, ",")},
		{"KLOG_SESSION_LIFETIME", strconv.Itoa(int(c.SessionLifetime / time.Minute))},
		{"KLOG_SESSION_SECURE_COOKIE", c.SecureCookie.String()},
		{"KLOG_BCRYPT_COST", strconv.Itoa(c.BcryptCost)},
		{"KLOG_LOG_LEVEL", strings.ToLower(c.LogLevel.String())},
		{"KLOG_MAIL_TRANSPORT", c.Mail.Transport},
		{"KLOG_SMTP_HOST", c.Mail.SMTPHost},
		{"KLOG_SMTP_PORT", strconv.Itoa(c.Mail.SMTPPort)},
		{"KLOG_SMTP_TLS", c.Mail.SMTPTLS},
		{"KLOG_SMTP_USERNAME", c.Mail.SMTPUsername},
		{"KLOG_SMTP_PASSWORD", redacted(c.Mail.SMTPPassword)},
		{"KLOG_MAIL_FROM", c.Mail.From},
		{"KLOG_MAIL_FROM_NAME", c.Mail.FromName},
		{"KLOG_MAINTAINER_EMAIL", c.Mail.MaintainerEmail},
		{"KLOG_HEALTH_CHECK", strconv.FormatBool(c.HealthCheck)},
		{"KLOG_TWO_FACTOR_REMEMBER_DAYS", strconv.Itoa(c.TwoFactorRememberDays)},
		{"KLOG_UPLOAD_CHUNK_SIZE", strconv.FormatInt(c.Uploads.ChunkSize, 10)},
		{"KLOG_UPLOAD_MAX_FILE_SIZE", optional(c.Uploads.MaxFileSize)},
		{"KLOG_UPLOAD_SESSION_TTL", strconv.Itoa(int(c.Uploads.SessionTTL / time.Hour))},
		{"KLOG_MAX_REQUEST_SIZE", strconv.FormatInt(c.Uploads.MaxRequestSize, 10)},
		{"KLOG_UPLOAD_PART_MAX_SIZE", strconv.FormatInt(c.Uploads.PartMaxSize, 10)},
		{"KLOG_SPOOL_DISK_BUDGET", strconv.FormatInt(c.Uploads.SpoolDiskBudget, 10)},
		{"KLOG_BODY_MEMORY_BUDGET", strconv.FormatInt(c.Uploads.BodyMemoryBudget, 10)},
		{"KLOG_IMAGE_MAX_DIMENSION", strconv.Itoa(c.Media.ImageMaxDimension)},
		{"KLOG_IMAGE_QUALITY", strconv.Itoa(c.Media.ImageQuality)},
		{"KLOG_VIDEO_MAX_DIMENSION", strconv.Itoa(c.Media.VideoMaxDimension)},
		{"KLOG_VIDEO_CRF", strconv.Itoa(c.Media.VideoCRF)},
		{"KLOG_VIDEO_PRESET", c.Media.VideoPreset},
		{"KLOG_FFMPEG_PATH", c.Media.FFmpegPath},
		{"KLOG_FFPROBE_PATH", c.Media.FFprobePath},
		{"KLOG_CHROMIUM_PATH", chromium},
		{"KLOG_CHROMIUM_NO_SANDBOX", strconv.FormatBool(c.Media.ChromiumNoSandbox)},
		{"KLOG_DEMO", strconv.FormatBool(c.Demo.Enabled)},
		{"KLOG_DEMO_EMAIL", c.Demo.Email},
		{"KLOG_DEMO_PASSWORD", c.Demo.Password},
		{"KLOG_DEMO_RESET_CRON", c.Demo.ResetCron},
	}
}
