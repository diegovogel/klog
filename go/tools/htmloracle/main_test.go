package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/net/html"
)

func kinds(found map[[2]string]bool) map[string]bool {
	k := map[string]bool{}
	for f := range found {
		k[f[0]] = true
	}
	return k
}

// Nesting past x/net/html's 512 open elements used to end the check with no
// verdict, so a tag hidden at that depth passed.
func TestCheck_DeepNestingIsStillJudged(t *testing.T) {
	deep := strings.Repeat("<strong>", 600)

	got := kinds(check(deep+`<img src=x onerror=alert(1)>`, memoryPolicy))
	if !got[dangerous] {
		t.Errorf("a disallowed element under 600 open elements was not flagged: %v", got)
	}

	got = kinds(check(deep+`<a href="javascript:alert(1)">x</a>`, memoryPolicy))
	if !got[dangerous] {
		t.Errorf("a javascript: link under 600 open elements was not flagged: %v", got)
	}

	got = kinds(check(deep+"text", memoryPolicy))
	if got[dangerous] || got[unverified] {
		t.Errorf("allowed deep nesting was flagged: %v", got)
	}
}

func TestCheck_ShallowOutputUsesTheTree(t *testing.T) {
	got := kinds(check(`<strong>a</strong><a href="https://example.com">b</a>`, memoryPolicy))
	if len(got) != 0 {
		t.Errorf("safe output was flagged: %v", got)
	}
	got = kinds(check(`<svg><script>alert(1)</script></svg>`, memoryPolicy))
	if !got[dangerous] {
		t.Errorf("svg was not flagged: %v", got)
	}
}

// An end tag whose junk opens a quoted value runs past the content and takes
// the page markup after it (D26).
func TestCheck_EndTagJunkThatSwallowsTheMarkupAfterIt(t *testing.T) {
	for _, out := range []string{`</em a"=">x`, "</strong a'='>x", `<p>Intro</p></p a"=">more`} {
		if got := kinds(check(out, clippingPolicy)); !got[dangerous] {
			t.Errorf("%q was not flagged: %v", out, got)
		}
	}
	for _, out := range []string{`</em a=">">x`, "</em junk>x", "a < b", "<p>x</p>"} {
		if !keepsFollowingMarkup(out) {
			t.Errorf("%q was flagged", out)
		}
	}
}

// keepsFollowingInTree is PHP's storedContentKeepsFollowingMarkup with
// x/net/html's tree builder in place of lexbor: the card's div holding the
// content, the page's next element after it, and whether the document
// still has that element.
func keepsFollowingInTree(t *testing.T, content string) bool {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(`<!DOCTYPE html><body><div>` + content + `</div><p id="after-content"></p></body>`))
	if err != nil {
		t.Fatalf("parse %q: %v", content, err)
	}
	var find func(n *html.Node) bool
	find = func(n *html.Node) bool {
		if n.Type == html.ElementNode {
			for _, a := range n.Attr {
				if a.Namespace == "" && a.Key == "id" && a.Val == "after-content" {
					return true
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if find(c) {
				return true
			}
		}
		return false
	}
	return find(doc)
}

// Every content of stored_check.json that a stored-content check accepts
// (PHP's verdicts, which internal/sanitize holds the Go checks to) keeps
// the page's markup after it in x/net/html too, by both its tree builder
// and this tool's tokenizer check, as it does in PHP's lexbor parser: a
// second HTML5 parser agrees that the accepted content is closed.
func TestCheck_StoredCheckGoldenKeepsFollowingMarkup(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "testdata", "golden", "stored_check.json"))
	if err != nil {
		t.Fatal(err)
	}
	var g struct {
		Data map[string]json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	// Each group's content column; the last three cells are the memory
	// check, the clipping check and PHP's keeps_following.
	for _, c := range []struct {
		group               string
		col, min, rowLength int
	}{
		{"sanitizer", 1, 2000, 5},
		{"extractor", 1, 300, 5},
		{"browser", 0, 200, 4},
	} {
		var grp struct {
			Hand   [][]json.RawMessage `json:"hand"`
			Seeded gstr                `json:"seeded"`
		}
		if err := json.Unmarshal(g.Data[c.group], &grp); err != nil {
			t.Fatalf("%s: %v", c.group, err)
		}
		var seeded [][]json.RawMessage
		if err := json.Unmarshal([]byte(grp.Seeded.s), &seeded); err != nil {
			t.Fatalf("%s seeded: %v", c.group, err)
		}
		accepted := 0
		for i, row := range append(grp.Hand, seeded...) {
			at := fmt.Sprintf("%s row %d", c.group, i)
			if len(row) != c.rowLength {
				t.Fatalf("%s has %d cells, want %d", at, len(row), c.rowLength)
			}
			var content gstr
			var memory, clipping, keeps *bool
			for k, dst := range map[int]any{c.col: &content, len(row) - 3: &memory, len(row) - 2: &clipping, len(row) - 1: &keeps} {
				if err := json.Unmarshal(row[k], dst); err != nil {
					t.Fatalf("%s cell %d: %v", at, k, err)
				}
			}
			if content.null || memory == nil || clipping == nil || keeps == nil || !*memory && !*clipping {
				continue
			}
			accepted++
			if !*keeps {
				t.Errorf("%s: PHP accepts %q, which swallows the markup after it in lexbor", at, content.s)
			}
			if !keepsFollowingInTree(t, content.s) {
				t.Errorf("%s: x/net/html's tree loses the markup after accepted content %q", at, content.s)
			}
			if !keepsFollowingMarkup(content.s) {
				t.Errorf("%s: x/net/html's tokenizer loses the markup after accepted content %q", at, content.s)
			}
		}
		if accepted <= c.min {
			t.Errorf("%s: only %d accepted contents, want more than %d", c.group, accepted, c.min)
		}
	}
}
