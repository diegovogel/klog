// Command mutate is the mutation test (go-port-architecture 13.1): it changes
// one place in the code at a time and runs the package's tests, which should
// then fail. A change they do not notice is a survivor. Run it in go/:
//
//	go run ./tools/mutate ./internal/auth ./internal/media/uploads.go
//
// The changed copy of the file is handed to go test with -overlay, so the
// source tree is never written. A survivor someone has looked at, and that no
// test could or should catch, is listed with its reason in accepted.tsv.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"go/build"
	"io"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

// The bar each gated part must reach, in tenths of a percent, a little under
// what it scored when the bar was set (go-port-architecture 13.1). The score is
// killed over the mutants that compile and are not accepted.
var bars = map[string]int{
	"internal/auth":     990,
	"internal/importer": 980,
	"internal/media":    980,
	"internal/netguard": 990,
	"internal/sanitize": 985,
	"internal/secret":   980,
	"internal/session":  980,
}

func main() {
	var o options
	flag.IntVar(&o.atOnce, "n", 4, "how many mutants are tested at once")
	flag.StringVar(&o.also, "also", "", "comma-separated packages whose tests also run against the survivors, to report which they catch")
	flag.StringVar(&o.accepted, "accepted", "tools/mutate/accepted.tsv", "the accepted survivors")
	list := flag.Bool("list", false, "only print the mutants")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: mutate [-n N] [-also PKGS] [-list] PACKAGE|FILE...")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() == 0 || o.atOnce < 1 {
		flag.Usage()
		os.Exit(2)
	}
	signals := []os.Signal{os.Interrupt, syscall.SIGTERM}
	// A closed terminal must clean up too, but nohup is left in charge.
	if !signal.Ignored(syscall.SIGHUP) {
		signals = append(signals, syscall.SIGHUP)
	}
	ctx, stop := signal.NotifyContext(context.Background(), signals...)
	defer stop()
	if err := run(ctx, o, flag.Args(), *list, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "mutate:", err)
		os.Exit(1)
	}
}

type options struct {
	atOnce   int
	also     string
	accepted string
}

// A target is one package and the files of it to mutate.
type target struct {
	dir   string // from the module root, slash separated
	files []string
}

// targets turns the arguments into packages, in the order first named.
func targets(args []string) ([]target, error) {
	var out []target
	for _, arg := range args {
		path := filepath.ToSlash(filepath.Clean(arg))
		info, err := os.Stat(path)
		if err != nil {
			return nil, err
		}
		dir, files := path, []string(nil)
		if info.IsDir() {
			entries, err := os.ReadDir(path)
			if err != nil {
				return nil, err
			}
			for _, e := range entries {
				name := e.Name()
				if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
					continue
				}
				// A file the build leaves out cannot be tested.
				if ok, err := build.Default.MatchFile(path, name); err != nil {
					return nil, err
				} else if ok {
					files = append(files, path+"/"+name)
				}
			}
		} else {
			dir, files = filepath.ToSlash(filepath.Dir(path)), []string{path}
		}
		if i := slices.IndexFunc(out, func(t target) bool { return t.dir == dir }); i >= 0 {
			out[i].files = append(out[i].files, files...)
		} else {
			out = append(out, target{dir: dir, files: files})
		}
	}
	return out, nil
}

func run(ctx context.Context, o options, args []string, listOnly bool, out io.Writer) error {
	all, err := targets(args)
	if err != nil {
		return err
	}
	accepted, err := readAccepted(o.accepted)
	if err != nil {
		return err
	}
	work, err := os.MkdirTemp("", "mutate-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)

	var failed []string
	// A row for a file that is gone would accept the same line again in a
	// new file of that name.
	for _, k := range accepted.gone() {
		fmt.Fprintf(out, "%s: the file of this accepted survivor is gone: %s\n", o.accepted, k)
		failed = []string{"accepted.tsv is out of date"}
	}
	for _, t := range all {
		var list []mutant
		sources := map[string][]byte{}
		for _, file := range t.files {
			src, err := os.ReadFile(file)
			if err != nil {
				return err
			}
			m, err := mutants(file, src)
			if err != nil {
				return err
			}
			sources[file] = src
			list = append(list, m...)
		}
		if listOnly {
			for _, m := range list {
				fmt.Fprintln(out, m.row())
			}
			fmt.Fprintf(out, "%s: %d mutants\n", t.dir, len(list))
			continue
		}
		stale := accepted.match(t.files, list)
		for _, row := range stale {
			fmt.Fprintf(out, "%s: nothing matches this accepted survivor: %s\n", o.accepted, row)
		}
		r := &runner{work: work, pkg: "./" + t.dir, sources: sources, atOnce: o.atOnce}
		res, err := r.test(ctx, list, accepted, o.also, out)
		if err != nil {
			return err
		}
		unused := accepted.unused(t.files, list, res.excused)
		for _, row := range unused {
			fmt.Fprintf(out, "%s: the tests catch this accepted survivor now: %s\n", o.accepted, row)
		}
		if len(stale) > 0 || len(unused) > 0 {
			failed = append(failed, t.dir+" (accepted.tsv is out of date)")
		}
		bar, ok := bars[t.dir]
		if ok && res.score < bar {
			failed = append(failed, fmt.Sprintf("%s (under %d.%d%%)", t.dir, bar/10, bar%10))
		}
		// A loaded machine makes every test time out, which is no catch.
		if ok && res.slow*10 > res.caught {
			failed = append(failed, t.dir+" (over a tenth of its kills are by the time limit)")
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("mutation gate failed: %s", strings.Join(failed, ", "))
	}
	return nil
}

// row is a mutant as the report prints it: where, then accepted.tsv's columns.
func (m mutant) row() string {
	return fmt.Sprintf("%s:%d\t%s\t%s\t%s", m.file, m.line, m.fn, m.old, m.new)
}

type key struct{ file, fn, old, new string }

func (m mutant) key() key { return key{m.file, m.fn, m.old, m.new} }

func (k key) String() string { return strings.Join([]string{k.file, k.fn, k.old, k.new}, "\t") }

// An acceptance list counts its rows: one row accepts one survivor, so two
// lines alike in one function need two.
type acceptance struct {
	rows map[key]int
	// armOnly counts the rows whose reason starts "arm64 only:", for mutants
	// that the tests catch on other machines.
	armOnly map[key]int
}

func readAccepted(name string) (acceptance, error) {
	a := acceptance{rows: map[key]int{}, armOnly: map[key]int{}}
	data, err := os.ReadFile(name)
	if errors.Is(err, os.ErrNotExist) {
		return a, nil
	} else if err != nil {
		return a, err
	}
	for i, line := range strings.Split(string(data), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) != 5 || strings.TrimSpace(f[4]) == "" {
			return a, fmt.Errorf("%s:%d: want file, function, old, new and a reason, tab separated", name, i+1)
		}
		k := key{f[0], f[1], f[2], f[3]}
		a.rows[k]++
		if strings.HasPrefix(f[4], "arm64 only:") {
			a.armOnly[k]++
		}
	}
	return a, nil
}

// gone returns the rows whose file does not exist, mutated in this run or not.
func (a acceptance) gone() []string {
	var out []string
	for k := range a.rows {
		if _, err := os.Stat(k.file); errors.Is(err, os.ErrNotExist) {
			out = append(out, k.String())
		}
	}
	slices.Sort(out)
	return out
}

func counts(list []mutant) map[key]int {
	have := map[key]int{}
	for _, m := range list {
		have[m.key()]++
	}
	return have
}

// match returns the rows for the given files that match no mutant: the code
// they were written for has changed.
func (a acceptance) match(files []string, list []mutant) []string {
	have := counts(list)
	var stale []string
	for k, n := range a.rows {
		if slices.Contains(files, k.file) && n > have[k] {
			stale = append(stale, k.String())
		}
	}
	slices.Sort(stale)
	return stale
}

// unused returns the rows for the given files whose mutant is there and did
// not survive. Left in the list, one would excuse the survivor when the test
// that catches it is weakened.
func (a acceptance) unused(files []string, list []mutant, excused map[key]int) []string {
	have := counts(list)
	var out []string
	for k, n := range a.rows {
		n = min(n, have[k]) - excused[k]
		if runtime.GOARCH != "arm64" {
			n -= a.armOnly[k]
		}
		if slices.Contains(files, k.file) && n > 0 {
			out = append(out, k.String())
		}
	}
	slices.Sort(out)
	return out
}

type outcome int

const (
	survived outcome = iota
	killed
	timedOut
	unbuildable
)

// What a failed test run prints: the test binary's own lines, or go test's
// word that the binary left with a status or a signal. And what a mutant that
// does not compile prints. A run that fails with neither, on a full disk for
// one, says nothing about the mutant.
var (
	testFailure  = regexp.MustCompile(`(?m)^(--- FAIL|FAIL$|panic: |fatal error: |exit status |signal: )`)
	compileError = regexp.MustCompile(`\.go:\d+:\d+: `)
)

// slack is what a mutant's time limit has on top of three baselines; a test
// shortens it.
var slack = 20 * time.Second

type runner struct {
	work    string
	pkg     string
	sources map[string][]byte
	atOnce  int
	limit   time.Duration
}

// goTest runs the tests of pkgs with one file replaced, in worker's folder.
func (r *runner) goTest(ctx context.Context, worker int, m *mutant, limit time.Duration, pkgs ...string) (outcome, string, error) {
	dir := filepath.Join(r.work, fmt.Sprint(worker))
	tmp := filepath.Join(dir, "tmp")
	// Emptied each time: a test that is killed cleans nothing up.
	if err := os.RemoveAll(dir); err != nil {
		return 0, "", err
	}
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return 0, "", err
	}
	args := []string{"-n", "10", "go", "test", "-count=1", "-failfast", "-vet=off", "-p=1", "-timeout=" + limit.String()}
	if m != nil {
		source, err := filepath.Abs(m.file)
		if err != nil {
			return 0, "", err
		}
		changed := filepath.Join(dir, "mutant.go")
		overlay, err := json.Marshal(map[string]any{"Replace": map[string]string{source: changed}})
		if err != nil {
			return 0, "", err
		}
		if err := os.WriteFile(changed, m.apply(r.sources[m.file]), 0o600); err != nil {
			return 0, "", err
		}
		list := filepath.Join(dir, "overlay.json")
		if err := os.WriteFile(list, overlay, 0o600); err != nil {
			return 0, "", err
		}
		args = append(args, "-overlay="+list)
	}
	// The second limit is for a build or a child process that hangs, which
	// go test's own does not cover.
	bounded, cancel := context.WithTimeout(ctx, 2*limit+time.Minute)
	defer cancel()
	cmd := exec.CommandContext(bounded, "nice", append(args, pkgs...)...)
	cmd.Env = append(os.Environ(), "TMPDIR="+tmp, "GOMAXPROCS=2")
	// Its own process group, so what the tests started dies with them.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 10 * time.Second
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Start(); err != nil {
		return 0, "", err
	}
	err := cmd.Wait()
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	text := output.String()
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return 0, "", ctx.Err()
	case bounded.Err() != nil || strings.Contains(text, "panic: test timed out"):
		return timedOut, text, nil
	case err == nil:
		return survived, text, nil
	case !errors.As(err, &exit):
		return 0, "", err
	case strings.Contains(text, "[build failed]") || strings.Contains(text, "[setup failed]"):
		if compileError.MatchString(text) {
			return unbuildable, text, nil
		}
	case testFailure.MatchString(text):
		return killed, text, nil
	}
	return 0, "", fmt.Errorf("go test failed, but not as a test or a compile error does:\n%s", text)
}

// each runs work once per index, atOnce at a time, and stops at an error.
func (r *runner) each(n int, work func(worker, i int) error) error {
	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		first error
		next  int
	)
	for worker := range r.atOnce {
		wg.Go(func() {
			for {
				mu.Lock()
				i := next
				next++
				stop := first != nil || i >= n
				mu.Unlock()
				if stop {
					return
				}
				if err := work(worker, i); err != nil {
					mu.Lock()
					first = errors.Join(first, err)
					mu.Unlock()
				}
			}
		})
	}
	wg.Wait()
	return first
}

// baseline runs pkgs unchanged and sets the time limit from how long that
// took. Tests that already fail would count every mutant as caught.
func (r *runner) baseline(ctx context.Context, pkgs ...string) (time.Duration, error) {
	start := time.Now()
	res, text, err := r.goTest(ctx, 0, nil, 10*time.Minute, pkgs...)
	if err != nil {
		return 0, err
	}
	if res != survived {
		return 0, fmt.Errorf("the tests of %s do not pass unchanged:\n%s", strings.Join(pkgs, " "), text)
	}
	// Room for the other workers slowing each other down.
	return 3*time.Since(start).Round(time.Second) + slack, nil
}

// A result is what the run of one package's mutants came to.
type result struct {
	score        int // in tenths of a percent
	caught, slow int // slow: those of caught that only the time limit ended
	// excused counts the rows that accepted a survivor, or stand for a mutant
	// that ran out of time, which says nothing about its row.
	excused map[key]int
}

// test runs the package's tests against every mutant and prints the survivors
// and the figures.
func (r *runner) test(ctx context.Context, list []mutant, accepted acceptance, also string, out io.Writer) (result, error) {
	start := time.Now()
	limit, err := r.baseline(ctx, r.pkg)
	if err != nil {
		return result{}, err
	}
	results := make([]outcome, len(list))
	err = r.each(len(list), func(worker, i int) error {
		res, _, err := r.goTest(ctx, worker, &list[i], limit, r.pkg)
		results[i] = res
		return err
	})
	if err != nil {
		return result{}, err
	}

	var caught, slow, broken, excused int
	var left []mutant
	var timed []mutant
	rows := maps.Clone(accepted.rows)
	used := map[key]int{}
	for i, m := range list {
		switch results[i] {
		case killed:
			caught++
		case timedOut:
			caught++
			slow++
			timed = append(timed, m)
		case unbuildable:
			broken++
		case survived:
			if rows[m.key()] > 0 {
				rows[m.key()]--
				used[m.key()]++
				excused++
			} else {
				left = append(left, m)
			}
		}
	}

	for _, m := range timed {
		if rows[m.key()] > 0 {
			rows[m.key()]--
			used[m.key()]++
		}
	}

	others := make([]bool, len(left))
	if also != "" && len(left) > 0 {
		pkgs := strings.Split(also, ",")
		limit, err := r.baseline(ctx, pkgs...)
		if err != nil {
			return result{}, err
		}
		err = r.each(len(left), func(worker, i int) error {
			res, _, err := r.goTest(ctx, worker, &left[i], limit, pkgs...)
			others[i] = res != survived
			return err
		})
		if err != nil {
			return result{}, err
		}
	}
	elsewhere := 0
	for i, m := range left {
		if others[i] {
			elsewhere++
			fmt.Fprintf(out, "caught by %s\t%s\n", also, m.row())
		} else {
			fmt.Fprintf(out, "survived\t%s\n", m.row())
		}
	}

	score := 1000
	if counted := caught + len(left); counted > 0 {
		score = caught * 1000 / counted
	}
	fmt.Fprintf(out, "%s: %d mutants, %d do not compile, %d killed (%d by the time limit), %d survived",
		r.pkg, len(list), broken, caught, slow, len(left))
	if also != "" {
		fmt.Fprintf(out, " (%d of them caught by %s)", elsewhere, also)
	}
	fmt.Fprintf(out, ", %d accepted: score %d.%d%% in %s\n", excused, score/10, score%10, time.Since(start).Round(time.Second))
	return result{score: score, caught: caught, slow: slow, excused: used}, nil
}
