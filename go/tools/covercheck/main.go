// Command covercheck is the coverage gate (go-port-architecture 13.1). It
// reads a profile written with -coverpkg=./internal/... and fails when the
// statements covered fall under the bar, overall or in one of the parts
// where a mistake costs the most:
//
//	go test -race -coverpkg=./internal/... -coverprofile=cover.out ./...
//	go run ./tools/covercheck cover.out
//
// Each test binary writes every block it could have run, so a block appears
// once per package tested: it counts once, and is covered when any of them
// ran it. The test support packages (testkit, storetest) are not the app and
// are left out of every figure.
package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
)

const module = "github.com/diegovogel/klog/"

// A group is one gated part of the profile. Its bar is in tenths of a
// percent, so no figure is rounded before it is compared.
type group struct {
	name string
	bar  int
	// dir takes every file in one folder and those under it, files only
	// those named.
	dir   string
	files []string
}

// The media package's upload files: upload sessions, chunk assembly, their
// locks and cleanup, the type its bytes show, moving a finished file into
// media/ and removing files.
var uploadFiles = []string{
	"internal/media/assemble.go",
	"internal/media/cleanup.go",
	"internal/media/keyedmutex.go",
	"internal/media/place.go",
	"internal/media/removals.go",
	"internal/media/sniff.go",
	"internal/media/uploads.go",
}

var support = []string{"internal/storetest", "internal/testkit"}

var groups = []group{
	{name: "overall", bar: 854},
	{name: "auth", bar: 950, dir: "internal/auth"},
	{name: "session", bar: 950, dir: "internal/session"},
	{name: "netguard", bar: 950, dir: "internal/netguard"},
	{name: "sanitize", bar: 950, dir: "internal/sanitize"},
	{name: "importer", bar: 950, dir: "internal/importer"},
	{name: "media uploads", bar: 950, files: uploadFiles},
}

type block struct {
	statements int
	covered    bool
}

// A profile holds the blocks of each file, by module-relative name.
type profile map[string]map[string]block

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: covercheck PROFILE")
		os.Exit(2)
	}
	if err := run(os.Args[1], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "covercheck:", err)
		os.Exit(1)
	}
}

func run(name string, out io.Writer) error {
	f, err := os.Open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	p, err := read(f)
	if err != nil {
		return err
	}
	return check(p, out)
}

// read parses a profile of any mode: "file:from,to statements count".
func read(r io.Reader) (profile, error) {
	p := profile{}
	s := bufio.NewScanner(r)
	for n := 1; s.Scan(); n++ {
		line := s.Text()
		if n == 1 {
			if !strings.HasPrefix(line, "mode: ") {
				return nil, errors.New("not a coverage profile: the first line is not its mode")
			}
			continue
		}
		bad := func() error { return fmt.Errorf("line %d is not a profile block: %q", n, line) }
		fields := strings.Fields(line)
		if len(fields) != 3 {
			return nil, bad()
		}
		file, span, ok := strings.Cut(fields[0], ":")
		statements, errS := strconv.Atoi(fields[1])
		count, errC := strconv.ParseUint(fields[2], 10, 64)
		if !ok || errS != nil || errC != nil || statements < 0 {
			return nil, bad()
		}
		file = strings.TrimPrefix(file, module)
		if p[file] == nil {
			p[file] = map[string]block{}
		}
		b := p[file][span]
		p[file][span] = block{statements: statements, covered: b.covered || count > 0}
	}
	return p, s.Err()
}

// check prints every group's figure and returns an error naming those that
// fail: under the bar, or with nothing in the profile to measure.
func check(p profile, out io.Writer) error {
	var failed []string
	for _, g := range groups {
		files, missing := g.members(p)
		var covered, total int
		for _, file := range files {
			for _, b := range p[file] {
				total += b.statements
				if b.covered {
					covered += b.statements
				}
			}
		}
		verdict := "ok"
		switch {
		case len(missing) > 0:
			verdict = "FAIL, not in the profile: " + strings.Join(missing, ", ")
		case total == 0:
			verdict = "FAIL, no statements in the profile"
		case covered*1000 < g.bar*total:
			verdict = "FAIL"
		}
		if verdict != "ok" {
			failed = append(failed, g.name)
		}
		// Cut off, not rounded: a figure under the bar never prints as it.
		tenths := 0
		if total > 0 {
			tenths = covered * 1000 / total
		}
		fmt.Fprintf(out, "%-14s %3d.%d%%  %5d of %5d statements, at least %d.%d%%  %s\n",
			g.name, tenths/10, tenths%10, covered, total, g.bar/10, g.bar%10, verdict)
	}
	if len(failed) > 0 {
		return fmt.Errorf("coverage gate failed: %s", strings.Join(failed, ", "))
	}
	return nil
}

// members lists the profile's files in g, and the files g names that the
// profile does not have: renamed or removed, they would leave the gate
// measuring less than it says.
func (g group) members(p profile) (files, missing []string) {
	if g.files != nil {
		for _, file := range g.files {
			if _, ok := p[file]; ok {
				files = append(files, file)
			} else {
				missing = append(missing, file)
			}
		}
		return files, missing
	}
	for file := range p {
		if (g.dir == "" && !slices.Contains(support, path.Dir(file))) || strings.HasPrefix(file, g.dir+"/") {
			files = append(files, file)
		}
	}
	return files, nil
}
