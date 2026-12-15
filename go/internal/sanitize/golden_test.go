package sanitize

import (
	"bytes"
	"compress/flate"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
)

// The goldens are written by go/tools/golden/php/*.php (architecture 13.5).
// A golden string is null (PHP's null), a JSON string, {"b64": ...} for bytes
// that are not valid UTF-8, or {"deflate": ..., "len": ..., "sha256": ...}
// for long ones (lib.php).

type gstr struct {
	s    string
	null bool
}

func (g *gstr) UnmarshalJSON(b []byte) error {
	switch {
	case bytes.Equal(b, []byte("null")):
		*g = gstr{null: true}
		return nil
	case len(b) > 0 && b[0] == '"':
		return json.Unmarshal(b, &g.s)
	}
	var o struct {
		B64     *string `json:"b64"`
		Deflate *string `json:"deflate"`
		Len     int     `json:"len"`
		SHA256  string  `json:"sha256"`
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&o); err != nil {
		return err
	}
	switch {
	case o.B64 != nil:
		raw, err := base64.StdEncoding.DecodeString(*o.B64)
		g.s = string(raw)
		return err
	case o.Deflate != nil:
		packed, err := base64.StdEncoding.DecodeString(*o.Deflate)
		if err != nil {
			return err
		}
		raw, err := io.ReadAll(flate.NewReader(bytes.NewReader(packed)))
		if err != nil {
			return err
		}
		sum := sha256.Sum256(raw)
		if len(raw) != o.Len || hex.EncodeToString(sum[:]) != o.SHA256 {
			return fmt.Errorf("deflated string does not match its length and hash")
		}
		g.s = string(raw)
		return nil
	}
	return fmt.Errorf("unknown golden string %s", b)
}

// goldenMeta is the meta block tools/golden writes (generators.go).
type goldenMeta struct {
	Generator   string            `json:"generator"`
	Script      string            `json:"script"`
	PHPVersion  string            `json:"php_version"`
	PCREVersion string            `json:"pcre_version"`
	LCCtype     string            `json:"lc_ctype"`
	Packages    map[string]string `json:"packages"`
	Sources     map[string]string `json:"sources"`
}

func loadGolden(t testing.TB, name string, data any) goldenMeta {
	t.Helper()
	return decodeGolden(t, name, data, true)
}

// loadGoldenLoose reads only the fields data names, for fuzz seeds.
func loadGoldenLoose(t testing.TB, name string, data any) {
	t.Helper()
	decodeGolden(t, name, data, false)
}

func decodeGolden(t testing.TB, name string, data any, strict bool) goldenMeta {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "testdata", "golden", name))
	if err != nil {
		t.Fatal(err)
	}
	var g struct {
		Meta goldenMeta `json:"meta"`
		Data any        `json:"data"`
	}
	g.Data = data
	dec := json.NewDecoder(bytes.NewReader(raw))
	if strict {
		dec.DisallowUnknownFields()
	}
	if err := dec.Decode(&g); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if g.Meta.LCCtype != "C" || g.Meta.PHPVersion == "" || len(g.Meta.Sources) == 0 {
		t.Fatalf("%s: incomplete meta block %+v", name, g.Meta)
	}
	return g.Meta
}

// mismatches reports differences without flooding the log.
type mismatches struct {
	t     *testing.T
	label string
	n     int
}

func (m *mismatches) check(id string, in, got, want string) {
	m.t.Helper()
	if got == want {
		return
	}
	m.n++
	if m.n <= 10 {
		m.t.Errorf("%s %s\n in:   %s\n got:  %s\n want: %s", m.label, id, short(in), short(got), short(want))
	}
}

func (m *mismatches) done() {
	m.t.Helper()
	if m.n > 10 {
		m.t.Errorf("%s: %d mismatches in all", m.label, m.n)
	}
}

func short(s string) string {
	if len(s) > 300 {
		return fmt.Sprintf("%q... (%d bytes)", s[:300], len(s))
	}
	return fmt.Sprintf("%q", s)
}

// orNull prints a nullable result the way the golden holds it.
func orNull(s string, ok bool) string {
	if !ok {
		return "<null>"
	}
	return s
}

func (g gstr) orNull() string {
	if g.null {
		return "<null>"
	}
	return g.s
}

type htmlCase struct {
	ID string `json:"id"`
	In gstr   `json:"in"`
}

type sanitizerGolden struct {
	NullInput gstr `json:"null_input"`
	Cases     []struct {
		htmlCase
		Out gstr `json:"out"`
	} `json:"cases"`
	FuzzWide   [][2]gstr `json:"fuzz_wide"`
	FuzzNarrow [][2]gstr `json:"fuzz_narrow"`
}

func TestMemory_Golden(t *testing.T) {
	t.Parallel()
	var g sanitizerGolden
	loadGolden(t, "sanitizer.json", &g)
	if !g.NullInput.null {
		t.Errorf("PHP's sanitize(null) is %q; Memory(\"\") gives null", g.NullInput.s)
	}
	m := &mismatches{t: t, label: "sanitize"}
	for _, c := range g.Cases {
		out, ok := Memory(c.In.s)
		m.check(c.ID, c.In.s, orNull(out.String(), ok), c.Out.orNull())
	}
	for name, set := range map[string][][2]gstr{"fuzz_wide": g.FuzzWide, "fuzz_narrow": g.FuzzNarrow} {
		for i, c := range set {
			out, ok := Memory(c[0].s)
			m.check(fmt.Sprintf("%s[%d]", name, i), c[0].s, orNull(out.String(), ok), c[1].orNull())
		}
	}
	m.done()
	if len(g.Cases) < 900 || len(g.FuzzWide) == 0 || len(g.FuzzNarrow) == 0 {
		t.Errorf("golden too small: %d cases, %d + %d seeded", len(g.Cases), len(g.FuzzWide), len(g.FuzzNarrow))
	}
}

type extractorGolden struct {
	Cases []struct {
		htmlCase
		Title   gstr `json:"title"`
		Content gstr `json:"content"`
	} `json:"cases"`
	FuzzWide   [][3]gstr `json:"fuzz_wide"`
	FuzzNarrow [][3]gstr `json:"fuzz_narrow"`
}

func TestExtract_Golden(t *testing.T) {
	t.Parallel()
	var g extractorGolden
	loadGolden(t, "extractor.json", &g)
	titles := &mismatches{t: t, label: "title"}
	contents := &mismatches{t: t, label: "content"}
	run := func(id, in string, title, content gstr) {
		gotTitle, gotContent, ok := Extract([]byte(in))
		titles.check(id, in, orNull(gotTitle, gotTitle != ""), title.orNull())
		contents.check(id, in, orNull(gotContent.String(), ok), content.orNull())
	}
	for _, c := range g.Cases {
		run(c.ID, c.In.s, c.Title, c.Content)
	}
	for name, set := range map[string][][3]gstr{"fuzz_wide": g.FuzzWide, "fuzz_narrow": g.FuzzNarrow} {
		for i, c := range set {
			run(fmt.Sprintf("%s[%d]", name, i), c[0].s, c[1], c[2])
		}
	}
	titles.done()
	contents.done()
	for _, c := range g.Cases {
		if !c.Title.null && c.Title.s == "" {
			t.Errorf("%s: PHP returned an empty title; Extract reports it as null", c.ID)
		}
	}
}

type stripTagsGolden struct {
	MemoryAllow   string `json:"memory_allow"`
	ClippingAllow string `json:"clipping_allow"`
	Cases         []struct {
		htmlCase
		Memory   gstr `json:"memory"`
		Clipping gstr `json:"clipping"`
	} `json:"cases"`
	FuzzWide      [][3]gstr `json:"fuzz_wide"`
	FuzzNarrow    [][3]gstr `json:"fuzz_narrow"`
	NotIdempotent []string  `json:"not_idempotent"`
}

func TestStripTags_Golden(t *testing.T) {
	t.Parallel()
	var g stripTagsGolden
	loadGolden(t, "strip_tags.json", &g)
	if g.MemoryAllow != memoryAllow || g.ClippingAllow != clippingAllow {
		t.Fatalf("allow lists: PHP %q and %q, Go %q and %q", g.MemoryAllow, g.ClippingAllow, memoryAllow, clippingAllow)
	}
	mem := &mismatches{t: t, label: "strip_tags(memory)"}
	clip := &mismatches{t: t, label: "strip_tags(clipping)"}
	for _, c := range g.Cases {
		mem.check(c.ID, c.In.s, StripTags(c.In.s, memoryAllow), c.Memory.s)
		clip.check(c.ID, c.In.s, StripTags(c.In.s, clippingAllow), c.Clipping.s)
	}
	for name, set := range map[string][][3]gstr{"fuzz_wide": g.FuzzWide, "fuzz_narrow": g.FuzzNarrow} {
		for i, c := range set {
			id := fmt.Sprintf("%s[%d]", name, i)
			mem.check(id, c[0].s, StripTags(c[0].s, memoryAllow), c[1].s)
			clip.check(id, c[0].s, StripTags(c[0].s, clippingAllow), c[2].s)
		}
	}
	mem.done()
	clip.done()
	// FuzzStripTags asserts idempotence; PHP must show it too.
	if len(g.NotIdempotent) > 0 {
		t.Errorf("PHP's strip_tags is not idempotent on %v; drop that property from FuzzStripTags", g.NotIdempotent)
	}
}

type indexTextGolden struct {
	Cases []struct {
		htmlCase
		Out gstr `json:"out"`
	} `json:"cases"`
	FuzzWide   [][2]gstr `json:"fuzz_wide"`
	FuzzNarrow [][2]gstr `json:"fuzz_narrow"`
}

func TestIndexText_Golden(t *testing.T) {
	t.Parallel()
	var g indexTextGolden
	loadGolden(t, "index_text.json", &g)
	m := &mismatches{t: t, label: "extractText"}
	for _, c := range g.Cases {
		m.check(c.ID, c.In.s, IndexText(c.In.s), c.Out.s)
	}
	for name, set := range map[string][][2]gstr{"fuzz_wide": g.FuzzWide, "fuzz_narrow": g.FuzzNarrow} {
		for i, c := range set {
			m.check(fmt.Sprintf("%s[%d]", name, i), c[0].s, IndexText(c[0].s), c[1].s)
		}
	}
	m.done()
}
