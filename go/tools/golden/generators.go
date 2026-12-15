package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/diegovogel/klog/tools/internal/phptests"
)

// A generator writes one golden from a PHP script run against the PHP
// checkout (architecture 13.5). php_tests.json is the exception: it comes
// from Pest's own lister (phptests.go) and keeps its own format.
//
// To add a golden: write go/tools/golden/php/NAME.php, which returns a
// closure taking the booted Laravel app and returning the data (boot.php
// prints it as JSON), and add a row here naming the files of the PHP
// checkout whose contents decide that data and the Composer packages whose
// version does, including any helper file the script requires.
// TestGolden_SourcesCurrent then fails when any of them changes without
// `go run ./tools/golden`.
type generator struct {
	file     string                              // under testdata/golden/
	script   string                              // under tools/golden/php/
	sources  func(repo string) ([]string, error) // repo-relative paths, besides boot.php and the script
	packages []string                            // Composer packages, versions from composer.lock
	generate string                              // package (from go/) whose `go generate` reads this golden
}

var generators = []generator{
	{
		file:   "schema.json",
		script: "schema.php",
		// The migrations decide the schema; config/database.php decides the
		// connection (foreign keys, journal mode) they run on; the Laravel
		// version decides the SQL its schema grammar writes.
		sources:  globs("database/migrations/*.php", "config/database.php"),
		packages: []string{"laravel/framework"},
	},
	{
		file:   "laravel_crypt.json",
		script: "laravel_crypt.php",
		// The User casts decide what is encrypted and how; the Laravel version
		// decides the Encrypter's format. seeded_iv.php fixes the IVs.
		sources:  globs("app/Models/User.php", "go/tools/golden/php/seeded_iv.php"),
		packages: []string{"laravel/framework"},
	},
	// The goldens of internal/sanitize. The HTML ones run the HTML corpus and
	// the seeded sets (lib.php, html_corpus.php, html_fuzz.php) through the
	// PHP class each ports.
	{
		file:    "sanitizer.json",
		script:  "sanitizer.php",
		sources: globs("app/Services/HtmlSanitizer.php", htmlLib, htmlCorpus, htmlFuzz),
	},
	{
		file:    "extractor.json",
		script:  "extractor.php",
		sources: globs("app/Services/WebClippingContentService.php", htmlLib, htmlCorpus, htmlFuzz),
	},
	{
		file:    "strip_tags.json",
		script:  "strip_tags.php",
		sources: globs("app/Services/HtmlSanitizer.php", "app/Services/WebClippingContentService.php", htmlLib, htmlCorpus, htmlFuzz),
	},
	{
		file:    "index_text.json",
		script:  "index_text.php",
		sources: globs("app/Services/SearchIndexer.php", "app/Services/HtmlSanitizer.php", htmlLib, htmlCorpus, htmlFuzz),
	},
	{
		file:   "entities.json",
		script: "entities.php",
		// PHP's own functions, plus Laravel's e() (EncodedHtmlString); the
		// name list is what html_entity_decode() is asked about.
		sources:  globs(htmlLib, htmlCorpus, "go/tools/golden/php/html5_entity_names.txt"),
		packages: []string{"laravel/framework"},
		generate: "./internal/sanitize", // tables.go
	},
}

// The helpers the sanitize scripts require.
const (
	htmlLib    = "go/tools/golden/php/lib.php"
	htmlCorpus = "go/tools/golden/php/html_corpus.php"
	htmlFuzz   = "go/tools/golden/php/html_fuzz.php"
)

// phpTestsFile is the golden written from `pest --list-tests`.
const phpTestsFile = "php_tests.json"

func findGenerator(file string) (generator, bool) {
	for _, g := range generators {
		if g.file == file {
			return g, true
		}
	}
	return generator{}, false
}

// globs lists the files each pattern matches, repo-relative and sorted. A
// pattern that matches nothing is an error, so a renamed folder cannot
// silently empty a golden's source list.
func globs(patterns ...string) func(repo string) ([]string, error) {
	return func(repo string) ([]string, error) {
		var out []string
		for _, p := range patterns {
			matches, err := filepath.Glob(filepath.Join(repo, filepath.FromSlash(p)))
			if err != nil {
				return nil, err
			}
			if len(matches) == 0 {
				return nil, fmt.Errorf("source pattern %s matches nothing in %s", p, repo)
			}
			for _, m := range matches {
				rel, err := filepath.Rel(repo, m)
				if err != nil {
					return nil, err
				}
				out = append(out, filepath.ToSlash(rel))
			}
		}
		slices.Sort(out)
		return slices.Compact(out), nil
	}
}

// Golden is the file format of every generated golden but php_tests.json.
type Golden struct {
	Meta Meta            `json:"meta"`
	Data json.RawMessage `json:"data"`
}

// Meta records what a golden was generated from (13.5).
type Meta struct {
	Generator   string            `json:"generator"`
	Script      string            `json:"script"` // repo-relative
	PHPVersion  string            `json:"php_version"`
	PCREVersion string            `json:"pcre_version"`
	LCCtype     string            `json:"lc_ctype"`
	Packages    map[string]string `json:"packages"` // Composer package -> version in composer.lock
	Sources     map[string]string `json:"sources"`  // repo-relative path -> SHA-256
}

// sourceFiles is every file whose content decides g's golden: the shared
// boot script, g's own script and g.sources.
func (g generator) sourceFiles(repo, module string) ([]string, error) {
	rel, err := filepath.Rel(repo, module)
	if err != nil {
		return nil, err
	}
	php := filepath.ToSlash(filepath.Join(rel, "tools", "golden", "php"))
	files := []string{php + "/boot.php", php + "/" + g.script}
	more, err := g.sources(repo)
	if err != nil {
		return nil, err
	}
	files = append(files, more...)
	slices.Sort(files)
	return slices.Compact(files), nil
}

func hashFiles(repo string, files []string) (map[string]string, error) {
	out := map[string]string{}
	for _, f := range files {
		sum, err := phptests.HashFile(filepath.Join(repo, filepath.FromSlash(f)))
		if err != nil {
			return nil, err
		}
		out[f] = sum
	}
	return out, nil
}

// staleness lists why a golden no longer matches the checkout: sources
// changed, added or removed, or a package version moved.
func (g generator) staleness(repo, module string, meta Meta) ([]string, error) {
	files, err := g.sourceFiles(repo, module)
	if err != nil {
		return nil, err
	}
	current, err := hashFiles(repo, files)
	if err != nil {
		return nil, err
	}
	diff := phptests.DiffSources(meta.Sources, current)
	versions, err := phptests.PackageVersions(repo, g.packages)
	if err != nil {
		return nil, err
	}
	if !maps.Equal(versions, meta.Packages) {
		diff = append(diff, fmt.Sprintf("package versions %v, the golden was written with %v", versions, meta.Packages))
	}
	slices.Sort(diff)
	return diff, nil
}

// encodeGolden writes the file: meta, then the data PHP printed, without
// re-encoding any value (numbers and strings stay as PHP wrote them).
// Objects are indented; each element of an array is one compact line, so a
// case is one line and a changed output is a one-line diff.
func encodeGolden(meta Meta, data []byte) ([]byte, error) {
	var compact bytes.Buffer
	if err := json.Compact(&compact, data); err != nil {
		return nil, fmt.Errorf("the PHP script printed invalid JSON: %v", err)
	}
	var m bytes.Buffer
	enc := json.NewEncoder(&m)
	enc.SetEscapeHTML(false)
	enc.SetIndent("  ", "  ")
	if err := enc.Encode(meta); err != nil {
		return nil, err
	}
	var out bytes.Buffer
	out.WriteString("{\n  \"meta\": ")
	out.Write(bytes.TrimRight(m.Bytes(), "\n"))
	out.WriteString(",\n  \"data\": ")
	layout(&out, compact.Bytes(), "  ", "  ")
	out.WriteString("\n}\n")
	return out.Bytes(), nil
}

// layout writes compact JSON with every object member on its own line and
// every array element on its own line, the element itself compact. prefix
// and indent are as in json.Indent.
func layout(out *bytes.Buffer, compact []byte, prefix, indent string) {
	type container struct{ expanded, object bool }
	var stack []container
	newline := func() {
		out.WriteByte('\n')
		out.WriteString(prefix)
		for range stack {
			out.WriteString(indent)
		}
	}
	// expanded is whether the innermost open container is laid out over
	// lines: every container whose ancestors are all objects.
	expanded := func() bool { return len(stack) > 0 && stack[len(stack)-1].expanded }
	inString, escaped := false, false
	for i, c := range compact {
		if inString {
			out.WriteByte(c)
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				inString = false
			}
			continue
		}
		switch c {
		case '"':
			inString = true
			out.WriteByte(c)
		case '{', '[':
			parentOpen := len(stack) == 0 || (stack[len(stack)-1].expanded && stack[len(stack)-1].object)
			out.WriteByte(c)
			stack = append(stack, container{expanded: parentOpen, object: c == '{'})
			if parentOpen && i+1 < len(compact) && compact[i+1] != '}' && compact[i+1] != ']' {
				newline()
			}
		case '}', ']':
			wasExpanded := expanded()
			empty := compact[i-1] == '{' || compact[i-1] == '['
			stack = stack[:len(stack)-1]
			if wasExpanded && !empty {
				newline()
			}
			out.WriteByte(c)
		case ',':
			out.WriteByte(c)
			if expanded() {
				newline()
			}
		case ':':
			out.WriteByte(c)
			if expanded() {
				out.WriteByte(' ')
			}
		default:
			out.WriteByte(c)
		}
	}
}

// loadGolden reads a generated golden.
func loadGolden(path string) (Golden, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Golden{}, err
	}
	var g Golden
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&g); err != nil {
		return Golden{}, fmt.Errorf("%s: %v", path, err)
	}
	if g.Meta.Generator == "" || g.Meta.Script == "" || len(g.Meta.Sources) == 0 || len(g.Data) == 0 {
		return Golden{}, fmt.Errorf("%s: incomplete meta block or no data", path)
	}
	return g, nil
}

func goldenDir(module string) string { return filepath.Join(module, "testdata", "golden") }

func splitList(s string) []string {
	var out []string
	for _, f := range strings.Split(s, ",") {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}
