package harness

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"maps"
	"net/mail"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// phpINI is passed with -d to every PHP process the harness starts, so the
// machine's php.ini cannot decide a case (the CLI default post_max_size is
// 8M, Herd's is 20M). These are production's values, read 2026-12-15
// (architecture section 19).
var phpINI = []string{
	"post_max_size=64M",
	"upload_max_filesize=64M",
	"max_input_vars=1000",
	// D32: PHP's default of 20 drops every file part past the 20th before
	// Laravel starts, so StoreMemoryRequest's 20-file rule never fires.
	// D32 raises production's PHP-FPM to the same 100.
	"max_file_uploads=100",
	// php.ini-production's value. php -S otherwise prints the warning PHP
	// raises while starting a request whose body is over post_max_size
	// before Laravel's 413, which sends a 200 with the warning on top.
	"display_startup_errors=0",
	// php.ini-production (setup-php's default in CI) says GPCS, and under it
	// php -S puts the process environment in neither $_ENV nor $_SERVER.
	// Laravel reads LARAVEL_STORAGE_PATH from those two only, so the server
	// would fall back to the checkout's storage folder while artisan, a CLI
	// process that always has it in $_SERVER, used the instance's.
	"variables_order=EGPCS",
}

// appURL is APP_URL and KLOG_URL for every instance. The port is unknown
// until the server has bound it. PHP builds redirects and links, mailed
// ones included, from the request's host, so its links carry the port; Go
// builds mailed links from KLOG_URL, so its do not. Tests therefore compare
// and follow app-written URLs by path and query (Instance.LocalPath).
const appURL = "http://127.0.0.1"

// MaintainerEmail receives every instance's error mail.
const MaintainerEmail = "maintainer@example.test"

// BcryptCost is the cost of fixture hashes and both apps' configured cost
// (BCRYPT_ROUNDS, KLOG_BCRYPT_COST), so neither app's rehash on login
// rewrites a fixture's users.password and a users row compares equal after
// a login on both targets. It is 10, not phpunit.xml's 4, because the Go
// configuration accepts 10 to 15 only (architecture 5.6 and 7).
const BcryptCost = 10

// passthrough is what a server inherits from the developer's shell. Anything
// else comes from the tables below, so a stray APP_ENV or DB_DATABASE in the
// shell can never reach an instance. HERD_PHP_* (prefix) lets Herd's php
// shim find its php.ini.
var passthrough = []string{"PATH", "HOME", "LANG", "PHPRC", "PHP_INI_SCAN_DIR"}

// InheritedEnv is the passthrough part of the process environment.
func InheritedEnv() map[string]string {
	env := map[string]string{}
	for _, kv := range os.Environ() {
		name, value, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(name, "HERD_PHP_") || slices.Contains(passthrough, name) {
			env[name] = value
		}
	}
	return env
}

// storageDirs are the folders Laravel expects under its storage path.
var storageDirs = []string{
	"storage/app/private",
	"storage/app/public",
	"storage/framework/cache/data",
	"storage/framework/sessions",
	"storage/framework/testing",
	"storage/framework/views",
	"storage/logs",
	"tmp",
}

// MakeStorageDirs creates storageDirs under root.
func MakeStorageDirs(root string) error {
	for _, d := range storageDirs {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			return err
		}
	}
	return nil
}

type phpEnvSpec struct {
	root     string // instance folder: database, storage, logs, temp files
	shared   string // template folder: compiled views and package manifests
	appKey   string
	mailPort int
	demo     bool
	override map[string]string // Options.Env, already checked by checkOverrides
}

// phpEnv is the whole environment of a PHP process. Laravel's Dotenv
// repository is immutable, so a variable present here beats the checkout's
// .env, and anything missing here falls back to it. The interlock
// (checkPHPEnv) therefore insists that every name the app can read is either
// set here or proven harmless.
func phpEnv(s phpEnvSpec) map[string]string {
	env := InheritedEnv()
	vars := map[string]string{
		// Paths: everything the app writes lands under root or the template.
		"LARAVEL_STORAGE_PATH": filepath.Join(s.root, "storage"),
		"TMPDIR":               filepath.Join(s.root, "tmp"),
		"DB_CONNECTION":        "sqlite",
		"DB_DATABASE":          filepath.Join(s.root, "klog.sqlite"),
		"DB_FOREIGN_KEYS":      "true",
		"VIEW_COMPILED_PATH":   filepath.Join(s.shared, "views"),
		"APP_SERVICES_CACHE":   filepath.Join(s.shared, "bootstrap-cache", "services.php"),
		"APP_PACKAGES_CACHE":   filepath.Join(s.shared, "bootstrap-cache", "packages.php"),
		// Files that never exist: a config or route cache built in the
		// checkout later cannot override this environment.
		"APP_CONFIG_CACHE": filepath.Join(s.shared, "bootstrap-cache", "config.php"),
		"APP_ROUTES_CACHE": filepath.Join(s.shared, "bootstrap-cache", "routes-v7.php"),
		"APP_EVENTS_CACHE": filepath.Join(s.shared, "bootstrap-cache", "events.php"),

		// Application. Production error pages, which the port must match.
		"APP_NAME":               "Klog",
		"APP_ENV":                "production",
		"APP_DEBUG":              "false",
		"APP_KEY":                s.appKey,
		"APP_URL":                appURL,
		"APP_LOCALE":             "en",
		"APP_FALLBACK_LOCALE":    "en",
		"APP_MAINTENANCE_DRIVER": "file",
		"BCRYPT_ROUNDS":          strconv.Itoa(BcryptCost),
		"IS_DEMO":                strconv.FormatBool(s.demo),
		"HEALTH_CHECK_ENABLED":   "false",

		// State that must survive between requests lives in the instance
		// database, as in production, so tests can age it from outside.
		"SESSION_DRIVER":        "database",
		"SESSION_LIFETIME":      "120",
		"SESSION_ENCRYPT":       "false",
		"SESSION_PATH":          "/",
		"SESSION_DOMAIN":        "",
		"SESSION_SECURE_COOKIE": "false",
		"CACHE_STORE":           "database",
		"CACHE_PREFIX":          "",
		"QUEUE_CONNECTION":      "sync",
		"BROADCAST_CONNECTION":  "log",
		"FILESYSTEM_DISK":       "local",

		// Mail goes to the instance's sink. Never set MAIL_URL, even empty:
		// Laravel then resolves the transport to "" and every send fails.
		"MAIL_MAILER":       "smtp",
		"MAIL_SCHEME":       "",
		"MAIL_HOST":         "127.0.0.1",
		"MAIL_PORT":         strconv.Itoa(s.mailPort),
		"MAIL_USERNAME":     "",
		"MAIL_PASSWORD":     "",
		"MAIL_FROM_ADDRESS": "klog@example.test",
		"MAIL_FROM_NAME":    "Klog",
		"MAINTAINER_EMAIL":  MaintainerEmail,

		// The log file under the instance plus the error-mail channel.
		"LOG_CHANNEL":              "stack",
		"LOG_STACK":                "single,email",
		"LOG_LEVEL":                "debug",
		"LOG_DEPRECATIONS_CHANNEL": "null",
	}
	maps.Copy(env, vars)
	maps.Copy(env, s.override)
	return env
}

// setting is one name Options.Env may set. Its check accepts only values
// both apps accept, the intersection of what the PHP config reads and the
// bounds of architecture section 7, so a test cannot depend on a value one
// target would refuse.
type setting struct {
	check  func(string) error
	goName string              // the Go app's name; "" when the setting has no Go counterpart
	toGo   func(string) string // converts the value for Go; nil keeps it
}

// overridable are the names Options.Env may set. Everything else is either
// part of the isolation or pointless to change.
var overridable = map[string]setting{
	"HEALTH_CHECK_ENABLED":     {check: oneOf("true", "false"), goName: "KLOG_HEALTH_CHECK"},
	"MAINTAINER_EMAIL":         {check: optional(emailAddress), goName: "KLOG_MAINTAINER_EMAIL"},
	"TWO_FACTOR_REMEMBER_DAYS": {check: between(1, 365), goName: "KLOG_TWO_FACTOR_REMEMBER_DAYS"},
	"SESSION_LIFETIME":         {check: between(5, 525600), goName: "KLOG_SESSION_LIFETIME"},
	"UPLOAD_CHUNK_SIZE":        {check: between(65536, 16777216), goName: "KLOG_UPLOAD_CHUNK_SIZE"},
	// Megabytes in PHP, bytes in Go.
	"UPLOAD_MAX_FILE_SIZE": {check: between(1, 5120), goName: "KLOG_UPLOAD_MAX_FILE_SIZE", toGo: megabytes},
	"UPLOAD_SESSION_TTL":   {check: between(1, 720), goName: "KLOG_UPLOAD_SESSION_TTL"},
	"IMAGE_MAX_DIMENSION":  {check: between(256, 8192), goName: "KLOG_IMAGE_MAX_DIMENSION"},
	"IMAGE_QUALITY":        {check: between(1, 100), goName: "KLOG_IMAGE_QUALITY"},
	"VIDEO_MAX_DIMENSION":  {check: between(240, 4320), goName: "KLOG_VIDEO_MAX_DIMENSION"},
	"VIDEO_CRF":            {check: between(0, 51), goName: "KLOG_VIDEO_CRF"},
	"VIDEO_PRESET": {check: oneOf("ultrafast", "superfast", "veryfast", "faster", "fast", "medium", "slow", "slower",
		"veryslow", "placebo"), goName: "KLOG_VIDEO_PRESET"},
	"DEMO_EMAIL":           {check: emailAddress, goName: "KLOG_DEMO_EMAIL"},
	"DEMO_PASSWORD":        {check: password, goName: "KLOG_DEMO_PASSWORD"},
	"DEMO_RESET_CRON":      {check: cron, goName: "KLOG_DEMO_RESET_CRON"},
	"DEMO_TRUSTED_PROXIES": {check: cidrList, goName: "KLOG_TRUSTED_PROXIES"},
	// "database" queues jobs without running them (no worker command is
	// allowlisted), which is what makes the shell-out routes safe to post
	// on PHP. Go has no queue setting and no install routes (planned
	// differences 2 and 3), so there it changes nothing.
	"QUEUE_CONNECTION": {check: oneOf("sync", "database")},
}

// goOverrides turns checked Options.Env entries into the Go app's settings.
// A setting without a Go counterpart is left out.
func goOverrides(override map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range override {
		s := overridable[k]
		if s.goName == "" {
			continue
		}
		if s.toGo != nil {
			v = s.toGo(v)
		}
		out[s.goName] = v
	}
	return out
}

func oneOf(values ...string) func(string) error {
	return func(v string) error {
		if slices.Contains(values, v) {
			return nil
		}
		return fmt.Errorf("want one of %v", values)
	}
}

func anyLine(v string) error {
	if strings.ContainsAny(v, "\r\n\x00") {
		return fmt.Errorf("contains a line break or NUL")
	}
	return nil
}

// between accepts plain decimal integers from lo to hi. PHP's (int) cast
// would read "12abc" as 12; Go would refuse it.
func between(lo, hi int64) func(string) error {
	return func(v string) error {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || strconv.FormatInt(n, 10) != v || n < lo || n > hi {
			return fmt.Errorf("want an integer from %d to %d", lo, hi)
		}
		return nil
	}
}

func megabytes(v string) string {
	n, _ := strconv.ParseInt(v, 10, 64)
	return strconv.FormatInt(n*1048576, 10)
}

func optional(check func(string) error) func(string) error {
	return func(v string) error {
		if v == "" {
			return nil
		}
		return check(v)
	}
}

// emailAddress accepts one bare address, which both Laravel's mailer and Go's
// net/mail take as it is.
func emailAddress(v string) error {
	a, err := mail.ParseAddress(v)
	if err != nil || a.Address != v || a.Name != "" {
		return fmt.Errorf("want one bare email address")
	}
	return nil
}

func password(v string) error {
	if utf8.RuneCountInString(v) < 8 {
		return fmt.Errorf("want at least 8 characters")
	}
	return anyLine(v)
}

var cronFieldRE = regexp.MustCompile(`^[0-9*/,-]+$`)

// cron accepts five numeric fields, the form both schedulers parse.
func cron(v string) error {
	fields := strings.Split(v, " ")
	if len(fields) != 5 {
		return fmt.Errorf("want five fields separated by single spaces")
	}
	for _, f := range fields {
		if !cronFieldRE.MatchString(f) {
			return fmt.Errorf("field %q: want digits, *, /, - and , only", f)
		}
	}
	return nil
}

// cidrList accepts what PHP's explode(',') passes to trustProxies as it is
// and Go reads as a CIDR list: prefixes, no spaces, never everything.
func cidrList(v string) error {
	for _, p := range strings.Split(v, ",") {
		prefix, err := netip.ParsePrefix(p)
		if err != nil || prefix.Bits() == 0 {
			return fmt.Errorf("%q: want CIDR prefixes separated by commas, none of them /0", p)
		}
	}
	return nil
}

// checkOverrides refuses an Options.Env entry that is not overridable or
// whose value fails its check.
func checkOverrides(override map[string]string) error {
	for _, k := range sortedKeys(override) {
		s, ok := overridable[k]
		if !ok {
			return fmt.Errorf("Options.Env[%s]: not overridable (allowed: %s)", k, strings.Join(sortedKeys(overridable), ", "))
		}
		if err := s.check(override[k]); err != nil {
			return fmt.Errorf("Options.Env[%s]=%q: %v", k, override[k], err)
		}
	}
	return nil
}

func sortedKeys[V any](m map[string]V) []string {
	return slices.Sorted(maps.Keys(m))
}

// EnvList is m as sorted NAME=value lines, for exec.Cmd.Env.
func EnvList(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for _, k := range sortedKeys(m) {
		out = append(out, k+"="+m[k])
	}
	return out
}

func newAppKey() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "base64:" + base64.StdEncoding.EncodeToString(b), nil
}
