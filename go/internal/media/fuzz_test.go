package media

import (
	"bytes"
	"errors"
	"slices"
	"testing"
)

// FuzzSniff: Sniff never panics, answers with one of labels (each a type
// finfo gave in mimetypes.json), fails only on ID3 nesting, and gives the
// same answer for the same bytes. Seeds are every golden sample.
func FuzzSniff(f *testing.F) {
	g := loadMimeGolden(f)
	for _, s := range g.Samples {
		f.Add([]byte(s.Bytes))
	}
	for _, s := range g.Sniff {
		f.Add([]byte(s.Bytes))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		got, err := Sniff(bytes.NewReader(b), int64(len(b)))
		if err != nil {
			if !errors.Is(err, ErrIndirectLimit) {
				t.Fatalf("Sniff(%q): %v", b, err)
			}
			return
		}
		if !slices.Contains(labels, got) {
			t.Fatalf("Sniff(%q) = %q, not one of labels", b, got)
		}
		if again, err := Sniff(bytes.NewReader(b), int64(len(b))); err != nil || again != got {
			t.Fatalf("Sniff(%q) = %q, then %q, %v", b, got, again, err)
		}
	})
}
