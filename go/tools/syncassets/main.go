// Command syncassets copies the front-end files of the PHP app into the Go
// tree, where //go:embed can reach them (its patterns cannot contain ".."):
//
//	../resources/css  -> internal/web/assets/css
//	../resources/js   -> internal/web/assets/js
//	../public/{sw.js, robots.txt, favicon.ico, favicon.svg, favicon-96x96.png,
//	  apple-touch-icon.png, icons/} -> internal/web/public
//	../database/seeders/demo-assets -> internal/seed/demo-assets
//
// The PHP tree stays the source until cutover (architecture 3.5). Links and
// dotfiles are skipped, copies whose source is gone are removed, and the Go
// files at the top of each destination (embed.go) are kept.
//
//	go run ./tools/syncassets          # from go/: write the copies
//	go run ./tools/syncassets -check   # exit 1 when any copy differs or is missing
package main

import (
	"bufio"
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

func main() {
	check := flag.Bool("check", false, "report differences and exit 1 instead of writing")
	flag.Parse()
	if err := run(*check, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "syncassets:", err)
		os.Exit(1)
	}
}

func run(check bool, out io.Writer) error {
	module, err := moduleDir()
	if err != nil {
		return err
	}
	repo := filepath.Dir(module)
	if v := os.Getenv("KLOG_PHP_REPO"); v != "" {
		if repo, err = filepath.Abs(v); err != nil {
			return err
		}
	}
	diffs, err := syncAll(repo, module, !check)
	if err != nil {
		return err
	}
	for _, d := range diffs {
		if !check {
			d = "fixed " + d
		}
		fmt.Fprintln(out, d)
	}
	if check && len(diffs) > 0 {
		return fmt.Errorf("%d difference(s); run `go run ./tools/syncassets` from go/", len(diffs))
	}
	return nil
}

// A tree is one destination folder and what fills it.
type tree struct {
	dest    string   // module-relative folder
	sources []source // in the PHP checkout
}

// A source is a file or a folder of the PHP checkout, copied to the same
// name under its tree's destination.
type source struct {
	from string // repo-relative
	to   string // destination-relative
	dir  bool
}

// trees is every copy the Go tree keeps.
var trees = []tree{
	{dest: "internal/web/assets", sources: []source{
		{from: "resources/css", to: "css", dir: true},
		{from: "resources/js", to: "js", dir: true},
	}},
	{dest: "internal/web/public", sources: []source{
		{from: "public/sw.js", to: "sw.js"},
		{from: "public/robots.txt", to: "robots.txt"},
		{from: "public/favicon.ico", to: "favicon.ico"},
		{from: "public/favicon.svg", to: "favicon.svg"},
		{from: "public/favicon-96x96.png", to: "favicon-96x96.png"},
		{from: "public/apple-touch-icon.png", to: "apple-touch-icon.png"},
		{from: "public/icons", to: "icons", dir: true},
	}},
	{dest: "internal/seed", sources: []source{
		{from: "database/seeders/demo-assets", to: "demo-assets", dir: true},
	}},
}

// syncAll compares every tree with its sources and, when write is set,
// brings the copies in line. It returns one line per difference found.
func syncAll(repo, module string, write bool) ([]string, error) {
	var diffs []string
	for _, tr := range trees {
		d, err := syncTree(repo, module, tr, write)
		if err != nil {
			return nil, err
		}
		diffs = append(diffs, d...)
	}
	return diffs, nil
}

func syncTree(repo, module string, tr tree, write bool) ([]string, error) {
	want := map[string]string{} // destination-relative path -> source path
	for _, s := range tr.sources {
		src := filepath.Join(repo, filepath.FromSlash(s.from))
		if !s.dir {
			info, err := os.Lstat(src)
			if err != nil {
				return nil, err
			}
			if !info.Mode().IsRegular() {
				return nil, fmt.Errorf("%s is not a regular file", s.from)
			}
			want[s.to] = src
			continue
		}
		files, err := listFiles(src)
		if err != nil {
			return nil, err
		}
		if len(files) == 0 {
			return nil, fmt.Errorf("%s holds no files", s.from)
		}
		for _, f := range files {
			want[s.to+"/"+f] = filepath.Join(src, filepath.FromSlash(f))
		}
	}

	destRoot := filepath.Join(module, filepath.FromSlash(tr.dest))
	have, err := listFiles(destRoot)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	var diffs []string
	for _, rel := range have {
		if _, ok := want[rel]; ok || keep(rel) {
			continue
		}
		diffs = append(diffs, fmt.Sprintf("stale: %s/%s (no source)", tr.dest, rel))
		if write {
			if err := os.Remove(filepath.Join(destRoot, filepath.FromSlash(rel))); err != nil {
				return nil, err
			}
		}
	}
	for _, rel := range sortedKeys(want) {
		src := want[rel]
		dst := filepath.Join(destRoot, filepath.FromSlash(rel))
		same, err := sameContent(src, dst)
		if err != nil {
			return nil, err
		}
		if same {
			continue
		}
		diffs = append(diffs, fmt.Sprintf("differs: %s/%s (from %s)", tr.dest, rel, mustRel(repo, src)))
		if write {
			if err := copyFile(src, dst); err != nil {
				return nil, err
			}
		}
	}
	if write {
		if err := removeEmptyDirs(destRoot); err != nil {
			return nil, err
		}
	}
	return diffs, nil
}

// keep is what a destination holds besides the copies: the Go files at its
// top (embed.go, tests).
func keep(rel string) bool {
	return !strings.Contains(rel, "/") && strings.HasSuffix(rel, ".go")
}

// listFiles lists the regular files under root, slash-separated and
// relative to it, sorted. Links and anything whose name starts with "." are
// skipped, folders included, as the copies leave them out.
func listFiles(root string) ([]string, error) {
	var out []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == root {
			return nil
		}
		if strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 || !(d.IsDir() || d.Type().IsRegular()) {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		out = append(out, filepath.ToSlash(rel))
		return nil
	})
	slices.Sort(out)
	return out, err
}

// sameContent is whether dst is a regular file with src's bytes.
func sameContent(src, dst string) (bool, error) {
	info, err := os.Lstat(dst)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() {
		return false, nil
	}
	a, err := os.ReadFile(src)
	if err != nil {
		return false, err
	}
	b, err := os.ReadFile(dst)
	if err != nil {
		return false, err
	}
	return bytes.Equal(a, b), nil
}

func copyFile(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	// A link in the destination is replaced, never written through.
	if info, err := os.Lstat(dst); err == nil && !info.Mode().IsRegular() {
		if err := os.RemoveAll(dst); err != nil {
			return err
		}
	}
	return os.WriteFile(dst, data, 0o644)
}

// removeEmptyDirs removes the folders under root that hold nothing, deepest
// first.
func removeEmptyDirs(root string) error {
	var dirs []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && p != root {
			dirs = append(dirs, p)
		}
		return nil
	})
	if err != nil {
		return err
	}
	slices.Reverse(dirs)
	for _, d := range dirs {
		entries, err := os.ReadDir(d)
		if err != nil {
			return err
		}
		if len(entries) == 0 {
			if err := os.Remove(d); err != nil {
				return err
			}
		}
	}
	return nil
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func mustRel(base, p string) string {
	rel, err := filepath.Rel(base, p)
	if err != nil {
		return p
	}
	return filepath.ToSlash(rel)
}

// moduleDir is the folder holding this module's go.mod, found by walking up
// from the working directory.
func moduleDir() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if isModule(filepath.Join(dir, "go.mod")) {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("no go.mod of github.com/diegovogel/klog above the working directory")
		}
		dir = parent
	}
}

func isModule(goMod string) bool {
	f, err := os.Open(goMod)
	if err != nil {
		return false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if fields := strings.Fields(sc.Text()); len(fields) == 2 && fields[0] == "module" {
			return fields[1] == "github.com/diegovogel/klog"
		}
	}
	return false
}
