package parity

import (
	"encoding/base64"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/diegovogel/klog/parity/harness"
)

// The feed and the memory card (phase 5): GET /, its paginator, the card's
// parts and the delete route that the card's form posts to.

// cardRE finds each card's delete form, whose action names the memory: PHP
// writes route() (an absolute URL), Go the path.
var cardRE = regexp.MustCompile(`<form method="POST" action="[^"]*/memories/(\d+)"`)

// cardIDs are the memories a feed page shows, in page order.
func cardIDs(t *testing.T, r *harness.Response) []int64 {
	t.Helper()
	var ids []int64
	for _, m := range cardRE.FindAllStringSubmatch(r.Body, -1) {
		id, err := strconv.ParseInt(m[1], 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	return ids
}

// sessionsHold reports whether any stored session holds text: Laravel's
// payload is base64 of the serialized session (SESSION_ENCRYPT is false on
// the parity target), Go's data column is JSON.
func sessionsHold(t *testing.T, app *harness.Instance, text string) bool {
	t.Helper()
	if app.Target == harness.TargetPHP {
		for _, row := range app.Rows("SELECT payload FROM sessions") {
			b, err := base64.StdEncoding.DecodeString(fmt.Sprint(row["payload"]))
			if err != nil {
				t.Fatalf("session payload: %v", err)
			}
			if strings.Contains(string(b), text) {
				return true
			}
		}
		return false
	}
	for _, row := range app.Rows("SELECT data FROM sessions") {
		if strings.Contains(fmt.Sprint(row["data"]), text) {
			return true
		}
	}
	return false
}

// memoriesByDate writes n fixture memories by uid, one a day back from
// start, and returns their ids in feed order (newest first).
func memoriesByDate(app *harness.Instance, uid int64, n int, start time.Time) []int64 {
	ids := make([]int64, n)
	for i := range n {
		ids[i] = app.CreateMemory(harness.Memory{UserID: uid, Title: fmt.Sprintf("Memory %02d", i+1), Date: start.AddDate(0, 0, -i)})
	}
	return ids
}

// 25 memories make three pages of ten, newest first; a page past the last is
// the empty state, and page values that FILTER_VALIDATE_INT refuses are
// page 1.
func TestMemories_FeedPagination(t *testing.T) {
	harness.GoFrom(t, 5)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	c, uid := signedIn(t, app)
	ids := memoriesByDate(app, uid, 25, time.Now().UTC().AddDate(0, 0, -1))

	for page, want := range [][]int64{ids[:10], ids[10:20], ids[20:]} {
		r := c.Get("/?page=" + strconv.Itoa(page+1))
		wantStatus(t, r, 200)
		if got := cardIDs(t, r); !slices.Equal(got, want) {
			t.Errorf("page %d shows %v, want %v", page+1, got, want)
		}
		first, last := page*10+1, min(page*10+10, 25)
		wantText(t, r, fmt.Sprintf("%d–%d of 25", first, last))
	}
	page2 := c.Get("/?page=2")
	if !strings.Contains(page2.Body, `aria-current="page">2</span>`) || !strings.Contains(page2.Body, `rel="prev"`) || !strings.Contains(page2.Body, `rel="next"`) {
		t.Errorf("page 2's links:\n%.2000s", page2.Body)
	}

	past := c.Get("/?page=99")
	wantStatus(t, past, 200)
	wantText(t, past, "No memories yet")
	if got := cardIDs(t, past); len(got) != 0 {
		t.Errorf("page 99 shows %v", got)
	}
	if strings.Contains(past.Body, `class="pagination"`) {
		t.Error("the empty state has a paginator")
	}

	for _, v := range []string{"02", "2.0", "abc", "0", "-1", "9223372036854775808"} {
		r := c.Get("/?page=" + url.QueryEscape(v))
		wantStatus(t, r, 200)
		if got := cardIDs(t, r); !slices.Equal(got, ids[:10]) {
			t.Errorf("?page=%s shows %v, want page 1", v, got)
		}
	}
	// An array page is page 1.
	r := c.Get("/?page%5B%5D=2")
	wantStatus(t, r, 200)
	if got := cardIDs(t, r); !slices.Equal(got, ids[:10]) {
		t.Errorf("?page[]=2 shows %v, want page 1", got)
	}
	for _, v := range []string{" 2", "+2"} {
		if got := cardIDs(t, c.Get("/?page="+url.QueryEscape(v))); !slices.Equal(got, ids[10:20]) {
			t.Errorf("?page=%q shows %v, want page 2", v, got)
		}
	}
}

// Memories on the same day come newest id first, across a page boundary,
// as PHP's plan over memories_memory_date_index returns them; a trashed
// memory takes no place.
func TestMemories_FeedTieOrder(t *testing.T) {
	harness.GoFrom(t, 5)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	c, uid := signedIn(t, app)
	day := time.Now().UTC().AddDate(0, 0, -3)
	var older, same []int64
	older = append(older, app.CreateMemory(harness.Memory{UserID: uid, Title: "Older", Date: day.AddDate(0, 0, -1)}))
	for i := range 12 {
		same = append(same, app.CreateMemory(harness.Memory{UserID: uid, Title: fmt.Sprintf("Same day %02d", i+1), Date: day}))
	}
	newer := app.CreateMemory(harness.Memory{UserID: uid, Title: "Newer", Date: day.AddDate(0, 0, 1)})
	if _, err := app.Fixtures.Exec(fmt.Sprintf("UPDATE memories SET deleted_at = '2026-01-01 00:00:00' WHERE id = %d; DELETE FROM memories_fts WHERE rowid = %[1]d;", same[5])); err != nil {
		t.Fatal(err)
	}

	want := []int64{newer}
	for i := len(same) - 1; i >= 0; i-- {
		if i != 5 {
			want = append(want, same[i])
		}
	}
	want = append(want, older...)
	got := append(cardIDs(t, c.Get("/")), cardIDs(t, c.Get("/?page=2"))...)
	if !slices.Equal(got, want) {
		t.Errorf("feed order %v, want %v", got, want)
	}
}

// D11: the store route flashes "Memory saved." under success; the feed it
// redirects to consumes the flash and never prints it.
func TestMemories_SavedFlashConsumedNotShown(t *testing.T) {
	harness.GoFrom(t, 5)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	c, _ := signedIn(t, app)
	form := url.Values{"title": {"Saved"}, "memory_date": {time.Now().UTC().AddDate(0, 0, -1).Format(time.DateOnly)}}
	wantRedirect(t, c.SubmitMultipart("/memories/create", "/memories", form, nil), "/")
	if !sessionsHold(t, app, "Memory saved.") {
		t.Fatal("the store flashed nothing")
	}
	feed := c.Get("/")
	wantText(t, feed, "Saved")
	wantNoText(t, feed, "Memory saved.")
	if sessionsHold(t, app, "Memory saved.") {
		t.Error("the flash outlived the feed request after the redirect")
	}
}

// D11: the delete route flashes "Memory deleted.", consumed the same way.
func TestMemories_DeletedFlashConsumedNotShown(t *testing.T) {
	harness.GoFrom(t, 5)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	c, uid := signedIn(t, app)
	keep := app.CreateMemory(harness.Memory{UserID: uid, Title: "Kept"})
	gone := app.CreateMemory(harness.Memory{UserID: uid, Title: "Gone"})

	// The card's own form: POST with _method=DELETE and the page's token.
	wantRedirect(t, c.Submit("/", http.MethodDelete, fmt.Sprintf("/memories/%d", gone), nil), "/")
	if !sessionsHold(t, app, "Memory deleted.") {
		t.Fatal("the delete flashed nothing")
	}
	feed := c.Get("/")
	wantNoText(t, feed, "Memory deleted.")
	if got := cardIDs(t, feed); !slices.Equal(got, []int64{keep}) {
		t.Errorf("the feed shows %v, want [%d]", got, keep)
	}
	if sessionsHold(t, app, "Memory deleted.") {
		t.Error("the flash outlived the feed request after the redirect")
	}
}

// The author is named on a card only once a second user row exists (every
// row counts: User::multipleExist).
func TestMemories_AuthorShownWithTwoUsers(t *testing.T) {
	harness.GoFrom(t, 5)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	c, uid := signedIn(t, app)
	app.CreateMemory(harness.Memory{UserID: uid, Title: "Mine"})
	if body := c.Get("/").Body; strings.Contains(body, "memory-card__author") {
		t.Error("the author is named with one user")
	}
	app.CreateUser(harness.User{Name: "Bea", Email: "bea@example.test", Deactivated: true})
	r := c.Get("/")
	if !strings.Contains(r.Body, `<span class="memory-card__author">by Test User</span>`) {
		t.Errorf("the author is not named with two users:\n%.3000s", r.Body)
	}
}

// Any signed-in member may delete any memory: there is no ownership check.
func TestMemories_AnyMemberDeletes(t *testing.T) {
	harness.GoFrom(t, 5)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	other := app.CreateUser(harness.User{Email: "bea@example.test"})
	id := app.CreateMemory(harness.Memory{UserID: other, Title: "Bea's"})
	c, _ := signedIn(t, app)
	wantRedirect(t, c.Submit("/", http.MethodDelete, fmt.Sprintf("/memories/%d", id), nil), "/")
	if got := app.SQL(fmt.Sprintf("SELECT deleted_at IS NOT NULL FROM memories WHERE id = %d", id)); got != "1" {
		t.Errorf("memory %d is not soft-deleted (%s)", id, got)
	}
	if got := app.SQL(fmt.Sprintf("SELECT count(*) FROM memories_fts WHERE rowid = %d", id)); got != "0" {
		t.Errorf("memory %d still has %s search rows", id, got)
	}
}

// D26: stored content that fails the stored-content check (a hand edit) is
// printed escaped, and the app logs a warning naming the row.
func TestMemories_StoredContentFailingCheckEscaped(t *testing.T) {
	harness.GoFrom(t, 5)
	t.Parallel()
	app := harness.New(t, harness.Options{ErrorsExpected: true})
	c, uid := signedIn(t, app)
	id := app.CreateMemory(harness.Memory{UserID: uid, Title: "Edited"})
	fine := app.CreateMemory(harness.Memory{UserID: uid, Title: "Fine", Content: "<strong>bold</strong> text"})
	if _, err := app.Fixtures.Exec(fmt.Sprintf(`UPDATE memories SET content = '<script>alert(1)</script><p onclick="x()">hi</p>' WHERE id = %d;
INSERT INTO web_clippings (memory_id, url, title, content, created_at, updated_at) VALUES (%[1]d, 'https://example.com/a', 'A page', '<img src=x onerror=alert(2)>', '2026-01-01 00:00:00', '2026-01-01 00:00:00');`, id)); err != nil {
		t.Fatal(err)
	}
	r := c.Get("/")
	wantStatus(t, r, 200)
	for _, raw := range []string{"<script>alert(1)", `<p onclick`, "<img src=x"} {
		if strings.Contains(r.Body, raw) {
			t.Errorf("the page prints %q raw", raw)
		}
	}
	for _, escaped := range []string{"&lt;script&gt;alert(1)&lt;/script&gt;", "&lt;img src=x onerror=alert(2)&gt;"} {
		if !strings.Contains(r.Body, escaped) {
			t.Errorf("the page lacks %q", escaped)
		}
	}
	if !strings.Contains(r.Body, "<strong>bold</strong> text") {
		t.Errorf("memory %d's content that passes the check is not printed as HTML", fine)
	}
	clipping := app.SQL("SELECT id FROM web_clippings")
	logged := app.AppLog()
	if !strings.Contains(logged, "Stored content failed the stored-content check and was printed escaped") {
		t.Fatalf("no warning logged:\n%s", logged)
	}
	for _, want := range []*regexp.Regexp{
		regexp.MustCompile(`"?memory_id"?\s*[:=]\s*` + strconv.FormatInt(id, 10) + `\b`),
		regexp.MustCompile(`"?web_clipping_id"?\s*[:=]\s*` + clipping + `\b`),
	} {
		if !want.MatchString(logged) {
			t.Errorf("the log does not match %s:\n%s", want, logged)
		}
	}
	if strings.Contains(logged, "alert(") {
		t.Errorf("the log holds the content:\n%s", logged)
	}
}

// hrefRE is the clipping anchor the card prints: Blade's
// <a href="{{$url}}">{{ $text }}</a>, the URL only e()-escaped.
var hrefRE = regexp.MustCompile(`<a href="([^"]*)">([^<]*)</a>`)

// D64: a clipping's URL is printed into href escaped as Blade's e()
// escapes it and nothing more: no percent-encoding, and any scheme, as a
// hand-stored javascript: URL shows (the form accepts only http and https).
func TestMemories_ClippingHrefAsBlade(t *testing.T) {
	harness.GoFrom(t, 5)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	c, uid := signedIn(t, app)
	id := app.CreateMemory(harness.Memory{UserID: uid, Title: "Links"})
	urls := []string{
		"https://en.wikipedia.org/wiki/Foo_(bar)?a=1&b='x'",
		"https://example.com/café au lait",
		"javascript:alert(1)",
		`https://example.com/"><script>x</script>`,
	}
	var sql strings.Builder
	for _, u := range urls {
		fmt.Fprintf(&sql, "INSERT INTO web_clippings (memory_id, url, created_at, updated_at) VALUES (%d, '%s', '2026-01-01 00:00:00', '2026-01-01 00:00:00');\n",
			id, strings.ReplaceAll(u, "'", "''"))
	}
	if _, err := app.Fixtures.Exec(sql.String()); err != nil {
		t.Fatal(err)
	}
	r := c.Get("/")
	wantStatus(t, r, 200)
	var got []string
	for _, m := range hrefRE.FindAllStringSubmatch(r.Body, -1) {
		href := html.UnescapeString(m[1])
		if slices.Contains(urls, href) {
			got = append(got, href)
			if text := html.UnescapeString(m[2]); text != href {
				t.Errorf("anchor text %q, want the URL (no title)", text)
			}
		}
	}
	if !slices.Equal(got, urls) {
		t.Errorf("hrefs %q, want %q", got, urls)
	}
	for _, raw := range []string{"Foo_%28bar%29", "caf%c3%a9", "#ZgotmplZ", "<script>x</script>"} {
		if strings.Contains(r.Body, raw) {
			t.Errorf("the page holds %q", raw)
		}
	}
}

// D66: a page whose offset overflows is a 500 once a memory exists, and
// the empty state when none does; the page below the boundary is the empty
// state either way.
func TestMemories_HugePageIs500(t *testing.T) {
	harness.GoFrom(t, 5)
	t.Parallel()
	app := harness.New(t, harness.Options{ErrorsExpected: true})
	c, uid := signedIn(t, app)
	for _, page := range []string{"922337203685477581", "922337203685477582", "9223372036854775807"} {
		r := c.Get("/?page=" + page)
		wantStatus(t, r, 200)
		wantText(t, r, "No memories yet")
	}
	app.CreateMemory(harness.Memory{UserID: uid, Title: "One"})
	r := c.Get("/?page=922337203685477581")
	wantStatus(t, r, 200)
	wantText(t, r, "No memories yet")
	for _, page := range []string{"922337203685477582", "9223372036854775807"} {
		if r := c.Get("/?page=" + page); r.Status != 500 {
			t.Errorf("?page=%s with a memory: status %d, want 500", page, r.Status)
		}
	}
}
