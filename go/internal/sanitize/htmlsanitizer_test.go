package sanitize

import "testing"

// Ports of tests/Unit/HtmlSanitizerTest.php, one Go test per PHP test.

func sanitizes(t *testing.T, in, want string) {
	t.Helper()
	got, ok := Memory(in)
	if !ok || got.String() != want {
		t.Errorf("Memory(%q) = %q, %v; want %q", in, got.String(), ok, want)
	}
}

func sanitizesToNull(t *testing.T, in string) {
	t.Helper()
	if got, ok := Memory(in); ok {
		t.Errorf("Memory(%q) = %q; want PHP's null", in, got.String())
	}
}

// PHP's sanitize(null) has no Go counterpart: Memory takes a string, and an
// absent field reaches it as "". The golden pins PHP's null result.
func TestHtmlSanitizer_HtmlSanitizer_ReturnsNullForNullInput(t *testing.T) {
	var g sanitizerGolden
	loadGolden(t, "sanitizer.json", &g)
	if !g.NullInput.null {
		t.Fatalf("PHP's sanitize(null) is %q", g.NullInput.s)
	}
	sanitizesToNull(t, "")
}

func TestHtmlSanitizer_HtmlSanitizer_ReturnsNullForEmptyString(t *testing.T) {
	sanitizesToNull(t, "")
}

func TestHtmlSanitizer_HtmlSanitizer_ReturnsNullForWhitespaceOnlyInput(t *testing.T) {
	sanitizesToNull(t, "   ")
}

func TestHtmlSanitizer_HtmlSanitizer_PreservesAllowedTags(t *testing.T) {
	html := "<strong>bold</strong> and <em>italic</em>"
	sanitizes(t, html, html)
}

func TestHtmlSanitizer_HtmlSanitizer_PreservesLinksWithAllowedAttributes(t *testing.T) {
	html := `<a href="https://example.com" target="_blank" rel="noopener noreferrer">link</a>`
	sanitizes(t, html, html)
}

func TestHtmlSanitizer_HtmlSanitizer_PreservesBrTags(t *testing.T) {
	html := "line one<br>line two"
	sanitizes(t, html, html)
}

func TestHtmlSanitizer_HtmlSanitizer_StripsDisallowedTags(t *testing.T) {
	sanitizes(t, `<script>alert("xss")</script><strong>safe</strong>`, `alert("xss")<strong>safe</strong>`)
}

func TestHtmlSanitizer_HtmlSanitizer_StripsDisallowedAttributesFromAllowedTags(t *testing.T) {
	sanitizes(t, `<strong onclick="alert(1)">bold</strong>`, "<strong>bold</strong>")
}

func TestHtmlSanitizer_HtmlSanitizer_StripsDisallowedAttributesFromLinks(t *testing.T) {
	sanitizes(t, `<a href="https://example.com" onclick="alert(1)" class="bad">link</a>`, `<a href="https://example.com">link</a>`)
}

func TestHtmlSanitizer_HtmlSanitizer_BlocksJavascriptURLsInHref(t *testing.T) {
	sanitizes(t, `<a href="javascript:alert(1)">click me</a>`, "<a>click me</a>")
}

func TestHtmlSanitizer_HtmlSanitizer_BlocksJavascriptURLsWithWhitespace(t *testing.T) {
	sanitizes(t, `<a href="  javascript:alert(1)">click me</a>`, "<a>click me</a>")
}

func TestHtmlSanitizer_HtmlSanitizer_PreservesPlainText(t *testing.T) {
	sanitizes(t, "just some text", "just some text")
}

func TestHtmlSanitizer_HtmlSanitizer_StripsImgTags(t *testing.T) {
	sanitizes(t, `<img src="x" onerror="alert(1)">text`, "text")
}

func TestHtmlSanitizer_HtmlSanitizer_StripsDivAndSpanTagsButKeepsContent(t *testing.T) {
	sanitizes(t, "<div><span>hello</span></div>", "hello")
}

func TestHtmlSanitizer_HtmlSanitizer_BlocksDataURLsInHref(t *testing.T) {
	sanitizes(t, `<a href="data:text/html,<script>alert(1)</script>">click me</a>`, "<a>click me</a>")
}

func TestHtmlSanitizer_HtmlSanitizer_BlocksVbscriptURLsInHref(t *testing.T) {
	sanitizes(t, `<a href="vbscript:MsgBox(1)">click me</a>`, "<a>click me</a>")
}

func TestHtmlSanitizer_HtmlSanitizer_PreservesHttpURLsInHref(t *testing.T) {
	html := `<a href="http://example.com">link</a>`
	sanitizes(t, html, html)
}

func TestHtmlSanitizer_HtmlSanitizer_PreservesHttpsURLsInHref(t *testing.T) {
	html := `<a href="https://example.com">link</a>`
	sanitizes(t, html, html)
}
