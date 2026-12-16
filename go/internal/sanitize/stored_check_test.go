package sanitize

import (
	"encoding/json"
	"fmt"
	"testing"
)

// The rows of tests/Feature/StoredContentCheckTest.php that are about the
// stored-content check itself (D26). The datasets are the PHP test's own;
// the "everything the writers write" and browser rows run over golden
// stored_check.json, which PHP wrote from that file's inputs (seeded ones
// included) with its verdicts and PHP's lexbor parser as the browser
// (storedContentKeepsFollowingMarkup). tools/htmloracle holds x/net/html to
// the same inputs.

// storedCheckRow is one row of stored_check.json: golden strings, then
// verdicts (null where the writer wrote null).
type storedCheckRow struct {
	strs  []gstr
	flags []*bool
}

type storedCheckGroup struct {
	Seed   int                 `json:"seed"`
	Count  int                 `json:"count"`
	Hand   [][]json.RawMessage `json:"hand"`
	Seeded gstr                `json:"seeded"`
}

// rows are the hand rows, then the seeded ones (one golden string holding
// their JSON array), each read as strs golden strings then flags verdicts.
func (g storedCheckGroup) rows(t *testing.T, strs, flags int) []storedCheckRow {
	t.Helper()
	var seeded [][]json.RawMessage
	if err := json.Unmarshal([]byte(g.Seeded.s), &seeded); err != nil {
		t.Fatalf("seeded rows: %v", err)
	}
	if len(seeded) != g.Count {
		t.Fatalf("seed %d: %d rows, the group says %d", g.Seed, len(seeded), g.Count)
	}
	var all []storedCheckRow
	for i, cells := range append(append([][]json.RawMessage{}, g.Hand...), seeded...) {
		if len(cells) != strs+flags {
			t.Fatalf("row %d has %d cells, want %d", i, len(cells), strs+flags)
		}
		r := storedCheckRow{strs: make([]gstr, strs), flags: make([]*bool, flags)}
		for k := range strs {
			if err := json.Unmarshal(cells[k], &r.strs[k]); err != nil {
				t.Fatalf("row %d cell %d: %v", i, k, err)
			}
		}
		for k := range flags {
			if err := json.Unmarshal(cells[strs+k], &r.flags[k]); err != nil {
				t.Fatalf("row %d cell %d: %v", i, strs+k, err)
			}
		}
		all = append(all, r)
	}
	return all
}

type storedCheckGolden struct {
	Sanitizer   storedCheckGroup `json:"sanitizer"`
	Extractor   storedCheckGroup `json:"extractor"`
	Browser     storedCheckGroup `json:"browser"`
	EndTagNames struct {
		Sanitizer [2]gstr `json:"sanitizer"`
		Extractor [2]gstr `json:"extractor"`
	} `json:"end_tag_names"`
}

func loadStoredCheck(t *testing.T) storedCheckGolden {
	t.Helper()
	var g storedCheckGolden
	loadGolden(t, "stored_check.json", &g)
	for _, c := range []struct {
		name              string
		g                 storedCheckGroup
		seed, count, hand int
	}{
		{"sanitizer", g.Sanitizer, 26, 3000, 17},
		{"extractor", g.Extractor, 2626, 600, 7},
		{"browser", g.Browser, 2026, 30000, 5},
	} {
		if c.g.Seed != c.seed || c.g.Count != c.count || len(c.g.Hand) != c.hand {
			t.Fatalf("%s group: seed %d, %d seeded, %d hand; the PHP test has seed %d, %d and %d",
				c.name, c.g.Seed, c.g.Count, len(c.g.Hand), c.seed, c.count, c.hand)
		}
	}
	return g
}

// flag is a verdict that must be present.
func flag(t *testing.T, at string, f *bool) bool {
	t.Helper()
	if f == nil {
		t.Fatalf("%s: verdict is null", at)
	}
	return *f
}

func TestStoredContentCheck_StoredContentCheckForMemories_AcceptsTheShapesTheMemoryWritersProduce(t *testing.T) {
	for _, c := range []struct{ name, content string }{
		{"empty", ""},
		{"plain text", "plain text & more"},
		{"a lone less-than", "a < b, 1 <\t2, ends with <"},
		{"allowed tags", "<strong>b</strong><em>i</em><br>"},
		{"self-closed allowed tags in any case", "<STRONG/><Em/><a/><bR/>"},
		{"a bare link", "<a>x</a>"},
		{"an empty href", `<a href="">x</a>`},
		{"a link with escaped values", `<a href="https://e.com/?a=1&amp;b=&quot;2&quot;&#039;&lt;&gt;" target="_blank" rel="noopener noreferrer">x</a>`},
		{"an href with leading space and upper case", `<a href="  HTTP://e.com">x</a>`},
		{"end tags with junk", "</STRONG></em/></a junk here></br\t x=\"y\">"},
		{"an end tag whose quoted junk holds a greater-than", `</em a=">">x`},
		{"an end tag with a vertical tab in its name", "</em\x0Bb\">\">x"},
		{"demo seeder paragraphs", "<p>We drove up to the lake &amp; stayed late.</p><p>Second paragraph.</p>"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got, ok := StoredMemory(c.content); !ok || got.String() != c.content {
				t.Errorf("StoredMemory(%q) = %q, %v; want it unchanged", c.content, got.String(), ok)
			}
		})
	}
}

func TestStoredContentCheck_StoredContentCheckForMemories_RejectsAnythingElse(t *testing.T) {
	for _, c := range []struct{ name, content string }{
		{"a script tag", "<script>alert(1)</script>"},
		{"an onerror attribute", "<img src=x onerror=alert(1)>"},
		{"a javascript href", `<a href="javascript:alert(1)">x</a>`},
		{"an extra attribute", `<a href="https://e.com" onclick="x">x</a>`},
		{"single quotes", "<a href='https://e.com'>x</a>"},
		{"junk after a value", `<a href="https://e.com"x>`},
		{"two spaces", `<a  href="https://e.com">x</a>`},
		{"a less-than in a value", `<a href="https://e.com/"><">x</a>`},
		{"a bare ampersand in a value", `<a href="https://e.com/&">x</a>`},
		{"unknown attribute after repeats", `<a target="_blank" target="_blank" rel="a" rel="b" href="https://e.com" href="https://f.com" x="">`},
		{"a space before the bracket", "<strong >x</strong>"},
		{"a capitalised start tag", "<Strong>x</strong>"},
		{"a paragraph with a class", `<p class="x">y</p>`},
		{"an upper-case paragraph", "<P>y</p>"},
		{"a heading", "<h1>x</h1>"},
		{"a comment", "<!-- x -->"},
		{"a doctype", "<!doctype html>"},
		{"a processing instruction", "<?php echo 1 ?>"},
		{"an end tag not allowed", "</div>"},
		{"a NUL in an end tag", "</strong\x00>"},
		{"an end tag whose double quote is still open at the end", `</em a"=">x`},
		{"an end tag whose single quote is still open at the end", "</strong a'='>x"},
		{"an end tag whose quote opens after spaces round the equals sign", `</a x = "> y`},
		{"an unclosed end tag", "</strong"},
		{"an unclosed start tag", "<strong"},
		{"a NUL in text", "a\x00b"},
		{"a space after a self-closing slash", "<br/ >"},
		{"an svg onload", "<svg/onload=alert(1)>"},
		{"invalid UTF-8 in a value", "<a href=\"https://e.com\" rel=\"\xff\">x</a>"},
		{"a surrogate in a value", "<a href=\"https://e.com\" rel=\"\xed\xa0\x80\">x</a>"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got, ok := StoredMemory(c.content); ok || got != Escape(c.content) {
				t.Errorf("StoredMemory(%q) = %q, %v; want it rejected and escaped", c.content, got.String(), ok)
			}
		})
	}
}

// Go's sanitizer writes what PHP's wrote for every input, and both checks
// give PHP's verdicts on it: the memory check accepts it, and PHP's browser
// keeps the markup after it.
func TestStoredContentCheck_StoredContentCheckForMemories_AcceptsEverythingTheSanitizerWrites(t *testing.T) {
	g := loadStoredCheck(t)
	m := &mismatches{t: t, label: "sanitizer"}
	checked := 0
	for i, r := range g.Sanitizer.rows(t, 2, 3) {
		at := fmt.Sprintf("row %d", i)
		in, want := r.strs[0], r.strs[1]
		out, ok := Memory(in.s)
		m.check(at, in.s, orNull(out.String(), ok), want.orNull())
		if want.null {
			continue
		}
		checked++
		memory, clipping, keeps := flag(t, at, r.flags[0]), flag(t, at, r.flags[1]), flag(t, at, r.flags[2])
		if !memory || !keeps {
			t.Fatalf("%s: PHP's own test fails on sanitize(%s)", at, short(in.s))
		}
		if got, ok := StoredMemory(want.s); !ok || got.String() != want.s {
			m.check(at+" memory check", want.s, "rejected", "accepted")
		}
		if _, ok := StoredClipping(want.s); ok != clipping {
			m.check(at+" clipping check", want.s, fmt.Sprint(ok), fmt.Sprint(clipping))
		}
	}
	m.done()
	if checked <= 2000 {
		t.Errorf("only %d sanitizer outputs checked; the PHP test wants more than 2000", checked)
	}
}

func TestStoredContentCheck_StoredContentCheckForWebClippings_AcceptsTheShapesTheExtractorProduces(t *testing.T) {
	for _, c := range []struct{ name, content string }{
		{"structural tags", "<h1>t</h1><p>a</p><UL><li>x</li></UL><br/><blockquote>q</blockquote>"},
		{"a self-closed heading", "<H6/>"},
		{"an end tag with junk", "</p junk>"},
		{"an end tag whose quoted junk holds a greater-than", `<p>a</p a=">">b`},
		{"text with entities left decoded", "<p>a < b & c</p>"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got, ok := StoredClipping(c.content); !ok || got.String() != c.content {
				t.Errorf("StoredClipping(%q) = %q, %v; want it unchanged", c.content, got.String(), ok)
			}
		})
	}
}

func TestStoredContentCheck_StoredContentCheckForWebClippings_RejectsAnythingElse(t *testing.T) {
	for _, c := range []struct{ name, content string }{
		{"an attribute", `<p class="x">`},
		{"a link", "<a>x</a>"},
		{"a memory-only tag", "<strong>x</strong>"},
		{"a script tag", "<script>"},
		{"a space before the bracket", "<p >"},
		{"an onerror attribute", "<img src=x onerror=alert(1)>"},
		{"a NUL in a tag", "<p\x00>"},
		{"an end tag whose quote is still open at the end", `<p>Intro</p></p a"=">more`},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got, ok := StoredClipping(c.content); ok || got != Escape(c.content) {
				t.Errorf("StoredClipping(%q) = %q, %v; want it rejected and escaped", c.content, got.String(), ok)
			}
		})
	}
}

// Go's extractor writes what PHP's wrote for every page, and both checks
// give PHP's verdicts on it: the clipping check accepts it, and PHP's
// browser keeps the markup after it.
func TestStoredContentCheck_StoredContentCheckForWebClippings_AcceptsEverythingTheExtractorWrites(t *testing.T) {
	g := loadStoredCheck(t)
	m := &mismatches{t: t, label: "extractor"}
	checked := 0
	for i, r := range g.Extractor.rows(t, 2, 3) {
		at := fmt.Sprintf("row %d", i)
		page, want := r.strs[0], r.strs[1]
		_, content, ok := Extract([]byte(page.s))
		m.check(at, page.s, orNull(content.String(), ok), want.orNull())
		if want.null {
			continue
		}
		checked++
		memory, clipping, keeps := flag(t, at, r.flags[0]), flag(t, at, r.flags[1]), flag(t, at, r.flags[2])
		if !clipping || !keeps {
			t.Fatalf("%s: PHP's own test fails on the extractor output for %s", at, short(page.s))
		}
		if got, ok := StoredClipping(want.s); !ok || got.String() != want.s {
			m.check(at+" clipping check", want.s, "rejected", "accepted")
		}
		if _, ok := StoredMemory(want.s); ok != memory {
			m.check(at+" memory check", want.s, fmt.Sprint(ok), fmt.Sprint(memory))
		}
	}
	m.done()
	if checked <= 300 {
		t.Errorf("only %d extractor outputs checked; the PHP test wants more than 300", checked)
	}
}

func TestStoredContentCheck_StoredContentCheckAgainstABrowser_HasTheWritersKeepOnlyTheNameOfAnEndTag(t *testing.T) {
	const (
		input = `</em a"=">x</strong junk>`
		page  = `<body><p>Intro</p></p a"=">more</body>`
	)
	if got, ok := Memory(input); !ok || got.String() != "</em>x</strong>" {
		t.Errorf("Memory(%q) = %q, %v", input, got.String(), ok)
	}
	if _, got, ok := Extract([]byte(page)); !ok || got.String() != "<p>Intro</p></p>more" {
		t.Errorf("Extract(%q) content = %q, %v", page, got.String(), ok)
	}

	g := loadStoredCheck(t)
	for _, c := range []struct {
		name string
		pair [2]gstr
		in   string
		want string
	}{
		{"sanitizer", g.EndTagNames.Sanitizer, input, "</em>x</strong>"},
		{"extractor", g.EndTagNames.Extractor, page, "<p>Intro</p></p>more"},
	} {
		if c.pair[0].s != c.in || c.pair[1].s != c.want {
			t.Errorf("golden %s pair is %q -> %q; the PHP test asserts %q -> %q", c.name, c.pair[0].s, c.pair[1].s, c.in, c.want)
		}
	}
}

// Each check gives PHP's verdict on every input, and accepts only content
// after which PHP's browser still finds the page's markup.
func TestStoredContentCheck_StoredContentCheckAgainstABrowser_NeverAcceptsContentThatSwallowsTheMarkupAfterIt(t *testing.T) {
	g := loadStoredCheck(t)
	rows := g.Browser.rows(t, 1, 3)
	for _, c := range []struct {
		name   string
		check  func(string) (HTML, bool)
		column int
	}{
		{"('passesStoredMemoryCheck')", StoredMemory, 0},
		{"('passesStoredClippingCheck')", StoredClipping, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := &mismatches{t: t, label: c.name}
			passed := 0
			for i, r := range rows {
				at := fmt.Sprintf("row %d", i)
				in := r.strs[0].s
				want, keeps := flag(t, at, r.flags[c.column]), flag(t, at, r.flags[2])
				_, got := c.check(in)
				m.check(at, in, fmt.Sprint(got), fmt.Sprint(want))
				if !got {
					continue
				}
				passed++
				if !keeps {
					t.Errorf("%s: the check accepts %s, after which PHP's browser loses the page markup", at, short(in))
				}
			}
			m.done()
			if passed <= 200 {
				t.Errorf("only %d inputs passed; the PHP test wants more than 200", passed)
			}
		})
	}
}
