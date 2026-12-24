package sanitize

import (
	"html/template"
	"strings"
	"testing"
)

// Everything PHP's writers produced for the goldens must pass the read-path
// check unchanged: an escaped row would show a user their memory as markup.
func TestStored_AcceptsEveryGoldenOutput(t *testing.T) {
	t.Parallel()
	var s sanitizerGolden
	loadGolden(t, "sanitizer.json", &s)
	outs := []gstr{}
	for _, c := range s.Cases {
		outs = append(outs, c.Out)
	}
	for _, c := range append(s.FuzzWide, s.FuzzNarrow...) {
		outs = append(outs, c[1])
	}
	n := 0
	for _, o := range outs {
		if o.null {
			continue
		}
		n++
		if got, ok := StoredMemory(o.s); !ok || got.String() != o.s {
			t.Errorf("StoredMemory rejects sanitizer output %s", short(o.s))
		}
	}

	var e extractorGolden
	loadGolden(t, "extractor.json", &e)
	contents := []gstr{}
	for _, c := range e.Cases {
		contents = append(contents, c.Content)
	}
	for _, c := range append(e.FuzzWide, e.FuzzNarrow...) {
		contents = append(contents, c[2])
	}
	for _, o := range contents {
		if o.null {
			continue
		}
		n++
		if got, ok := StoredClipping(o.s); !ok || got.String() != o.s {
			t.Errorf("StoredClipping rejects extractor output %s", short(o.s))
		}
	}
	if n < 10000 {
		t.Errorf("only %d outputs checked", n)
	}
}

// DemoSeeder writes memory content as bare paragraphs, past the sanitizer.
func TestStoredMemory_AcceptsDemoSeederParagraphs(t *testing.T) {
	in := "<p>We drove up to the lake &amp; stayed late.</p><p>Second paragraph.</p>"
	if _, ok := StoredMemory(in); !ok {
		t.Errorf("rejected %q", in)
	}
}

func TestStoredMemory_RejectsAndEscapes(t *testing.T) {
	for _, in := range []string{
		"<script>alert(1)</script>",
		"<img src=x onerror=alert(1)>",
		"<a href=\"javascript:alert(1)\">x</a>",
		"<a href=\"https://e.com\" onclick=\"x\">x</a>",
		"<a href='https://e.com'>x</a>",
		"<a href=\"https://e.com\"x>",
		"<a  href=\"https://e.com\">x</a>",
		"<a href=\"https://e.com/\"><\">x</a>",
		"<a href=\"https://e.com/&\">x</a>",
		"<a target=\"_blank\" target=\"_blank\" rel=\"a\" rel=\"b\" href=\"https://e.com\" href=\"https://f.com\" x=\"\">",
		"<strong >x</strong>",
		"<Strong>x</strong>",
		"<p class=\"x\">y</p>",
		"<P>y</p>",
		"<h1>x</h1>",
		"<!-- x -->",
		"<!doctype html>",
		"<?php echo 1 ?>",
		"</div>",
		"</strong\x00>",
		"</strong",
		"<strong",
		"a\x00b",
		"<br/ >",
		"<svg/onload=alert(1)>",
		"<a href=\"https://e.com\" rel=\"\xff\">x</a>",
		// A quote after '=' in end-tag junk opens a value a browser ends
		// only at its closing quote, here past the end of the content.
		`</em a"=">x`,
		"</strong a'='>x",
		`</a x = "> y`,
	} {
		got, ok := StoredMemory(in)
		if ok {
			t.Errorf("StoredMemory accepted %q", in)
			continue
		}
		if !ok && got != Escape(in) {
			t.Errorf("StoredMemory(%q) = %q, want the escaped string", in, got.String())
		}
	}
}

func TestStoredMemory_AcceptedShapes(t *testing.T) {
	for _, in := range []string{
		"",
		"plain text & more",
		"a < b, 1 <\t2, ends with <",
		"<strong>b</strong><em>i</em><br>",
		"<STRONG/><Em/><a/><bR/>",
		"<a>x</a>",
		`<a href="">x</a>`,
		`<a href="https://e.com/?a=1&amp;b=&quot;2&quot;&#039;&lt;&gt;" target="_blank" rel="noopener noreferrer">x</a>`,
		`<a href="  HTTP://e.com">x</a>`,
		"</STRONG></em/></a junk here></br\t x=\"y\">",
		`</em a=">">x`,
		"</em\vb\">\">x", // a vertical tab is part of the tag name, so the quote opens nothing
		"<p>para</p>",
	} {
		if got, ok := StoredMemory(in); !ok || got.String() != in {
			t.Errorf("StoredMemory rejected %q", in)
		}
	}
}

func TestStoredClipping(t *testing.T) {
	for _, in := range []string{"<h1>t</h1><p>a</p><UL><li>x</li></UL><br/><blockquote>q</blockquote>", "<H6/>", "</p junk>", `<p>a</p a=">">b`} {
		if _, ok := StoredClipping(in); !ok {
			t.Errorf("StoredClipping rejected %q", in)
		}
	}
	for _, in := range []string{"<p class=\"x\">", "<a>x</a>", "<strong>x</strong>", "<script>", "<p >", "<img src=x>", "<p\x00>", `<p>Intro</p></p a"=">more`} {
		if got, ok := StoredClipping(in); ok || got != Escape(in) {
			t.Errorf("StoredClipping(%q) = %q, %v", in, got.String(), ok)
		}
	}
}

func TestHTML_Template(t *testing.T) {
	h, _ := Memory("<em>x</em> & y")
	if h.Template() != template.HTML("<em>x</em> & y") {
		t.Errorf("Template() = %q", h.Template())
	}
	var zero HTML
	if zero.String() != "" || zero.Template() != "" {
		t.Error("zero HTML is not empty")
	}
	if Escape("<b>").Template() != template.HTML("&lt;b&gt;") {
		t.Errorf("Escape(<b>) = %q", Escape("<b>").Template())
	}
}

// The check must accept a writer's output however it was produced, so build
// some from the sanitizer directly as well.
func TestStoredMemory_AcceptsSanitizedHandCases(t *testing.T) {
	for i, in := range []string{
		`<A HREF="https://e.com" TARGET="_top" onclick="x">y</A>`,
		`<strong class="a">b</strong><em/>`,
		`<a href="http://e.com/<x>">z</a>`,
		"<a href=\"https://e.com\"\n rel=\"x\">y</a>",
		strings.Repeat("<a href=\"https://e.com/é\">", 3),
		`</em a"=">x`,
	} {
		out, ok := Memory(in)
		if !ok {
			continue
		}
		if _, ok := StoredMemory(out.String()); !ok {
			t.Errorf("case %d: StoredMemory rejects Memory(%q) = %q", i, in, out.String())
		}
	}
}

// The writers keep only the name of an end tag, so no quote in its junk can
// run past the content (D26).
func TestWriters_DropEndTagJunk(t *testing.T) {
	if got, _ := Memory(`</em a"=">x`); got.String() != `</em>x` {
		t.Errorf("Memory = %q", got.String())
	}
	if _, got, _ := Extract([]byte(`<body><p>Intro</p></p a"=">more</body>`)); got.String() != `<p>Intro</p></p>more` {
		t.Errorf("Extract = %q", got.String())
	}
}

// Where the check's walk of an end tag and of a link could let a byte past.
func TestStored_Edges(t *testing.T) {
	rejected := []string{
		// A token is no longer than it is.
		"</em/><script>", "x</em/><script>", "</em junk><script>", "</em x><!--", "</em <",
		// A NUL, or a "<" not followed by whitespace, in an end tag's junk.
		"</em \x00>", "</em <x>", "</em <br>", "</em <x >",
		// An open quote carries the tag past the end of the content.
		`</em a="x>`, "</em a='x>",
		// Bytes a link's value never holds, its first included.
		`<a rel="<">`, `<a rel=">">`, `<a rel="'">`, `<a rel="&">`, "<a rel=\"a\x00\">",
	}
	// Each of HTML's whitespace characters ends an attribute name, an
	// unquoted value and the space before a value.
	for _, ws := range []string{" ", "\t", "\n", "\f", "\r"} {
		rejected = append(rejected, "</em"+ws+`a=">`, "</em a="+ws+`">`, "</em a=b"+ws+`c=">`, "</em a"+ws+`=">`)
	}
	for _, in := range rejected {
		if _, ok := StoredMemory(in); ok {
			t.Errorf("accepted %q", in)
		}
	}
	for _, in := range []string{`</em =">`, "</em a=>", "</em a=b>", "</em < >", "</em a=\"b\">"} {
		if _, ok := StoredMemory(in); !ok {
			t.Errorf("rejected %q", in)
		}
	}
}

func TestInRanges_Ends(t *testing.T) {
	ranges := [][2]rune{{10, 20}, {30, 30}}
	for r, want := range map[rune]bool{9: false, 10: true, 20: true, 21: false, 30: true, 31: false, 0x10FFFF: false} {
		if InRanges(r, ranges) != want {
			t.Errorf("InRanges(%d) != %v", r, want)
		}
	}
}

// A tag that nothing else follows is still found: its pattern must run.
func TestHasTagOpen_ALoneTag(t *testing.T) {
	for s, want := range map[string]bool{"<style": true, "a<STYLE>": true, "<p>x": false, "<": false, "": false} {
		if got := hasTagOpen(s, "style"); got != want {
			t.Errorf("%q: %v", s, got)
		}
	}
}
