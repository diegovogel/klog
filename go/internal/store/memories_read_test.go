package store_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// feedOrderGolden is testdata/golden/feed_order.json (go/tools/golden/php/
// feed_order.php): PHP's feed pages and card orders over fixed rows.
type feedOrderGolden struct {
	SQLiteVersion string          `json:"sqlite_version"`
	FeedSQL       string          `json:"feed_sql"`
	FeedPlan      json.RawMessage `json:"feed_plan"`
	CardsPlan     json.RawMessage `json:"cards_plan"`
	Scenarios     []feedScenario  `json:"scenarios"`
}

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
	Pages  [][]int64  `json:"pages"`
	Cards  []feedCard `json:"cards"`
	Search []struct {
		RowID        int64  `json:"rowid"`
		Title        string `json:"title"`
		Content      string `json:"content"`
		TagNames     string `json:"tag_names"`
		ClippingURLs string `json:"clipping_urls"`
	} `json:"search"`
}

type feedCard struct {
	ID         int64           `json:"id"`
	MemoryDate json.RawMessage `json:"memory_date"`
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

func loadFeedOrder(t *testing.T) feedOrderGolden {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "testdata", "golden", "feed_order.json"))
	if err != nil {
		t.Fatal(err)
	}
	var g struct {
		Meta json.RawMessage `json:"meta"`
		Data feedOrderGolden `json:"data"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&g); err != nil {
		t.Fatalf("feed_order.json: %v", err)
	}
	if len(g.Data.Scenarios) == 0 {
		t.Fatal("feed_order.json has no scenarios")
	}
	return g.Data
}

// goldenTrash is the deleted_at the golden's trashed rows get here.
const goldenTrash = "2026-01-15 12:00:00"

func gText(v any) store.Text {
	if v == nil {
		return store.Text{}
	}
	return store.NewText(v.(string))
}

func gInt(v any) int64 { return int64(v.(float64)) }

func gTrash(v any) store.Text {
	if v.(bool) {
		return store.NewText(goldenTrash)
	}
	return store.Text{}
}

// importScenario writes a scenario's rows with their ids, through the
// importer's inserts, for an author with id 1.
func importScenario(t *testing.T, a *testkit.App, s int, g feedOrderGolden) {
	t.Helper()
	author := a.CreateUser(t, "golden@example.test", store.RoleMember)
	if author.ID != 1 {
		t.Fatalf("author id %d", author.ID)
	}
	tables := g.Scenarios[s].Tables
	mediable := map[string]store.MediableType{`App\Models\Memory`: store.MediableMemory, `App\Models\WebClipping`: store.MediableWebClipping}
	appWrite(t, a, func(ctx context.Context, tx *store.Tx) error {
		var errs []error
		for _, r := range tables.Memories {
			errs = append(errs, store.ImportMemory(ctx, tx, store.Memory{ID: gInt(r[0]), Title: gText(r[1]), Content: gText(r[2]),
				MemoryDate: gText(r[3]), DeletedAt: gTrash(r[4]), UserID: 1}))
		}
		for _, r := range tables.Media {
			typ, ok := mediable[r[1].(string)]
			if !ok {
				return fmt.Errorf("mediable type %v", r[1])
			}
			errs = append(errs, store.ImportMedia(ctx, tx, store.Media{ID: gInt(r[0]), MediableType: typ, MediableID: gInt(r[2]),
				Filename: "f", OriginalFilename: "f", MimeType: r[4].(string), Path: "p", Type: store.MediaType(r[3].(string)),
				Order: gInt(r[5]), ProcessingStatus: store.ProcessingStatus(r[6].(string)), DeletedAt: gTrash(r[7])}))
		}
		for _, r := range tables.WebClippings {
			errs = append(errs, store.ImportWebClipping(ctx, tx, store.WebClipping{ID: gInt(r[0]), MemoryID: gInt(r[1]),
				URL: r[2].(string), DeletedAt: gTrash(r[3])}))
		}
		for _, r := range tables.Tags {
			errs = append(errs, store.ImportTag(ctx, tx, store.Tag{ID: gInt(r[0]), Name: r[1].(string), Slug: r[2].(string), DeletedAt: gTrash(r[3])}))
		}
		for _, r := range tables.Children {
			errs = append(errs, store.ImportChild(ctx, tx, store.Child{ID: gInt(r[0]), Name: r[1].(string), DeletedAt: gTrash(r[2])}))
		}
		for _, r := range tables.MemoryTag {
			errs = append(errs, store.ImportMemoryTag(ctx, tx, store.Pivot{ID: gInt(r[0]), MemoryID: gInt(r[1]), OtherID: gInt(r[2])}))
		}
		for _, r := range tables.ChildMemory {
			errs = append(errs, store.ImportChildMemory(ctx, tx, store.Pivot{ID: gInt(r[0]), MemoryID: gInt(r[1]), OtherID: gInt(r[2])}))
		}
		if err := errors.Join(errs...); err != nil {
			return err
		}
		_, err := store.RebuildSearchIndex(ctx, tx)
		return err
	})
}

// TestFeedPage_OrderMatchesGolden: every scenario's pages, ties, trashed
// rows, NULL and mixed-format dates included, come in PHP's order, and the
// search rows the rebuild writes are the ones PHP's observer wrote.
func TestFeedPage_OrderMatchesGolden(t *testing.T) {
	g := loadFeedOrder(t)
	for i, s := range g.Scenarios {
		t.Run(s.Name, func(t *testing.T) {
			a := testkit.New(t)
			importScenario(t, a, i, g)
			for n, want := range s.Pages {
				rows, _, err := store.FeedPage(context.Background(), a.Store.Read(), 10, n+1)
				if err != nil {
					t.Fatal(err)
				}
				var got []int64
				for _, m := range rows {
					got = append(got, m.ID)
				}
				if !slices.Equal(got, want) {
					t.Errorf("page %d: %v, want %v", n+1, got, want)
				}
			}
			for _, r := range s.Search {
				wantSearchRow(t, a.Store.Read(), r.RowID, r.Title, r.Content, r.TagNames, r.ClippingURLs)
			}
			if n := count(t, a.Store.Read(), `SELECT count(*) FROM memories_fts`); n != len(s.Search) {
				t.Errorf("%d search rows, want %d", n, len(s.Search))
			}
		})
	}
}

// TestLoadCardData_Orders: the card data of the golden's "cards" scenario
// in PHP's orders: media, clippings and screenshots by id (not "order"),
// tags by tag id, children by child_memory row; trashed rows left out.
func TestLoadCardData_Orders(t *testing.T) {
	g := loadFeedOrder(t)
	s := slices.IndexFunc(g.Scenarios, func(s feedScenario) bool { return s.Name == "cards" })
	if s < 0 {
		t.Fatal(`feed_order.json has no "cards" scenario`)
	}
	a := testkit.New(t)
	importScenario(t, a, s, g)
	ctx := context.Background()
	rows, _, err := store.FeedPage(ctx, a.Store.Read(), 10, 1)
	if err != nil {
		t.Fatal(err)
	}
	d, err := store.LoadCardData(ctx, a.Store.Read(), rows)
	if err != nil {
		t.Fatal(err)
	}
	ids := func(n int, id func(int) int64) []int64 {
		out := []int64{}
		for i := range n {
			out = append(out, id(i))
		}
		return out
	}
	cards := g.Scenarios[s].Cards
	if len(cards) != len(rows) {
		t.Fatalf("%d cards, golden has %d", len(rows), len(cards))
	}
	for i, want := range cards {
		m := rows[i].ID
		if m != want.ID {
			t.Fatalf("card %d is memory %d, want %d", i, m, want.ID)
		}
		check := func(what string, got, want []int64) {
			if want == nil {
				want = []int64{}
			}
			if !slices.Equal(got, want) {
				t.Errorf("memory %d %s: %v, want %v", m, what, got, want)
			}
		}
		check("media", ids(len(d.Media[m]), func(j int) int64 { return d.Media[m][j].ID }), want.Media)
		check("tags", ids(len(d.Tags[m]), func(j int) int64 { return d.Tags[m][j].ID }), want.Tags)
		check("children", ids(len(d.Children[m]), func(j int) int64 { return d.Children[m][j].ID }), want.Children)
		var wantClips, wantShots, gotShots []int64
		for _, c := range want.Clippings {
			wantClips = append(wantClips, c.ID)
			shot := int64(0)
			if c.Screenshot != nil {
				shot = *c.Screenshot
			}
			wantShots = append(wantShots, shot)
		}
		check("clippings", ids(len(d.Clippings[m]), func(j int) int64 { return d.Clippings[m][j].ID }), wantClips)
		for _, c := range d.Clippings[m] {
			gotShots = append(gotShots, d.Screenshots[c.ID].ID)
		}
		check("screenshots", gotShots, wantShots)
		if u, ok := d.Users[rows[i].UserID]; !ok || u.Email != "golden@example.test" {
			t.Errorf("memory %d: author %+v", m, u)
		}
	}
	if d.MultipleUsers {
		t.Error("one user counts as several")
	}
	a.CreateUser(t, "deactivated@example.test", store.RoleMember, testkit.Deactivated())
	if d, err = store.LoadCardData(ctx, a.Store.Read(), rows); err != nil || !d.MultipleUsers {
		t.Errorf("a second (deactivated) user: MultipleUsers %v, %v", d.MultipleUsers, err)
	}
}

func TestLoadCardData_SevenStatements(t *testing.T) {
	a := testkit.New(t)
	var memories []store.Memory
	load := func(ms []store.Memory) int {
		t.Helper()
		var n int
		ctx := store.ObserveStatements(context.Background(), func(string) { n++ })
		if _, err := store.LoadCardData(ctx, a.Store.Read(), ms); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := load(nil); n != 0 {
		t.Errorf("no memories: %d statements", n)
	}
	for i := range 10 {
		m := a.CreateMemory(t, testkit.TagPairs(fmt.Sprintf("t%d", i), fmt.Sprintf("t%d", i)), testkit.Children(fmt.Sprintf("c%d", i)))
		if i%2 == 0 {
			a.CreateMedia(t, store.MediableMemory, m.ID)
			c := a.CreateClipping(t, m.ID, "https://example.com/")
			a.CreateMedia(t, store.MediableWebClipping, c.ID)
		}
		memories = append(memories, m)
	}
	plain := a.CreateMemory(t)
	for _, c := range []struct {
		name string
		ms   []store.Memory
	}{
		{"one plain memory", []store.Memory{plain}},
		{"one full memory", memories[:1]},
		{"ten memories", memories},
	} {
		if n := load(c.ms); n != 7 {
			t.Errorf("%s: %d statements, want 7", c.name, n)
		}
	}
}

func TestFeedPage_OverflowIs500WithRows(t *testing.T) {
	a := testkit.New(t)
	ctx := context.Background()
	var statements []string
	octx := store.ObserveStatements(ctx, func(q string) { statements = append(statements, q) })

	// No memories: the empty page, whatever the number (paginate never
	// reaches forPage).
	rows, total, err := store.FeedPage(octx, a.Store.Read(), 10, 922337203685477582)
	if err != nil || rows != nil || total != 0 || len(statements) != 1 {
		t.Errorf("no memories: %v, %d, %v after %d statements", rows, total, err, len(statements))
	}

	a.CreateMemory(t)
	for _, c := range []struct {
		page int
		err  bool
	}{
		{922337203685477581, false}, // offset 9223372036854775800 fits
		{922337203685477582, true},
		{9223372036854775807, true},
	} {
		statements = nil
		rows, total, err := store.FeedPage(octx, a.Store.Read(), 10, c.page)
		if c.err {
			if !errors.Is(err, store.ErrFeedPageOverflow) || len(statements) != 1 || strings.Contains(statements[0], "OFFSET") {
				t.Errorf("page %d: %v after %q", c.page, err, statements)
			}
			continue
		}
		if err != nil || len(rows) != 0 || total != 1 || len(statements) != 2 {
			t.Errorf("page %d: %v, %d, %v after %d statements", c.page, rows, total, err, len(statements))
		}
	}
	if _, _, err := store.FeedPage(ctx, a.Store.Read(), 10, 0); err == nil {
		t.Error("page 0 is accepted")
	}
}

// TestExists_BindsLikePHP: a validated id is bound as Laravel binds it, so
// SQLite's affinity answers as it does for PHP: " 1", "+2" and "1.0" match
// the INTEGER id, text that is not a number never does.
func TestExists_BindsLikePHP(t *testing.T) {
	a := testkit.New(t)
	ctx := context.Background()
	a.CreateChild(t, "Amy", false)
	a.CreateChild(t, "Bea", true)
	a.CreateTag(t, "sun", "sun", false)
	a.CreateTag(t, "rain", "rain", true)
	for _, c := range []struct {
		raw         any
		child, tag2 bool
		tag1        bool
	}{
		{" 1", true, false, true},
		{"+2", true, false, false},
		{"1.0", true, false, true},
		{1, true, false, true},
		{int64(2), true, false, false},
		{true, true, false, true},
		{1.0, true, false, true},
		{"1a", false, false, false},
		{"0x1", false, false, false},
		{"3", false, false, false},
	} {
		child, err := store.ChildExistsWithTrashed(ctx, a.Store.Read(), c.raw)
		if err != nil {
			t.Fatal(err)
		}
		tag, err := store.TagExists(ctx, a.Store.Read(), c.raw)
		if err != nil {
			t.Fatal(err)
		}
		if child != c.child || tag != c.tag1 {
			t.Errorf("%#v: child exists %v, tag exists %v; want %v, %v", c.raw, child, tag, c.child, c.tag1)
		}
	}
	// A trashed child exists (exists:children,id); a trashed tag does not.
	if ok, _ := store.ChildExistsWithTrashed(ctx, a.Store.Read(), "2"); !ok {
		t.Error("the trashed child does not exist")
	}
	if ok, _ := store.TagExists(ctx, a.Store.Read(), "2"); ok {
		t.Error("the trashed tag exists")
	}
	if _, err := store.TagExists(ctx, a.Store.Read(), []string{"1"}); err == nil {
		t.Error("an array is bound")
	}
}

func TestMemoriesForDelete_NumericBefore(t *testing.T) {
	a := testkit.New(t)
	ctx := context.Background()
	for _, d := range []string{"2024-01-15 00:00:00", "2024-06-15 00:00:00", "2023-05-01 00:00:00", "0001-01-01 00:00:00"} {
		a.CreateMemory(t, testkit.MemoryDate(d))
	}
	a.CreateMemory(t, testkit.MemoryDate("2020-01-01 00:00:00"), testkit.Trashed())
	str := func(s string) *string { return &s }
	for _, c := range []struct {
		before *string
		want   []int64
	}{
		{nil, []int64{1, 2, 3, 4}},
		{str("2024-06-01"), []int64{1, 3, 4}},
		{str("2024-06-15 00:00:00"), []int64{1, 3, 4}},
		{str("3a"), []int64{1, 2, 3, 4}},
		{str("0x1"), []int64{4}},
		{str("  "), nil},
		// A number by SQLite's affinity matches nothing on PHP's NUMERIC
		// column (D65), though as text '2023-05-01' < '2024'.
		{str("2024"), nil},
		{str(" 3"), nil},
		{str("3e0"), nil},
		{str("1e999"), nil},
	} {
		rows, err := store.MemoriesForDelete(ctx, a.Store.Read(), c.before)
		if err != nil {
			t.Fatal(err)
		}
		var got []int64
		for _, m := range rows {
			got = append(got, m.ID)
		}
		if !slices.Equal(got, c.want) {
			b := "nil"
			if c.before != nil {
				b = fmt.Sprintf("%q", *c.before)
			}
			t.Errorf("before %s: %v, want %v", b, got, c.want)
		}
	}
}

func TestOptionLists_ByNameThenID(t *testing.T) {
	a := testkit.New(t)
	ctx := context.Background()
	for _, n := range []string{"Zed", "amy", "Amy", "Bea"} {
		a.CreateChild(t, n, false)
		a.CreateTag(t, n, strings.ToLower(n)+n, false)
	}
	a.CreateChild(t, "Gone", true)
	a.CreateTag(t, "Gone", "gone", true)
	children, err := store.ChildrenByName(ctx, a.Store.Read())
	if err != nil {
		t.Fatal(err)
	}
	tags, err := store.TagsByName(ctx, a.Store.Read())
	if err != nil {
		t.Fatal(err)
	}
	var cn, tn []string
	for _, c := range children {
		cn = append(cn, c.Name)
	}
	for _, t := range tags {
		tn = append(tn, t.Name)
	}
	// BINARY collation: uppercase first.
	want := []string{"Amy", "Bea", "Zed", "amy"}
	if !slices.Equal(cn, want) || !slices.Equal(tn, want) {
		t.Errorf("children %q, tags %q; want %q", cn, tn, want)
	}
	if d, err := store.LatestMemoryDate(ctx, a.Store.Read()); err != nil || d.Valid {
		t.Errorf("no memories: latest %v, %v", d, err)
	}
	a.CreateMemory(t, testkit.MemoryDate("2026-01-02 00:00:00"))
	a.CreateMemory(t, testkit.MemoryDate("2026-01-09 00:00:00"), testkit.Trashed())
	a.CreateMemory(t, testkit.MemoryDate("2026-01-05"))
	if d, err := store.LatestMemoryDate(ctx, a.Store.Read()); err != nil || d != store.NewText("2026-01-05") {
		t.Errorf("latest %v, %v", d, err)
	}
}
