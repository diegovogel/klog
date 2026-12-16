package main

import (
	"strings"
	"testing"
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
