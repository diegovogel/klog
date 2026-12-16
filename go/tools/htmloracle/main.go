// htmloracle parses every memory and clipping body the PHP writers produced
// for the goldens (testdata/golden/sanitizer.json and extractor.json) the way
// a browser does, with golang.org/x/net/html's HTML5 fragment algorithm in a
// <div> context (memory-card.blade.php prints both inside one), and fails if
// any of them yields an element, attribute or URL a browser could act on.
//
// The sanitize package's golden tests hold the Go port to those same bytes,
// so this judges the Go output too. It is its own module so that x/net never
// enters the app's module graph. Run from go/:
//
//	cd tools/htmloracle && go run . ../../testdata/golden
package main

import (
	"bytes"
	"compress/flate"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

type policy struct {
	name     string
	elements map[string]bool
	attrs    map[string]map[string]bool
}

var memoryPolicy = policy{
	name:     "memory",
	elements: map[string]bool{"strong": true, "em": true, "a": true, "br": true},
	attrs:    map[string]map[string]bool{"a": {"href": true, "target": true, "rel": true}},
}

var clippingPolicy = policy{
	name: "clipping",
	elements: map[string]bool{"h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true, "p": true,
		"ul": true, "ol": true, "li": true, "br": true, "blockquote": true},
	attrs: map[string]map[string]bool{},
}

const (
	dangerous  = "DANGEROUS"
	unexpected = "unexpected"
	unverified = "unverified"
)

var urlAttrs = map[string]bool{"href": true, "src": true, "action": true, "formaction": true, "data": true,
	"background": true, "poster": true, "srcdoc": true, "ping": true, "cite": true, "xlink:href": true, "srcset": true}

// urlKind classifies a URL the way a browser resolves it: absolute http(s),
// relative (stays on the Klog origin), or any other scheme.
func urlKind(v string) string {
	v = strings.Map(func(r rune) rune {
		if r == '\t' || r == '\n' || r == '\r' {
			return -1
		}
		return r
	}, v)
	v = strings.ToLower(strings.TrimLeftFunc(v, func(r rune) bool { return r <= 0x20 }))
	if strings.HasPrefix(v, "http://") || strings.HasPrefix(v, "https://") {
		return "http"
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		if c == ':' && i > 0 {
			return "scheme"
		}
		if !(c >= 'a' && c <= 'z') && !(i > 0 && (c >= '0' && c <= '9' || c == '+' || c == '-' || c == '.')) {
			break
		}
	}
	return "relative"
}

func check(out string, pol policy) map[[2]string]bool {
	found := map[[2]string]bool{}
	if !keepsFollowingMarkup(out) {
		found[[2]string{dangerous, "swallows the page markup after the content"}] = true
	}
	ctx := &html.Node{Type: html.ElementNode, Data: "div", DataAtom: atom.Div}
	nodes, err := html.ParseFragment(strings.NewReader(out), ctx)
	if err != nil {
		// x/net/html refuses more than 512 open elements. The tokenizer has no
		// depth limit and yields every tag the tree builder would see, so it
		// judges the same names and attributes (without namespaces, but svg
		// and math are disallowed elements either way).
		found[[2]string{unexpected, "judged by the tokenizer: " + err.Error()}] = true
		tokenCheck(out, pol, found)
		return found
	}
	var walk func(n *html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			judge(n.Data, n.DataAtom, n.Namespace, n.Attr, pol, found)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	for _, n := range nodes {
		walk(n)
	}
	return found
}

// keepsFollowingMarkup reports whether a tokenizer, given the content and
// then the markup the card prints after it, still yields that markup as a
// tag of its own: an end tag whose quoted junk is open at the end of the
// content would carry it off (D26).
func keepsFollowingMarkup(out string) bool {
	const after = `<p id="after-content">`
	z := html.NewTokenizer(strings.NewReader(out + after))
	var last string
	for z.Next() != html.ErrorToken {
		last = string(z.Raw())
	}
	return last == after
}

// tokenCheck judges every start tag the tokenizer yields. A tokenizer error
// other than the end of input is no verdict, and fails the run.
func tokenCheck(out string, pol policy, found map[[2]string]bool) {
	z := html.NewTokenizer(strings.NewReader(out))
	for {
		switch z.Next() {
		case html.ErrorToken:
			if err := z.Err(); err != io.EOF {
				found[[2]string{unverified, "tokenizer gave up: " + err.Error()}] = true
			}
			return
		case html.StartTagToken, html.SelfClosingTagToken:
			t := z.Token()
			judge(t.Data, t.DataAtom, "", t.Attr, pol, found)
		}
	}
}

func judge(name string, a atom.Atom, namespace string, attrs []html.Attribute, pol policy, found map[[2]string]bool) {
	switch {
	case namespace != "":
		found[[2]string{dangerous, "foreign element <" + namespace + ":" + name + ">"}] = true
	case pol.elements[name]:
	case a != 0:
		found[[2]string{dangerous, "disallowed element <" + name + ">"}] = true
	default:
		found[[2]string{unexpected, "unknown element name (inert)"}] = true
	}
	for _, at := range attrs {
		key := strings.ToLower(at.Key)
		switch {
		case strings.HasPrefix(key, "on"):
			found[[2]string{dangerous, "event handler " + key + " on <" + name + ">"}] = true
		case key == "style":
			found[[2]string{dangerous, "style on <" + name + ">"}] = true
		case urlAttrs[key] && urlKind(at.Val) == "scheme":
			found[[2]string{dangerous, "non-http(s) scheme in " + key + " on <" + name + ">"}] = true
		case urlAttrs[key] && !pol.attrs[name][key]:
			found[[2]string{dangerous, "URL attribute " + key + " on <" + name + ">"}] = true
		case urlAttrs[key] && urlKind(at.Val) == "relative":
			found[[2]string{unexpected, "relative URL in " + key + " on <" + name + ">"}] = true
		case pol.attrs[name][key]:
		default:
			found[[2]string{unexpected, "attribute " + key + " on <" + name + ">"}] = true
		}
	}
}

// gstr decodes one golden string (go/tools/golden/php/lib.php).
type gstr struct {
	s    string
	null bool
}

func (g *gstr) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		g.null = true
		return nil
	}
	if len(b) > 0 && b[0] == '"' {
		return json.Unmarshal(b, &g.s)
	}
	var o struct {
		B64     *string `json:"b64"`
		Deflate *string `json:"deflate"`
	}
	if err := json.Unmarshal(b, &o); err != nil {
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
		g.s = string(raw)
		return err
	}
	return fmt.Errorf("unknown golden string %s", b)
}

// outputs reads one golden and returns the non-null outputs at column col of
// the seeded sets and under key in the hand cases.
func outputs(dir, file, key string, col int) ([]string, error) {
	raw, err := os.ReadFile(filepath.Join(dir, file))
	if err != nil {
		return nil, err
	}
	var g struct {
		Data struct {
			Cases      []map[string]gstr `json:"cases"`
			FuzzWide   [][]gstr          `json:"fuzz_wide"`
			FuzzNarrow [][]gstr          `json:"fuzz_narrow"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &g); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	var outs []string
	for _, c := range g.Data.Cases {
		if v, ok := c[key]; ok && !v.null {
			outs = append(outs, v.s)
		}
	}
	for _, set := range [][][]gstr{g.Data.FuzzWide, g.Data.FuzzNarrow} {
		for _, row := range set {
			if !row[col].null {
				outs = append(outs, row[col].s)
			}
		}
	}
	return outs, nil
}

func main() {
	dir := "../../testdata/golden"
	if len(os.Args) > 1 {
		dir = os.Args[1]
	}
	runs := []struct {
		file, key string
		col       int
		pol       policy
	}{
		{"sanitizer.json", "out", 1, memoryPolicy},
		{"extractor.json", "content", 2, clippingPolicy},
	}
	failed := false
	for _, r := range runs {
		outs, err := outputs(dir, r.file, r.key, r.col)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		if len(outs) == 0 {
			fmt.Fprintf(os.Stderr, "%s: no outputs\n", r.file)
			os.Exit(2)
		}
		counts := map[[2]string]int{}
		example := map[[2]string]string{}
		for _, out := range outs {
			for f := range check(out, r.pol) {
				counts[f]++
				if _, ok := example[f]; !ok {
					example[f] = out
				}
			}
		}
		fmt.Printf("%s (%s policy): %d outputs\n", r.file, r.pol.name, len(outs))
		keys := make([][2]string, 0, len(counts))
		for f := range counts {
			keys = append(keys, f)
		}
		sort.Slice(keys, func(i, j int) bool { return keys[i][0]+keys[i][1] < keys[j][0]+keys[j][1] })
		for _, f := range keys {
			ex := example[f]
			if len(ex) > 200 {
				ex = ex[:200] + "..."
			}
			fmt.Printf("  %-10s %6d  %s  e.g. %q\n", f[0], counts[f], f[1], ex)
			if f[0] == dangerous || f[0] == unverified {
				failed = true
			}
		}
	}
	if failed {
		fmt.Println("FAIL: a browser could act on PHP's output, or an output could not be checked")
		os.Exit(1)
	}
	fmt.Println("ok: no dangerous or unverified findings")
}
