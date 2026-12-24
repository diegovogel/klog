package parity

import (
	"fmt"
	"html"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The page comparison's reading of a page (import_test.go): one line per node,
// so two renderings of one page can be compared as text. It reads the
// well-formed HTML the two apps' templates write; it is not an HTML5 parser.
//
// What it does not see, on purpose: comments (html/template removes them),
// the order of attributes, the amount of white space outside pre and
// textarea, "<br />" against "<br>", and what normalizeValue replaces.

var (
	assetPathRE = regexp.MustCompile(`/assets/[0-9a-f]{16}/`)
	spaceRE     = regexp.MustCompile(`[ \t\r\n\f]+`)
)

// normalizeValue replaces what differs between two instances by nature: the
// origin PHP writes into its absolute URLs (Go writes paths) and the asset
// version.
func normalizeValue(v string, origins []string) string {
	for _, o := range origins {
		// PHP writes an address into a script with its slashes escaped.
		if escaped := strings.ReplaceAll(o, "/", `\/`); strings.Contains(v, escaped) {
			v = strings.ReplaceAll(strings.ReplaceAll(v, escaped, ""), `\/`, "/")
		}
		v = strings.ReplaceAll(v, o+"/", "/")
		v = strings.ReplaceAll(v, o, "/")
	}
	return assetPathRE.ReplaceAllString(v, "/assets/V/")
}

func isLetter(c byte) bool { return c|0x20 >= 'a' && c|0x20 <= 'z' }

// domLines is the page as lines: a start tag with its attributes sorted and
// decoded, an end tag, or a quoted run of text. origins are the instance's
// URLs, longest first.
func domLines(page string, origins ...string) []string {
	var out []string
	pre := 0
	text := func(s string, keep bool) {
		s = html.UnescapeString(s)
		if !keep {
			s = spaceRE.ReplaceAllString(s, " ")
		}
		if s = normalizeValue(s, origins); s != "" {
			out = append(out, fmt.Sprintf("%q", s))
		}
	}
	for i := 0; i < len(page); {
		if page[i] != '<' || i+1 >= len(page) || !(isLetter(page[i+1]) || page[i+1] == '/' || page[i+1] == '!') {
			end := i + 1
			for end < len(page) && !(page[end] == '<' && end+1 < len(page) && (isLetter(page[end+1]) || page[end+1] == '/' || page[end+1] == '!')) {
				end++
			}
			text(page[i:end], pre > 0)
			i = end
			continue
		}
		if strings.HasPrefix(page[i:], "<!--") {
			end := strings.Index(page[i:], "-->")
			if end < 0 {
				break
			}
			i += end + 3
			continue
		}
		if page[i+1] == '!' || page[i+1] == '/' {
			end := strings.IndexByte(page[i:], '>')
			if end < 0 {
				break
			}
			tag := strings.ToLower(strings.Join(strings.Fields(page[i:i+end+1]), " "))
			if tag == "</pre>" && pre > 0 {
				pre--
			}
			out = append(out, tag)
			i += end + 1
			continue
		}
		name, attrs, end := startTag(page, i)
		i = end
		var b strings.Builder
		b.WriteString("<" + name)
		slices.SortStableFunc(attrs, func(x, y [2]string) int { return strings.Compare(x[0], y[0]) })
		csrf := slices.Contains(attrs, [2]string{"name", "_token"}) || slices.Contains(attrs, [2]string{"name", "csrf-token"})
		for _, a := range attrs {
			value := normalizeValue(a[1], origins)
			switch {
			case csrf && (a[0] == "value" || a[0] == "content") && len(a[1]) == 40:
				value = "TOKEN"
			case a[0] == "class":
				value = strings.Join(strings.Fields(value), " ")
			}
			fmt.Fprintf(&b, " %s=%q", a[0], value)
		}
		out = append(out, b.String()+">")
		switch name {
		case "pre":
			pre++
			// HTML drops a newline straight after the start tag.
			if strings.HasPrefix(page[i:], "\n") {
				i++
			}
		case "script", "style", "textarea", "title":
			stop := strings.Index(strings.ToLower(page[i:]), "</"+name)
			if stop < 0 {
				stop = len(page) - i
			}
			body := page[i : i+stop]
			if name == "textarea" {
				body = strings.TrimPrefix(body, "\n")
			}
			text(body, name == "textarea")
			i += stop
		}
	}
	return out
}

// startTag reads the start tag at page[i] and returns its name, its attributes
// decoded and where it ends.
func startTag(page string, i int) (string, [][2]string, int) {
	j := i + 1
	upTo := func(stop string) string {
		start := j
		for j < len(page) && !strings.ContainsRune(stop, rune(page[j])) {
			j++
		}
		return page[start:j]
	}
	skip := func() {
		for j < len(page) && strings.ContainsRune(" \t\r\n\f", rune(page[j])) {
			j++
		}
	}
	name := strings.ToLower(upTo(" \t\r\n\f/>"))
	var attrs [][2]string
	for {
		skip()
		if j >= len(page) {
			return name, attrs, j
		}
		switch page[j] {
		case '>':
			return name, attrs, j + 1
		case '/':
			j++
			continue
		}
		key := strings.ToLower(page[j : j+1])
		j++
		key += strings.ToLower(upTo(" \t\r\n\f=/>"))
		skip()
		value := ""
		if j < len(page) && page[j] == '=' {
			j++
			skip()
			if j < len(page) && (page[j] == '"' || page[j] == '\'') {
				quote := string(page[j])
				j++
				value = upTo(quote)
				j++
			} else {
				value = upTo(" \t\r\n\f>")
			}
		}
		attrs = append(attrs, [2]string{key, html.UnescapeString(value)})
	}
}

// hunk is one place where two pages differ: the PHP lines, the Go lines in
// their place, and the line both had just before.
type hunk struct {
	after    string
	php, go_ []string
}

// diffLines is the hunks between two pages, from a longest common subsequence.
func diffLines(a, b []string) []hunk {
	head := 0
	for head < len(a) && head < len(b) && a[head] == b[head] {
		head++
	}
	tail := 0
	for tail < len(a)-head && tail < len(b)-head && a[len(a)-1-tail] == b[len(b)-1-tail] {
		tail++
	}
	x, y := a[head:len(a)-tail], b[head:len(b)-tail]
	common := make([][]int32, len(x)+1)
	for i := range common {
		common[i] = make([]int32, len(y)+1)
	}
	for i := len(x) - 1; i >= 0; i-- {
		for j := len(y) - 1; j >= 0; j-- {
			if x[i] == y[j] {
				common[i][j] = common[i+1][j+1] + 1
			} else {
				common[i][j] = max(common[i+1][j], common[i][j+1])
			}
		}
	}
	var out []hunk
	after := ""
	if head > 0 {
		after = a[head-1]
	}
	var cur *hunk
	for i, j := 0, 0; i < len(x) || j < len(y); {
		if i < len(x) && j < len(y) && x[i] == y[j] {
			after, cur = x[i], nil
			i, j = i+1, j+1
			continue
		}
		if cur == nil {
			out = append(out, hunk{after: after})
			cur = &out[len(out)-1]
		}
		if j == len(y) || i < len(x) && common[i+1][j] >= common[i][j+1] {
			cur.php = append(cur.php, x[i])
			i++
		} else {
			cur.go_ = append(cur.go_, y[j])
			j++
		}
	}
	return out
}

func (h hunk) String() string {
	var b strings.Builder
	b.WriteString("  after " + h.after + "\n")
	for _, l := range h.php {
		b.WriteString("- " + l + "\n")
	}
	for _, l := range h.go_ {
		b.WriteString("+ " + l + "\n")
	}
	return b.String()
}

// allowedDifference is one entry of testdata/page_differences.txt.
type allowedDifference struct {
	number   string // PD<n>, a planned difference of go-port.md, or D<n> of the register
	pages    *regexp.Regexp
	reason   string
	php, go_ []string
	used     bool
}

// parseAllowed reads the entries: "== NUMBER PAGE-REGEXP", the reason on the
// next lines, then "- " lines only PHP writes and "+ " lines only Go writes.
// "#" starts a comment line.
func parseAllowed(file string) ([]*allowedDifference, error) {
	var out []*allowedDifference
	for n, line := range strings.Split(file, "\n") {
		var last *allowedDifference
		if len(out) > 0 {
			last = out[len(out)-1]
		}
		switch {
		case line == "" || strings.HasPrefix(line, "#"):
		case strings.HasPrefix(line, "== "):
			number, pages, _ := strings.Cut(line[3:], " ")
			if !regexp.MustCompile(`^(PD|D)[0-9]+$`).MatchString(number) || pages == "" {
				return nil, fmt.Errorf("line %d: want \"== PD<n>|D<n> PAGE-REGEXP\", got %q", n+1, line)
			}
			re, err := regexp.Compile(pages)
			if err != nil {
				return nil, fmt.Errorf("line %d: %v", n+1, err)
			}
			out = append(out, &allowedDifference{number: number, pages: re})
		case last == nil:
			return nil, fmt.Errorf("line %d: text before the first entry", n+1)
		case strings.HasPrefix(line, "- "):
			last.php = append(last.php, line[2:])
		case strings.HasPrefix(line, "+ "):
			last.go_ = append(last.go_, line[2:])
		default:
			last.reason += line + " "
		}
	}
	for _, a := range out {
		if a.reason == "" || len(a.php)+len(a.go_) == 0 {
			return nil, fmt.Errorf("the entry %s %s has no reason or no lines", a.number, a.pages)
		}
	}
	return out, nil
}

// allow reports whether an entry covers the hunk on the page, and marks it.
func allow(entries []*allowedDifference, page string, h hunk) bool {
	for _, a := range entries {
		if a.pages.MatchString(page) && slices.Equal(a.php, h.php) && slices.Equal(a.go_, h.go_) {
			a.used = true
			return true
		}
	}
	return false
}

// The page comparison can fail: each difference it is meant to see makes a
// hunk, what it is meant to overlook makes none, and an entry covers exactly
// its own lines on its own pages.
func TestImport_PageComparisonSeesDifferences(t *testing.T) {
	const php = `<!DOCTYPE html><html><head><meta name="csrf-token" content="` + "0123456789012345678901234567890123456789" + `">
		<link href="http://127.0.0.1:9/assets/0123456789abcdef/css/app.css" rel="stylesheet"></head>
		<body><!-- a comment --><a  class=" b  a " href="http://127.0.0.1:9">Home &amp; more</a>
		<input type="date" name="d" required><br /><pre>
one
  two</pre><textarea>  kept  </textarea><script>fetch("http:\/\/127.0.0.1:9\/x")</script></body></html>`
	same := func(old, repl string) []hunk {
		t.Helper()
		if !strings.Contains(php, old) {
			t.Fatalf("the page has no %q", old)
		}
		return diffLines(domLines(php, "http://127.0.0.1:9"), domLines(strings.Replace(php, old, repl, 1), "http://127.0.0.1:9"))
	}
	for old, repl := range map[string]string{
		`href="http://127.0.0.1:9"`:                `href="/"`,
		`"http:\/\/127.0.0.1:9\/x"`:                `"/x"`,
		`/assets/0123456789abcdef/`:                `/assets/fedcba9876543210/`,
		`<!-- a comment -->`:                       ``,
		`class=" b  a " href="http://127.0.0.1:9"`: `href="http://127.0.0.1:9" class="b a"`,
		`<br />`: `<br>`,
		"<body>": "<body>",
		`0123456789012345678901234567890123456789`:        `abcdefghijabcdefghijabcdefghijabcdefghij`,
		"<input type=\"date\" name=\"d\" required><br />": `<input name="d" required="" type="date"><br/>`,
		"Home &amp; more</a>\n\t\t<input":                 "Home &#38; more</a> <input",
	} {
		if got := same(old, repl); len(got) != 0 {
			t.Errorf("%q to %q is a difference: %v", old, repl, got)
		}
	}
	for old, repl := range map[string]string{
		"Home &amp; more":             "Home and more",
		`" b  a "`:                    `"b"`,
		` required`:                   ``,
		"  two</pre>":                 " two</pre>",
		"  kept  ":                    "kept",
		"<br />":                      "",
		`</a>`:                        `</a><span></span>`,
		`type="date"`:                 `type="text"`,
		"href=\"http://127.0.0.1:9\"": `href="/search"`,
		`\/x")`:                       `\/y")`,
	} {
		if got := same(old, repl); len(got) == 0 {
			t.Errorf("%q to %q went unseen", old, repl)
		}
	}

	entries, err := parseAllowed("# c\n== PD1 ^one$\nwhy\n- <b>\n+ <i>\n")
	if err != nil {
		t.Fatal(err)
	}
	h := hunk{php: []string{"<b>"}, go_: []string{"<i>"}}
	for page, want := range map[string]bool{"one": true, "two": false} {
		if got := allow(entries, page, h); got != want {
			t.Errorf("allow(%s) = %v", page, got)
		}
	}
	if allow(entries, "one", hunk{php: h.php, go_: []string{"<i>", "<i>"}}) {
		t.Error("an entry covered more than its lines")
	}
	for _, bad := range []string{"== X1 a\nwhy\n- a", "== PD1 a\n- a", "== PD1 a\nwhy", "why", "== PD1 (\nwhy\n- a"} {
		if _, err := parseAllowed(bad); err == nil {
			t.Errorf("parseAllowed(%q) passed", bad)
		}
	}
}

// Every entry's number is a planned difference or a register row.
func TestImport_PageDifferencesAreNumbered(t *testing.T) {
	doc := repoFile(t, "docs/plans/go-port-architecture.md")
	plan := repoFile(t, "docs/plans/go-port.md")
	_, planned, _ := strings.Cut(plan, "\n## Planned differences")
	planned, _, _ = strings.Cut(planned, "\n## ")
	for _, a := range pageDifferences(t) {
		if n, ok := strings.CutPrefix(a.number, "PD"); ok {
			if !strings.Contains(planned, "\n"+n+". ") {
				t.Errorf("%s: go-port.md has no planned difference %s", a.number, n)
			}
		} else if !strings.Contains(doc, "\n| "+a.number+" |") {
			t.Errorf("%s: no register row", a.number)
		}
	}
}

func pageDifferences(t *testing.T) []*allowedDifference {
	t.Helper()
	b, err := os.ReadFile("testdata/page_differences.txt")
	if err != nil {
		t.Fatal(err)
	}
	entries, err := parseAllowed(string(b))
	if err != nil {
		t.Fatalf("testdata/page_differences.txt: %v", err)
	}
	return entries
}
