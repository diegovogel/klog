package importer

import (
	"bufio"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// laravelEnv is the only part of <from>/.env the importer reads (step 1).
type laravelEnv struct {
	AppKey       string
	PreviousKeys string
	SecureCookie string // SESSION_SECURE_COOKIE as written, "" when absent
	HasSecure    bool
	DBDatabase   string
}

var laravelEnvNames = map[string]bool{"APP_KEY": true, "APP_PREVIOUS_KEYS": true, "SESSION_SECURE_COOKIE": true, "DB_DATABASE": true}

// readLaravelEnv reads the four names from a dotenv file: KEY=VALUE lines,
// optional "export ", # comments, values in single or double quotes. Every
// other line is skipped unread.
func readLaravelEnv(path string) (laravelEnv, error) {
	var e laravelEnv
	f, err := os.Open(path)
	if err != nil {
		return e, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		k = strings.TrimSpace(k)
		if !ok || !laravelEnvNames[k] {
			continue
		}
		v = dotenvValue(strings.TrimSpace(v))
		switch k {
		case "APP_KEY":
			e.AppKey = v
		case "APP_PREVIOUS_KEYS":
			e.PreviousKeys = v
		case "SESSION_SECURE_COOKIE":
			e.SecureCookie, e.HasSecure = v, true
		case "DB_DATABASE":
			e.DBDatabase = v
		}
	}
	return e, sc.Err()
}

func dotenvValue(v string) string {
	if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') {
		if end := strings.IndexByte(v[1:], v[0]); end >= 0 {
			return v[1 : end+1]
		}
	}
	if i := strings.Index(v, " #"); i >= 0 {
		v = v[:i]
	}
	return strings.TrimSpace(v)
}

// secureCookieLine is the step 1 config line: how to carry PHP's
// SESSION_SECURE_COOKIE over, read as Laravel's env() reads it.
func secureCookieLine(e laravelEnv) (string, error) {
	if !e.HasSecure {
		return "SESSION_SECURE_COOKIE is unset: leave KLOG_SESSION_SECURE_COOKIE unset", nil
	}
	switch strings.ToLower(e.SecureCookie) {
	case "true", "(true)":
		return "KLOG_SESSION_SECURE_COOKIE=true", nil
	case "false", "(false)":
		return "KLOG_SESSION_SECURE_COOKIE=false", nil
	case "", "null", "(null)", "empty", "(empty)":
		return "SESSION_SECURE_COOKIE is empty: leave KLOG_SESSION_SECURE_COOKIE unset", nil
	}
	return "", fmt.Errorf("SESSION_SECURE_COOKIE=%q: not true, false or empty; set KLOG_SESSION_SECURE_COOKIE by hand", e.SecureCookie)
}

// databasePath is DB_DATABASE (absolute, or relative to <from>), or
// storage_path('database.sqlite'), config/database.php's default.
func databasePath(from string, e laravelEnv) string {
	switch {
	case e.DBDatabase == "":
		return filepath.Join(from, "storage", "database.sqlite")
	case filepath.IsAbs(e.DBDatabase):
		return e.DBDatabase
	}
	return filepath.Join(from, e.DBDatabase)
}

// fingerprint is what must not change in the source while it is read
// (step 2): size, modification time and SHA-256.
type fingerprint struct {
	size    int64
	modTime time.Time
	sum     [sha256.Size]byte
}

func fingerprintFile(path string) (fingerprint, error) {
	f, err := os.Open(path)
	if err != nil {
		return fingerprint{}, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return fingerprint{}, err
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return fingerprint{}, err
	}
	fp := fingerprint{size: st.Size(), modTime: st.ModTime()}
	copy(fp.sum[:], h.Sum(nil))
	return fp, nil
}

// checkSourceIdle refuses a source app that may still be writing: no
// maintenance marker, a journal beside the database, or (on Linux) an
// artisan process working in <from>.
func checkSourceIdle(from, db, procRoot string) error {
	var errs []error
	if _, err := os.Stat(filepath.Join(from, "storage", "framework", "down")); err != nil {
		errs = append(errs, fmt.Errorf("%s/storage/framework/down is missing: run php artisan down and stop the queue worker first", from))
	}
	for _, suffix := range []string{"-journal", "-wal"} {
		if _, err := os.Lstat(db + suffix); err == nil {
			errs = append(errs, fmt.Errorf("%s%s exists: the Laravel database is being written", db, suffix))
		}
	}
	if procRoot != "" {
		pids, err := artisanProcesses(procRoot, from)
		if err != nil {
			errs = append(errs, err)
		}
		for _, pid := range pids {
			errs = append(errs, fmt.Errorf("process %s runs artisan in %s: wait for it to finish", pid, from))
		}
	}
	return errors.Join(errs...)
}

// DefaultProcRoot is where artisanProcesses looks: /proc on Linux, nowhere
// elsewhere.
func DefaultProcRoot() string {
	if runtime.GOOS == "linux" {
		return "/proc"
	}
	return ""
}

// artisanProcesses lists the processes whose working folder is from and
// whose command line names artisan. Processes it may not inspect (another
// user's) are skipped: the cutover runs as the site user.
func artisanProcesses(procRoot, from string) ([]string, error) {
	want, err := filepath.EvalSymlinks(from)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", procRoot, err)
	}
	var pids []string
	for _, e := range entries {
		pid := e.Name()
		if strings.Trim(pid, "0123456789") != "" {
			continue
		}
		cwd, err := os.Readlink(filepath.Join(procRoot, pid, "cwd"))
		if err != nil || filepath.Clean(cwd) != want {
			continue
		}
		cmdline, err := os.ReadFile(filepath.Join(procRoot, pid, "cmdline"))
		if err != nil {
			continue
		}
		for arg := range strings.SplitSeq(string(cmdline), "\x00") {
			if filepath.Base(arg) == "artisan" {
				pids = append(pids, pid)
				break
			}
		}
	}
	return pids, nil
}
