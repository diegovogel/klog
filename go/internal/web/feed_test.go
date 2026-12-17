package web_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/config"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// GET /: the feed (routes/web.php, memory-feed.blade.php).

const emptyStateTitle = `<h2 class="feed__empty-title">No memories yet</h2>`

// execSQL runs a statement on the app's database, for rows only a hand
// edit can make.
func execSQL(t *testing.T, a *testkit.App, query string, args ...any) {
	t.Helper()
	err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
		_, err := tx.ExecContext(tx.Context(), query, args...)
		return err
	})
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

// The page around the cards: the title (the app name escaped twice, as
// the Blade component attribute and the layout each escape it), the
// search form and the empty state.
func TestFeed_PageShell(t *testing.T) {
	a := testkit.New(t, testkit.WithConfig(func(c *config.Config) { c.AppName = "A&B" }))
	cl := signedInMember(t, a, "member@example.test")
	body := cl.Get("/").Status(200).Text()
	for _, want := range []string{
		"<title>Feed – A&amp;amp;B</title>",
		`<form method="GET" action="/search" class="feed__search-form" role="search">`,
		`placeholder="Search memories…"`,
		`aria-label="Search memories"`,
		`<button type="submit">Search</button>`,
		emptyStateTitle,
		"<p>Start capturing moments by creating your first memory.</p>",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the feed lacks %q", want)
		}
	}
	if strings.Contains(body, "feed__pagination") || strings.Contains(body, "memory-card") {
		t.Error("the empty feed shows cards or pagination")
	}
}

// A page past the last is the empty state, without pagination, as an
// empty feed is; a single page prints the pagination block with no links.
func TestFeed_EmptyStatePastTheLastPage(t *testing.T) {
	a := testkit.New(t)
	cl := signedInMember(t, a, "member@example.test")
	for range 3 {
		a.CreateMemory(t)
	}

	first := cl.Get("/").Status(200).Text()
	if ids, _ := feedCards(t, first); len(ids) != 3 || strings.Contains(first, emptyStateTitle) {
		t.Errorf("page 1: cards %v, empty state %v", ids, strings.Contains(first, emptyStateTitle))
	}
	if !strings.Contains(first, `<div class="feed__pagination">`) || strings.Contains(first, `<nav class="pagination"`) {
		t.Error("page 1 of 1: want the pagination block without links")
	}

	past := cl.Get("/?page=2").Status(200).Text()
	if !strings.Contains(past, emptyStateTitle) || strings.Contains(past, "memory-card") || strings.Contains(past, "feed__pagination") {
		t.Errorf("page 2 of 1 is not the bare empty state:\n%s", past)
	}
}

// D11: the success flash a delete leaves is consumed by the feed it
// redirects to, never printed.
func TestFeed_FlashNotShown(t *testing.T) {
	a := testkit.New(t)
	cl := signedInMember(t, a, "member@example.test")
	a.CreateMemory(t)
	m := a.CreateMemory(t)

	cl.Delete(memoryPath(m.ID), nil).RedirectsTo("/")
	if _, ok := cl.Session().Get("success"); !ok {
		t.Fatal("the delete flashed nothing")
	}
	if body := cl.Get("/").Status(200).Text(); strings.Contains(body, "Memory deleted.") {
		t.Error("the feed prints the flash")
	}
	if v, ok := cl.Session().Get("success"); ok {
		t.Errorf("the flash outlived the request after it: %s", v)
	}
}

// D63: a memory whose memory_date is NULL (a hand edit) makes the page
// that shows it a 500, as toDateString() on null does in PHP; NULLs sort
// last, so the pages before it still render.
func TestFeed_NullMemoryDateIs500(t *testing.T) {
	a := testkit.New(t)
	cl := signedInMember(t, a, "member@example.test")
	for range 10 {
		a.CreateMemory(t)
	}
	m := a.CreateMemory(t)
	execSQL(t, a, `UPDATE memories SET memory_date = NULL WHERE id = ?`, m.ID)

	if ids, _ := feedCards(t, cl.Get("/").Status(200).Text()); slices.Contains(ids, m.ID) || len(ids) != 10 {
		t.Errorf("page 1 shows %v", ids)
	}
	cl.Get("/?page=2").Status(500)
	if logs := a.Logs(); !strings.Contains(logs, "toDateString() on null") || !strings.Contains(logs, `"level":"ERROR"`) {
		t.Errorf("the 500 is not logged:\n%s", logs)
	}
}

// A stored memory_date that Carbon cannot parse is a 500 too.
func TestFeed_UnreadableMemoryDateIs500(t *testing.T) {
	a := testkit.New(t)
	cl := signedInMember(t, a, "member@example.test")
	a.CreateMemory(t, testkit.MemoryDate("abc"))
	cl.Get("/").Status(500)
}

// D66: from 922337203685477582 to PHP_INT_MAX, (page - 1) * 10 is past
// int64: a 500 when a live memory exists, the empty state when none does.
// 922337203685477581 is the empty state either way, and a value past
// PHP_INT_MAX fails FILTER_VALIDATE_INT, so it is page 1.
func TestFeed_HugePageIs500WithMemories(t *testing.T) {
	a := testkit.New(t)
	cl := signedInMember(t, a, "member@example.test")
	for _, p := range []string{"922337203685477581", "922337203685477582", "9223372036854775807"} {
		cl.Get("/?page=" + p).Status(200).Contains(emptyStateTitle)
	}

	m := a.CreateMemory(t)
	cl.Get("/?page=922337203685477581").Status(200).Contains(emptyStateTitle)
	cl.Get("/?page=922337203685477582").Status(500)
	cl.Get("/?page=9223372036854775807").Status(500)
	if ids, _ := feedCards(t, cl.Get("/?page=9223372036854775808").Status(200).Text()); !slices.Equal(ids, []int64{m.ID}) {
		t.Errorf("a page past PHP_INT_MAX shows %v, want page 1", ids)
	}
}

// Every case of pagination.json through GET /: the status, the ids on the
// page, the empty state, and the pagination block, built from memories
// dated as the golden script dated them.
func TestFeed_PaginationGoldenOverHTTP(t *testing.T) {
	var g struct {
		Cases []struct {
			Total      int
			Page       json.RawMessage
			Status     int
			IDs        []int64 `json:"ids"`
			Links      string
			EmptyState bool `json:"empty_state"`
		}
	}
	golden(t, "pagination.json", &g)
	a := testkit.New(t)
	author := a.CreateUser(t, "golden@example.test", store.RoleMember, testkit.Name("Golden"))
	cl := a.Client(t)
	cl.ActingAs(author)
	start := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	made := 0
	block := regexp.MustCompile(`(?s)<div class="feed__pagination">(.*?)</div>\s*</main>`)
	for _, c := range g.Cases {
		for ; made < c.Total; made++ {
			n := made + 1
			a.CreateMemory(t, testkit.Author(author.ID), testkit.Title(fmt.Sprintf("Memory %d", n)),
				testkit.MemoryDate(start.AddDate(0, 0, n).Format("2006-01-02")+" 00:00:00"))
		}
		var query string
		var s string
		if json.Unmarshal(c.Page, &s) == nil {
			query = "page=" + url.QueryEscape(s)
		} else {
			var list []string
			json.Unmarshal(c.Page, &list)
			query = url.Values{"page[]": list}.Encode()
		}
		res := cl.Get("/?" + query)
		name := fmt.Sprintf("total %d page %s", c.Total, c.Page)
		if res.Code != c.Status {
			t.Errorf("%s: status %d, PHP %d", name, res.Code, c.Status)
			continue
		}
		if c.Status != 200 {
			continue
		}
		body := res.Text()
		ids, _ := feedCards(t, body)
		if !slices.Equal(ids, c.IDs) && len(ids)+len(c.IDs) > 0 {
			t.Errorf("%s: ids %v, PHP %v", name, ids, c.IDs)
		}
		if got := strings.Contains(body, emptyStateTitle); got != c.EmptyState {
			t.Errorf("%s: empty state %v, PHP %v", name, got, c.EmptyState)
		}
		if c.EmptyState {
			continue
		}
		m := block.FindStringSubmatch(body)
		if m == nil {
			t.Errorf("%s: no pagination block", name)
			continue
		}
		if got, want := normalizeHTML(m[1]), normalizeHTML(c.Links); got != want {
			t.Errorf("%s: pagination differs from PHP\n got: %s\nwant: %s", name, got, want)
		}
	}
}

var (
	htmlSpaceAfterTag  = regexp.MustCompile(`>\s+`)
	htmlSpaceBeforeTag = regexp.MustCompile(`\s+<`)
	htmlSpaceRun       = regexp.MustCompile(`\s+`)
)

// normalizeHTML drops the whitespace around tags that Blade's indentation
// leaves, collapses the rest, and reads PHP's absolute page URLs
// (http://localhost?page=N) as Go's paths (/?page=N).
func normalizeHTML(s string) string {
	s = strings.ReplaceAll(s, "http://localhost?page=", "/?page=")
	s = htmlSpaceAfterTag.ReplaceAllString(s, ">")
	s = htmlSpaceBeforeTag.ReplaceAllString(s, "<")
	return strings.TrimSpace(htmlSpaceRun.ReplaceAllString(s, " "))
}

// TestMemoryCardAuthorEagerLoading_DoesNotFireAPerCardUserCountQueryOnTheFeed:
// the whole GET / request for a page of cards by several authors counts
// the users once (PHP's User::multipleExist cache; Go's LoadCardData).
func TestMemoryCardAuthorEagerLoading_DoesNotFireAPerCardUserCountQueryOnTheFeed(t *testing.T) {
	a := testkit.New(t)
	var authors []store.User
	for i := range 3 {
		author := a.CreateUser(t, fmt.Sprintf("author%d@example.test", i), store.RoleMember)
		authors = append(authors, author)
		for range 3 {
			a.CreateMemory(t, testkit.Author(author.ID))
		}
	}
	cl := a.Client(t)
	cl.ActingAs(authors[0])
	var userCounts, statements int
	r := cl.Request("GET", "/", nil)
	r = r.WithContext(store.ObserveStatements(r.Context(), func(q string) {
		statements++
		if lower := strings.ToLower(q); strings.Contains(lower, "count(*)") && strings.Contains(lower, "users") {
			userCounts++
		}
	}))
	res := cl.Do(r).Status(200)
	if statements == 0 {
		t.Fatal("no statements observed")
	}
	if userCounts != 1 {
		t.Errorf("%d user count statements, want 1", userCounts)
	}
	if n := strings.Count(string(res.Body), `class="memory-card__author"`); n != 9 {
		t.Errorf("%d author labels, want 9", n)
	}
}
