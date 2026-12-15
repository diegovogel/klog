package main

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/diegovogel/klog/parity/harness"
)

// passthrough is what a generator inherits from the shell, as in the parity
// harness: the PHP binary's own needs (Herd's shim reads HERD_PHP_*), never
// an app setting.
var passthrough = []string{"PATH", "HOME", "LANG", "PHPRC", "PHP_INI_SCAN_DIR"}

// scratchDirs are the folders Laravel expects under its storage path.
var scratchDirs = []string{
	"storage/app/private",
	"storage/app/public",
	"storage/framework/cache/data",
	"storage/framework/sessions",
	"storage/framework/testing",
	"storage/framework/views",
	"storage/logs",
	"bootstrap-cache",
	"tmp",
}

// runScript runs tools/golden/php/<script> through boot.php against the
// checkout at repo, in a scratch folder that holds the database, storage and
// caches and is removed afterwards. It returns what the script printed.
// Nothing is written to the checkout: boot.php refuses to run the script
// unless every path the app can write to is inside the scratch folder.
func runScript(repo, module, script string) ([]byte, error) {
	dir, err := os.MkdirTemp("", "klog-golden-")
	if err == nil {
		// macOS temp folders sit behind a symlink; PHP reports real paths.
		dir, err = filepath.EvalSymlinks(dir)
	}
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	for _, d := range scratchDirs {
		if err := os.MkdirAll(filepath.Join(dir, filepath.FromSlash(d)), 0o700); err != nil {
			return nil, err
		}
	}
	db := filepath.Join(dir, "database.sqlite")
	if err := os.WriteFile(db, nil, 0o600); err != nil {
		return nil, err
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}

	env := map[string]string{}
	for _, kv := range os.Environ() {
		name, value, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(name, "HERD_PHP_") || slices.Contains(passthrough, name) {
			env[name] = value
		}
	}
	cache := filepath.Join(dir, "bootstrap-cache")
	for k, v := range map[string]string{
		"KLOG_GOLDEN_TMP":      dir,
		"LARAVEL_STORAGE_PATH": filepath.Join(dir, "storage"),
		"TMPDIR":               filepath.Join(dir, "tmp"),
		"APP_NAME":             "Klog",
		"APP_ENV":              "production",
		"APP_DEBUG":            "false",
		"APP_KEY":              "base64:" + base64.StdEncoding.EncodeToString(key),
		"APP_URL":              "http://localhost",
		"APP_LOCALE":           "en",
		"APP_FALLBACK_LOCALE":  "en",
		"DB_CONNECTION":        "sqlite",
		"DB_URL":               "",
		"DB_DATABASE":          db,
		"DB_FOREIGN_KEYS":      "true",
		"VIEW_COMPILED_PATH":   filepath.Join(dir, "storage", "framework", "views"),
		"APP_SERVICES_CACHE":   filepath.Join(cache, "services.php"),
		"APP_PACKAGES_CACHE":   filepath.Join(cache, "packages.php"),
		"APP_CONFIG_CACHE":     filepath.Join(cache, "config.php"),
		"APP_ROUTES_CACHE":     filepath.Join(cache, "routes-v7.php"),
		"APP_EVENTS_CACHE":     filepath.Join(cache, "events.php"),
		"CACHE_STORE":          "array",
		"SESSION_DRIVER":       "array",
		"QUEUE_CONNECTION":     "sync",
		"MAIL_MAILER":          "array",
		"LOG_CHANNEL":          "stderr",
		"IS_DEMO":              "false",
	} {
		env[k] = v
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	list := make([]string, 0, len(keys))
	for _, k := range keys {
		list = append(list, k+"="+env[k])
	}

	php := filepath.Join(module, "tools", "golden", "php")
	cmd := exec.Command(harness.PHPBin(), "-d", "pcre.backtrack_limit=1000000000",
		filepath.Join(php, "boot.php"), filepath.Join(php, script))
	cmd.Dir = repo
	cmd.Env = list
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("php %s: %v\n%s%s", script, err, out, stderr.Bytes())
	}
	return out, nil
}
