package parity

import (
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

// Search (phase 7): GET /search, its filters, validation, page and links,
// and that the index follows the writes of the app.

func day(s string) time.Time {
	d, err := time.Parse(time.DateOnly, s)
	if err != nil {
		panic(err)
	}
	return d
}

// searchGet is GET /search with q and any extra pairs, as the form sends
// them.
func searchGet(c *harness.Client, q string, pairs ...string) *harness.Response {
	v := url.Values{"q": {q}}
	for i := 0; i+1 < len(pairs); i += 2 {
		v.Add(pairs[i], pairs[i+1])
	}
	return c.Get("/search?" + v.Encode())
}

// formMemory stores a memory through the create form, which is the only way
// to give one a clipping or a child, and returns its id.
func formMemory(t *testing.T, app *harness.Instance, c *harness.Client, title, date string, extra url.Values) int64 {
	t.Helper()
	form := url.Values{"title": {title}, "memory_date": {date}}
	for k, v := range extra {
		form[k] = v
	}
	wantRedirect(t, c.SubmitMultipart("/memories/create", "/memories", form, nil), "/")
	id, err := strconv.ParseInt(app.SQL("SELECT max(id) FROM memories"), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func sqlID(t *testing.T, app *harness.Instance, query string) int64 {
	t.Helper()
	id, err := strconv.ParseInt(app.SQL(query), 10, 64)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return id
}

// wantGroups compares the ids of a page with groups: the groups come in
// order, and inside a group, whose scores are (near) equal, in any order.
func wantGroups(t *testing.T, got []int64, groups [][]int64) {
	t.Helper()
	rest := got
	for _, g := range groups {
		if len(rest) < len(g) {
			t.Errorf("got %v, want the groups %v", got, groups)
			return
		}
		head, want := slices.Clone(rest[:len(g)]), slices.Clone(g)
		slices.Sort(head)
		slices.Sort(want)
		if !slices.Equal(head, want) {
			t.Errorf("got %v, want the groups %v", got, groups)
			return
		}
		rest = rest[len(g):]
	}
	if len(rest) != 0 {
		t.Errorf("got %v, want the groups %v", got, groups)
	}
}

func TestSearch_FixedQueries(t *testing.T) {
	harness.GoFrom(t, 7)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	c, uid := signedIn(t, app)
	n := 0
	mem := func(title, content string, tags ...harness.Tag) int64 {
		n++
		return app.CreateMemory(harness.Memory{UserID: uid, Title: title, Content: content, Tags: tags,
			Date: day("2026-01-01").AddDate(0, 0, n)})
	}
	dishes := mem("Dish night", "We cooked two dishes together.")
	washing := mem("Washing up", "One dish was left over after a very long evening of talking about nothing much at all in the kitchen with everyone.")
	run := mem("Morning run", "Running in the park.")
	birthday := mem("Birthday party", "Cake.")
	cafe := mem("Café visit", "Croissants.")
	istanbul := mem("Istanbul", "Ferries on the Bosphorus.")
	holiday := mem("Beach day", "", harness.Tag{Name: "Holiday", Slug: "holiday"})
	recipe := formMemory(t, app, c, "Saved recipe", "2026-01-09", url.Values{"clippings[]": {"https://example.com/ramen"}})
	n++
	shopping := mem("Shopping", "Apples and oranges, or nothing.")
	dropped := mem("Dropped call", "")
	hello := mem("Greeting", "hello world")
	world := mem("Greeting", "world hello")
	twin1 := mem("Twins", "Same words.")
	twin2 := mem("Twins", "Same words.")
	// Memories of one day come newest id first, as on the feed.
	app.SQL(fmt.Sprintf("UPDATE memories SET memory_date = (SELECT memory_date FROM memories WHERE id = %d) WHERE id = %d", twin1, twin2))

	newest := [][]int64{{twin2}, {twin1}, {world}, {hello}, {dropped}, {shopping}, {recipe}, {holiday}, {istanbul}, {cafe}}
	for _, k := range []struct {
		q     string
		total int
		want  [][]int64
	}{
		{"dish", 2, [][]int64{{dishes}, {washing}}},
		{"dishes", 2, [][]int64{{dishes}, {washing}}},
		{"running", 1, [][]int64{{run}}},
		{"birth", 1, [][]int64{{birthday}}},
		{"cafe", 1, [][]int64{{cafe}}},
		{"café", 1, [][]int64{{cafe}}},
		{"CAFÉ", 1, [][]int64{{cafe}}},
		{"istanbul", 1, [][]int64{{istanbul}}},
		{"İSTANBUL", 1, [][]int64{{istanbul}}},
		{"holiday", 1, [][]int64{{holiday}}},
		{"ramen", 1, [][]int64{{recipe}}},
		{"AND OR NOT", 1, [][]int64{{shopping}}},
		{`"; DROP`, 1, [][]int64{{dropped}}},
		{"_", 0, nil},
		{"twins _", 2, [][]int64{{twin1, twin2}}},
		{"xyzzy _", 0, nil},
		{"hello\u00a0world", 1, [][]int64{{hello}}},
		{"hello world", 2, [][]int64{{hello, world}}},
		{"!!!", 14, newest},
		{"", 14, newest},
		{"xyzzy", 0, nil},
		{"twins", 2, [][]int64{{twin1, twin2}}},
		{"NEAR(dish night)", 0, nil},
		{"dish*night", 1, [][]int64{{dishes}}},
	} {
		t.Run(k.q, func(t *testing.T) {
			r := searchGet(c, k.q)
			wantStatus(t, r, 200)
			wantGroups(t, cardIDs(t, r), k.want)
			summary := fmt.Sprintf("%d results", k.total)
			if k.total == 1 {
				summary = "1 result for"
			}
			if k.q != "" {
				wantText(t, r, summary)
			}
		})
	}
}

func TestSearch_Filters(t *testing.T) {
	harness.GoFrom(t, 7)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	c, uid := signedIn(t, app)
	other := app.CreateUser(harness.User{Email: "ben@example.test", Name: "Ben"})
	gone := app.CreateUser(harness.User{Email: "cleo@example.test", Name: "Cleo", Deactivated: true})
	mem := func(title, content, date string, author int64) int64 {
		return app.CreateMemory(harness.Memory{UserID: author, Title: title, Content: content, Date: day(date)})
	}
	fixture := func(typ, mime, name string) harness.Media {
		return harness.Media{Type: typ, MimeType: mime, Filename: name, Path: "uploads/" + name, OriginalFilename: name}
	}
	media := func(memory int64, typ, mime, name string, trashed bool) {
		m := fixture(typ, mime, name)
		m.MemoryID, m.Trashed = memory, trashed
		app.CreateMedia(m)
	}
	text := mem("zebra text", "stripes", "2026-01-01", uid)
	photo := mem("zebra photo", "", "2026-01-02", uid)
	// The last second of a "to" day is in it.
	app.SQL(fmt.Sprintf("UPDATE memories SET memory_date = '2026-01-02 23:59:59' WHERE id = %d", photo))
	media(photo, "image", "image/jpeg", "a.jpg", false)
	video := mem("zebra video", "", "2026-01-03", uid)
	media(video, "video", "video/mp4", "b.mp4", false)
	audio := mem("zebra audio", "", "2026-01-04", uid)
	media(audio, "audio", "audio/mpeg", "c.mp3", false)
	clip := formMemory(t, app, c, "zebra clip", "2026-01-05", url.Values{"clippings[]": {"https://example.com/z"}})
	kid1 := formMemory(t, app, c, "zebra kid one", "2026-01-06", url.Values{"new_children[]": {"Kid One"}})
	kid2 := formMemory(t, app, c, "zebra kid two", "2026-01-07", url.Values{"new_children[]": {"Kid Two"}})
	theirs := mem("zebra theirs", "", "2026-01-08", other)
	formMemory(t, app, c, "zebra gone kid", "2026-01-09", url.Values{"new_children[]": {"Kid Three"}})
	left := mem("zebra left", "", "2026-01-10", gone)
	plain := mem("plain", "nothing here", "2026-01-11", uid)
	media(plain, "image", "image/jpeg", "d.jpg", true)
	// Trashed media and clippings count for no type.
	media(plain, "video", "video/mp4", "f.mp4", true)
	media(plain, "audio", "audio/mpeg", "g.mp3", true)
	app.SQL(fmt.Sprintf("INSERT INTO web_clippings (memory_id, url, created_at, updated_at, deleted_at) VALUES "+
		"(%d, 'https://example.com/gone', '2026-01-11 00:00:00', '2026-01-11 00:00:00', '2026-01-12 00:00:00')", plain))
	// Screenshots belong to their clipping, not to the memory with its id:
	// the clipping above and the memory "zebra text" share id 1.
	shot := sqlID(t, app, "SELECT min(id) FROM web_clippings")
	if shot != text {
		t.Fatalf("the clipping is %d, the memory without media %d: the fixture needs one id", shot, text)
	}
	for _, f := range []harness.Media{fixture("image", "image/png", "s.png"), fixture("video", "video/mp4", "t.mp4"),
		fixture("audio", "audio/mpeg", "u.mp3")} {
		f.ClippingID = shot
		app.CreateMedia(f)
	}
	// A trashed memory never shows, whatever it matches.
	dead := formMemory(t, app, c, "zebra dead", "2026-01-12", url.Values{"new_children[]": {"Kid One"}, "content": {"dead"}})
	media(dead, "image", "image/jpeg", "e.jpg", false)
	wantRedirect(t, c.Submit("/", http.MethodDelete, fmt.Sprintf("/memories/%d", dead), nil), "/")

	child := func(name string) string {
		return strconv.FormatInt(sqlID(t, app, "SELECT id FROM children WHERE name = '"+name+"'"), 10)
	}
	one, two, three := child("Kid One"), child("Kid Two"), child("Kid Three")
	app.SQL("UPDATE children SET deleted_at = '2026-01-15 12:00:00' WHERE id = " + three)
	id := func(n int64) string { return strconv.FormatInt(n, 10) }

	// want is newest first; the plain memory is the one "zebra" does not find.
	for _, k := range []struct {
		name  string
		pairs []string
		want  []int64
	}{
		{"text", []string{"types[]", "text"}, []int64{plain, text}},
		{"photo", []string{"types[]", "photo"}, []int64{photo}},
		{"video", []string{"types[]", "video"}, []int64{video}},
		{"audio", []string{"types[]", "audio"}, []int64{audio}},
		{"webclip", []string{"types[]", "webclip"}, []int64{clip}},
		{"two types", []string{"types[]", "photo", "types[]", "video"}, []int64{video, photo}},
		{"a repeated type", []string{"types[]", "photo", "types[]", "photo"}, []int64{photo}},
		{"from and to, both ends in", []string{"from", "2026-01-03", "to", "2026-01-05"}, []int64{clip, audio, video}},
		{"one day", []string{"from", "2026-01-04", "to", "2026-01-04"}, []int64{audio}},
		{"from", []string{"from", "2026-01-10"}, []int64{plain, left}},
		{"to", []string{"to", "2026-01-02"}, []int64{photo, text}},
		{"a date in its own offset", []string{"from", "2026-01-03T01:00:00+14:00", "to", "2026-01-03T01:00:00+14:00"}, []int64{video}},
		{"a child", []string{"children[]", one}, []int64{kid1}},
		{"two children", []string{"children[]", one, "children[]", two}, []int64{kid2, kid1}},
		{"a trashed child", []string{"children[]", three}, nil},
		{"a user", []string{"user_id", id(other)}, []int64{theirs}},
		{"a deactivated user", []string{"user_id", id(gone)}, []int64{left}},
		{"type and date", []string{"types[]", "text", "from", "2026-01-02"}, []int64{plain}},
		{"child and another user", []string{"children[]", one, "user_id", id(other)}, nil},
		{"child and type", []string{"children[]", one, "types[]", "photo"}, nil},
	} {
		t.Run(k.name, func(t *testing.T) {
			r := searchGet(c, "", k.pairs...)
			wantStatus(t, r, 200)
			if got := cardIDs(t, r); !slices.Equal(got, k.want) {
				t.Errorf("got %v, want %v", got, k.want)
			}
			with := slices.DeleteFunc(slices.Clone(k.want), func(n int64) bool { return n == plain })
			r = searchGet(c, "zebra", k.pairs...)
			wantStatus(t, r, 200)
			got := cardIDs(t, r)
			slices.Sort(got)
			slices.Sort(with)
			if !slices.Equal(got, with) {
				t.Errorf("with q: got %v, want %v", got, with)
			}
		})
	}
	// The form shows the day as written, not the day in UTC.
	wantMatch(t, searchGet(c, "", "from", "2026-01-03T01:00:00+14:00"), true, `name="from" value="2026-01-03"`)
}

// searchJSON is GET /search with a JSON body, which the request validates
// over the query string.
func searchJSON(t *testing.T, app *harness.Instance, c *harness.Client, path, body string) *harness.Response {
	t.Helper()
	k := call{method: "GET", path: path, header: map[string]string{"Accept": acceptJSON}}
	if body != "" {
		k.header["Content-Type"] = "application/json"
		k.body = strings.NewReader(body)
	}
	return send(t, app, c, k)
}

func TestSearch_Validation(t *testing.T) {
	harness.GoFrom(t, 7)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	c, uid := signedIn(t, app)
	app.CreateMemory(harness.Memory{UserID: uid, Title: "Only one", Date: day("2026-03-01")})

	one := func(field, message string) string {
		return fmt.Sprintf(`{"message":%q,"errors":{%q:[%q]}}`, message, field, message)
	}
	for _, k := range []struct{ query, want string }{
		{"q%5B%5D=a", one("q", "The q field must be a string.")},
		{"q=" + strings.Repeat("a", 201), one("q", "The q field must not be greater than 200 characters.")},
		{"types=photo", one("types", "The types field must be an array.")},
		{"types%5B%5D=bogus", one("types.0", "The selected types.0 is invalid.")},
		{"types%5B%5D=Photo", one("types.0", "The selected types.0 is invalid.")},
		{"types%5B%5D=", `{"message":"The types.0 field must be a string. (and 1 more error)","errors":{"types.0":["The types.0 field must be a string.","The selected types.0 is invalid."]}}`},
		{"from=abc", one("from", "The from field must be a valid date.")},
		{"from=2026-02-30", one("from", "The from field must be a valid date.")},
		{"from=2026-05-01&to=2026-04-01", one("to", "The to field must be a date after or equal to from.")},
		{"from=tomorrow&to=2026-01-01", `{"message":"The from field must be a valid date. (and 1 more error)","errors":{"from":["The from field must be a valid date."],"to":["The to field must be a date after or equal to from."]}}`},
		{"children=1", one("children", "The children field must be an array.")},
		{"children%5B%5D=999", one("children.0", "The selected children.0 is invalid.")},
		{"children%5B%5D=1.0", one("children.0", "The children.0 field must be an integer.")},
		{"user_id=999", one("user_id", "The selected user id is invalid.")},
		{"user_id=0", one("user_id", "The selected user id is invalid.")},
		{"user_id=1.0", one("user_id", "The user id field must be an integer.")},
	} {
		t.Run(k.query, func(t *testing.T) {
			wantJSON(t, searchJSON(t, app, c, "/search?"+k.query, ""), 422, "", k.want)
		})
	}
	for _, ok := range []string{
		"", "q=" + strings.Repeat("%C3%A9", 200), "types%5B%5D=%20photo%20", "from=2026-1-5&to=20260105", "from=1/5/2026",
		"user_id=%2B" + strconv.FormatInt(uid, 10), "user_id=", "from=&to=", "types%5Bx%5D=audio",
	} {
		wantStatus(t, searchJSON(t, app, c, "/search?"+ok, ""), 200)
	}

	// A number in a JSON body is a Unix timestamp to after_or_equal and to
	// the filter: 20260105 is in August 1970.
	wantJSON(t, searchJSON(t, app, c, "/search", `{"from":"2026-01-01","to":20260105}`), 422, "",
		one("to", "The to field must be a date after or equal to from."))
	r := searchJSON(t, app, c, "/search", `{"from":20260105,"to":"2026-03-01"}`)
	wantStatus(t, r, 200)
	wantText(t, r, "Only one")
	if !strings.Contains(r.Body, `value="1970-08-23"`) {
		t.Error("the from input does not show the timestamp's date")
	}
	wantStatus(t, searchJSON(t, app, c, "/search", `{"types":[],"children":{}}`), 200)

	// A browser is sent back: to its Referer, else to the previous page.
	wantStatus(t, searchGet(c, "ok"), 200)
	wantRedirect(t, c.Get("/search?from=abc"), "/search?q=ok")
	wantRedirect(t, send(t, app, c, call{method: "GET", path: "/search?from=abc",
		header: map[string]string{"Referer": app.BaseURL + "/"}}), "/")
}

// The inputs that are a 500 in PHP, on a server whose log is not checked.
func TestSearch_Errors(t *testing.T) {
	harness.GoFrom(t, 7)
	t.Parallel()
	app := harness.New(t, harness.Options{ErrorsExpected: true})
	c, uid := signedIn(t, app)
	app.CreateMemory(harness.Memory{UserID: uid, Title: "Only one memory", Date: day("2026-03-01")})

	// filters() hands a null types or children to array_values and
	// array_map (D80).
	for _, path := range []string{"/search?types=", "/search?children=", "/search?q=x&types=&children="} {
		wantStatus(t, c.Get(path), 500)
	}
	wantStatus(t, searchJSON(t, app, c, "/search", `{"types":null}`), 500)
	// Each type is a condition of its own, and SQLite refuses an expression
	// about 1,000 deep (D82).
	wantStatus(t, c.Get("/search?"+strings.Repeat("types%5B%5D=text&", 998)), 500)
	wantStatus(t, c.Get("/search?"+strings.Repeat("types%5B%5D=text&", 900)), 200)
	// The offset of the last page number does not fit an int64 (D66).
	wantStatus(t, c.Get("/search?page=9223372036854775807"), 500)
	wantStatus(t, c.Get("/search?q=memory&page=9223372036854775807"), 500)
	r := c.Get("/search?q=xyzzy&page=9223372036854775807")
	wantStatus(t, r, 200)
	wantText(t, r, "0 results")
}

var spaces = regexp.MustCompile(`\s+`)

func squash(s string) string { return spaces.ReplaceAllString(s, " ") }

// attr is the unescaped value of the first value="..." after marker.
func attr(t *testing.T, body, marker string) string {
	t.Helper()
	m := regexp.MustCompile(regexp.QuoteMeta(marker) + `\s+value="([^"]*)"`).FindStringSubmatch(squash(body))
	if m == nil {
		t.Fatalf("no value after %q", marker)
	}
	return html.UnescapeString(m[1])
}

func wantMatch(t *testing.T, r *harness.Response, want bool, pattern string) {
	t.Helper()
	if got := regexp.MustCompile(pattern).MatchString(squash(r.Body)); got != want {
		t.Errorf("match of %q = %v, want %v", pattern, got, want)
	}
}

func TestSearch_Page(t *testing.T) {
	harness.GoFrom(t, 7)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	c, uid := signedIn(t, app)
	const open = `<details class="search__filters" ?open ?>`

	empty := c.Get("/search")
	wantStatus(t, empty, 200)
	wantHeader(t, empty, "Cache-Control", "no-cache, private")
	wantMatch(t, empty, true, `<title>Search – Klog</title>`)
	wantText(t, empty, "No memories yet")
	wantNoText(t, empty, "No memories match your search")
	wantMatch(t, empty, false, open)
	wantMatch(t, empty, false, `search__results-summary`)
	wantMatch(t, empty, false, `name="user_id"`)
	wantMatch(t, empty, false, `name="children\[\]"`)
	wantMatch(t, c.Get("/"), true, `<form method="GET" action="[^"]*/search" class="feed__search-form" role="search">`)

	other := app.CreateUser(harness.User{Email: "ben@example.test", Name: "Ben <O'Hara>"})
	kid := formMemory(t, app, c, "With a child", "2026-02-01", url.Values{"new_children[]": {"Mia"}, "content": {"hello"}})
	mia := strconv.FormatInt(sqlID(t, app, "SELECT id FROM children"), 10)

	all := c.Get("/search")
	wantMatch(t, all, false, open)
	wantMatch(t, all, false, `search__results-summary`)
	wantText(t, all, "Children Mia")
	wantText(t, all, "Ben <O'Hara>")

	const q = `a & <b> "c" 'd' +é`
	r := searchGet(c, q)
	wantStatus(t, r, 200)
	if got := attr(t, r.Body, `name="q"`); got != q {
		t.Errorf("the search box holds %q, want %q", got, q)
	}
	wantMatch(t, r, true, open)
	wantText(t, r, "0 results for "+q)
	wantText(t, r, "No memories match your search")
	wantText(t, r, "Try a different query or clear your filters .")

	r = searchGet(c, "", "types[]", "text", "types[]", "audio", "from", "2026-01-02", "to", "2026-03-04",
		"children[]", mia, "user_id", strconv.FormatInt(uid, 10))
	wantStatus(t, r, 200)
	wantMatch(t, r, true, open)
	wantMatch(t, r, true, `name="types\[\]" value="text" checked ?> Text </label>`)
	wantMatch(t, r, true, `name="types\[\]" value="audio" checked ?> Audio </label>`)
	wantMatch(t, r, true, `name="types\[\]" value="photo" ?> Photo </label>`)
	wantMatch(t, r, true, `name="types\[\]" value="webclip" ?> Webclip </label>`)
	wantMatch(t, r, true, `name="children\[\]" value="`+mia+`" checked ?> Mia </label>`)
	wantMatch(t, r, true, `name="from" value="2026-01-02"`)
	wantMatch(t, r, true, `name="to" value="2026-03-04"`)
	wantMatch(t, r, true, `<option value="`+strconv.FormatInt(uid, 10)+`" selected ?>Test User</option>`)
	wantMatch(t, r, true, `<option value="`+strconv.FormatInt(other, 10)+`" ?>Ben`)
	// The child's memory has content, so the filters together find it.
	wantText(t, r, "1 result ")
	wantNoText(t, r, "result for")

	r = searchGet(c, "", "user_id", strconv.FormatInt(uid, 10))
	wantText(t, r, "1 result ")
	if got := cardIDs(t, r); !slices.Equal(got, []int64{kid}) {
		t.Errorf("got %v, want [%d]", got, kid)
	}
	// Authors come by name.
	wantMatch(t, r, true, `Anyone</option> <option value="`+strconv.FormatInt(other, 10)+`"`)
}

var searchHrefRE = regexp.MustCompile(`href="([^"]*/search\?[^"]*)"`)

// searchLinks are the paginator's addresses as paths, each once.
func searchLinks(t *testing.T, app *harness.Instance, r *harness.Response) []string {
	t.Helper()
	var out []string
	for _, m := range searchHrefRE.FindAllStringSubmatch(r.Body, -1) {
		path, err := app.LocalPath(html.UnescapeString(m[1]))
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(out, path) {
			out = append(out, path)
		}
	}
	return out
}

func TestSearch_Pagination(t *testing.T) {
	harness.GoFrom(t, 7)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	c, uid := signedIn(t, app)
	ids := memoriesByDate(app, uid, 25, day("2026-04-30"))

	for page, want := range [][]int64{ids[:10], ids[10:20], ids[20:]} {
		r := c.Get("/search?from=2026-01-01&page=" + strconv.Itoa(page+1))
		wantStatus(t, r, 200)
		if got := cardIDs(t, r); !slices.Equal(got, want) {
			t.Errorf("page %d shows %v, want %v", page+1, got, want)
		}
		wantText(t, r, "25 results")
		wantText(t, r, fmt.Sprintf("%d–%d of 25", page*10+1, min(page*10+10, 25)))
	}

	// Every memory scores the same for "memory": one page holds ten of them.
	seen := map[int64]bool{}
	for page := 1; page <= 3; page++ {
		for _, id := range cardIDs(t, searchGet(c, "memory", "page", strconv.Itoa(page))) {
			seen[id] = true
		}
	}
	if len(seen) != 25 {
		t.Errorf("the three pages of a text search show %d memories, want 25", len(seen))
	}

	got := searchLinks(t, app, c.Get("/search?q=memory&page=2"))
	want := []string{"/search?q=memory&page=1", "/search?q=memory&page=3"}
	if !slices.Equal(got, want) {
		t.Errorf("links %q\nwant %q", got, want)
	}
	// withQueryString keeps the whole query but page: nested keys as they
	// are, integer keys renumbered, later duplicates winning.
	got = searchLinks(t, app, c.Get("/search?5=y&from=2026-01-01&page=2&x=1&x=2&a.b=%2B+c&=z&07=s&_token=t&e%5Bk%5D%5B%5D=v&q=&n&PAGE=9"))
	want = []string{
		"/search?0=y&from=2026-01-01&x=2&a_b=%2B%20c&07=s&_token=t&e%5Bk%5D%5B0%5D=v&PAGE=9&page=1",
		"/search?0=y&from=2026-01-01&x=2&a_b=%2B%20c&07=s&_token=t&e%5Bk%5D%5B0%5D=v&PAGE=9&page=3",
	}
	if !slices.Equal(got, want) {
		t.Errorf("links %q\nwant %q", got, want)
	}
	got = searchLinks(t, app, c.Get("/search?types%5B1%5D=text&types%5B0%5D=text&from=2000-01-01"))
	if len(got) != 0 {
		t.Errorf("links of one page: %q", got)
	}

	// The links are the query's even when the filters come from a JSON body.
	r := searchJSON(t, app, c, "/search?zz=1", `{"from":"2026-01-01","page":2}`)
	wantStatus(t, r, 200)
	if got := cardIDs(t, r); !slices.Equal(got, ids[10:20]) {
		t.Errorf("page 2 from a JSON body shows %v", got)
	}
	want = []string{"/search?zz=1&page=1", "/search?zz=1&page=3"}
	if got := searchLinks(t, app, r); !slices.Equal(got, want) {
		t.Errorf("links %q\nwant %q", got, want)
	}

	// The links are on the path as it was asked for, but for slashes at its
	// end.
	r = c.Get("/%73earch?from=2026-01-01")
	wantStatus(t, r, 200)
	wantMatch(t, r, true, `href="[^"]*/%73earch\?from=2026-01-01&amp;page=2"`)
	want = []string{"/search?from=2026-01-01&page=2", "/search?from=2026-01-01&page=3"}
	if got := searchLinks(t, app, c.Get("/search/?from=2026-01-01")); !slices.Equal(got, want) {
		t.Errorf("links of /search/: %q\nwant %q", got, want)
	}

	past := c.Get("/search?from=2026-01-01&page=99")
	wantStatus(t, past, 200)
	wantText(t, past, "25 results")
	wantText(t, past, "No memories match your search")
	wantMatch(t, past, false, `class="pagination"`)
	past = c.Get("/search?page=99")
	wantText(t, past, "No memories yet")
}

func TestSearch_FollowsWrites(t *testing.T) {
	harness.GoFrom(t, 7)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	c, _ := signedIn(t, app)
	found := func(q string) []int64 {
		r := searchGet(c, q)
		wantStatus(t, r, 200)
		return cardIDs(t, r)
	}
	if got := found("walrus"); len(got) != 0 {
		t.Fatalf("an empty archive finds %v", got)
	}
	id := formMemory(t, app, c, "Findable walrus", "2026-02-02",
		url.Values{"content": {"one<br>two&amp;three"}, "new_tags[]": {"Arctic"}, "clippings[]": {"https://example.com/tusks"}})
	for _, q := range []string{"walrus", "arctic", "tusks", "one", "two", "three", "two three"} {
		if got := found(q); !slices.Equal(got, []int64{id}) {
			t.Errorf("%q finds %v, want [%d]", q, got, id)
		}
	}
	wantRedirect(t, c.Submit("/", http.MethodDelete, fmt.Sprintf("/memories/%d", id), nil), "/")
	if got := found("walrus"); len(got) != 0 {
		t.Errorf("a deleted memory is still found: %v", got)
	}
}

// search:reindex, and klog search reindex, make the index again from the
// live memories.
func TestSearch_Reindex(t *testing.T) {
	harness.GoFrom(t, 7)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	c, uid := signedIn(t, app)
	kept := formMemory(t, app, c, "Findable walrus", "2026-02-02",
		url.Values{"content": {"<p>one &amp; two</p>"}, "new_tags[]": {"Arctic"}, "clippings[]": {"https://example.com/tusks"}})
	plain := app.CreateMemory(harness.Memory{UserID: uid, Title: "Plain", Date: day("2026-02-03")})
	dead := app.CreateMemory(harness.Memory{UserID: uid, Title: "Gone", Date: day("2026-02-04")})
	wantRedirect(t, c.Submit("/", http.MethodDelete, fmt.Sprintf("/memories/%d", dead), nil), "/")

	// One row missing, one out of date and one of no memory.
	app.SQL("DELETE FROM memories_fts")
	app.SQL(fmt.Sprintf("INSERT INTO memories_fts (rowid, title, content, tag_names, clipping_urls) VALUES "+
		"(%d, 'old', '', '', ''), (99, 'stale', '', '', '')", kept))

	out := app.Command("search:reindex")
	for _, line := range []string{"Rebuilding search index...", "Indexed 2 memories."} {
		if !strings.Contains(out, line) {
			t.Errorf("output %q, want %q in it", out, line)
		}
	}
	rows := app.SQL(`SELECT group_concat(line, ';') FROM (SELECT rowid || '|' || title || '|' || content || '|' || tag_names
		|| '|' || clipping_urls AS line FROM memories_fts ORDER BY rowid)`)
	want := fmt.Sprintf("%d|Findable walrus|one & two|Arctic|https://example.com/tusks;%d|Plain|||", kept, plain)
	if rows != want {
		t.Errorf("rows %q\nwant %q", rows, want)
	}
}
