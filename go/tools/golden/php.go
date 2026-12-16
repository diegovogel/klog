package main

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/diegovogel/klog/parity/harness"
)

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
	// Laravel's storage folders, as the parity harness makes them, and
	// the bootstrap cache.
	if err := harness.MakeStorageDirs(dir); err != nil {
		return nil, err
	}
	cache := filepath.Join(dir, "bootstrap-cache")
	if err := os.Mkdir(cache, 0o700); err != nil {
		return nil, err
	}
	db := filepath.Join(dir, "database.sqlite")
	if err := os.WriteFile(db, nil, 0o600); err != nil {
		return nil, err
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}

	// What the PHP binary itself needs from the shell, as in the parity
	// harness; never an app setting.
	env := harness.InheritedEnv()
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

	php := filepath.Join(module, "tools", "golden", "php")
	cmd := exec.Command(harness.PHPBin(), "-d", "pcre.backtrack_limit=1000000000",
		filepath.Join(php, "boot.php"), filepath.Join(php, script))
	cmd.Dir = repo
	cmd.Env = harness.EnvList(env)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("php %s: %v\n%s%s", script, err, out, stderr.Bytes())
	}
	return out, nil
}
