package sanitize

import (
	"strings"
	"testing"
)

// The fuzzers hold properties PHP shows, not PHP's exact output (the goldens
// do that): output passes the read-path check, no panic, and strip_tags is
// idempotent (strip_tags.json records PHP's own idempotence per case). The
// sanitizer, the extractor and extractText are not idempotent in PHP, so no
// such property is asserted for them. Seeds are the golden inputs.

func seedFromGolden(f *testing.F, name string, add func(string)) {
	f.Helper()
	var g struct {
		Cases      []htmlCase `json:"cases"`
		FuzzWide   [][]gstr   `json:"fuzz_wide"`
		FuzzNarrow [][]gstr   `json:"fuzz_narrow"`
	}
	loadGoldenLoose(f, name, &g)
	// Whole pages are left to the golden tests: they slow every fuzz run.
	for _, c := range g.Cases {
		if len(c.In.s) <= 4096 {
			add(c.In.s)
		}
	}
	for _, set := range [][][]gstr{g.FuzzWide, g.FuzzNarrow} {
		for i, c := range set {
			if i%25 == 0 {
				add(c[0].s)
			}
		}
	}
}

func FuzzSanitize(f *testing.F) {
	seedFromGolden(f, "sanitizer.json", func(s string) { f.Add(s) })
	f.Fuzz(func(t *testing.T, in string) {
		out, ok := Memory(in)
		if !ok {
			if out.String() != "" {
				t.Fatalf("null result carries %q", out.String())
			}
			return
		}
		if Trim(in) == "" {
			t.Fatalf("Memory(%q) is not null", in)
		}
		if got, ok := StoredMemory(out.String()); !ok || got != out {
			t.Fatalf("StoredMemory rejects Memory(%q) = %q", in, out.String())
		}
		_ = IndexText(out.String())
	})
}

func FuzzExtract(f *testing.F) {
	seedFromGolden(f, "extractor.json", func(s string) { f.Add([]byte(s)) })
	f.Fuzz(func(t *testing.T, page []byte) {
		title, content, ok := Extract(page)
		if title != Trim(title) {
			t.Fatalf("title %q is not trimmed", title)
		}
		if !ok {
			if content.String() != "" {
				t.Fatalf("null content carries %q", content.String())
			}
			return
		}
		if got, ok := StoredClipping(content.String()); !ok || got != content {
			t.Fatalf("StoredClipping rejects Extract(%q) = %q", page, content.String())
		}
	})
}

func FuzzStripTags(f *testing.F) {
	seedFromGolden(f, "strip_tags.json", func(s string) { f.Add(s) })
	f.Fuzz(func(t *testing.T, in string) {
		for _, allow := range []string{memoryAllow, clippingAllow, ""} {
			out := StripTags(in, allow)
			if again := StripTags(out, allow); again != out {
				t.Fatalf("strip_tags(%q, %q) = %q, then %q", in, allow, out, again)
			}
			if len(out) > len(in) {
				t.Fatalf("strip_tags grew %q to %q", in, out)
			}
			if allow == "" && strings.ContainsRune(out, 0) {
				t.Fatalf("NUL survived in %q", out)
			}
		}
	})
}
