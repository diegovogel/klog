package web

import (
	"encoding/json"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/diegovogel/klog/internal/validate"
	"github.com/diegovogel/klog/internal/web/templates"
)

// paginationGolden is testdata/golden/pagination.json: GET /?page=... for
// totals of 0 to 141 memories, as PHP answered it.
type paginationGolden struct {
	PerPage int `json:"per_page"`
	Cases   []struct {
		Total       int
		Page        json.RawMessage
		Status      int
		IDs         []int64 `json:"ids"`
		CurrentPage int     `json:"current_page"`
		HasPages    bool    `json:"has_pages"`
		Links       string
		EmptyState  bool `json:"empty_state"`
		Exception   string
	}
}

func readPaginationGolden(t *testing.T) paginationGolden {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "testdata", "golden", "pagination.json"))
	if err != nil {
		t.Fatal(err)
	}
	var file struct{ Data paginationGolden }
	if err := json.Unmarshal(b, &file); err != nil {
		t.Fatal(err)
	}
	if file.Data.PerPage != 10 || len(file.Data.Cases) == 0 {
		t.Fatalf("pagination.json: per_page %d, %d cases", file.Data.PerPage, len(file.Data.Cases))
	}
	return file.Data
}

// pageQuery is the query string the golden script sent for a page input:
// page=V for a string, page[]=V for a list.
func pageQuery(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return "page=" + url.QueryEscape(s)
	}
	var list []string
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatalf("page input %s", raw)
	}
	q := url.Values{"page[]": list}
	return q.Encode()
}

var (
	spaceAfterTag  = regexp.MustCompile(`>\s+`)
	spaceBeforeTag = regexp.MustCompile(`\s+<`)
	spaceRun       = regexp.MustCompile(`\s+`)
)

// normalizeLinks makes Blade's and Go's links() output comparable: the
// whitespace Blade's indentation leaves between and around tags is
// dropped, other runs become one space, and PHP's absolute page URLs
// (http://localhost?page=N) become Go's paths (/?page=N).
func normalizeLinks(s string) string {
	s = strings.ReplaceAll(s, "http://localhost?page=", "/?page=")
	s = spaceAfterTag.ReplaceAllString(s, ">")
	s = spaceBeforeTag.ReplaceAllString(s, "<")
	return strings.TrimSpace(spaceRun.ReplaceAllString(s, " "))
}

// TestPagination_Golden: for every case of pagination.json, the current
// page resolved from the input, hasPages(), and the HTML of links() (the
// tailwind view) equal PHP's. A case PHP answered with a 500 is a page
// whose offset overflows int64 (D66), which store.FeedPage refuses.
func TestPagination_Golden(t *testing.T) {
	g := readPaginationGolden(t)
	views, err := NewViews(templates.FS, (&Server{}).funcs())
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range g.Cases {
		in, err := validate.ParseSymfonyQuery(pageQuery(t, c.Page), validate.DefaultLimits)
		if err != nil {
			t.Fatal(err)
		}
		page := currentPage(in)
		if c.Status == 500 {
			if c.Total == 0 || int64(page-1) <= math.MaxInt64/int64(g.PerPage) {
				t.Errorf("total %d page %s: PHP failed (%s) but page %d with that total does not overflow", c.Total, c.Page, c.Exception, page)
			}
			continue
		}
		if page != c.CurrentPage {
			t.Errorf("total %d page %s: current page %d, PHP %d", c.Total, c.Page, page, c.CurrentPage)
			continue
		}
		v := paginationView(page, g.PerPage, c.Total, len(c.IDs), feedURL)
		if v.Show != c.HasPages {
			t.Errorf("total %d page %s: hasPages %v, PHP %v", c.Total, c.Page, v.Show, c.HasPages)
		}
		b, err := views.Bytes("vendor/pagination/tailwind", v)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := normalizeLinks(string(b)), normalizeLinks(c.Links); got != want {
			t.Errorf("total %d page %s: links differ from PHP\n got: %s\nwant: %s", c.Total, c.Page, got, want)
		}
	}
}

// The window over many pages, beyond the golden's totals: the beginning,
// the full slider around the current page and the ending.
func TestPagination_URLWindow(t *testing.T) {
	render := func(es []PageElement) string {
		var parts []string
		for _, e := range es {
			if e.Dots {
				parts = append(parts, "...")
				continue
			}
			var ns []string
			for _, p := range e.Pages {
				n := p.URL[len("/?page="):]
				if p.Current {
					n = "[" + n + "]"
				}
				ns = append(ns, n)
			}
			parts = append(parts, strings.Join(ns, ","))
		}
		return strings.Join(parts, " ")
	}
	for _, c := range []struct {
		current, last int
		want          string
	}{
		{1, 1, "[1]"},
		{2, 13, "1,[2],3,4,5,6,7,8,9,10,11,12,13"},
		{7, 14, "1,2,3,4,5,6,[7],8,9,10 ... 13,14"},
		{8, 14, "1,2 ... 5,6,7,[8],9,10,11,12,13,14"},
		{8, 100, "1,2 ... 5,6,7,[8],9,10,11 ... 99,100"},
		{50, 100, "1,2 ... 47,48,49,[50],51,52,53 ... 99,100"},
		{93, 100, "1,2 ... 90,91,92,[93],94,95,96 ... 99,100"},
		{94, 100, "1,2 ... 91,92,93,[94],95,96,97,98,99,100"},
		{math.MaxInt64, 100, "1,2 ... 91,92,93,94,95,96,97,98,99,100"},
	} {
		if got := render(urlWindow(c.current, c.last, feedURL)); got != c.want {
			t.Errorf("current %d of %d: %s, want %s", c.current, c.last, got, c.want)
		}
	}
}

// currentPage is resolveCurrentPage over filter_var(FILTER_VALIDATE_INT),
// whose answers here were checked with PHP 8.5.13.
func TestPagination_CurrentPage(t *testing.T) {
	for _, c := range []struct {
		in   string
		want int
	}{
		{"-0", 1}, {"+0", 1}, {"00", 1}, {"0", 1}, {" 3 ", 3}, {"\f3", 1}, {"\v3\n", 3},
		{"9223372036854775807", math.MaxInt64}, {"9223372036854775808", 1}, {"-9223372036854775808", 1},
		{"1e3", 1}, {"0x1A", 1}, {"+02", 1}, {"-1", 1}, {"+5", 5}, {"5 ", 5}, {"\x003", 1}, {"3\x00", 1}, {"", 1},
	} {
		var in validate.Input
		in.Set("page", validate.StringValue(c.in))
		if got := currentPage(in); got != c.want {
			t.Errorf("page %q: %d, want %d", c.in, got, c.want)
		}
	}
	for _, c := range []struct {
		v    validate.Value
		want int
	}{
		{validate.Value{Kind: validate.KindBool, Bool: true}, 1},
		{validate.Value{Kind: validate.KindBool}, 1},
		{validate.Value{Kind: validate.KindNull}, 1},
		{validate.Value{Kind: validate.KindNumber, Str: "4"}, 4},
		// json_decode makes these floats, which filter_var casts at
		// precision 14 before the integer check.
		{validate.Value{Kind: validate.KindNumber, Str: "2.0"}, 2},
		{validate.Value{Kind: validate.KindNumber, Str: "1e1"}, 10},
		{validate.Value{Kind: validate.KindNumber, Str: "1E1"}, 10},
		{validate.Value{Kind: validate.KindNumber, Str: "20e-1"}, 2},
		{validate.Value{Kind: validate.KindNumber, Str: "0.2e1"}, 2},
		{validate.Value{Kind: validate.KindNumber, Str: "1.5e1"}, 15},
		{validate.Value{Kind: validate.KindNumber, Str: "2.000000000000001"}, 2},
		{validate.Value{Kind: validate.KindNumber, Str: "99999999999999.0"}, 99999999999999},
		{validate.Value{Kind: validate.KindNumber, Str: "2.5"}, 1},
		{validate.Value{Kind: validate.KindNumber, Str: "-5.0"}, 1},
		{validate.Value{Kind: validate.KindNumber, Str: "1e14"}, 1},
		{validate.Value{Kind: validate.KindNumber, Str: "1e15"}, 1},
		{validate.Value{Kind: validate.KindNumber, Str: "99999999999999.9"}, 1},
		{validate.Value{Kind: validate.KindNumber, Str: "9223372036854775808"}, 1},
		{validate.MapValue(validate.Input{}), 1},
	} {
		var in validate.Input
		in.Set("page", c.v)
		if got := currentPage(in); got != c.want {
			t.Errorf("page %+v: %d, want %d", c.v, got, c.want)
		}
	}
	if got := currentPage(validate.Input{}); got != 1 {
		t.Errorf("no page: %d", got)
	}
}
