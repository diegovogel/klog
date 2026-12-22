package web_test

import (
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/diegovogel/klog/internal/config"
	"github.com/diegovogel/klog/internal/sanitize"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// GET /search (SearchController, SearchRequest, search/index.blade.php).

const (
	noMatchesTitle = `<h2 class="search__empty-title">No memories match your search</h2>`
	authorSelect   = `<select name="user_id">`
)

// searchCards is the ids of the cards GET path shows, in their order.
func searchCards(t *testing.T, cl *testkit.Client, path string) ([]int64, string) {
	t.Helper()
	body := cl.Get(path).Status(200).Text()
	ids, _ := feedCards(t, body)
	return ids, body
}

func TestSearchController_Auth_RedirectsGuestsToLogin(t *testing.T) {
	a := testkit.New(t)
	a.Client(t).Get("/search").RedirectsTo("/login")
}

func TestSearchController_Auth_LoadsTheSearchPageForAuthenticatedUsers(t *testing.T) {
	a := testkit.New(t)
	signedInMember(t, a, "member@example.test").Get("/search").Status(200).Contains("Search memories").
		Contains("<title>Search – Klog</title>")
}

func TestSearchController_InitialState_ShowsAllMemoriesWhenNoQueryOrFiltersArePresent(t *testing.T) {
	a := testkit.New(t)
	cl := signedInMember(t, a, "member@example.test")
	for range 3 {
		a.CreateMemory(t)
	}
	ids, body := searchCards(t, cl, "/search")
	if len(ids) != 3 || strings.Contains(body, "search__results-summary") || strings.Contains(body, `class="search__filters" open`) {
		t.Errorf("%d cards, or a summary or open filters on the initial state", len(ids))
	}
}

func TestSearchController_InitialState_DoesNotRenderTheNoResultsMessageOnTheInitialState(t *testing.T) {
	a := testkit.New(t)
	cl := signedInMember(t, a, "member@example.test")
	a.CreateMemory(t)
	if _, body := searchCards(t, cl, "/search"); strings.Contains(body, noMatchesTitle) {
		t.Error("the no-results message is shown")
	}
}

func TestSearchController_QueryFilterPlumbing_PassesTheQueryThroughToTheService(t *testing.T) {
	a := testkit.New(t)
	cl := signedInMember(t, a, "member@example.test")
	needle := a.CreateMemory(t, testkit.Title("Needle in haystack"))
	a.CreateMemory(t, testkit.Title("Unrelated"))
	ids, body := searchCards(t, cl, "/search?q=needle")
	if !slices.Equal(ids, []int64{needle.ID}) {
		t.Errorf("cards %v", ids)
	}
	for _, want := range []string{`value="needle"`, "for <strong>needle</strong>", `class="search__filters" open`} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
}

func TestSearchController_QueryFilterPlumbing_PassesFiltersThroughToTheService(t *testing.T) {
	a := testkit.New(t)
	cl := signedInMember(t, a, "member@example.test")
	a.CreateMemory(t, testkit.MemoryDate("2025-01-15 00:00:00"))
	december := a.CreateMemory(t, testkit.MemoryDate("2025-12-15 00:00:00"))
	ids, body := searchCards(t, cl, "/search?from=2025-11-01")
	if !slices.Equal(ids, []int64{december.ID}) || !strings.Contains(body, `name="from" value="2025-11-01"`) {
		t.Errorf("cards %v, or the date is not kept", ids)
	}
}

func TestSearchController_QueryFilterPlumbing_RejectsInvalidFilterValues(t *testing.T) {
	a := testkit.New(t)
	signedInMember(t, a, "member@example.test").Get("/search?types%5B%5D=bogus").
		Status(302).SessionHasErrors("default", "types.0")
}

func TestSearchController_QueryFilterPlumbing_RejectsDateRangesWhereToIsBeforeFrom(t *testing.T) {
	a := testkit.New(t)
	signedInMember(t, a, "member@example.test").Get("/search?from=2025-12-31&to=2025-01-01").
		Status(302).SessionHasErrors("default", "to")
}

func TestSearchController_QueryFilterPlumbing_TakesAnEmptyTypesOrChildrenAsNoFilter(t *testing.T) {
	a := testkit.New(t)
	cl := signedInMember(t, a, "member@example.test")
	a.CreateMemory(t)
	a.CreateMemory(t)
	for _, path := range []string{"/search?types=&children=", "/search?types=", "/search?children="} {
		if ids, _ := searchCards(t, cl, path); len(ids) != 2 {
			t.Errorf("%s: cards %v", path, ids)
		}
	}
}

func TestSearchController_QueryFilterPlumbing_TakesOnlyAYMDDateForFromAndTo(t *testing.T) {
	const from, to = "The from field must match the format Y-m-d.", "The to field must match the format Y-m-d."
	for _, c := range []struct {
		name  string
		query url.Values
		want  map[string]string
	}{
		{"a date in words", url.Values{"from": {"10 January 2026"}}, map[string]string{"from": from}},
		{"a compact date", url.Values{"to": {"20260105"}}, map[string]string{"to": to}},
		{"a day that does not exist", url.Values{"from": {"2026-02-30"}, "to": {"2026-01-01"}}, map[string]string{"from": from}},
		{"a from that is not compared with", url.Values{"from": {"tomorrow"}, "to": {"2026-01-01"}}, map[string]string{"from": from}},
		{"both", url.Values{"from": {"soon"}, "to": {"later"}}, map[string]string{"from": from, "to": to}},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := testkit.New(t)
			cl := signedInMember(t, a, "member@example.test")
			cl.Get("/search?" + c.query.Encode()).Status(302)
			errs := cl.Session().Errors("default")
			for _, key := range []string{"from", "to"} {
				var want []string
				if m, ok := c.want[key]; ok {
					want = []string{m}
				}
				if got := errs.Get(key); !slices.Equal(got, want) {
					t.Errorf("%s: %q, want %q", key, got, want)
				}
			}
		})
	}
}

func TestSearchController_QueryFilterPlumbing_CountsARepeatedTypeAndChildOnce(t *testing.T) {
	a := testkit.New(t)
	cl := signedInMember(t, a, "member@example.test")
	m := a.CreateMemory(t, testkit.Content("words"), testkit.Children("Ana"))
	// As many conditions are more than SQLite takes in one statement.
	res, statements := observed(cl, "/search?"+strings.Repeat("types%5B%5D=text&", 997)+"children%5B%5D=1&children%5B%5D=1")
	res.Status(200)
	if ids, _ := feedCards(t, res.Text()); !slices.Equal(ids, []int64{m.ID}) {
		t.Errorf("cards %v", ids)
	}
	for _, s := range statements {
		if strings.Contains(s, "memories.content != ''") &&
			(strings.Count(s, "memories.content != ''") != 1 || !strings.Contains(s, "children.id IN (?)")) {
			t.Errorf("a repeat reaches the statement: %s", s)
		}
	}
}

func TestSearchController_AuthorFilterVisibility_HidesTheAuthorFilterWhenOnlyOneUserExists(t *testing.T) {
	a := testkit.New(t)
	if _, body := searchCards(t, signedInMember(t, a, "member@example.test"), "/search"); strings.Contains(body, authorSelect) {
		t.Error("the author filter is shown to the only user")
	}
}

func TestSearchController_AuthorFilterVisibility_ShowsTheAuthorFilterWhenMultipleUsersExist(t *testing.T) {
	a := testkit.New(t)
	cl := signedInMember(t, a, "member@example.test")
	// A deactivated user counts and is listed.
	other := a.CreateUser(t, "gone@example.test", store.RoleMember, testkit.Name("Gone"), testkit.Deactivated())
	_, body := searchCards(t, cl, "/search?user_id="+strconv.FormatInt(other.ID, 10))
	option := fmt.Sprintf("value=\"%d\" selected>Gone</option>", other.ID)
	if !strings.Contains(body, authorSelect) || !strings.Contains(body, option) {
		t.Errorf("no author filter with %q", option)
	}
}

func TestSearchController_NoResultsState_ShowsTheNoMatchesMessageWhenAQueryHasZeroHits(t *testing.T) {
	a := testkit.New(t)
	cl := signedInMember(t, a, "member@example.test")
	a.CreateMemory(t, testkit.Title("Something"))
	ids, body := searchCards(t, cl, "/search?q=xyzzyunrelated")
	if len(ids) != 0 || !strings.Contains(body, noMatchesTitle) || !strings.Contains(body, "0 results") {
		t.Errorf("cards %v, or no empty state", ids)
	}
}

func TestSearchController_FeedSearchField_RendersASearchFormOnTheFeedThatPostsToTheSearchRoute(t *testing.T) {
	a := testkit.New(t)
	signedInMember(t, a, "member@example.test").Get("/").Status(200).Contains(`action="/search"`).Contains(`name="q"`)
}

func TestSearchController_FilterUI_ListsEachChildAsACheckbox(t *testing.T) {
	a := testkit.New(t)
	cl := signedInMember(t, a, "member@example.test")
	alice := a.CreateChild(t, "Alice", false)
	bob := a.CreateChild(t, "Bob", false)
	a.CreateChild(t, "Carol", true)
	_, body := searchCards(t, cl, "/search?children%5B%5D="+strconv.FormatInt(bob.ID, 10))
	alices := regexpBox(alice.ID, false, "Alice")
	bobs := regexpBox(bob.ID, true, "Bob")
	flat := strings.Join(strings.Fields(body), " ")
	if !strings.Contains(flat, alices) || !strings.Contains(flat, bobs) || strings.Contains(body, "Carol") {
		t.Errorf("want %q and %q without the trashed child:\n%s", alices, bobs, body)
	}
}

// regexpBox is a child's checkbox with the white space collapsed.
func regexpBox(id int64, checked bool, name string) string {
	state := ""
	if checked {
		state = " checked"
	}
	return fmt.Sprintf(`name="children[]" value="%d"%s> %s </label>`, id, state, name)
}

// TestMemoryCardAuthorEagerLoading_DoesNotN1TheAuthorRelationOnSearchResults:
// the authors of a page of results are read by one statement.
func TestMemoryCardAuthorEagerLoading_DoesNotN1TheAuthorRelationOnSearchResults(t *testing.T) {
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
	res, statements := observed(cl, "/search")
	res.Status(200)
	var lookups int
	for _, q := range statements {
		if strings.HasPrefix(q, "SELECT id, name FROM users WHERE id IN") {
			lookups++
		}
	}
	if lookups != 1 {
		t.Errorf("%d author lookups, want 1: %q", lookups, statements)
	}
	if n := strings.Count(res.Text(), `class="memory-card__author"`); n != 9 {
		t.Errorf("%d author labels, want 9", n)
	}
}

// observed is GET path and the statements it ran.
func observed(cl *testkit.Client, path string) (*testkit.Response, []string) {
	var statements []string
	r := cl.Request("GET", path, nil)
	r = r.WithContext(store.ObserveStatements(r.Context(), func(q string) { statements = append(statements, q) }))
	return cl.Do(r), statements
}

// TestSearch_QueryCountIsConstant: a page of one result and a page of ten
// run the same number of statements, with a query and filters or without.
func TestSearch_QueryCountIsConstant(t *testing.T) {
	a := testkit.New(t)
	cl := signedInMember(t, a, "member@example.test")
	add := func() {
		m := a.CreateMemory(t, testkit.Title("word"), testkit.Content("text"), testkit.Tags("tag"), testkit.Children("Ana"))
		a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaImage())
		a.CreateClipping(t, m.ID, "https://example.com/")
	}
	paths := []string{"/search", "/search?q=word&types%5B%5D=photo&types%5B%5D=text&from=2000-01-01"}
	add()
	one := map[string]int{}
	for _, p := range paths {
		res, statements := observed(cl, p)
		res.Status(200)
		one[p] = len(statements)
	}
	for range 11 {
		add()
	}
	for _, p := range paths {
		res, statements := observed(cl, p)
		res.Status(200)
		if ids, _ := feedCards(t, res.Text()); len(ids) != 10 || len(statements) != one[p] {
			t.Errorf("%s: %d cards, %d statements; one result took %d", p, len(ids), len(statements), one[p])
		}
	}
}

// TestSearch_JSONBody: a JSON body's null types or children is no filter, and
// its number is no date.
func TestSearch_JSONBody(t *testing.T) {
	a := testkit.New(t)
	cl := signedInMember(t, a, "member@example.test")
	a.CreateMemory(t, testkit.MemoryDate("2026-01-05 00:00:00"))
	get := func(body string) *testkit.Response {
		r := cl.Request("GET", "/search", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept", jsonAccept)
		return cl.Do(r)
	}
	res := get(`{"types":null,"children":null,"to":"2026-01-31"}`).Status(200)
	if ids, _ := feedCards(t, res.Text()); len(ids) != 1 {
		t.Errorf("cards %v", ids)
	}
	if body := get(`{"from": 20260105, "to": "2000-01-01"}`).Status(422).Text(); !strings.Contains(body, `"from":`) || strings.Contains(body, `"to":`) {
		t.Errorf("errors %s", body)
	}
}

func TestStoredContentCheck_MemoryCard_AppliesTheCheckToTheCardsOnTheSearchPageToo(t *testing.T) {
	a := testkit.New(t)
	trusted := `<strong>kept</strong> as HTML`
	untrusted := `<img src=x onerror=alert(1)>`
	a.CreateMemory(t, testkit.Content(trusted))
	bad := a.CreateMemory(t, testkit.Content(untrusted))

	res := signedInMember(t, a, "member@example.test").Get("/search").Status(200).
		Contains(`<div class="memory-card__text">` + trusted + `</div>`).
		Contains(`<div class="memory-card__text">` + sanitize.Escape(untrusted).String() + `</div>`)
	if strings.Contains(res.Text(), untrusted) {
		t.Errorf("the search page prints %q raw", untrusted)
	}
	wantOneWarning(t, a, "memory_id", bad.ID, untrusted)
}

// TestSearch_TitleUsesTheAppName: escaped twice, as the feed's title is.
func TestSearch_TitleUsesTheAppName(t *testing.T) {
	a := testkit.New(t, testkit.WithConfig(func(c *config.Config) { c.AppName = "A&B" }))
	signedInMember(t, a, "member@example.test").Get("/search").Status(200).Contains("<title>Search – A&amp;amp;B</title>")
}
