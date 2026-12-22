package web

import (
	"fmt"
	"html"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/diegovogel/klog/internal/memories"
	"github.com/diegovogel/klog/internal/sanitize"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/validate"
)

// SearchPage is search/index: the form filled with the filters in use, the
// count when there is a query or a filter, and the cards of the page with
// its pagination, or an empty state when the page has none.
type SearchPage struct {
	Page
	Query       string
	Active      bool // a query or a filter is in use
	Types       []SearchCheck
	From, To    string // "Y-m-d" or ""
	Children    []ChildOption
	Authors     []SearchAuthor
	ShowAuthors bool // more than one user exists
	Total       int
	Cards       []CardView
	Pagination  PaginationView
}

// SearchCheck is one memory type's checkbox.
type SearchCheck struct {
	Value   string
	Checked bool
}

// SearchAuthor is one option of the author filter.
type SearchAuthor struct {
	ID       int64
	Name     string
	Selected bool
}

// search is GET /search (SearchController@index). A page whose offset
// overflows with matches present (D66) or a card whose memory_date cannot be
// read (D63) is a 500, as on the feed.
func (s *Server) search(w http.ResponseWriter, rq *Request) error {
	ctx := rq.R.Context()
	q := s.d.DB.Read()
	term, f, err := parseSearch(rq.Input, searchLookups{
		child: func(raw any) (bool, error) { return store.ChildExistsWithTrashed(ctx, q, raw) },
		user:  func(raw any) (bool, error) { return store.UserExists(ctx, q, raw) },
	}, rq.Now)
	if err != nil {
		return err
	}
	fp, err := memories.Search(ctx, q, term, f, currentPage(rq.Input), rq.Now)
	if err != nil {
		return err
	}
	users, err := store.UsersByName(ctx, q)
	if err != nil {
		return err
	}
	children, err := store.ChildrenByName(ctx, q)
	if err != nil {
		return err
	}

	page := SearchPage{
		Page: s.page(rq, "Search – "+sanitize.Escape(s.d.Config.AppName).String()),
		// e() prints bytes that are not UTF-8 as U+FFFD.
		Query:       html.UnescapeString(sanitize.Escape(term).String()),
		Active:      term != "" || len(f.Types) > 0 || f.From != nil || f.To != nil || len(f.Children) > 0 || f.UserID != nil,
		ShowAuthors: len(users) > 1,
		Total:       fp.Total,
	}
	for _, t := range memories.TypeValues {
		page.Types = append(page.Types, SearchCheck{Value: t, Checked: slices.Contains(f.Types, t)})
	}
	if f.From != nil {
		page.From = f.From.Format(time.DateOnly)
	}
	if f.To != nil {
		page.To = f.To.Format(time.DateOnly)
	}
	for _, c := range children {
		page.Children = append(page.Children, ChildOption{ID: c.ID, Name: c.Name, Checked: slices.Contains(f.Children, c.ID)})
	}
	for _, u := range users {
		page.Authors = append(page.Authors, SearchAuthor{ID: u.ID, Name: u.Name, Selected: f.UserID != nil && *f.UserID == u.ID})
	}
	if len(fp.Cards) > 0 {
		if page.Cards, err = s.cardViews(rq, fp.Cards, page.CSRF); err != nil {
			return err
		}
		page.Pagination = paginationView(fp.Page, fp.PerPage, fp.Total, len(fp.Cards),
			searchURL(urlPath(rq), query(rq.R)))
	}
	return s.render(w, rq, http.StatusOK, "search", page)
}

// searchURL is the paginator's url($page) after withQueryString(): the path
// as it was asked for ("/%73earch" stays so), the query string's values
// (never a JSON body's) as PHP rewrites them, then page.
func searchURL(path string, q validate.Input) func(int) string {
	var parts []string
	next := 0
	for _, e := range q.Entries() {
		key := e.Key
		if key == "page" {
			continue
		}
		// array_merge numbers the integer keys again from 0.
		if _, ok := arrayIntKey(key); ok {
			key = strconv.Itoa(next)
			next++
		}
		parts = buildQuery(parts, rawURLEncode(key), e.Value)
	}
	prefix := path + "?"
	if len(parts) > 0 {
		prefix += strings.Join(parts, "&") + "&"
	}
	return func(page int) string { return prefix + "page=" + strconv.Itoa(page) }
}

// searchLookups are the queries of SearchRequest's exists rules; each gets
// the value as Laravel binds it.
type searchLookups struct {
	child func(raw any) (bool, error) // exists:children,id (trashed children count)
	user  func(raw any) (bool, error) // exists:users,id
}

// parseSearch is SearchRequest: its rules, then searchTerm() and filters().
func parseSearch(in validate.Input, l searchLookups, now time.Time) (string, memories.SearchFilters, error) {
	var none memories.SearchFilters
	var lookupErr error
	v := validate.New(in)
	v.Clock(now)
	v.Field("q", validate.Nullable, validate.String, validate.Max(200))
	v.Field("types", validate.Nullable, validate.Array)
	v.Field("types.*", validate.String, validate.In(memories.TypeValues...))
	v.Field("from", validate.Bail, validate.Nullable, validate.DateFormat("Y-m-d"))
	to := []validate.Rule{validate.Bail, validate.Nullable, validate.DateFormat("Y-m-d")}
	// Only a day is compared with `to`, as SearchRequest asks first.
	day := validate.New(in)
	day.Field("from", validate.DateFormat("Y-m-d"))
	if !day.Fails() {
		to = append(to, validate.AfterOrEqual("from"))
	}
	v.Field("to", to...)
	v.Field("children", validate.Nullable, validate.Array)
	v.Field("children.*", validate.Integer, validate.Exists(existsRule(&lookupErr, l.child)))
	v.Field("user_id", validate.Nullable, validate.Integer, validate.Exists(existsRule(&lookupErr, l.user)))
	errs := v.Errors()
	if lookupErr != nil {
		return "", none, lookupErr
	}
	if !errs.Empty() {
		return "", none, &ValidationError{Bag: "default", Errors: errs}
	}

	var f memories.SearchFilters
	// An empty types or children is null and filters nothing. A repeated
	// entry counts once: every repeat of a type is another condition in SQL.
	f.Types = firstOfEach(listStrings(in, "types"))
	children, err := listInts(in, "children")
	if err != nil {
		return "", none, err
	}
	f.Children = firstOfEach(children)
	if f.From, err = searchDate(in, "from"); err != nil {
		return "", none, err
	}
	if f.To, err = searchDate(in, "to"); err != nil {
		return "", none, err
	}
	if v, ok := in.Get("user_id"); ok && phpTruthy(v) {
		id, err := validatedInt(in, "user_id")
		if err != nil {
			return "", none, err
		}
		f.UserID = &id
	}
	q, _ := in.String("q")
	return q, f, nil
}

// firstOfEach is array_unique: the first of each value, in order.
func firstOfEach[T comparable](values []T) []T {
	var out []T
	seen := make(map[T]bool, len(values))
	for _, v := range values {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

// searchDate is a validated date filter (Y-m-d), nil when the request has
// none.
func searchDate(in validate.Input, key string) (*time.Time, error) {
	v, ok := in.Get(key)
	if !ok || !phpTruthy(v) {
		return nil, nil
	}
	t, err := time.Parse(time.DateOnly, v.Str)
	if err != nil {
		return nil, fmt.Errorf("web: search: validated %s: %w", key, err)
	}
	return &t, nil
}
