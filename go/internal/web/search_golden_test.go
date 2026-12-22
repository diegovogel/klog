package web_test

import (
	"encoding/json"
	"html"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

type searchPageCase struct {
	Query   string          `json:"query"`
	Status  int             `json:"status"`
	IDs     []int64         `json:"ids"`
	Section json.RawMessage `json:"section"`
}

// normalizeSearch makes Blade's and Go's search sections comparable: the
// cards are cut out, white space around tags is dropped and other runs
// become one space, PHP's absolute URLs become paths and entities the
// characters they stand for.
func normalizeSearch(s string) string {
	if from := strings.Index(s, `<div class="search__results">`); from >= 0 {
		to := strings.Index(s, `<div class="search__pagination">`)
		s = s[:from] + `<div class="search__results"></div>` + s[to:]
	}
	s = strings.ReplaceAll(s, "http://localhost/search", "/search")
	s = strings.Join(strings.Fields(s), " ")
	for _, r := range [][2]string{{" >", ">"}, {"> ", ">"}, {" <", "<"}} {
		s = strings.ReplaceAll(s, r[0], r[1])
	}
	return html.UnescapeString(s)
}

// searchSection is the page's <section class="search">.
func searchSection(body string) string {
	from := strings.Index(body, `<section class="search">`)
	to := strings.LastIndex(body, "</section>")
	if from < 0 || to < from {
		return ""
	}
	return body[from : to+len("</section>")]
}

// TestSearch_PageGolden: every case of search_page.json answers with PHP's
// status, results in PHP's order and PHP's page, the cards aside: the form
// with the filters in use, the summary, the empty states and the pagination
// links.
func TestSearch_PageGolden(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "testdata", "golden", "search_page.json"))
	if err != nil {
		t.Fatal(err)
	}
	var g struct {
		Data struct {
			Empty []searchPageCase `json:"empty"`
			Cases []searchPageCase `json:"cases"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	if len(g.Data.Empty) == 0 || len(g.Data.Cases) < 30 {
		t.Fatalf("%d and %d cases", len(g.Data.Empty), len(g.Data.Cases))
	}

	a := testkit.New(t)
	viewer := a.CreateUser(t, "golden@example.test", store.RoleMember, testkit.Name("Golden"))
	cl := a.Client(t)
	cl.ActingAs(viewer)
	check := func(set string, c searchPageCase) {
		res := cl.Get("/search?" + c.Query).Status(c.Status)
		if c.Status != 200 {
			return
		}
		body := res.Text()
		if ids, _ := feedCards(t, body); !slices.Equal(ids, c.IDs) {
			t.Errorf("%s ?%s: ids %v, PHP %v", set, c.Query, ids, c.IDs)
		}
		// PHP prints a NUL as it is, html/template as U+FFFD (D72).
		section := strings.ReplaceAll(goldenText(t, c.Section), "\x00", "\uFFFD")
		got, want := normalizeSearch(searchSection(body)), normalizeSearch(section)
		if got != want {
			i := 0
			for i < len(got) && i < len(want) && got[i] == want[i] {
				i++
			}
			from := max(i-120, 0)
			t.Errorf("%s ?%s: the page differs at %d:\ngot  %q\nwant %q", set, c.Query, i,
				got[from:min(i+120, len(got))], want[from:min(i+120, len(want))])
		}
	}
	for _, c := range g.Data.Empty {
		check("empty", c)
	}

	// The fixture of search_page.php, with the same ids.
	a.CreateUser(t, "anna@example.test", store.RoleMember, testkit.Name(`Anna <&> "A"`), testkit.Deactivated())
	a.CreateChild(t, "Ana", false)
	a.CreateChild(t, "Ben & Co", false)
	a.CreateChild(t, "Cleo", true)
	for n := 1; n <= 13; n++ {
		title, author := "word "+strconv.Itoa(n), viewer.ID
		if n == 12 {
			title = "other"
		}
		if n == 9 || n == 10 {
			author = 2
		}
		opts := []testkit.MemoryOption{testkit.Author(author), testkit.Title(title),
			testkit.MemoryDate(time.Date(2026, 1, n, 0, 0, 0, 0, time.UTC).Format(store.TimeLayout))}
		if n%2 == 1 || n > 5 {
			opts = append(opts, testkit.Content("some text"))
		}
		switch n {
		case 6:
			opts = append(opts, testkit.Tags("beach"))
		case 7:
			opts = append(opts, testkit.Children("Ana"))
		case 8:
			opts = append(opts, testkit.Children("Ben & Co"))
		case 11:
			opts = append(opts, testkit.Trashed())
		}
		m := a.CreateMemory(t, opts...)
		switch n {
		case 2:
			a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaImage())
		case 3:
			a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaVideo())
		case 4:
			a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaAudio())
		case 5:
			a.CreateClipping(t, m.ID, "https://example.com/unicorn")
		}
	}
	for _, c := range g.Data.Cases {
		check("filled", c)
	}
}
