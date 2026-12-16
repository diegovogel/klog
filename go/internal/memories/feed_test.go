package memories_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/diegovogel/klog/internal/memories"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// feedScenario is one scenario of testdata/golden/feed_order.json
// (go/tools/golden/php/feed_order.php).
type feedScenario struct {
	Name   string `json:"name"`
	Tables struct {
		Memories     [][]any `json:"memories"`      // id, title, content, memory_date, trashed
		Media        [][]any `json:"media"`         // id, mediable_type, mediable_id, type, mime_type, order, processing_status, trashed
		WebClippings [][]any `json:"web_clippings"` // id, memory_id, url, trashed
		Tags         [][]any `json:"tags"`          // id, name, slug, trashed
		Children     [][]any `json:"children"`      // id, name, trashed
		MemoryTag    [][]any `json:"memory_tag"`    // id, memory_id, tag_id
		ChildMemory  [][]any `json:"child_memory"`  // id, memory_id, child_id
	} `json:"tables"`
	Pages  [][]int64         `json:"pages"`
	Cards  []feedCard        `json:"cards"`
	Search []json.RawMessage `json:"search"`
}

type feedCard struct {
	ID         int64           `json:"id"`
	MemoryDate json.RawMessage `json:"memory_date"` // present (null) for a card PHP cannot render (D63)
	Types      []string        `json:"types"`
	Media      []int64         `json:"media"`
	Images     []int64         `json:"images"`
	Videos     []int64         `json:"videos"`
	Audio      []int64         `json:"audio"`
	Clippings  []struct {
		ID         int64  `json:"id"`
		Screenshot *int64 `json:"screenshot"`
	} `json:"clippings"`
	Children []int64 `json:"children"`
	Tags     []int64 `json:"tags"`
}

type feedOrder struct {
	SQLiteVersion string          `json:"sqlite_version"`
	FeedSQL       string          `json:"feed_sql"`
	FeedPlan      []string        `json:"feed_plan"`
	CardsPlan     json.RawMessage `json:"cards_plan"`
	Scenarios     []feedScenario  `json:"scenarios"`
}

func gText(v any) store.Text {
	if v == nil {
		return store.Text{}
	}
	return store.NewText(v.(string))
}

func gInt(v any) int64 { return int64(v.(float64)) }

func gTrash(v any) store.Text {
	if v.(bool) {
		return store.NewText("2026-01-15 12:00:00")
	}
	return store.Text{}
}

// rebuild writes a scenario's rows with their ids, for an author with id
// 1, and indexes the memories.
func rebuild(t *testing.T, a *testkit.App, s feedScenario) {
	t.Helper()
	if author := a.CreateUser(t, "golden@example.test", store.RoleMember, testkit.Name("Golden")); author.ID != 1 {
		t.Fatalf("author id %d", author.ID)
	}
	mediable := map[string]store.MediableType{`App\Models\Memory`: store.MediableMemory, `App\Models\WebClipping`: store.MediableWebClipping}
	write(t, a, func(ctx context.Context, tx *store.Tx) error {
		var errs []error
		for _, r := range s.Tables.Memories {
			errs = append(errs, store.ImportMemory(ctx, tx, store.Memory{ID: gInt(r[0]), Title: gText(r[1]), Content: gText(r[2]),
				MemoryDate: gText(r[3]), DeletedAt: gTrash(r[4]), UserID: 1}))
		}
		for _, r := range s.Tables.Media {
			typ, ok := mediable[r[1].(string)]
			if !ok {
				return fmt.Errorf("mediable type %v", r[1])
			}
			errs = append(errs, store.ImportMedia(ctx, tx, store.Media{ID: gInt(r[0]), MediableType: typ, MediableID: gInt(r[2]),
				Filename: "f", OriginalFilename: "f", MimeType: r[4].(string), Path: "p", Type: store.MediaType(r[3].(string)),
				Order: gInt(r[5]), ProcessingStatus: store.ProcessingStatus(r[6].(string)), DeletedAt: gTrash(r[7])}))
		}
		for _, r := range s.Tables.WebClippings {
			errs = append(errs, store.ImportWebClipping(ctx, tx, store.WebClipping{ID: gInt(r[0]), MemoryID: gInt(r[1]),
				URL: r[2].(string), DeletedAt: gTrash(r[3])}))
		}
		for _, r := range s.Tables.Tags {
			errs = append(errs, store.ImportTag(ctx, tx, store.Tag{ID: gInt(r[0]), Name: r[1].(string), Slug: r[2].(string),
				DeletedAt: gTrash(r[3])}))
		}
		for _, r := range s.Tables.Children {
			errs = append(errs, store.ImportChild(ctx, tx, store.Child{ID: gInt(r[0]), Name: r[1].(string), DeletedAt: gTrash(r[2])}))
		}
		for _, r := range s.Tables.MemoryTag {
			errs = append(errs, store.ImportMemoryTag(ctx, tx, store.Pivot{ID: gInt(r[0]), MemoryID: gInt(r[1]), OtherID: gInt(r[2])}))
		}
		for _, r := range s.Tables.ChildMemory {
			errs = append(errs, store.ImportChildMemory(ctx, tx, store.Pivot{ID: gInt(r[0]), MemoryID: gInt(r[1]), OtherID: gInt(r[2])}))
		}
		if err := errors.Join(errs...); err != nil {
			return err
		}
		_, err := store.RebuildSearchIndex(ctx, tx)
		return err
	})
}

func orEmpty(s []int64) []int64 {
	if s == nil {
		return []int64{}
	}
	return s
}

func mediaIDs(ms []store.Media) []int64 {
	out := []int64{}
	for _, m := range ms {
		out = append(out, m.ID)
	}
	return out
}

// TestFeed_TieOrderMatchesPHP: every feed_order.json scenario, rebuilt with
// the same ids, gives PHP's pages (ties across page boundaries, trashed
// rows, NULL and mixed-format dates) and, for every card, PHP's media,
// images, videos, audio, clippings, screenshots, children, tags and types.
// A page holding a NULL-dated memory fails, as the card does in PHP (D63).
func TestFeed_TieOrderMatchesPHP(t *testing.T) {
	var g feedOrder
	loadGolden(t, "feed_order.json", &g)
	if len(g.Scenarios) < 4 {
		t.Fatalf("feed_order.json has %d scenarios", len(g.Scenarios))
	}
	for _, s := range g.Scenarios {
		t.Run(s.Name, func(t *testing.T) {
			a := testkit.New(t)
			rebuild(t, a, s)
			cards := map[int64]feedCard{}
			for _, c := range s.Cards {
				cards[c.ID] = c
			}
			for n, want := range s.Pages {
				rows, _, err := store.FeedPage(context.Background(), a.Store.Read(), memories.PerPage, n+1)
				if err != nil {
					t.Fatal(err)
				}
				got := []int64{}
				nullDate := false
				for _, m := range rows {
					got = append(got, m.ID)
					nullDate = nullDate || cards[m.ID].MemoryDate != nil
				}
				if !slices.Equal(got, want) {
					t.Errorf("page %d: %v, want %v", n+1, got, want)
				}
				page, err := memories.Feed(context.Background(), a.Store.Read(), n+1, a.Clock().Now())
				if nullDate {
					if err == nil {
						t.Errorf("page %d holds a NULL memory_date and did not fail", n+1)
					}
					continue
				}
				if err != nil {
					t.Fatalf("page %d: %v", n+1, err)
				}
				if page.Total != len(s.Search) || page.Page != n+1 || page.PerPage != 10 || len(page.Cards) != len(want) {
					t.Errorf("page %d: total %d, page %d, per page %d, %d cards", n+1, page.Total, page.Page, page.PerPage, len(page.Cards))
				}
				for _, c := range page.Cards {
					checkCard(t, c, cards[c.Memory.ID])
				}
			}
		})
	}
}

func checkCard(t *testing.T, c memories.Card, want feedCard) {
	t.Helper()
	id := c.Memory.ID
	check := func(what string, got, want []int64) {
		t.Helper()
		if !slices.Equal(got, orEmpty(want)) {
			t.Errorf("memory %d %s: %v, want %v", id, what, got, orEmpty(want))
		}
	}
	var all []store.Media
	all = append(append(append(all, c.Images...), c.Videos...), c.Audio...)
	got := mediaIDs(all)
	slices.Sort(got)
	wantAll := slices.Clone(orEmpty(want.Media))
	slices.Sort(wantAll)
	check("media", got, wantAll)
	check("images", mediaIDs(c.Images), want.Images)
	check("videos", mediaIDs(c.Videos), want.Videos)
	check("audio", mediaIDs(c.Audio), want.Audio)
	var clips, shots, wantClips, wantShots []int64
	for _, cc := range c.Clippings {
		clips = append(clips, cc.Clipping.ID)
		shot := int64(0)
		if cc.Screenshot != nil {
			shot = cc.Screenshot.ID
		}
		shots = append(shots, shot)
	}
	for _, wc := range want.Clippings {
		wantClips = append(wantClips, wc.ID)
		shot := int64(0)
		if wc.Screenshot != nil {
			shot = *wc.Screenshot
		}
		wantShots = append(wantShots, shot)
	}
	check("clippings", orEmpty(clips), wantClips)
	check("screenshots", orEmpty(shots), wantShots)
	var children, tags []int64
	for _, ch := range c.Children {
		children = append(children, ch.ID)
	}
	for _, tg := range c.Tags {
		tags = append(tags, tg.ID)
	}
	check("children", orEmpty(children), want.Children)
	check("tags", orEmpty(tags), want.Tags)
	if !slices.Equal(c.Types, want.Types) || c.Types == nil {
		t.Errorf("memory %d types %#v, want %#v", id, c.Types, want.Types)
	}
	if c.Author != "Golden" || c.ShowAuthor {
		t.Errorf("memory %d: author %q shown %v, want Golden not shown (one user)", id, c.Author, c.ShowAuthor)
	}
	if !c.Memory.MemoryDate.Valid || c.Date.Format("2006-01-02") != c.Memory.MemoryDate.V[:10] {
		t.Errorf("memory %d: date %v from %q", id, c.Date, c.Memory.MemoryDate.V)
	}
}

// feedStatements runs Feed for page under a statement observer and
// returns the statements it ran.
func feedStatements(t *testing.T, a *testkit.App, page int) (memories.FeedPage, []string, error) {
	t.Helper()
	var statements []string
	ctx := store.ObserveStatements(context.Background(), func(q string) { statements = append(statements, q) })
	p, err := memories.Feed(ctx, a.Store.Read(), page, a.Clock().Now())
	return p, statements, err
}

// TestFeed_PlanUsesTheDateIndex: the page query Feed runs walks
// memories_memory_date_index, the index PHP's plan uses (feed_order.json's
// feed_plan), so a schema or query change that loses it is noticed.
func TestFeed_PlanUsesTheDateIndex(t *testing.T) {
	var g feedOrder
	loadGolden(t, "feed_order.json", &g)
	if !slices.ContainsFunc(g.FeedPlan, func(s string) bool { return strings.Contains(s, "memories_memory_date_index") }) {
		t.Fatalf("PHP's feed plan %q no longer uses the date index: revisit the tie order", g.FeedPlan)
	}
	a := testkit.New(t)
	a.CreateMemory(t)
	_, statements, err := feedStatements(t, a, 1)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(statements, func(q string) bool { return strings.Contains(q, "ORDER BY memory_date DESC") })
	if i < 0 {
		t.Fatalf("no page query among %q", statements)
	}
	rows, err := a.Store.Read().QueryContext(context.Background(), "EXPLAIN QUERY PLAN "+statements[i], memories.PerPage, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(plan, func(s string) bool { return strings.Contains(s, "USING INDEX memories_memory_date_index") }) ||
		slices.ContainsFunc(plan, func(s string) bool { return strings.Contains(s, "TEMP B-TREE") }) {
		t.Errorf("plan of %q: %q", statements[i], plan)
	}
}

// TestFeed_QueryCountIsConstant: a page of 1 card and a page of 10 cards
// with media, clippings with screenshots, tags and children run the same
// statements: the count, the page and LoadCardData's seven.
func TestFeed_QueryCountIsConstant(t *testing.T) {
	a := testkit.New(t)
	full := func(i int) {
		m := a.CreateMemory(t, testkit.Tags(fmt.Sprintf("tag %d", i), "shared"), testkit.Children(fmt.Sprintf("Kid %d", i)),
			testkit.Content("<p>text</p>"))
		a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaImage())
		a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaVideo())
		a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaAudio())
		c := a.CreateClipping(t, m.ID, fmt.Sprintf("https://example.com/%d", i))
		a.CreateMedia(t, store.MediableWebClipping, c.ID)
	}
	full(0)
	one, oneStatements, err := feedStatements(t, a, 1)
	if err != nil || len(one.Cards) != 1 {
		t.Fatalf("%d cards, %v", len(one.Cards), err)
	}
	for i := 1; i < 12; i++ {
		full(i)
	}
	ten, tenStatements, err := feedStatements(t, a, 1)
	if err != nil || len(ten.Cards) != 10 {
		t.Fatalf("%d cards, %v", len(ten.Cards), err)
	}
	// The IN lists grow with the page; nothing else may.
	inList := regexp.MustCompile(`\?(\s*,\s*\?)*`)
	for i := range oneStatements {
		oneStatements[i] = inList.ReplaceAllString(oneStatements[i], "?")
	}
	for i := range tenStatements {
		tenStatements[i] = inList.ReplaceAllString(tenStatements[i], "?")
	}
	if len(oneStatements) != 9 || !slices.Equal(oneStatements, tenStatements) {
		t.Errorf("1 card: %d statements, 10 cards: %d statements (want 9 each, the same)", len(oneStatements), len(tenStatements))
	}
	for _, c := range ten.Cards {
		if len(c.Images) != 1 || len(c.Videos) != 1 || len(c.Audio) != 1 || len(c.Clippings) != 1 ||
			c.Clippings[0].Screenshot == nil || len(c.Tags) != 2 || len(c.Children) != 1 {
			t.Errorf("memory %d: card %+v", c.Memory.ID, c)
		}
	}
	// An empty page runs the count only.
	empty := testkit.New(t)
	if _, s, err := feedStatements(t, empty, 1); err != nil || len(s) != 1 {
		t.Errorf("empty feed: %d statements, %v", len(s), err)
	}
}

// TestFeed_HugePage: D66 through Feed. Page 922337203685477582 (its offset
// overflows int64) is an error with a memory present, and no page query
// runs; with none it is the empty state, as is page 922337203685477581.
func TestFeed_HugePage(t *testing.T) {
	a := testkit.New(t)
	for _, page := range []int{922337203685477582, math.MaxInt64, 922337203685477581} {
		p, statements, err := feedStatements(t, a, page)
		if err != nil || len(p.Cards) != 0 || p.Total != 0 || len(statements) != 1 {
			t.Errorf("no memories, page %d: %+v, %d statements, %v", page, p, len(statements), err)
		}
	}
	a.CreateMemory(t)
	for _, page := range []int{922337203685477582, math.MaxInt64} {
		_, statements, err := feedStatements(t, a, page)
		if !errors.Is(err, store.ErrFeedPageOverflow) || len(statements) != 1 {
			t.Errorf("one memory, page %d: %v after %d statements, want ErrFeedPageOverflow after the count", page, err, len(statements))
		}
	}
	p, _, err := feedStatements(t, a, 922337203685477581)
	if err != nil || len(p.Cards) != 0 || p.Total != 1 {
		t.Errorf("one memory, page 922337203685477581: %+v, %v; want the empty state", p, err)
	}
}

// TestFeed_NullOrUnreadableDateFails: a card whose memory_date is NULL or
// does not parse fails the page (D63), and every other page still renders.
func TestFeed_NullOrUnreadableDateFails(t *testing.T) {
	for _, stored := range []any{nil, "not a date"} {
		a := testkit.New(t)
		bad := a.CreateMemory(t)
		write(t, a, func(ctx context.Context, tx *store.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE memories SET memory_date = ? WHERE id = ?`, stored, bad.ID)
			return err
		})
		if _, err := memories.Feed(context.Background(), a.Store.Read(), 1, a.Clock().Now()); err == nil {
			t.Errorf("memory_date %v: the page did not fail", stored)
		}
		if p, err := memories.Feed(context.Background(), a.Store.Read(), 2, a.Clock().Now()); err != nil || len(p.Cards) != 0 {
			t.Errorf("memory_date %v: page 2: %+v, %v", stored, p, err)
		}
	}
}
