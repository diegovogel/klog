package web_test

import (
	"bufio"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/diegovogel/klog/internal/sanitize"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// The memory card on the feed: ports of the card rows of
// MemoryTaggingTest, MemoryChildTaggingTest, CreateMemoryTest and the
// "memory card" block of StoredContentCheckTest, plus the card's own
// checks.

const storedContentWarning = "Stored content failed the stored-content check and was printed escaped"

// storedContentWarnings are the log records of the stored-content check
// (D26), as decoded JSON.
func storedContentWarnings(t *testing.T, a *testkit.App) []map[string]any {
	t.Helper()
	return logRecords(t, a, func(rec map[string]any) bool { return rec["msg"] == storedContentWarning })
}

// anyWarnings is every WARN record, as Log::shouldNotHaveReceived('warning')
// forbids any warning, not only the stored-content one.
func anyWarnings(t *testing.T, a *testkit.App) []map[string]any {
	t.Helper()
	return logRecords(t, a, func(rec map[string]any) bool { return rec["level"] == "WARN" })
}

// logRecords is every JSON log record that keep accepts.
func logRecords(t *testing.T, a *testkit.App, keep func(map[string]any) bool) []map[string]any {
	t.Helper()
	var out []map[string]any
	sc := bufio.NewScanner(strings.NewReader(a.Logs()))
	sc.Buffer(nil, 64<<20)
	for sc.Scan() {
		var rec map[string]any
		if json.Unmarshal(sc.Bytes(), &rec) == nil && keep(rec) {
			out = append(out, rec)
		}
	}
	return out
}

// wantOneWarning fails t unless exactly one stored-content warning was
// logged, at WARN, naming key = id and not holding content.
func wantOneWarning(t *testing.T, a *testkit.App, key string, id int64, content string) {
	t.Helper()
	ws := storedContentWarnings(t, a)
	if len(ws) != 1 {
		t.Fatalf("%d stored-content warnings, want 1:\n%s", len(ws), a.Logs())
	}
	w := ws[0]
	if w["level"] != "WARN" || w[key] != float64(id) {
		t.Errorf("warning %v, want level WARN and %s %d", w, key, id)
	}
	for k, v := range w {
		if s, ok := v.(string); ok && strings.Contains(s, content) {
			t.Errorf("the warning's %s holds the content: %q", k, s)
		}
	}
}

func TestMemoryTagging_MemoryTagging_DisplaysTagsOnTheMemoryCard(t *testing.T) {
	a := testkit.New(t)
	cl := signedInMember(t, a, "member@example.test")
	a.CreateMemory(t, testkit.Tags("coffee", "park"))

	cl.Get("/").Status(200).Contains("Tags:").Contains("coffee").Contains("park")
}

func TestMemoryTagging_MemoryTagging_DoesNotShowTagsLabelWhenNoTagsExist(t *testing.T) {
	a := testkit.New(t)
	cl := signedInMember(t, a, "member@example.test")
	a.CreateMemory(t)

	if body := cl.Get("/").Status(200).Text(); strings.Contains(body, "Tags:") {
		t.Error("the feed shows the Tags: label for a memory without tags")
	}
}

func TestMemoryChildTagging_ChildTagging_DisplaysChildrenOnTheMemoryCard(t *testing.T) {
	a := testkit.New(t)
	cl := signedInMember(t, a, "member@example.test")
	a.CreateMemory(t, testkit.Children("Emma", "Liam"))

	cl.Get("/").Status(200).Contains("Emma").Contains("Liam")
}

func TestMemoryChildTagging_ChildTagging_DoesNotShowChildLabelsWhenNoChildrenAreTagged(t *testing.T) {
	a := testkit.New(t)
	cl := signedInMember(t, a, "member@example.test")
	a.CreateMemory(t)

	if body := cl.Get("/").Status(200).Text(); strings.Contains(body, "memory-card__child-label") {
		t.Error("the feed shows child labels for a memory without children")
	}
}

func TestCreateMemory_CreateMemory_RendersContentAsHTMLOnTheFeed(t *testing.T) {
	a := testkit.New(t)
	cl := signedInMember(t, a, "member@example.test")
	a.CreateMemory(t, testkit.Content("<strong>Bold</strong> and <em>italic</em>"))

	cl.Get("/").Status(200).Contains("<strong>Bold</strong> and <em>italic</em>")
}

func TestStoredContentCheck_MemoryCard_PrintsMemoryContentThatPassesTheCheckAsHTML(t *testing.T) {
	a := testkit.New(t)
	content := `<strong>bold</strong> and <a href="https://example.com" target="_blank" rel="noopener noreferrer">a link</a>`
	a.CreateMemory(t, testkit.Content(content))

	signedInMember(t, a, "member@example.test").Get("/").Status(200).
		Contains(`<div class="memory-card__text">` + content + `</div>`)
	if ws := anyWarnings(t, a); len(ws) != 0 {
		t.Errorf("a warning was logged for content that passes the check: %v", ws)
	}
}

func TestStoredContentCheck_MemoryCard_PrintsMemoryContentThatFailsTheCheckEscapedAndLogsTheMemoryId(t *testing.T) {
	for name, content := range map[string]string{
		"a script tag":         `<p>Hi</p><script>alert(1)</script>`,
		"an onerror attribute": `<img src=x onerror=alert(1)>`,
		"a javascript href":    `<a href="javascript:alert(1)">click</a>`,
		"a tag not allowed":    `<iframe src="https://example.com"></iframe>`,
		"unclosed markup":      `text <strong`,
	} {
		t.Run(name, func(t *testing.T) {
			a := testkit.New(t)
			m := a.CreateMemory(t, testkit.Content(content))

			res := signedInMember(t, a, "member@example.test").Get("/").Status(200).
				Contains(`<div class="memory-card__text">` + sanitize.Escape(content).String() + `</div>`)
			if strings.Contains(res.Text(), content) {
				t.Errorf("the feed prints %q raw", content)
			}
			wantOneWarning(t, a, "memory_id", m.ID, content)
		})
	}
}

func TestStoredContentCheck_MemoryCard_PrintsClippingContentThatPassesTheCheckAsHTML(t *testing.T) {
	a := testkit.New(t)
	content := `<h2>Title</h2><p>Body</p><ul><li>One</li></ul>`
	m := a.CreateMemory(t)
	a.CreateClipping(t, m.ID, "https://example.com/page", testkit.ClippingContent(content))

	signedInMember(t, a, "member@example.test").Get("/").Status(200).
		Contains(`<div class="clipping-content-dialog__body">` + content + `</div>`)
	if ws := anyWarnings(t, a); len(ws) != 0 {
		t.Errorf("a warning was logged for content that passes the check: %v", ws)
	}
}

func TestStoredContentCheck_MemoryCard_PrintsClippingContentThatFailsTheCheckEscapedAndLogsTheClippingId(t *testing.T) {
	for name, content := range map[string]string{
		"a script tag":         `<p>Hi</p><script>alert(1)</script>`,
		"an onerror attribute": `<p onclick="x">Hi</p><img src=x onerror=alert(1)>`,
		"a javascript href":    `<a href="javascript:alert(1)">click</a>`,
		"a tag not allowed":    `<p>Hi</p><strong>there</strong>`,
		"unclosed markup":      `<p>text</p><h2`,
	} {
		t.Run(name, func(t *testing.T) {
			a := testkit.New(t)
			m := a.CreateMemory(t)
			clip := a.CreateClipping(t, m.ID, "https://example.com/page", testkit.ClippingContent(content))

			res := signedInMember(t, a, "member@example.test").Get("/").Status(200).
				Contains(`<div class="clipping-content-dialog__body">` + sanitize.Escape(content).String() + `</div>`)
			if strings.Contains(res.Text(), content) {
				t.Errorf("the feed prints %q raw", content)
			}
			wantOneWarning(t, a, "web_clipping_id", clip.ID, content)
		})
	}
}

// The author's name shows only when more than one users row exists
// (User::multipleExist counts every user, deactivated ones included).
func TestMemoryCard_AuthorOnlyWithTwoUsers(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "ana@example.test", store.RoleMember, testkit.Name("Ana <B>"))
	a.CreateMemory(t, testkit.Author(u.ID))
	cl := a.Client(t)
	cl.ActingAs(u)

	if body := cl.Get("/").Status(200).Text(); strings.Contains(body, "memory-card__author") {
		t.Error("the author shows with one user")
	}
	a.CreateUser(t, "gone@example.test", store.RoleMember, testkit.Deactivated())
	cl.Get("/").Status(200).Contains(`<span class="memory-card__footer-pipe">|</span>`).
		Contains(`<span class="memory-card__author">by Ana &lt;B&gt;</span>`)
}

// D64: the clipping's anchor is Blade's <a href="{{$url}}">{{ $text }}</a>
// byte for byte: the URL only e()-escaped, never percent-encoded or
// scheme-filtered, and the text the title or else the URL.
func TestMemoryCard_ClippingHrefAsBlade(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t)
	a.CreateClipping(t, m.ID, `https://en.wikipedia.org/wiki/Foo_(bar)?a=1&b='x'`)
	a.CreateClipping(t, m.ID, `javascript:alert(1)`)
	a.CreateClipping(t, m.ID, `https://example.com/café x"y`, testkit.ClippingTitle(`<script>alert(1)</script>`))
	a.CreateClipping(t, m.ID, `https://example.com/empty`, testkit.ClippingTitle(""))

	body := signedInMember(t, a, "member@example.test").Get("/").Status(200).Text()
	for _, want := range []string{
		`<a href="https://en.wikipedia.org/wiki/Foo_(bar)?a=1&amp;b=&#039;x&#039;">https://en.wikipedia.org/wiki/Foo_(bar)?a=1&amp;b=&#039;x&#039;</a>`,
		`<a href="javascript:alert(1)">javascript:alert(1)</a>`,
		`<a href="https://example.com/café x&quot;y">&lt;script&gt;alert(1)&lt;/script&gt;</a>`,
		`<a href="https://example.com/empty"></a>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the card lacks %s", want)
		}
	}
	if strings.Contains(body, "<script>alert(1)") {
		t.Error("a clipping title is printed raw")
	}
}

// A fetched title keeps the page's bytes, and the archived text's heading
// prints them as Blade does: a NUL stays, a bad byte is U+FFFD.
func TestMemoryCard_ClippingHeadingAsBlade(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t)
	a.CreateClipping(t, m.ID, "https://example.com/a", testkit.ClippingTitle("caf\xe9\x00 'x'"),
		testkit.ClippingContent("<p>Body</p>"))

	signedInMember(t, a, "member@example.test").Get("/").Status(200).
		Contains("<h2>caf\uFFFD\x00 &#039;x&#039;</h2>")
}

var (
	cardRE     = regexp.MustCompile(`(?s)<article class="memory-card">.*?</article>`)
	cardIDRE   = regexp.MustCompile(`action="/memories/(\d+)"`)
	cardDateRE = regexp.MustCompile(`<time datetime="([^"]*)">([^<]*)</time>`)
)

// feedCards maps each card on a feed page to its markup, by memory id, in
// page order.
func feedCards(t *testing.T, body string) (ids []int64, cards map[int64]string) {
	t.Helper()
	cards = map[int64]string{}
	for _, c := range cardRE.FindAllString(body, -1) {
		m := cardIDRE.FindStringSubmatch(c)
		if m == nil {
			t.Fatalf("a card without a delete form: %s", c)
		}
		var id int64
		fmt.Sscan(m[1], &id)
		ids = append(ids, id)
		cards[id] = c
	}
	return ids, cards
}

// Everything the card prints for one memory, in the card's order: media
// and clipping screenshots by id (not by "order"), children in the order
// they were attached, tags by tag id, falsy content not printed, and
// trashed rows left out.
func TestMemoryCard_Parts(t *testing.T) {
	a := testkit.New(t)
	cl := signedInMember(t, a, "member@example.test")
	a.CreateTag(t, "coffee", "coffee", false)
	m := a.CreateMemory(t, testkit.Title(""), testkit.Content("0"), testkit.MemoryDate("2026-01-05 00:00:00"),
		testkit.Children("Liam", "Emma"), testkit.Tags("park", "coffee"))
	clip := a.CreateClipping(t, m.ID, "https://example.com/a", testkit.ClippingTitle("A page"), testkit.ClippingContent("<p>Body</p>"))
	shot := a.CreateMedia(t, store.MediableWebClipping, clip.ID, testkit.MediaOrder(1))
	a.CreateMedia(t, store.MediableWebClipping, clip.ID, testkit.MediaOrder(0))
	a.CreateClipping(t, m.ID, "https://example.com/gone", testkit.ClippingTrashed())
	img1 := a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaOrder(5))
	img2 := a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaOrder(0))
	a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaProcessing())
	a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaFailed())
	a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaTrashed())
	audio := a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaAudio(), testkit.MediaProcessing())
	a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaMOV())
	video := a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaVideo())
	a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaVideo(), testkit.MediaFailed())

	body := cl.Get("/").Status(200).Text()
	_, cards := feedCards(t, body)
	card := cards[m.ID]
	inOrder := []string{
		`<h1 class="memory-card__title"></h1>`,
		"webclip, photo, audio, video",
		`<a href="https://example.com/a">A page</a>`,
		`<img src="/media/` + shot.Filename + `"`,
		`alt="A screenshot of the URL"`,
		`<h2>A page</h2>`,
		`<div class="clipping-content-dialog__body"><p>Body</p></div>`,
		`<source src="/media/` + audio.Filename + `" type="audio/mp4">`,
		`<img src="/media/` + img1.Filename + `">`,
		`<img src="/media/` + img2.Filename + `">`,
		"Processing image…",
		"Image processing failed",
		"Processing video…",
		`<video src="/media/` + video.Filename + `"`,
		"Video processing failed",
		`<time datetime="2026-01-05">Jan 5, 2026</time>`,
		`<span class="memory-card__child-label">Liam</span>`,
		`<span class="memory-card__child-label">Emma</span>`,
		`<form method="POST" action="/memories/` + fmt.Sprint(m.ID) + `" data-confirm-delete>`,
		`<input type="hidden" name="_token" value="` + cl.Token() + `" autocomplete="off">`,
		`<input type="hidden" name="_method" value="DELETE">`,
		`<div class="memory-card__tags">Tags: coffee, park</div>`,
	}
	rest := card
	for _, want := range inOrder {
		i := strings.Index(rest, want)
		if i < 0 {
			t.Fatalf("the card lacks %q after the previous parts:\n%s", want, card)
		}
		rest = rest[i+len(want):]
	}
	for _, absent := range []string{"memory-card__text", "https://example.com/gone"} {
		if strings.Contains(card, absent) {
			t.Errorf("the card shows %q", absent)
		}
	}
	if n := strings.Count(card, "<img src="); n != 4 {
		t.Errorf("%d img elements, want 4 (screenshot twice, two complete images)", n)
	}
}

// The card's date is the stored memory_date read as Eloquent reads it,
// printed as toDateString() and format('M j, Y') in its own offset
// (golden memory_dates.json, read side): hand-edited forms included.
func TestMemoryCard_DatesAsPHP(t *testing.T) {
	var g struct {
		Read []struct {
			Written *string
			Stored  struct{ Value json.RawMessage }
			ToDate  json.RawMessage `json:"to_date_string"`
			Card    json.RawMessage
		}
	}
	golden(t, "memory_dates.json", &g)
	a := testkit.New(t)
	author := a.CreateUser(t, "author@example.test", store.RoleMember)
	type want struct{ iso, human string }
	wants := map[int64]want{}
	for _, r := range g.Read {
		var iso, human string
		if r.Written == nil || json.Unmarshal(r.ToDate, &iso) != nil || json.Unmarshal(r.Card, &human) != nil {
			continue // PHP throws: TestFeed_NullMemoryDateIs500 and TestFeed_UnreadableMemoryDateIs500
		}
		stored := string(r.Stored.Value)
		var s string
		if json.Unmarshal(r.Stored.Value, &s) == nil {
			stored = s
		}
		m := a.CreateMemory(t, testkit.Author(author.ID), testkit.MemoryDate(stored))
		wants[m.ID] = want{iso, human}
	}
	// Offsets the golden's rows do not tell apart from UTC: the date is
	// the one in the stored offset (Carbon::parse, checked with PHP 8.5.13).
	for _, r := range []struct{ stored, iso, human string }{
		{"2026-01-14 02:00:00+05:00", "2026-01-14", "Jan 14, 2026"},
		{"2026-01-14 23:00:00-05:00", "2026-01-14", "Jan 14, 2026"},
	} {
		m := a.CreateMemory(t, testkit.Author(author.ID), testkit.MemoryDate(r.stored))
		wants[m.ID] = want{r.iso, r.human}
	}
	if len(wants) < 20 {
		t.Fatalf("only %d readable dates in memory_dates.json", len(wants))
	}
	cl := signedInMember(t, a, "member@example.test")
	seen := 0
	for page := 1; ; page++ {
		ids, cards := feedCards(t, cl.Get(fmt.Sprintf("/?page=%d", page)).Status(200).Text())
		if len(ids) == 0 {
			break
		}
		for _, id := range ids {
			d := cardDateRE.FindStringSubmatch(cards[id])
			if d == nil {
				t.Fatalf("memory %d: no date in the card", id)
			}
			if w := wants[id]; d[1] != w.iso || d[2] != w.human {
				t.Errorf("memory %d (%s): date %s / %s, PHP %s / %s", id, a.Memory(t, id).MemoryDate.V, d[1], d[2], w.iso, w.human)
			}
			seen++
		}
	}
	if seen != len(wants) {
		t.Errorf("%d cards over the pages, want %d", seen, len(wants))
	}
}
