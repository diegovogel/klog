package harness

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// The interlock refuses to start PHP unless every setting the app can read
// is either set by the harness or proven harmless. A name the harness does
// not set falls back to the checkout's .env (or .env.production, which
// Laravel loads instead when APP_ENV is production), so an unknown name is a
// way for the developer's own database, mail server or storage to leak into
// a test.

// unsetOnly are names the harness deliberately leaves unset so config's
// default applies. Their default is part of the isolation, so the interlock
// fails if a dotenv file sets one (the file would win).
var unsetOnly = map[string]string{
	"APP_PREVIOUS_KEYS":               "decryption must use APP_KEY alone",
	"ASSET_URL":                       "asset URLs must point at the instance",
	"AUTH_GUARD":                      "framework default",
	"AUTH_MODEL":                      "framework default",
	"AUTH_PASSWORD_BROKER":            "framework default",
	"AUTH_PASSWORD_RESET_TOKEN_TABLE": "framework default",
	"AUTH_PASSWORD_TIMEOUT":           "framework default",
	"BCRYPT_LIMIT":                    "framework default",
	"HASH_DRIVER":                     "fixtures write bcrypt",
	"HASH_VERIFY":                     "framework default",
	"CONCURRENCY_DRIVER":              "framework default",
	"DB_URL":                          "would replace DB_DATABASE",
	"DB_CACHE_CONNECTION":             "cache rows live in the instance database",
	"DB_CACHE_TABLE":                  "cache rows live in the instance database",
	"DB_CACHE_LOCK_CONNECTION":        "cache rows live in the instance database",
	"DB_CACHE_LOCK_TABLE":             "cache rows live in the instance database",
	"DB_QUEUE":                        "queued jobs live in the instance database",
	"DB_QUEUE_CONNECTION":             "queued jobs live in the instance database",
	"DB_QUEUE_TABLE":                  "queued jobs live in the instance database",
	"DB_QUEUE_RETRY_AFTER":            "framework default",
	"QUEUE_FAILED_DRIVER":             "failed jobs live in the instance database",
	"FFMPEG_PATH":                     "found on PATH",
	"FFPROBE_PATH":                    "found on PATH",
	"LOG_DEPRECATIONS_TRACE":          "framework default",
	"MAIL_URL":                        "would replace the sink's host and port",
	"MAIL_EHLO_DOMAIN":                "framework default",
	"MAIL_MARKDOWN_THEME":             "framework default",
	"SESSION_CONNECTION":              "sessions live in the instance database",
	"SESSION_TABLE":                   "sessions live in the instance database",
	"SESSION_STORE":                   "framework default",
	"SESSION_COOKIE":                  "derived from APP_NAME",
	"SESSION_EXPIRE_ON_CLOSE":         "framework default",
	"SESSION_HTTP_ONLY":               "framework default",
	"SESSION_SAME_SITE":               "framework default",
	"SESSION_PARTITIONED_COOKIE":      "framework default",
	// Overridable through Options.Env; otherwise config's default.
	"TWO_FACTOR_REMEMBER_DAYS": "config default unless Options.Env sets it",
	"UPLOAD_CHUNK_SIZE":        "config default unless Options.Env sets it",
	"UPLOAD_MAX_FILE_SIZE":     "config default unless Options.Env sets it",
	"UPLOAD_SESSION_TTL":       "config default unless Options.Env sets it",
	"IMAGE_MAX_DIMENSION":      "config default unless Options.Env sets it",
	"IMAGE_QUALITY":            "config default unless Options.Env sets it",
	"VIDEO_MAX_DIMENSION":      "config default unless Options.Env sets it",
	"VIDEO_CRF":                "config default unless Options.Env sets it",
	"VIDEO_PRESET":             "config default unless Options.Env sets it",
	"DEMO_EMAIL":               "config default unless Options.Env sets it",
	"DEMO_PASSWORD":            "config default unless Options.Env sets it",
	"DEMO_RESET_CRON":          "config default unless Options.Env sets it",
	"DEMO_TRUSTED_PROXIES":     "config default unless Options.Env sets it",
}

// unusedPrefixes and unusedNames configure drivers and features the pinned
// settings never select, so any value in a dotenv file is harmless.
var unusedPrefixes = map[string]string{
	"AWS_":            "no s3 disk is selected",
	"REDIS_":          "no redis store, queue or session is selected",
	"MEMCACHED_":      "no memcached store is selected",
	"POSTMARK_":       "mailer is smtp",
	"RESEND_":         "mailer is smtp",
	"SLACK_":          "no slack channel is in the log stack",
	"LOG_SLACK_":      "no slack channel is in the log stack",
	"PAPERTRAIL_":     "no papertrail channel is in the log stack",
	"LOG_PAPERTRAIL_": "no papertrail channel is in the log stack",
	"LOG_STDERR_":     "no stderr channel is in the log stack",
	"LOG_SYSLOG_":     "no syslog channel is in the log stack",
	"SQS_":            "queue is sync or database",
	"BEANSTALKD_":     "queue is sync or database",
	"DYNAMODB_":       "cache is database",
	"MYSQL_ATTR_":     "DB_CONNECTION is sqlite",
	"PUSHER_":         "broadcasting is log",
	"ABLY_":           "broadcasting is log",
	"REVERB_":         "broadcasting is log",
	"ARGON_":          "hashing is bcrypt",
}

var unusedNames = map[string]string{
	"DB_HOST":                     "DB_CONNECTION is sqlite",
	"DB_PORT":                     "DB_CONNECTION is sqlite",
	"DB_USERNAME":                 "DB_CONNECTION is sqlite",
	"DB_PASSWORD":                 "DB_CONNECTION is sqlite",
	"DB_SOCKET":                   "DB_CONNECTION is sqlite",
	"DB_CHARSET":                  "DB_CONNECTION is sqlite",
	"DB_COLLATION":                "DB_CONNECTION is sqlite",
	"DB_SSLMODE":                  "DB_CONNECTION is sqlite",
	"DB_ENCRYPT":                  "DB_CONNECTION is sqlite",
	"DB_TRUST_SERVER_CERTIFICATE": "DB_CONNECTION is sqlite",
	"APP_FAKER_LOCALE":            "faker is not used by requests",
	"APP_MAINTENANCE_STORE":       "maintenance driver is file",
	"FRONTEND_URL":                "used only by password reset mail, which the app does not send",
	"LOG_DAILY_DAYS":              "no daily channel is in the log stack",
	"MAIL_LOG_CHANNEL":            "mailer is smtp",
	"MAIL_SENDMAIL_PATH":          "mailer is smtp",
	"SESSION_CACHE_KEY":           "session driver is database",
	"SCREENSHOTS_NO_SANDBOX":      "the screenshot add-on is never installed by the harness, so Chromium never starts",
}

// pathsUnderRoot and pathsUnderShared must point inside the instance folder
// or the template folder.
var (
	pathsUnderRoot   = []string{"LARAVEL_STORAGE_PATH", "TMPDIR", "DB_DATABASE"}
	pathsUnderShared = []string{"VIEW_COMPILED_PATH", "APP_SERVICES_CACHE", "APP_PACKAGES_CACHE",
		"APP_CONFIG_CACHE", "APP_ROUTES_CACHE", "APP_EVENTS_CACHE"}
)

// settingsScan is every name the PHP app can read, and where it is read.
type settingsScan struct {
	sources map[string][]string // name -> files
	dotenv  map[string][]string // name -> dotenv files that set it
}

var (
	envCallRE    = regexp.MustCompile(`\benv\(\s*['"]([A-Za-z_][A-Za-z0-9_]*)['"]`)
	envDynamicRE = regexp.MustCompile(`\benv\(\s*[^'"\s)]`)
	dotenvKeyRE  = regexp.MustCompile(`^\s*(?:export\s+)?([A-Za-z_][A-Za-z0-9_.]*)\s*=`)
)

// dotenvFiles are the files Laravel can load with APP_ENV=production.
var dotenvFiles = []string{".env", ".env.production"}

// scanSettings reads config/ (the app's and the framework's defaults, which
// Laravel merges under it), bootstrap/app.php and the dotenv files.
func scanSettings(repo string) (*settingsScan, error) {
	s := &settingsScan{sources: map[string][]string{}, dotenv: map[string][]string{}}
	var files []string
	for _, dir := range []string{"config", "vendor/laravel/framework/config"} {
		err := filepath.WalkDir(filepath.Join(repo, dir), func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.IsDir() && strings.HasSuffix(path, ".php") {
				files = append(files, path)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	files = append(files, filepath.Join(repo, "bootstrap", "app.php"))
	for _, path := range files {
		src, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		rel, _ := filepath.Rel(repo, path)
		if loc := envDynamicRE.FindIndex(src); loc != nil {
			return nil, fmt.Errorf("%s: env() with a name that is not a string literal; the interlock cannot check it", rel)
		}
		for _, m := range envCallRE.FindAllSubmatch(src, -1) {
			name := string(m[1])
			s.sources[name] = appendOnce(s.sources[name], rel)
		}
	}
	for _, name := range dotenvFiles {
		f, err := os.Open(filepath.Join(repo, name))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64*1024), 1024*1024)
		for sc.Scan() {
			if m := dotenvKeyRE.FindStringSubmatch(sc.Text()); m != nil {
				s.dotenv[m[1]] = appendOnce(s.dotenv[m[1]], name)
			}
		}
		err = sc.Err()
		f.Close()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
	}
	return s, nil
}

func appendOnce(list []string, v string) []string {
	for _, x := range list {
		if x == v {
			return list
		}
	}
	return append(list, v)
}

func unusedReason(name string) (string, bool) {
	if why, ok := unusedNames[name]; ok {
		return why, true
	}
	for prefix, why := range unusedPrefixes {
		if strings.HasPrefix(name, prefix) {
			return why, true
		}
	}
	return "", false
}

// checkPHPEnv is the interlock, run on the effective environment of the
// template and of every instance. It collects every problem, so one run shows
// them all.
func checkPHPEnv(scan *settingsScan, env map[string]string, root, shared string) error {
	var problems []string
	names := map[string]bool{}
	for n := range scan.sources {
		names[n] = true
	}
	for n := range scan.dotenv {
		names[n] = true
	}
	for _, name := range sortedKeys(names) {
		if _, set := env[name]; set {
			continue
		}
		if _, ok := unsetOnly[name]; ok {
			if files := scan.dotenv[name]; len(files) > 0 {
				problems = append(problems, fmt.Sprintf("%s is set in %s, but the harness relies on config's default: pin it in phpEnv or remove it from the file",
					name, strings.Join(files, " and ")))
			}
			continue
		}
		if _, ok := unusedReason(name); ok {
			continue
		}
		where := append(append([]string(nil), scan.dotenv[name]...), scan.sources[name]...)
		problems = append(problems, fmt.Sprintf("%s (in %s) is neither pinned nor allowed: pin it in phpEnv, or add it to unsetOnly or the unused lists with a reason",
			name, strings.Join(where, ", ")))
	}

	inherited := inheritedEnv()
	pinned := phpEnv(phpEnvSpec{root: root, shared: shared})
	for _, name := range sortedKeys(env) {
		_, isPinned := pinned[name]
		_, isOverride := overridable[name]
		_, isInherited := inherited[name]
		if !isPinned && !isOverride && !isInherited {
			problems = append(problems, fmt.Sprintf("%s is set but is not a harness setting", name))
		}
	}
	if _, ok := env["PHP_CLI_SERVER_WORKERS"]; ok {
		problems = append(problems, "PHP_CLI_SERVER_WORKERS is set: php -S with workers answers \"database is locked\"; concurrency tests stay native")
	}
	for _, name := range pathsUnderRoot {
		if !within(env[name], root) {
			problems = append(problems, fmt.Sprintf("%s=%q is outside the instance folder %s", name, env[name], root))
		}
	}
	for _, name := range pathsUnderShared {
		if !within(env[name], shared) {
			problems = append(problems, fmt.Sprintf("%s=%q is outside the template folder %s", name, env[name], shared))
		}
	}
	want := map[string]string{"APP_ENV": "production", "DB_CONNECTION": "sqlite", "MAIL_MAILER": "smtp",
		"MAIL_HOST": "127.0.0.1", "SESSION_DRIVER": "database", "CACHE_STORE": "database"}
	for _, name := range sortedKeys(want) {
		if env[name] != want[name] {
			problems = append(problems, fmt.Sprintf("%s=%q, want %q", name, env[name], want[name]))
		}
	}
	if q := env["QUEUE_CONNECTION"]; q != "sync" && q != "database" {
		problems = append(problems, fmt.Sprintf("QUEUE_CONNECTION=%q, want sync or database", q))
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		return fmt.Errorf("isolation interlock:\n  %s", strings.Join(problems, "\n  "))
	}
	return nil
}

// within reports whether path is strictly inside dir.
func within(path, dir string) bool {
	if path == "" || dir == "" || !filepath.IsAbs(path) {
		return false
	}
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != "." && !strings.HasPrefix(rel, "..")
}
