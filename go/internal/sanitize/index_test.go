package sanitize_test

import (
	"testing"

	"github.com/diegovogel/klog/internal/sanitize"
)

func wantIndexText(t *testing.T, in, want string) {
	t.Helper()
	if got := sanitize.IndexText(in); got != want {
		t.Errorf("IndexText(%q) = %q, want %q", in, got, want)
	}
}

func TestSearchIndexer_ExtractText_ReplacesTagsWithSpacesToPreserveWordBoundaries(t *testing.T) {
	wantIndexText(t, "hello<br>world", "hello world")
}

func TestSearchIndexer_ExtractText_DecodesHtmlEntities(t *testing.T) {
	wantIndexText(t, "caf&eacute; &amp; cream", "café & cream")
}

func TestSearchIndexer_ExtractText_CollapsesRunsOfWhitespace(t *testing.T) {
	wantIndexText(t, "<p>one</p>  <p>two</p>", "one two")
}

func TestSearchIndexer_ExtractText_ReturnsEmptyStringForEmptyInput(t *testing.T) {
	wantIndexText(t, "", "")
}
