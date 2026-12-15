package harness

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMain(m *testing.M) { Main(m) }

// phpCheckout is the PHP checkout beside the Go module, or skips the test
// when there is none: a checkout needs artisan and its installed vendor/
// (the interlock reads the framework's config, PHP runs the autoloader).
func phpCheckout(t *testing.T) string {
	t.Helper()
	repo, err := RepoDir()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"artisan", "vendor/autoload.php"} {
		if _, err := os.Stat(filepath.Join(repo, p)); err != nil {
			t.Skip("no PHP checkout with vendor/ beside the Go module")
		}
	}
	return repo
}

// fakeRepo writes a minimal checkout with the given files.
func fakeRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	repo := t.TempDir()
	base := map[string]string{
		"config/app.php": `<?php return ['name' => env('APP_NAME', 'Klog'), 'key' => env('APP_KEY')];`,
		"vendor/laravel/framework/config/app.php": `<?php return ['url' => env('APP_URL', 'http://localhost')];`,
		"bootstrap/app.php":                       `<?php if (env('IS_DEMO', false)) {}`,
	}
	for k, v := range files {
		base[k] = v
	}
	for name, content := range base {
		path := filepath.Join(repo, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return repo
}

func instanceEnv(t *testing.T, override map[string]string) (env map[string]string, root, shared string) {
	t.Helper()
	shared = t.TempDir()
	root = filepath.Join(shared, "instances", "i-1")
	return phpEnv(phpEnvSpec{root: root, shared: shared, appKey: "base64:x", mailPort: 2525, override: override}), root, shared
}

func interlock(t *testing.T, repo string, env map[string]string, root, shared string) error {
	t.Helper()
	scan, err := scanSettings(repo)
	if err != nil {
		t.Fatal(err)
	}
	return checkPHPEnv(scan, env, root, shared)
}

// The checkout itself, with its .env (the CI fallback copied from
// .env.example, or a developer's own) and every config file, passes.
func TestInterlock_CheckoutPasses(t *testing.T) {
	repo := phpCheckout(t)
	env, root, shared := instanceEnv(t, nil)
	if err := interlock(t, repo, env, root, shared); err != nil {
		t.Fatal(err)
	}
	// .env.example is what CI copies to .env: every key in it is covered.
	example, err := os.ReadFile(filepath.Join(repo, ".env.example"))
	if err != nil {
		t.Fatal(err)
	}
	fake := fakeRepo(t, map[string]string{".env": string(example)})
	if err := interlock(t, fake, env, root, shared); err != nil {
		t.Fatalf(".env.example: %v", err)
	}
}

func TestInterlock_FailsOnSettingsNeitherPinnedNorAllowed(t *testing.T) {
	env, root, shared := instanceEnv(t, nil)
	cases := []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"unknown key in .env", map[string]string{".env": "APP_NAME=Klog\nSOME_NEW_SETTING=1\n"}, "SOME_NEW_SETTING (in .env)"},
		{"unknown key in .env.production", map[string]string{".env.production": "# comment\nexport OTHER_SETTING=\"x\"\n"}, "OTHER_SETTING (in .env.production)"},
		{"default-only key set in .env", map[string]string{".env": "MAIL_URL=smtp://real.example:25\n"}, "MAIL_URL is set in .env"},
		{"default-only key set in .env.production", map[string]string{".env.production": "DB_URL=sqlite:///real.db\n"}, "DB_URL is set in .env.production"},
		{"unpinned overridable key set in .env", map[string]string{".env": "UPLOAD_CHUNK_SIZE=1\n"}, "UPLOAD_CHUNK_SIZE is set in .env"},
		{"unknown env() in app config", map[string]string{"config/klog.php": "<?php return ['x' => env(\n  'NEW_KNOB', 3)];"}, "NEW_KNOB (in config/klog.php)"},
		{"unknown env() in framework config", map[string]string{"vendor/laravel/framework/config/cache.php": `<?php return ['y' => env("FRAMEWORK_KNOB")];`}, "FRAMEWORK_KNOB (in vendor/laravel/framework/config/cache.php)"},
		{"unknown env() in bootstrap/app.php", map[string]string{"bootstrap/app.php": `<?php env('BOOT_KNOB');`}, "BOOT_KNOB (in bootstrap/app.php)"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := interlock(t, fakeRepo(t, c.files), env, root, shared)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want an error containing %q", err, c.want)
			}
		})
	}
}

func TestInterlock_AllowsUnusedDriversAndPinnedKeys(t *testing.T) {
	env, root, shared := instanceEnv(t, nil)
	repo := fakeRepo(t, map[string]string{
		".env":            "AWS_BUCKET=real\nREDIS_HOST=10.0.0.1\nDB_HOST=db\nDB_DATABASE=/real/database.sqlite\nMAIL_HOST=smtp.real.example\nLOG_STACK=single\n",
		".env.production": "APP_KEY=base64:real\n",
	})
	if err := interlock(t, repo, env, root, shared); err != nil {
		t.Fatal(err)
	}
}

func TestInterlock_RefusesDynamicEnvNames(t *testing.T) {
	repo := fakeRepo(t, map[string]string{"config/x.php": `<?php return ['a' => env($name)];`})
	if _, err := scanSettings(repo); err == nil || !strings.Contains(err.Error(), "config/x.php") {
		t.Fatalf("got %v", err)
	}
}

func TestInterlock_ChecksTheEffectiveEnvironment(t *testing.T) {
	repo := fakeRepo(t, nil)
	cases := []struct {
		name   string
		change func(env map[string]string, root, shared string)
		want   string
	}{
		{"storage outside the instance", func(e map[string]string, _, _ string) { e["LARAVEL_STORAGE_PATH"] = "/repo/storage" }, "LARAVEL_STORAGE_PATH"},
		{"database outside the instance", func(e map[string]string, _, shared string) {
			e["DB_DATABASE"] = filepath.Join(shared, "klog.sqlite")
		}, "DB_DATABASE"},
		{"temp dir outside", func(e map[string]string, _, _ string) { e["TMPDIR"] = "/tmp" }, "TMPDIR"},
		{"views outside the template", func(e map[string]string, _, _ string) { e["VIEW_COMPILED_PATH"] = "/repo/storage/framework/views" }, "VIEW_COMPILED_PATH"},
		{"config cache outside", func(e map[string]string, _, _ string) { e["APP_CONFIG_CACHE"] = "" }, "APP_CONFIG_CACHE"},
		{"workers", func(e map[string]string, _, _ string) { e["PHP_CLI_SERVER_WORKERS"] = "4" }, "PHP_CLI_SERVER_WORKERS"},
		{"stray setting", func(e map[string]string, _, _ string) { e["DB_URL"] = "sqlite:///x" }, "DB_URL is set but is not a harness setting"},
		{"mail elsewhere", func(e map[string]string, _, _ string) { e["MAIL_HOST"] = "smtp.example" }, "MAIL_HOST"},
		{"queue", func(e map[string]string, _, _ string) { e["QUEUE_CONNECTION"] = "redis" }, "QUEUE_CONNECTION"},
		{"pinned name missing", func(e map[string]string, _, _ string) { delete(e, "APP_URL") }, "APP_URL (in vendor/laravel/framework/config/app.php)"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			env, root, shared := instanceEnv(t, nil)
			c.change(env, root, shared)
			err := interlock(t, repo, env, root, shared)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want an error containing %q", err, c.want)
			}
		})
	}
}

func TestOverrides(t *testing.T) {
	for _, ok := range []map[string]string{
		nil,
		{"QUEUE_CONNECTION": "database"},
		{"HEALTH_CHECK_ENABLED": "true", "UPLOAD_MAX_FILE_SIZE": "25", "DEMO_TRUSTED_PROXIES": "127.0.0.1/32,10.0.0.0/8"},
		{"MAINTAINER_EMAIL": "", "DEMO_EMAIL": "demo@example.test", "DEMO_PASSWORD": "demo1234", "DEMO_RESET_CRON": "*/5 * * * *"},
		{"SESSION_LIFETIME": "5", "UPLOAD_CHUNK_SIZE": "65536", "VIDEO_CRF": "0", "VIDEO_PRESET": "veryslow"},
	} {
		if err := checkOverrides(ok); err != nil {
			t.Errorf("%v: %v", ok, err)
		}
	}
	for _, bad := range []map[string]string{
		{"DB_DATABASE": "/repo/storage/database.sqlite"},
		{"LARAVEL_STORAGE_PATH": "/repo/storage"},
		{"MAIL_HOST": "smtp.example"},
		{"APP_KEY": "base64:x"},
		{"PHP_CLI_SERVER_WORKERS": "4"},
		{"QUEUE_CONNECTION": "redis"},
		{"UPLOAD_MAX_FILE_SIZE": "-1"},
		{"UPLOAD_MAX_FILE_SIZE": "0"},
		{"UPLOAD_MAX_FILE_SIZE": "5121"},
		{"MAINTAINER_EMAIL": "a@b\nBcc: c@d"},
		{"MAINTAINER_EMAIL": "Ana <ana@example.test>"},
		// Values PHP's (int) cast reads but the Go configuration refuses.
		{"SESSION_LIFETIME": "1"},
		{"UPLOAD_CHUNK_SIZE": "0"},
		{"IMAGE_QUALITY": "85abc"},
		{"IMAGE_QUALITY": "085"},
		{"VIDEO_PRESET": "fastest"},
		{"DEMO_PASSWORD": "short"},
		{"DEMO_RESET_CRON": "@hourly"},
		{"DEMO_TRUSTED_PROXIES": "*"},
		{"DEMO_TRUSTED_PROXIES": "0.0.0.0/0"},
		{"DEMO_TRUSTED_PROXIES": "10.0.0.0/8, 10.1.0.0/16"},
		{"NOT_A_SETTING": "1"},
	} {
		if err := checkOverrides(bad); err == nil {
			t.Errorf("%v was accepted", bad)
		}
	}
	// An accepted override still goes through the interlock.
	env, root, shared := instanceEnv(t, map[string]string{"QUEUE_CONNECTION": "database"})
	if err := interlock(t, fakeRepo(t, nil), env, root, shared); err != nil {
		t.Fatal(err)
	}
	if env["QUEUE_CONNECTION"] != "database" {
		t.Errorf("override not applied: %q", env["QUEUE_CONNECTION"])
	}
}

// Every overridable setting reaches the Go app under its own name, in
// its own unit, or is a documented no-op there.
func TestGoOverrides(t *testing.T) {
	for name, s := range overridable {
		if s.goName == "" && name != "QUEUE_CONNECTION" {
			t.Errorf("%s has no Go name", name)
		}
		if s.goName != "" && !strings.HasPrefix(s.goName, "KLOG_") {
			t.Errorf("%s maps to %s", name, s.goName)
		}
	}
	got := goOverrides(map[string]string{"UPLOAD_MAX_FILE_SIZE": "25", "QUEUE_CONNECTION": "database", "SESSION_LIFETIME": "30"})
	want := map[string]string{"KLOG_UPLOAD_MAX_FILE_SIZE": "26214400", "KLOG_SESSION_LIFETIME": "30"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// The overrides that only matter on one target still start an instance on
// both, so a test using them can run against either app.
func TestInstance_OverridesStartOnBothTargets(t *testing.T) {
	GoFrom(t, 2)
	i := New(t, Options{Env: map[string]string{"QUEUE_CONNECTION": "database", "UPLOAD_MAX_FILE_SIZE": "25"}})
	if i.Target == TargetGo {
		if i.env["KLOG_UPLOAD_MAX_FILE_SIZE"] != "26214400" {
			t.Errorf("KLOG_UPLOAD_MAX_FILE_SIZE = %q", i.env["KLOG_UPLOAD_MAX_FILE_SIZE"])
		}
	} else if i.env["QUEUE_CONNECTION"] != "database" || i.env["UPLOAD_MAX_FILE_SIZE"] != "25" {
		t.Errorf("PHP env: queue %q, max size %q", i.env["QUEUE_CONNECTION"], i.env["UPLOAD_MAX_FILE_SIZE"])
	}
}

func TestPHPEnv_InheritsOnlyThePassthroughList(t *testing.T) {
	t.Setenv("DB_DATABASE", "/repo/storage/database.sqlite")
	t.Setenv("APP_ENV", "local")
	t.Setenv("PHP_CLI_SERVER_WORKERS", "4")
	t.Setenv("SOME_SECRET", "x")
	env, root, _ := instanceEnv(t, nil)
	if env["DB_DATABASE"] != filepath.Join(root, "klog.sqlite") || env["APP_ENV"] != "production" {
		t.Errorf("shell values leaked: DB_DATABASE=%q APP_ENV=%q", env["DB_DATABASE"], env["APP_ENV"])
	}
	for _, k := range []string{"PHP_CLI_SERVER_WORKERS", "SOME_SECRET", "MAIL_URL", "DB_URL"} {
		if _, ok := env[k]; ok {
			t.Errorf("%s is set", k)
		}
	}
}

func TestWithin(t *testing.T) {
	for _, c := range []struct {
		path, dir string
		want      bool
	}{
		{"/a/b/c", "/a/b", true},
		{"/a/b", "/a/b", false},
		{"/a/bc", "/a/b", false},
		{"/a/b/../c", "/a/b", false},
		{"relative", "/a", false},
		{"", "/a", false},
	} {
		if got := within(c.path, c.dir); got != c.want {
			t.Errorf("within(%q, %q) = %v", c.path, c.dir, got)
		}
	}
}
