// Command testmap keeps go/testmap.tsv, the map from every PHP test to its
// Go counterpart (architecture 13.4).
//
//	go run ./tools/testmap skeleton tests/Feature/ChunkedUploadTest.php
//	go run ./tools/testmap check
//	go run ./tools/testmap init   # writes the first testmap.tsv; refuses to overwrite
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/diegovogel/klog/parity/harness"
	"github.com/diegovogel/klog/tools/internal/phptests"
)

// TSVPath is testmap.tsv, relative to the Go module.
const TSVPath = "testmap.tsv"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: testmap skeleton FILE | check | init")
		return 2
	}
	mod, err := harness.ModuleDir()
	if err != nil {
		fmt.Fprintln(stderr, "testmap:", err)
		return 1
	}
	switch args[0] {
	case "skeleton":
		if len(args) != 2 {
			fmt.Fprintln(stderr, "usage: testmap skeleton FILE")
			return 2
		}
		err = skeleton(mod, args[1], stdout)
	case "check":
		var problems []string
		problems, err = check(mod)
		if err == nil && len(problems) > 0 {
			for _, p := range problems {
				fmt.Fprintln(stderr, p)
			}
			fmt.Fprintf(stderr, "testmap: %d problems\n", len(problems))
			return 1
		}
		if err == nil {
			fmt.Fprintln(stdout, "testmap.tsv: ok")
		}
	case "init":
		err = initTSV(mod, stdout)
	default:
		fmt.Fprintf(stderr, "testmap: unknown command %q\n", args[0])
		return 2
	}
	if err != nil {
		fmt.Fprintln(stderr, "testmap:", err)
		return 1
	}
	return 0
}

func loadTests(mod string) ([]phptests.PHPTest, error) {
	g, err := phptests.Load(filepath.Join(mod, phptests.GoldenPath))
	if err != nil {
		return nil, err
	}
	return g.Tests, nil
}

// skeleton prints the Go test names for one PHP file, with dataset cases
// as the table the Go test runs.
func skeleton(mod, file string, w io.Writer) error {
	rel := filepath.ToSlash(file)
	if i := strings.LastIndex(rel, "tests/"); i >= 0 {
		rel = rel[i:]
	}
	tests, err := loadTests(mod)
	if err != nil {
		return err
	}
	n := 0
	for _, t := range tests {
		if t.File != rel {
			continue
		}
		n++
		fmt.Fprintln(w, GoName(t.File, t.Describe, t.It))
		for _, d := range t.Datasets {
			fmt.Fprintf(w, "\tcase %q\n", d)
		}
	}
	if n == 0 {
		return fmt.Errorf("no tests for %s in php_tests.json", rel)
	}
	return nil
}

func check(mod string) ([]string, error) {
	tests, err := loadTests(mod)
	if err != nil {
		return nil, err
	}
	rows, err := ReadTSV(filepath.Join(mod, TSVPath))
	if err != nil {
		return nil, err
	}
	phase, err := harness.GoPhase()
	if err != nil {
		return nil, err
	}
	return Check(rows, tests, phase, mod), nil
}

func initTSV(mod string, w io.Writer) error {
	path := filepath.Join(mod, TSVPath)
	if _, err := os.Stat(path); err == nil {
		return errors.New("testmap.tsv exists; edit it instead (init writes only the first one)")
	}
	tests, err := loadTests(mod)
	if err != nil {
		return err
	}
	rows, err := Assign(tests)
	if err != nil {
		return err
	}
	text, err := FormatTSV(rows)
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		return err
	}
	fmt.Fprintf(w, "wrote %s: %d rows\n", path, len(rows))
	return nil
}
