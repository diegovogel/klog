package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/diegovogel/klog/parity/harness"
)

// TestASCIIMap_Current fails when internal/memories/ascii_en.go is not what
// go generate writes from testdata/golden/ascii_en.json: after regenerating
// the golden, run go generate ./internal/memories.
func TestASCIIMap_Current(t *testing.T) {
	mod, err := harness.ModuleDir()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(mod, "testdata", "golden", "ascii_en.json"))
	if err != nil {
		t.Fatal(err)
	}
	want, err := generate(raw)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(mod, "internal", "memories", "ascii_en.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Error("internal/memories/ascii_en.go is stale: run go generate ./internal/memories")
	}
}

// TestGenerate_Refuses: a key the map cannot hold is an error, not a
// silently dropped entry.
func TestGenerate_Refuses(t *testing.T) {
	for name, data := range map[string]string{
		"empty key":    `[["", "x"]]`,
		"repeated key": `[["a", "x"], ["a", "y"]]`,
		"not a string": `[[1, "x"]]`,
	} {
		raw := []byte(`{"data": {"language_entries": 0, "regex_ascii": "", "regex_printable_ascii": "", "map": ` + data + `}}`)
		if _, err := generate(raw); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

// TestGenerate_ASCIIOnly: the generated file escapes every non-ASCII key
// and replacement, so it holds no character the repository forbids in its
// sources (the em dash is one of voku's keys).
func TestGenerate_ASCIIOnly(t *testing.T) {
	raw := []byte("{\"data\": {\"language_entries\": 0, \"map\": [[\"\u2014\", \"-\"], [\"\u00e9\", \"e\"], [\"a\", \"\u00e9\"]]}}")
	src, err := generate(raw)
	if err != nil {
		t.Fatal(err)
	}
	for i, c := range src {
		if c >= 0x80 {
			t.Fatalf("byte %d of the generated source is not ASCII:\n%s", i, src)
		}
	}
}
