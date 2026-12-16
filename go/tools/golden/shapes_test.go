package main

import (
	"bytes"
	"cmp"
	"compress/flate"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/diegovogel/klog/parity/harness"
	"github.com/diegovogel/klog/tools/internal/phptests"
)

// The shape tests read the phase-5 goldens (feed_order, pagination,
// ascii_en, slugs, mimetypes, memory_dates, stored_check and the memory
// store's case of http_errors) and fail when one lost a part the Go tests
// rely on, or when PHP's answer moved off a fact the port is built on (the
// feed's tie order, the card's orders, D65, D66, D67). They read only the
// committed files, so they run without PHP.

// goldenData decodes the data block of testdata/golden/name into v.
func goldenData(t *testing.T, name string, v any) {
	t.Helper()
	mod, err := harness.ModuleDir()
	if err != nil {
		t.Fatal(err)
	}
	g, err := loadGolden(filepath.Join(goldenDir(mod), name))
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(g.Data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
}

// gstr is a golden string (lib.php): a JSON string, {"b64": ...} for bytes
// that are not UTF-8, or {"deflate": ..., "len": ..., "sha256": ...}.
type gstr string

func (g *gstr) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '"' {
		return json.Unmarshal(b, (*string)(g))
	}
	var o struct {
		B64     *string `json:"b64"`
		Deflate *string `json:"deflate"`
		Len     int     `json:"len"`
		SHA256  string  `json:"sha256"`
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&o); err != nil {
		return err
	}
	switch {
	case o.B64 != nil:
		raw, err := base64.StdEncoding.DecodeString(*o.B64)
		*g = gstr(raw)
		return err
	case o.Deflate != nil:
		packed, err := base64.StdEncoding.DecodeString(*o.Deflate)
		if err != nil {
			return err
		}
		raw, err := io.ReadAll(flate.NewReader(bytes.NewReader(packed)))
		if err != nil {
			return err
		}
		sum := sha256.Sum256(raw)
		if len(raw) != o.Len || hex.EncodeToString(sum[:]) != o.SHA256 {
			return fmt.Errorf("a deflated golden string does not match its length and hash")
		}
		*g = gstr(raw)
		return nil
	}
	return fmt.Errorf("unknown golden string %s", b)
}

type feedScenario struct {
	Name   string
	Tables struct {
		Memories     [][5]any `json:"memories"`      // id, title, content, memory_date, trashed
		Media        [][8]any `json:"media"`         // id, mediable_type, mediable_id, type, mime, order, status, trashed
		WebClippings [][4]any `json:"web_clippings"` // id, memory_id, url, trashed
		Tags         [][4]any `json:"tags"`          // id, name, slug, trashed
		Children     [][3]any `json:"children"`      // id, name, trashed
		MemoryTag    [][3]int `json:"memory_tag"`    // id, memory_id, tag_id
		ChildMemory  [][3]int `json:"child_memory"`  // id, memory_id, child_id
	}
	Pages [][]int
	Cards []struct {
		ID         int
		MemoryDate *string `json:"memory_date"`
		Types      []string
		Media      []int
		Images     []int
		Videos     []int
		Audio      []int
		Clippings  []struct {
			ID         int
			Screenshot *int
		}
		Children []int
		Tags     []int
	}
	Search []struct {
		RowID        int `json:"rowid"`
		Title        string
		Content      string
		TagNames     string `json:"tag_names"`
		ClippingURLs string `json:"clipping_urls"`
	}
}

type feedOrder struct {
	SQLiteVersion string   `json:"sqlite_version"`
	FeedSQL       string   `json:"feed_sql"`
	FeedPlan      []string `json:"feed_plan"`
	Scenarios     []feedScenario
	CardsPlan     []struct {
		SQL      string
		Bindings []any
		Plan     []string
	} `json:"cards_plan"`
}

func num(v any) int { return int(v.(float64)) }

// TestGoldenFeedOrder_TieOrder: PHP's feed lists live memories by
// memory_date descending, compared as text (stored forms that differ only in
// shape sort apart), NULL last, and equal dates by id descending: SQLite
// walks memories_memory_date_index backwards. Go writes that ORDER BY out.
func TestGoldenFeedOrder_TieOrder(t *testing.T) {
	var g feedOrder
	goldenData(t, "feed_order.json", &g)
	if !slices.Equal(g.FeedPlan, []string{"SCAN memories USING INDEX memories_memory_date_index"}) {
		t.Errorf("feed plan %q", g.FeedPlan)
	}
	if want := `order by "memory_date" desc limit 10 offset 0`; !strings.HasSuffix(g.FeedSQL, want) {
		t.Errorf("feed SQL %q does not end %q", g.FeedSQL, want)
	}
	names := []string{}
	for _, s := range g.Scenarios {
		names = append(names, s.Name)
		type row struct {
			id   int
			date *string
		}
		var live []row
		for _, m := range s.Tables.Memories {
			if m[4].(bool) {
				continue
			}
			r := row{id: num(m[0])}
			if d, ok := m[3].(string); ok {
				r.date = &d
			}
			live = append(live, r)
		}
		slices.SortFunc(live, func(a, b row) int {
			switch {
			case a.date == nil && b.date != nil:
				return 1
			case a.date != nil && b.date == nil:
				return -1
			case a.date != nil && *a.date != *b.date:
				return -strings.Compare(*a.date, *b.date)
			}
			return -cmp.Compare(a.id, b.id)
		})
		var want, got []int
		for _, r := range live {
			want = append(want, r.id)
		}
		for i, p := range s.Pages {
			if len(p) > 10 || i < len(s.Pages)-1 && len(p) != 10 {
				t.Errorf("%s: page %d has %d memories", s.Name, i+1, len(p))
			}
			got = append(got, p...)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: PHP's feed order is %v, not memory_date DESC, id DESC (%v)", s.Name, got, want)
		}
	}
	for _, want := range []string{"three tied", "eleven with a tie across the page boundary",
		"twenty-five with trashed rows, NULL and mixed formats", "cards"} {
		if !slices.Contains(names, want) {
			t.Errorf("no scenario %q", want)
		}
	}
}

// TestGoldenFeedOrder_CardOrders: the orders PHP's card takes from SQLite's
// plans. Media come in id order (the plan uses the morphs index on
// mediable_type and mediable_id, not the one with "order"), and a clipping's
// screenshot is its live media row with the lowest id; clippings and tags
// come in id order; children come in child_memory row order (the eager load
// scans the pivot), which is attach order, not child id order. Trashed rows
// are left out everywhere.
func TestGoldenFeedOrder_CardOrders(t *testing.T) {
	var g feedOrder
	goldenData(t, "feed_order.json", &g)
	i := slices.IndexFunc(g.Scenarios, func(s feedScenario) bool { return s.Name == "cards" })
	if i < 0 {
		t.Fatal("no cards scenario")
	}
	s := g.Scenarios[i]
	media := map[[2]any][]int{} // [type, id] -> live media ids in id order
	mediaType := map[int]string{}
	for _, m := range s.Tables.Media {
		if !m[7].(bool) {
			k := [2]any{m[1], num(m[2])}
			media[k] = append(media[k], num(m[0]))
			mediaType[num(m[0])] = m[3].(string)
		}
	}
	content := map[int]any{}
	for _, m := range s.Tables.Memories {
		content[num(m[0])] = m[2]
	}
	trashedTag, trashedChild := map[int]bool{}, map[int]bool{}
	for _, tg := range s.Tables.Tags {
		trashedTag[num(tg[0])] = tg[3].(bool)
	}
	for _, c := range s.Tables.Children {
		trashedChild[num(c[0])] = c[2].(bool)
	}
	sawOrderOutOfIDOrder := false
	for _, m := range s.Tables.Media {
		if m[1] == `App\Models\Memory` && num(m[2]) == 1 && num(m[0]) == 1 && num(m[5]) != 0 {
			sawOrderOutOfIDOrder = true
		}
	}
	if !sawOrderOutOfIDOrder {
		t.Fatal("the cards scenario no longer has media whose order differs from id order")
	}
	for _, c := range s.Cards {
		if got, want := c.Media, media[[2]any{`App\Models\Memory`, c.ID}]; !slices.Equal(got, want) {
			t.Errorf("memory %d: media %v, want id order %v", c.ID, got, want)
		}
		// The card splits media by the type column, keeping their order.
		split := map[string][]int{}
		for _, id := range c.Media {
			split[mediaType[id]] = append(split[mediaType[id]], id)
		}
		if !slices.Equal(c.Images, split["image"]) || !slices.Equal(c.Videos, split["video"]) || !slices.Equal(c.Audio, split["audio"]) {
			t.Errorf("memory %d: images %v, videos %v, audio %v, want %v by type", c.ID, c.Images, c.Videos, c.Audio, split)
		}
		var clippings []int
		for _, w := range s.Tables.WebClippings {
			if num(w[1]) == c.ID && !w[3].(bool) {
				clippings = append(clippings, num(w[0]))
			}
		}
		// Memory::types: text when content is not PHP-empty, webclip when a
		// live clipping exists, then each media type in the order it first
		// appears in id order.
		var types []string
		if txt, ok := content[c.ID].(string); ok && txt != "" && txt != "0" {
			types = append(types, "text")
		}
		if len(clippings) > 0 {
			types = append(types, "webclip")
		}
		for _, id := range c.Media {
			kind := map[string]string{"image": "photo", "video": "video", "audio": "audio"}[mediaType[id]]
			if !slices.Contains(types, kind) {
				types = append(types, kind)
			}
		}
		if !slices.Equal(c.Types, types) {
			t.Errorf("memory %d: types %v, want %v", c.ID, c.Types, types)
		}
		for j, w := range c.Clippings {
			if j >= len(clippings) || w.ID != clippings[j] {
				t.Errorf("memory %d: clippings not in id order", c.ID)
				break
			}
			shots := media[[2]any{`App\Models\WebClipping`, w.ID}]
			if len(shots) == 0 && w.Screenshot != nil || len(shots) > 0 && (w.Screenshot == nil || *w.Screenshot != shots[0]) {
				t.Errorf("clipping %d: screenshot %v, want the lowest live id of %v", w.ID, w.Screenshot, shots)
			}
		}
		var tags, children []int
		for _, p := range s.Tables.MemoryTag {
			if p[1] == c.ID && !trashedTag[p[2]] {
				tags = append(tags, p[2])
			}
		}
		slices.Sort(tags)
		for _, p := range s.Tables.ChildMemory {
			if p[1] == c.ID && !trashedChild[p[2]] {
				children = append(children, p[2])
			}
		}
		if !slices.Equal(c.Tags, tags) {
			t.Errorf("memory %d: tags %v, want tag id order %v", c.ID, c.Tags, tags)
		}
		if !slices.Equal(c.Children, children) {
			t.Errorf("memory %d: children %v, want child_memory row order %v", c.ID, c.Children, children)
		}
		if slices.IsSorted(c.Children) && len(c.Children) > 1 && c.ID == 1 {
			t.Errorf("memory %d: children %v are in id order, so the scenario no longer tells the two orders apart", c.ID, c.Children)
		}
	}
	for _, r := range s.Search {
		if r.RowID == 1 && (r.TagNames != "zebra apple mango" || r.ClippingURLs != "https://example.com/one https://example.com/three") {
			t.Errorf("search row 1: tag_names %q, clipping_urls %q", r.TagNames, r.ClippingURLs)
		}
	}
	if len(g.CardsPlan) == 0 {
		t.Error("no cards_plan")
	}
	// Media come in id order only because no media query sorts and the
	// planner walks the morphs index (whose rows are in rowid order within
	// a key), not media_mediable_id_mediable_type_order_index. A golden
	// written against a SQLite that plans otherwise fails here.
	if g.SQLiteVersion == "" {
		t.Error("no sqlite_version")
	}
	mediaQueries := 0
	for _, q := range g.CardsPlan {
		if !strings.Contains(q.SQL, `from "media"`) {
			continue
		}
		mediaQueries++
		if strings.Contains(strings.ToLower(q.SQL), "order by") {
			t.Errorf("a media query sorts: %s", q.SQL)
		}
		if len(q.Plan) != 1 || !strings.Contains(q.Plan[0], "USING INDEX media_mediable_type_mediable_id_index ") {
			t.Errorf("media query plan %q (SQLite %s) does not use media_mediable_type_mediable_id_index: %s", q.Plan, g.SQLiteVersion, q.SQL)
		}
	}
	if mediaQueries == 0 {
		t.Error("cards_plan has no media query")
	}
}

type paginationCase struct {
	Total       int
	Page        any
	Status      int
	IDs         []int
	CurrentPage *int64 `json:"current_page"`
	HasPages    *bool  `json:"has_pages"`
	Links       *string
	EmptyState  *bool `json:"empty_state"`
	Exception   string
	Message     string
}

// TestGoldenPagination_Shape: every total meets every page input once; the
// D66 range is a 500 with the cast warning when a memory exists and the
// empty state when none does.
func TestGoldenPagination_Shape(t *testing.T) {
	var g struct {
		PerPage int `json:"per_page"`
		Cases   []paginationCase
	}
	goldenData(t, "pagination.json", &g)
	if g.PerPage != 10 {
		t.Errorf("per_page %d", g.PerPage)
	}
	totals := []int{0, 1, 10, 11, 25, 130, 141}
	inputs := 16
	if len(g.Cases) != len(totals)*inputs {
		t.Fatalf("%d cases, want %d", len(g.Cases), len(totals)*inputs)
	}
	for _, c := range g.Cases {
		huge := c.Page == "922337203685477582" || c.Page == "9223372036854775807"
		switch {
		case huge && c.Total > 0:
			if c.Status != 500 || c.Exception != "ErrorException" || !strings.Contains(c.Message, "is not representable as an int") {
				t.Errorf("total %d page %v: %d %s %q, want D66's 500", c.Total, c.Page, c.Status, c.Exception, c.Message)
			}
		case c.Status != 200 || c.CurrentPage == nil || c.HasPages == nil || c.Links == nil || c.EmptyState == nil:
			t.Errorf("total %d page %v: incomplete case", c.Total, c.Page)
		case *c.EmptyState != (len(c.IDs) == 0):
			t.Errorf("total %d page %v: empty state %v with %d memories", c.Total, c.Page, *c.EmptyState, len(c.IDs))
		}
	}
}

// TestGoldenASCII_Shape: the map is the one ascii_en.go was generated from
// (tools/asciimap's TestASCIIMap_Current compares the bytes).
func TestGoldenASCII_Shape(t *testing.T) {
	var g struct {
		LanguageEntries     int    `json:"language_entries"`
		RegexASCII          string `json:"regex_ascii"`
		RegexPrintableASCII string `json:"regex_printable_ascii"`
		Map                 [][2]gstr
	}
	goldenData(t, "ascii_en.json", &g)
	if len(g.Map) < 1000 || g.RegexASCII == "" || g.RegexPrintableASCII == "" {
		t.Fatalf("%d map entries, regexes %q %q", len(g.Map), g.RegexASCII, g.RegexPrintableASCII)
	}
	seen := map[gstr]bool{}
	multi := 0
	for _, p := range g.Map {
		if p[0] == "" || seen[p[0]] {
			t.Errorf("empty or repeated key %q", p[0])
		}
		seen[p[0]] = true
		if len([]rune(string(p[0]))) > 1 {
			multi++
		}
	}
	if multi == 0 {
		t.Error("no key of several characters: the map lost what strtr gives precedence to")
	}
}

// TestGoldenSlugs_Shape: the D27 case slugs to "", and both sides of voku's
// 64-byte line are there.
func TestGoldenSlugs_Shape(t *testing.T) {
	var g struct {
		Cases []struct {
			Name            string
			In, ASCII, Slug gstr
		}
	}
	goldenData(t, "slugs.json", &g)
	byName := map[string]gstr{}
	for _, c := range g.Cases {
		byName[c.Name] = c.Slug
	}
	if s, ok := byName["empty after removal"]; !ok || s != "" {
		t.Errorf(`"!!!" slugs to %q (present %v), want "" (D27)`, s, ok)
	}
	for _, n := range []string{"64 bytes with greek digraph", "65 bytes with greek digraph", "invalid utf-8"} {
		if _, ok := byName[n]; !ok {
			t.Errorf("no case %q", n)
		}
	}
	// Invalid UTF-8 skips voku's map: valid characters beside it are
	// stripped, not transliterated.
	for n, want := range map[string]gstr{"invalid utf-8 with accent": "caf", "invalid utf-8 with greek digraph": "",
		"65 bytes invalid utf-8 with accent": gstr(strings.Repeat("a", 62))} {
		if s, ok := byName[n]; !ok || s != want {
			t.Errorf("%s slugs to %q (present %v), want %q", n, s, ok, want)
		}
	}
}

// TestGoldenMimeTypes_Shape: the 14 cases, a resolve row per probe pair,
// and each sample stored or refused.
func TestGoldenMimeTypes_Shape(t *testing.T) {
	var g struct {
		Table []struct {
			Name, Value, Label string
			MediaType          string `json:"media_type"`
			Extensions         []string
			Extension          string
		}
		AcceptedValues    []string            `json:"accepted_values"`
		AcceptAttribute   string              `json:"accept_attribute"`
		LabelsByMediaType map[string][]string `json:"labels_by_media_type"`
		Probes            []string
		Normalize         [][2]string
		Resolve           [][3]*string
		NeedsOptimization [][2]any `json:"needs_optimization"`
		Extensions        [][2]*string
		Samples           []struct {
			Name             string
			Bytes            gstr
			ClientName       string  `json:"client_name"`
			ClientType       *string `json:"client_type"`
			Finfo            string
			Detected         string
			GuessedExtension *string `json:"guessed_extension"`
			PassesRule       bool    `json:"passes_rule"`
			Stored           *struct {
				MimeType         string `json:"mime_type"`
				Type             string
				ProcessingStatus string `json:"processing_status"`
				Order            int
				OriginalFilename gstr `json:"original_filename"`
				Size             int
				Path             string
			}
			StoreError *string `json:"store_error"`
		}
		Sniff []struct {
			Name  string
			Bytes gstr
			Finfo string
		}
		ID3Reach []struct {
			TagSize int `json:"tag_size"`
			Finfo   string
		} `json:"id3_reach"`
		ID3Nesting []struct {
			N           int
			Finfo       any
			GetMimeType any `json:"get_mime_type"`
		} `json:"id3_nesting"`
		Realistic []struct {
			Kind   string
			Count  int
			SHA256 string `json:"sha256"`
			Finfo  string
			Others [][2]any
		}
	}
	goldenData(t, "mimetypes.json", &g)
	if len(g.Realistic) != 12 {
		t.Fatalf("%d realistic kinds, want 12", len(g.Realistic))
	}
	for _, k := range g.Realistic {
		if k.Count != 2000 || len(k.SHA256) != 64 || k.Finfo == "" || len(k.Others) >= k.Count {
			t.Errorf("realistic %s: count %d, sha256 %q, finfo %q, %d others", k.Kind, k.Count, k.SHA256, k.Finfo, len(k.Others))
		}
	}
	if len(g.Sniff) < 100 || len(g.ID3Reach) != 3 || len(g.ID3Nesting) != 2 {
		t.Fatalf("%d sniff rows, %d id3_reach rows, %d id3_nesting rows", len(g.Sniff), len(g.ID3Reach), len(g.ID3Nesting))
	}
	if g.ID3Reach[1].Finfo != "audio/mpeg" || g.ID3Reach[2].Finfo != "application/octet-stream" {
		t.Errorf("id3_reach: want the last frame libmagic reads detected and the next one not, got %+v", g.ID3Reach)
	}
	if g.ID3Nesting[0].Finfo != "audio/mpeg" || fmt.Sprint(g.ID3Nesting[1].Finfo) == "audio/mpeg" {
		t.Errorf("id3_nesting: want 49 tags detected and 50 an error, got %+v", g.ID3Nesting)
	}
	if len(g.Table) != 14 || len(g.AcceptedValues) != 21 || len(g.Resolve) != len(g.Probes)*len(g.Probes) {
		t.Fatalf("%d cases, %d accepted values, %d resolve rows for %d probes", len(g.Table), len(g.AcceptedValues), len(g.Resolve), len(g.Probes))
	}
	pastHead := false
	for _, s := range g.Samples {
		if (s.Stored == nil) == (s.StoreError == nil) {
			t.Errorf("%s: want exactly one of stored and store_error", s.Name)
		}
		if s.Stored != nil && !strings.HasPrefix(s.Stored.Path, "uploads/2026/01/<uuid>.") {
			t.Errorf("%s: stored path %q", s.Name, s.Stored.Path)
		}
		if strings.Contains(s.Name, "past 512 bytes") {
			pastHead = true
		}
	}
	if !pastHead {
		t.Error("no sample whose deciding bytes lie past 512 bytes")
	}
}

// TestGoldenMemoryDates_Shape: D67 is fixed (only Y-m-d is stored, as
// Y-m-d 00:00:00), and D65 holds (a --before SQLite reads as a number
// matches nothing; a falsy one means every memory).
func TestGoldenMemoryDates_Shape(t *testing.T) {
	var g struct {
		Today string
		Store []struct {
			In              gstr
			AfterMiddleware *gstr `json:"after_middleware"`
			Origins         []string
			Errors          []string
			Stored          *struct {
				Value  any
				TypeOf string `json:"typeof"`
			}
		}
		Read []struct {
			Written *string
			Stored  struct {
				Value  any
				TypeOf string `json:"typeof"`
			}
			ToDateString any `json:"to_date_string"`
			Card         any
			DeleteLine   any `json:"delete_line"`
			CreateForm   any `json:"create_form"`
		}
		DeleteMemories []struct {
			N          int
			Title      string
			MemoryDate string `json:"memory_date"`
		} `json:"delete_memories"`
		Delete []struct {
			Before  string
			Exit    int
			Lines   []string
			Deleted []int
		}
	}
	goldenData(t, "memory_dates.json", &g)
	if g.Today != "2026-01-15 12:00:00" {
		t.Errorf("today %q", g.Today)
	}
	d67 := 0
	trimmed := map[gstr]*gstr{}
	for _, c := range g.Store {
		trimmed[c.In] = c.AfterMiddleware
		if slices.Contains(c.Origins, "d67") {
			d67++
			if c.Stored != nil {
				t.Errorf("%q (D67) was stored as %v", c.In, c.Stored.Value)
			}
		}
		if c.Stored != nil && (len(c.In) != 10 || c.Stored.Value != string(c.In)+" 00:00:00" || c.Stored.TypeOf != "text") {
			t.Errorf("%q was stored as %v (%s)", c.In, c.Stored.Value, c.Stored.TypeOf)
		}
	}
	if d67 < 4 {
		t.Errorf("only %d D67 inputs", d67)
	}
	// The rule runs on the raw value; HTTP trims it first and nulls "".
	for in, want := range map[gstr]string{"2026-01-14 ": "2026-01-14", " 2026-01-14": "2026-01-14", "2026-01-14\n": "2026-01-14"} {
		if got, ok := trimmed[in]; !ok || got == nil || string(*got) != want {
			t.Errorf("%q after the middleware: %v (present %v), want %q", in, got, ok, want)
		}
	}
	if got, ok := trimmed[""]; !ok || got != nil {
		t.Errorf(`"" after the middleware: %v (present %v), want null`, got, ok)
	}
	if len(g.Read) < 20 {
		t.Errorf("only %d read cases", len(g.Read))
	}
	byBefore := map[string][]int{}
	for _, d := range g.Delete {
		byBefore[d.Before] = d.Deleted
	}
	if len(g.DeleteMemories) != 4 || g.DeleteMemories[3].MemoryDate != "0001-01-01 00:00:00" {
		t.Fatalf("delete memories %v", g.DeleteMemories)
	}
	// Memories 3 (2023-05-01) and 4 (0001-01-01) sort below "2024", "1e999"
	// and "0x1" as text, so an empty answer means SQLite compared numbers;
	// "0x1" is not a number to SQLite and compares as text.
	all := []int{1, 2, 3, 4}
	for before, want := range map[string][]int{"2024": nil, "20240601": nil, " 3": nil, "3e0": nil, "1e999": nil,
		"0x1": {4}, "2024-06-01": {1, 3, 4}, "3a": all, "": all, "0": all} {
		got, ok := byBefore[before]
		if !ok || !slices.Equal(got, want) {
			t.Errorf("--before=%q deleted %v (present %v), want %v", before, got, ok, want)
		}
	}
}

// TestGoldenStoredCheck_Shape: the three groups decode, with the hand and
// seeded counts of StoredContentCheckTest.php.
func TestGoldenStoredCheck_Shape(t *testing.T) {
	type group struct {
		Seed   int
		Count  int
		Hand   []json.RawMessage
		Seeded gstr
	}
	var g struct {
		Sanitizer, Extractor, Browser group
		EndTagNames                   map[string][2]gstr `json:"end_tag_names"`
	}
	goldenData(t, "stored_check.json", &g)
	for _, c := range []struct {
		name             string
		g                group
		hand, seed, n, w int
	}{
		{"sanitizer", g.Sanitizer, 17, 26, 3000, 5},
		{"extractor", g.Extractor, 7, 2626, 600, 5},
		{"browser", g.Browser, 5, 2026, 30000, 4},
	} {
		var seeded [][]json.RawMessage
		if err := json.Unmarshal([]byte(c.g.Seeded), &seeded); err != nil {
			t.Fatalf("%s: seeded rows: %v", c.name, err)
		}
		if len(c.g.Hand) != c.hand || c.g.Seed != c.seed || c.g.Count != c.n || len(seeded) != c.n {
			t.Errorf("%s: %d hand rows, seed %d, count %d, %d seeded rows", c.name, len(c.g.Hand), c.g.Seed, c.g.Count, len(seeded))
		}
		for _, row := range seeded {
			if len(row) != c.w {
				t.Fatalf("%s: a row of %d fields, want %d", c.name, len(row), c.w)
			}
		}
	}
	if g.EndTagNames["sanitizer"][1] != "</em>x</strong>" || g.EndTagNames["extractor"][1] != "<p>Intro</p></p>more" {
		t.Errorf("end tag names %q", g.EndTagNames)
	}
}

// TestGoldenHTTPErrors_UnknownUpload: the memory store's firstOrFail 404
// names the model and no ids (spec correction 6).
func TestGoldenHTTPErrors_UnknownUpload(t *testing.T) {
	var g struct {
		Cases []struct {
			Name, Method, Path string
			HeadersIn          map[string]string `json:"headers_in"`
			Status             int
			Headers            map[string]string
			SecurityHeaders    bool `json:"security_headers"`
			Body               string
		}
	}
	goldenData(t, "http_errors.json", &g)
	for _, c := range g.Cases {
		if c.Name != "404 unknown upload on the memory store (json)" {
			continue
		}
		var body struct{ Message string }
		if err := json.Unmarshal([]byte(c.Body), &body); err != nil {
			t.Fatal(err)
		}
		if c.Status != 404 || c.Method != "POST" || c.Path != "/memories" ||
			body.Message != `No query results for model [App\Models\UploadSession].` {
			t.Errorf("%d %s %s %q", c.Status, c.Method, c.Path, body.Message)
		}
		return
	}
	t.Error("http_errors.json has no memory store case")
}

// phase5Goldens are the goldens whose scripts phase 5 wrote or extended.
var phase5Goldens = []string{"feed_order.json", "pagination.json", "ascii_en.json", "slugs.json", "mimetypes.json",
	"memory_dates.json", "stored_check.json", "http_errors.json"}

var (
	appClassRef = regexp.MustCompile(`\bApp\\((?:[A-Z][A-Za-z0-9]*\\)*[A-Z][A-Za-z0-9]*)`)
	factoryRef  = regexp.MustCompile(`\b([A-Z][A-Za-z0-9]*)::factory\(`)
	configRef   = regexp.MustCompile(`config\('([a-z_]+)\.`)
)

// TestGolden_Phase5ScriptsListTheirAppFiles: each phase-5 script's row in
// generators.go lists the app classes it names, the factories it calls and
// the config files it reads, so a change to one of them makes
// TestGolden_SourcesCurrent fail instead of leaving the golden stale. It
// cannot see what those files use in turn (views, other classes): the
// rows' comments say why those are listed.
func TestGolden_Phase5ScriptsListTheirAppFiles(t *testing.T) {
	mod, err := harness.ModuleDir()
	if err != nil {
		t.Fatal(err)
	}
	repo, err := harness.RepoDir()
	if err != nil {
		t.Fatal(err)
	}
	if !phptests.PHPTreePresent(repo) {
		t.Skip("the PHP tree is gone; the goldens are fixed data")
	}
	for _, file := range phase5Goldens {
		i := slices.IndexFunc(generators, func(g generator) bool { return g.file == file })
		if i < 0 {
			t.Errorf("no generator for %s", file)
			continue
		}
		g := generators[i]
		src, err := os.ReadFile(filepath.Join(mod, "tools", "golden", "php", g.script))
		if err != nil {
			t.Fatal(err)
		}
		listed, err := g.sources(repo)
		if err != nil {
			t.Fatal(err)
		}
		var want []string
		for _, m := range appClassRef.FindAllStringSubmatch(string(src), -1) {
			want = append(want, "app/"+strings.ReplaceAll(m[1], `\`, "/")+".php")
		}
		for _, m := range factoryRef.FindAllStringSubmatch(string(src), -1) {
			want = append(want, "database/factories/"+m[1]+"Factory.php")
		}
		for _, m := range configRef.FindAllStringSubmatch(string(src), -1) {
			want = append(want, "config/"+m[1]+".php")
		}
		slices.Sort(want)
		for _, w := range slices.Compact(want) {
			if _, err := os.Stat(filepath.Join(repo, filepath.FromSlash(w))); err != nil {
				continue // a namespace or a class Laravel provides
			}
			if !slices.Contains(listed, w) {
				t.Errorf("%s: %s uses %s, which its row in generators.go does not list", file, g.script, w)
			}
		}
	}
}
