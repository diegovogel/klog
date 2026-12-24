// The klog builds that deploy_linux_test.go deploys. They are apart from it so
// that a machine of another system can make them.

package deploy_test

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/diegovogel/klog/internal/testkit"
)

// A variant is a klog build with a commit of its own. exit, migrate and setting
// add a file to the build (go build -overlay).
type variant struct {
	name    string
	exit    string // the body of the hook serve runs after opening the database
	migrate string // the SQL of one schema migration more
	setting string // the name of one setting more
}

const moreSchema = "CREATE TABLE deploytest (id INTEGER PRIMARY KEY);"

var variants = map[string]variant{
	"a": {name: "a"},
	"b": {name: "b"},
	"c": {name: "c"},
	// Ends after it has opened (and migrated) the database, before it listens.
	"dies": {name: "dies", exit: `os.Exit(1)`},
	// Runs, and never listens.
	"hangs": {name: "hangs", exit: `time.Sleep(time.Hour)`},
	// Serves, then ends after six seconds, again and again.
	"crashes": {name: "crashes", exit: `go func() { time.Sleep(6 * time.Second); os.Exit(1) }()`},
	// Serves for three seconds: thirty of deploy.sh's on the tests' fast clock,
	// longer than a short look and shorter than the daemon's start seconds.
	"crashes-soon": {name: "crashes-soon", exit: `go func() { time.Sleep(3 * time.Second); os.Exit(1) }()`},
	"schema2":      {name: "schema2", migrate: moreSchema},
	"schema2-dies": {name: "schema2-dies", migrate: moreSchema, exit: `os.Exit(1)`},
	// A second build like it, as a failed attempt to repair it.
	"schema2-dies-again": {name: "schema2-dies-again", migrate: moreSchema, exit: `os.Exit(1)`},
	// Turns maintenance mode on as it starts, so its sign-in page answers 503.
	"maintenance": {name: "maintenance", exit: `_ = os.WriteFile(a.Config.DataDir+"/maintenance", nil, 0o600)`},
	// A newer release, one that knows a setting more, and does not work.
	"newer-dies": {name: "newer-dies", setting: "KLOG_DEPLOYTEST", exit: `os.Exit(1)`},
	"newer-schema2-dies": {name: "newer-schema2-dies", setting: "KLOG_DEPLOYTEST", migrate: moreSchema,
		exit: `os.Exit(1)`},
	// Serves, /up too, and cannot draw the sign-in page.
	"nologin": {name: "nologin", migrate: "ALTER TABLE sessions RENAME TO sessions_away;"},
}

// commitOf is the made-up commit id of a variant.
func commitOf(name string) string {
	sum := sha256.Sum256([]byte("klog deploy test " + name))
	return fmt.Sprintf("%x", sum[:20])
}

var (
	buildDir  string
	buildLock sync.Mutex
)

func TestMain(m *testing.M) {
	code := func() int {
		dir, err := os.MkdirTemp("", "klog-deploy-builds-")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		defer os.RemoveAll(dir)
		buildDir = dir
		return m.Run()
	}()
	os.Exit(code)
}

func binary(t *testing.T, name string) []byte {
	t.Helper()
	buildLock.Lock()
	defer buildLock.Unlock()
	if dir := os.Getenv("KLOG_DEPLOY_BINARIES"); dir != "" {
		return read(t, filepath.Join(dir, name))
	}
	out := filepath.Join(buildDir, name)
	if _, err := os.Stat(out); err != nil {
		build(t, variants[name], out)
	}
	return read(t, out)
}

func build(t *testing.T, v variant, out string) {
	t.Helper()
	testkit.RequireTool(t, "go")
	module, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	replace := map[string]string{}
	add := func(to, content string) {
		from := filepath.Join(work, strings.ReplaceAll(to, "/", "_"))
		write(t, from, content, 0o600)
		replace[filepath.Join(module, to)] = from
	}
	if v.exit != "" {
		add("internal/cli/zz_deploytest.go", "package cli\n\nimport (\n\t\"os\"\n\t\"time\"\n\n"+
			"\t\"github.com/diegovogel/klog/internal/app\"\n)\n\nvar _, _ = os.Exit, time.Sleep\n\n"+
			"func init() { beforeServe = func(a *app.App) { "+v.exit+" } }\n")
	}
	if v.migrate != "" {
		add("internal/store/schema/0002_deploytest.sql", v.migrate+"\n")
	}
	if v.setting != "" {
		add("internal/config/zz_deploytest.go",
			"package config\n\nfunc init() { Names = append(Names, "+strconv.Quote(v.setting)+") }\n")
	}
	var pairs []string
	for to, from := range replace {
		pairs = append(pairs, strconv.Quote(to)+":"+strconv.Quote(from))
	}
	overlay := filepath.Join(work, "overlay.json")
	write(t, overlay, `{"Replace":{`+strings.Join(pairs, ",")+`}}`, 0o600)
	cmd := exec.Command("go", "build", "-overlay", overlay, "-ldflags",
		"-X github.com/diegovogel/klog/internal/cli.Version="+commitOf(v.name), "-o", out, "./cmd/klog")
	cmd.Dir = module
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build (%s): %v\n%s", v.name, err, output)
	}
}

// With KLOG_DEPLOY_WRITE_BINARIES set, this writes every build there, for a
// run on a machine without Go: compile the tests with "go test -c", then run
// this one with GOOS and GOARCH set to that machine's.
func TestDeploy_WriteBinaries(t *testing.T) {
	dir := os.Getenv("KLOG_DEPLOY_WRITE_BINARIES")
	if dir == "" {
		t.Skip("KLOG_DEPLOY_WRITE_BINARIES is not set")
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		t.Fatal(err)
	}
	for name, v := range variants {
		build(t, v, filepath.Join(dir, name))
	}
}

func read(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func write(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}
