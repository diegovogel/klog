package memories_test

import (
	"context"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/memories"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// search is one page of GET /search's query.
func search(t *testing.T, a *testkit.App, query string, f memories.SearchFilters, page int) memories.FeedPage {
	t.Helper()
	p, err := memories.Search(context.Background(), a.Store.Read(), query, f, page, a.Clock().Now())
	if err != nil {
		t.Fatalf("search %q %+v: %v", query, f, err)
	}
	return p
}

// wantFound checks the total and, in their order, the titles found.
func wantFound(t *testing.T, p memories.FeedPage, titles ...string) {
	t.Helper()
	got := []string{}
	for _, c := range p.Cards {
		got = append(got, c.Memory.Title.V)
	}
	if p.Total != len(titles) || !slices.Equal(got, titles) {
		t.Errorf("found %d: %q, want %q", p.Total, got, titles)
	}
}

func day(t *testing.T, s string) *time.Time {
	t.Helper()
	d, err := time.Parse(time.DateOnly, s)
	if err != nil {
		t.Fatal(err)
	}
	return &d
}

func TestSearchService_ReservedKeywordHardening_ReturnsResultsWithoutExplodingOnAllCapsBooleanWords(t *testing.T) {
	a := testkit.New(t)
	a.CreateMemory(t, testkit.Title("Needle"))
	wantFound(t, search(t, a, "AND OR NOT", memories.SearchFilters{}, 1))
}

func TestSearchService_SearchByQuery_MatchesMemoryTitleWithStemming(t *testing.T) {
	a := testkit.New(t)
	a.CreateMemory(t, testkit.Title("Dishes we cooked"))
	a.CreateMemory(t, testkit.Title("Unrelated"))
	wantFound(t, search(t, a, "dish", memories.SearchFilters{}, 1), "Dishes we cooked")
}

func TestSearchService_SearchByQuery_MatchesMemoryContent(t *testing.T) {
	a := testkit.New(t)
	a.CreateMemory(t, testkit.Title("A"), testkit.Content("We had pancakes for breakfast"))
	a.CreateMemory(t, testkit.Title("B"), testkit.Content("Pizza night"))
	wantFound(t, search(t, a, "pancake", memories.SearchFilters{}, 1), "A")
}

func TestSearchService_SearchByQuery_MatchesViaTagNames(t *testing.T) {
	a := testkit.New(t)
	a.CreateMemory(t, testkit.Title("Beach"), testkit.Tags("vacation"))
	a.CreateMemory(t, testkit.Title("Unrelated"))
	wantFound(t, search(t, a, "vacation", memories.SearchFilters{}, 1), "Beach")
}

func TestSearchService_SearchByQuery_MatchesViaWebClippingUrls(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t, testkit.Title("Bookmark"))
	a.CreateClipping(t, m.ID, "https://example.com/unicorn")
	a.CreateMemory(t, testkit.Title("Unrelated"))
	wantFound(t, search(t, a, "unicorn", memories.SearchFilters{}, 1), "Bookmark")
}

func TestSearchService_SearchByQuery_SupportsPrefixMatching(t *testing.T) {
	a := testkit.New(t)
	a.CreateMemory(t, testkit.Title("Birthday party"))
	wantFound(t, search(t, a, "birth", memories.SearchFilters{}, 1), "Birthday party")
}

func TestSearchService_SearchByQuery_ReturnsEmptyResultsWhenNothingMatches(t *testing.T) {
	a := testkit.New(t)
	a.CreateMemory(t, testkit.Title("Apples"))
	wantFound(t, search(t, a, "xyzzy", memories.SearchFilters{}, 1))
}

func TestSearchService_SearchByQuery_SanitizesFts5OperatorInjection(t *testing.T) {
	a := testkit.New(t)
	a.CreateMemory(t, testkit.Title("safe"))
	wantFound(t, search(t, a, `"; DROP TABLE memories; --`, memories.SearchFilters{}, 1))
	wantFound(t, search(t, a, "", memories.SearchFilters{}, 1), "safe")
}

func TestSearchService_FiltersWithoutQuery_ReturnsAllMemoriesWhenNoQueryAndNoFilters(t *testing.T) {
	a := testkit.New(t)
	for i := range 3 {
		a.CreateMemory(t, testkit.Title(strconv.Itoa(i)), testkit.MemoryDate("2026-01-0"+strconv.Itoa(i+1)+" 00:00:00"))
	}
	wantFound(t, search(t, a, "", memories.SearchFilters{}, 1), "2", "1", "0")
}

func TestSearchService_FiltersWithoutQuery_FiltersByAuthor(t *testing.T) {
	a := testkit.New(t)
	diego := a.CreateUser(t, "one@example.test", store.RoleMember)
	wife := a.CreateUser(t, "two@example.test", store.RoleMember)
	a.CreateMemory(t, testkit.Author(diego.ID), testkit.Title("his"))
	a.CreateMemory(t, testkit.Author(wife.ID), testkit.Title("hers"))
	a.CreateMemory(t, testkit.Author(wife.ID), testkit.Title("hers too"))
	wantFound(t, search(t, a, "", memories.SearchFilters{UserID: &wife.ID}, 1), "hers too", "hers")
}

func TestSearchService_FiltersWithoutQuery_FiltersByDateRange(t *testing.T) {
	a := testkit.New(t)
	for _, d := range []string{"2025-01-15", "2025-06-15", "2025-12-15"} {
		a.CreateMemory(t, testkit.Title(d), testkit.MemoryDate(d+" 00:00:00"))
	}
	f := memories.SearchFilters{From: day(t, "2025-05-01"), To: day(t, "2025-07-01")}
	wantFound(t, search(t, a, "", f, 1), "2025-06-15")
	// Both ends take their whole day.
	a.CreateMemory(t, testkit.Title("late"), testkit.MemoryDate("2025-07-01 23:59:59"))
	a.CreateMemory(t, testkit.Title("early"), testkit.MemoryDate("2025-05-01 00:00:00"))
	wantFound(t, search(t, a, "", f, 1), "late", "2025-06-15", "early")
}

func TestSearchService_FiltersWithoutQuery_FiltersByChildrenWhereHas(t *testing.T) {
	a := testkit.New(t)
	alice := a.CreateChild(t, "Alice", false)
	a.CreateMemory(t, testkit.Title("alice's"), testkit.Children("Alice"))
	a.CreateMemory(t, testkit.Title("bob's"), testkit.Children("Bob"))
	a.CreateMemory(t, testkit.Title("nobody's"))
	wantFound(t, search(t, a, "", memories.SearchFilters{Children: []int64{alice.ID}}, 1), "alice's")
	// An id twice finds the memory once.
	wantFound(t, search(t, a, "", memories.SearchFilters{Children: []int64{alice.ID, alice.ID}}, 1), "alice's")
}

func TestSearchService_FiltersWithoutQuery_FiltersByTypePhoto(t *testing.T) {
	a := testkit.New(t)
	photo := a.CreateMemory(t, testkit.Title("photo"))
	a.CreateMedia(t, store.MediableMemory, photo.ID, testkit.MediaImage())
	a.CreateMemory(t, testkit.Title("text"), testkit.Content("text only"))
	trashed := a.CreateMemory(t, testkit.Title("trashed photo"))
	a.CreateMedia(t, store.MediableMemory, trashed.ID, testkit.MediaImage(), testkit.MediaTrashed())
	wantFound(t, search(t, a, "", memories.SearchFilters{Types: []string{"photo"}}, 1), "photo")
}

func TestSearchService_FiltersWithoutQuery_FiltersByTypeTextNonEmptyContent(t *testing.T) {
	a := testkit.New(t)
	a.CreateMemory(t, testkit.Title("text"), testkit.Content("hello world"))
	a.CreateMemory(t, testkit.Title("null"))
	a.CreateMemory(t, testkit.Title("empty"), testkit.Content(""))
	wantFound(t, search(t, a, "", memories.SearchFilters{Types: []string{"text"}}, 1), "text")
}

func TestSearchService_FiltersWithoutQuery_FiltersByTypeWebclip(t *testing.T) {
	a := testkit.New(t)
	with := a.CreateMemory(t, testkit.Title("clipped"))
	a.CreateClipping(t, with.ID, "https://example.com/")
	gone := a.CreateMemory(t, testkit.Title("trashed clipping"))
	a.CreateClipping(t, gone.ID, "https://example.com/", testkit.ClippingTrashed())
	a.CreateMemory(t, testkit.Title("plain"))
	wantFound(t, search(t, a, "", memories.SearchFilters{Types: []string{"webclip"}}, 1), "clipped")
}

func TestSearchService_FiltersWithoutQuery_CombinesTypeFiltersWithORLogic(t *testing.T) {
	a := testkit.New(t)
	for name, kind := range map[string]testkit.MediaOption{
		"photo": testkit.MediaImage(), "video": testkit.MediaVideo(), "audio": testkit.MediaAudio(),
	} {
		m := a.CreateMemory(t, testkit.Title(name))
		a.CreateMedia(t, store.MediableMemory, m.ID, kind)
	}
	p := search(t, a, "", memories.SearchFilters{Types: []string{"photo", "video"}}, 1)
	if p.Total != 2 {
		t.Errorf("photo or video: %d", p.Total)
	}
	wantFound(t, search(t, a, "", memories.SearchFilters{Types: []string{"audio"}}, 1), "audio")
}

func TestSearchService_QueryCombinedWithFilters_IntersectsFtsMatchWithEloquentFilters(t *testing.T) {
	a := testkit.New(t)
	wife := a.CreateUser(t, "one@example.test", store.RoleMember)
	husband := a.CreateUser(t, "two@example.test", store.RoleMember)
	a.CreateMemory(t, testkit.Author(wife.ID), testkit.Title("Birthday cake"))
	a.CreateMemory(t, testkit.Author(husband.ID), testkit.Title("Birthday party"))
	wantFound(t, search(t, a, "birthday", memories.SearchFilters{UserID: &wife.ID}, 1), "Birthday cake")
}

func TestSearchService_Pagination_PaginatesResults(t *testing.T) {
	a := testkit.New(t)
	for range 25 {
		a.CreateMemory(t)
	}
	for page, want := range map[int]int{1: 10, 3: 5, 4: 0} {
		p := search(t, a, "", memories.SearchFilters{}, page)
		if p.Total != 25 || p.PerPage != 10 || p.Page != page || len(p.Cards) != want {
			t.Errorf("page %d: total %d, per page %d, %d cards, want %d", page, p.Total, p.PerPage, len(p.Cards), want)
		}
	}
}

func TestSearchIndexer_Index_IndexesHtmlStrippedContentInAWayThatLetsFTSMatchIndividualWords(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t, testkit.Title("Boundary search"), testkit.Content("<p>Hello<br>world</p>"))
	p := search(t, a, "world", memories.SearchFilters{}, 1)
	if p.Total != 1 || len(p.Cards) != 1 || p.Cards[0].Memory.ID != m.ID {
		t.Errorf("world: %d results", p.Total)
	}
}
