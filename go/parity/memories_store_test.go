package parity

import (
	"bytes"
	"fmt"
	"html"
	"image"
	"image/gif"
	"image/jpeg"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/diegovogel/klog/parity/harness"
)

// The create form and the store route (phase 5).

var (
	inputRE = regexp.MustCompile(`(?s)<input\b([^>]*)>`)
	attrRE  = regexp.MustCompile(`([a-zA-Z_:-]+)(?:\s*=\s*"([^"]*)")?`)
)

// formInput is one <input> of a page: its attributes, entities decoded, and
// whether it carries checked.
type formInput struct {
	name, value string
	checked     bool
}

// formInputs lists a page's inputs in page order.
func formInputs(body string) []formInput {
	var out []formInput
	for _, m := range inputRE.FindAllStringSubmatch(body, -1) {
		var in formInput
		for _, a := range attrRE.FindAllStringSubmatch(m[1], -1) {
			switch a[1] {
			case "name":
				in.name = html.UnescapeString(a[2])
			case "value":
				in.value = html.UnescapeString(a[2])
			case "checked":
				in.checked = true
			}
		}
		out = append(out, in)
	}
	return out
}

// inputValues are the values of the inputs named name, with whether each
// is checked.
func inputValues(body, name string) []formInput {
	var out []formInput
	for _, in := range formInputs(body) {
		if in.name == name {
			out = append(out, in)
		}
	}
	return out
}

// tableCounts counts the rows of every memory table.
func tableCounts(app *harness.Instance) map[string]string {
	out := map[string]string{}
	for _, table := range []string{"memories", "memories_fts", "media", "web_clippings", "tags", "memory_tag", "children", "child_memory", "upload_sessions"} {
		out[table] = app.SQL("SELECT count(*) FROM " + table)
	}
	return out
}

// insertChild writes a child row and returns its id.
func insertChild(t *testing.T, app *harness.Instance, name string) string {
	t.Helper()
	out, err := app.Fixtures.Exec(fmt.Sprintf("INSERT INTO children (name, created_at, updated_at) VALUES ('%s', '2026-01-01 00:00:00', '2026-01-01 00:00:00'); SELECT last_insert_rowid();", name))
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// A failed submit brings back what was typed and chosen (title, date,
// content, children, new children, tags, new tags), never the files or the
// clippings, with the field's error under it and the form's banner.
func TestMemories_CreateFormOldInput(t *testing.T) {
	harness.GoFrom(t, 5)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	c, uid := signedIn(t, app)
	ada := insertChild(t, app, "Ada")
	bob := insertChild(t, app, "Bob")
	app.CreateMemory(harness.Memory{UserID: uid, Title: "Tagged", Tags: []harness.Tag{{Name: "Beach", Slug: "beach"}, {Name: "Rain", Slug: "rain"}}})
	beach := app.SQL("SELECT id FROM tags WHERE slug = 'beach'")

	future := time.Now().UTC().AddDate(0, 0, 3).Format(time.DateOnly)
	form := url.Values{
		"title":          {"Long day"},
		"memory_date":    {future},
		"content":        {"<p>Hello <strong>there</strong></p>"},
		"children[]":     {ada},
		"new_children[]": {"Cy"},
		"tags[]":         {beach},
		"new_tags[]":     {"sun"},
		"clippings[]":    {"https://example.com/kept-nowhere"},
	}
	files := []harness.File{{Field: "media[]", Name: "photo.png", ContentType: "image/png", Data: tinyPNG(t)}}
	wantRedirect(t, c.SubmitMultipart("/memories/create", "/memories", form, files), "/memories/create")

	page := c.Get("/memories/create")
	wantStatus(t, page, 200)
	wantText(t, page, "There were problems with some of the memory info. Please see below.")
	wantText(t, page, "The memory date field must be a date before or equal to today.")
	want := map[string][]formInput{
		"title":          {{name: "title", value: "Long day"}},
		"memory_date":    {{name: "memory_date", value: future}},
		"children[]":     {{name: "children[]", value: ada, checked: true}, {name: "children[]", value: bob}},
		"new_children[]": {{name: "new_children[]", value: "Cy", checked: true}},
		"tags[]":         {{name: "tags[]", value: beach}},
		"new_tags[]":     {{name: "new_tags[]", value: "sun"}},
		"clippings[]":    nil,
		"media[]":        {{name: "media[]"}},
	}
	for name, w := range want {
		if got := inputValues(page.Body, name); !slices.Equal(got, w) {
			t.Errorf("inputs %s: %+v, want %+v", name, got, w)
		}
	}
	m := regexp.MustCompile(`(?s)<textarea\b[^>]*name="content"[^>]*>(.*?)</textarea>`).FindStringSubmatch(page.Body)
	if m == nil || html.UnescapeString(m[1]) != "<p>Hello <strong>there</strong></p>" {
		t.Errorf("content textarea %q", m)
	}
	if strings.Contains(page.Body, "kept-nowhere") {
		t.Error("the clipping came back")
	}
	if got := app.SQL("SELECT count(*) FROM memories"); got != "1" {
		t.Errorf("%s memories, want only the fixture", got)
	}

	// The next load has no old input: today's date and nothing chosen.
	// Today is read on both sides of the request, so a run across midnight
	// UTC accepts either day.
	dayBefore := time.Now().UTC().Format(time.DateOnly)
	fresh := c.Get("/memories/create")
	dayAfter := time.Now().UTC().Format(time.DateOnly)
	if got := inputValues(fresh.Body, "memory_date"); len(got) != 1 || (got[0].value != dayBefore && got[0].value != dayAfter) {
		t.Errorf("fresh memory_date %+v", got)
	}
	if got := inputValues(fresh.Body, "new_tags[]"); len(got) != 0 {
		t.Errorf("fresh new tags %+v", got)
	}
}

// D10: an unknown upload id is a 404 that rolls the whole memory back:
// no memory, tag, child, clipping or search row is left.
func TestMemories_StoreUnknownUploadLeavesNoRows(t *testing.T) {
	harness.GoFrom(t, 5)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	c, _ := signedIn(t, app)
	before := tableCounts(app)
	form := url.Values{
		"title":          {"Rolled back"},
		"memory_date":    {time.Now().UTC().AddDate(0, 0, -1).Format(time.DateOnly)},
		"content":        {"<p>text</p>"},
		"new_tags[]":     {"Sun"},
		"new_children[]": {"Cy"},
		"clippings[]":    {"https://example.com/a"},
		"uploads[]":      {"0b7e5d2a-3c1f-4a8e-9d6b-1f2e3a4b5c6d"},
	}
	r := c.Submit("/memories/create", http.MethodPost, "/memories", form)
	wantStatus(t, r, 404)
	files := []harness.File{{Field: "media[]", Name: "photo.png", ContentType: "image/png", Data: tinyPNG(t)}}
	wantStatus(t, c.SubmitMultipart("/memories/create", "/memories", form, files), 404)
	if after := tableCounts(app); !mapsEqual(after, before) {
		t.Errorf("rows after the 404s %v, before %v", after, before)
	}
	if n := len(mediaFiles(t, app)); n != 0 {
		t.Errorf("%d files left in the media folder", n)
	}
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// mediaRoot is where the app keeps media files: the local disk on PHP
// (storage/app/private), data/media on Go.
func mediaRoot(app *harness.Instance) string {
	if app.Target == harness.TargetPHP {
		return filepath.Join(app.Root, "storage", "app", "private")
	}
	return filepath.Join(app.Root, "data", "media")
}

// mediaFiles lists the files under the media folder, relative to it.
func mediaFiles(t *testing.T, app *harness.Instance) []string {
	t.Helper()
	root := mediaRoot(app)
	var out []string
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) && p == root {
				return filepath.SkipDir
			}
			return err
		}
		if !d.IsDir() {
			rel, _ := filepath.Rel(root, p)
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func encodeImage(t *testing.T, enc func(*bytes.Buffer, image.Image) error) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := enc(&b, image.NewGray(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// The form without JavaScript sends files as media[]: each is stored under
// uploads/YYYY/MM/<uuid>.<ext> with the type its bytes show (a PNG named
// .jpg and claimed image/jpeg is image/png), the client's base name, its
// size and its position in the request.
func TestMemories_StoreDirectFiles(t *testing.T) {
	harness.GoFrom(t, 5)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	c, _ := signedIn(t, app)
	png := tinyPNG(t)
	gifData := encodeImage(t, func(b *bytes.Buffer, m image.Image) error { return gif.Encode(b, m, nil) })
	jpg := encodeImage(t, func(b *bytes.Buffer, m image.Image) error { return jpeg.Encode(b, m, nil) })
	files := []harness.File{
		{Field: "media[]", Name: "photo.jpg", ContentType: "image/jpeg", Data: png},
		{Field: "media[]", Name: "anim.gif", ContentType: "image/gif", Data: gifData},
		{Field: "media[]", Name: `C:\fakepath\scan.jpeg`, ContentType: "image/jpeg", Data: jpg},
	}
	form := url.Values{"title": {"Photos"}, "memory_date": {time.Now().UTC().AddDate(0, 0, -1).Format(time.DateOnly)}}
	wantRedirect(t, c.SubmitMultipart("/memories/create", "/memories", form, files), "/")

	month := time.Now().UTC().Format("2006/01")
	pathRE := regexp.MustCompile(`^uploads/` + month + `/([0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12})\.([a-z0-9]+)$`)
	rows := app.Rows(`SELECT original_filename, mime_type, size, type, "order", processing_status, path, filename, metadata, captured_at, deleted_at FROM media ORDER BY id`)
	want := []struct {
		name, mime, ext string
		data            []byte
	}{
		{"photo.jpg", "image/png", "png", png},
		{"anim.gif", "image/gif", "gif", gifData},
		{"scan.jpeg", "image/jpeg", "jpg", jpg},
	}
	if len(rows) != len(want) {
		t.Fatalf("%d media rows, want %d: %v", len(rows), len(want), rows)
	}
	for i, w := range want {
		r := rows[i]
		got := fmt.Sprintf("%v|%v|%v|%v|%v|%v", r["original_filename"], r["mime_type"], r["size"], r["type"], r["order"], r["processing_status"])
		if exp := fmt.Sprintf("%s|%s|%d|image|%d|complete", w.name, w.mime, len(w.data), i); got != exp {
			t.Errorf("media %d: %s, want %s", i, got, exp)
		}
		if r["metadata"] != nil || r["captured_at"] != nil || r["deleted_at"] != nil {
			t.Errorf("media %d: metadata %v, captured_at %v, deleted_at %v", i, r["metadata"], r["captured_at"], r["deleted_at"])
		}
		path := fmt.Sprint(r["path"])
		m := pathRE.FindStringSubmatch(path)
		if m == nil || m[1] != r["filename"] || m[2] != w.ext {
			t.Errorf("media %d: path %q, filename %v, want uploads/%s/<filename>.%s", i, path, r["filename"], month, w.ext)
			continue
		}
		b, err := os.ReadFile(filepath.Join(mediaRoot(app), filepath.FromSlash(path)))
		if err != nil || !bytes.Equal(b, w.data) {
			t.Errorf("media %d: the file at %s: %v (%d bytes)", i, path, err, len(b))
		}
	}
	if n := len(mediaFiles(t, app)); n != len(want) {
		t.Errorf("%d files in the media folder, want %d", n, len(want))
	}
}

// D21: a new tag whose slug matches a trashed tag restores that tag, and the
// memories it was attached to get their search rows back with its name.
func TestMemories_RestoredTagReindexed(t *testing.T) {
	harness.GoFrom(t, 5)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	c, uid := signedIn(t, app)
	other := app.CreateMemory(harness.Memory{UserID: uid, Title: "Planting", Tags: []harness.Tag{{Name: "Garden", Slug: "garden"}}})
	// Trash the tag as SoftDeleteTag does: the memory's row loses the name.
	if _, err := app.Fixtures.Exec(fmt.Sprintf(`UPDATE tags SET deleted_at = '2026-01-01 00:00:00' WHERE slug = 'garden';
UPDATE memories_fts SET tag_names = '' WHERE rowid = %d;`, other)); err != nil {
		t.Fatal(err)
	}

	form := url.Values{"title": {"Weeding"}, "memory_date": {time.Now().UTC().AddDate(0, 0, -1).Format(time.DateOnly)}, "new_tags[]": {"garden"}}
	wantRedirect(t, c.SubmitMultipart("/memories/create", "/memories", form, nil), "/")

	if got := app.Rows("SELECT name, deleted_at FROM tags WHERE slug = 'garden'"); len(got) != 1 || got[0]["name"] != "Garden" || got[0]["deleted_at"] != nil {
		t.Errorf("tag garden %v, want Garden restored", got)
	}
	rows := app.Rows("SELECT rowid, title, tag_names FROM memories_fts ORDER BY rowid")
	if len(rows) != 2 {
		t.Fatalf("search rows %v", rows)
	}
	for _, r := range rows {
		if r["tag_names"] != "Garden" {
			t.Errorf("search row %v, want tag_names Garden", r)
		}
	}
	if got := app.SQL("SELECT count(*) FROM tags"); got != "1" {
		t.Errorf("%s tags, want 1", got)
	}
}

// memoryDateCase is one store case of memory_dates.json.
type memoryDateCase struct {
	In              string   `json:"in"`
	AfterMiddleware *string  `json:"after_middleware"`
	Errors          []string `json:"errors"`
	Stored          *struct {
		Value  string `json:"value"`
		Typeof string `json:"typeof"`
	} `json:"stored"`
}

// The memory_date forms of memory_dates.json, posted to the form: what is
// stored, or the message the form shows (date_format:Y-m-d, D67). A case
// whose verdict hangs on the golden's "today" is left out, and a date after
// the real today is added.
func TestMemories_MemoryDateStoredForms(t *testing.T) {
	harness.GoFrom(t, 5)
	t.Parallel()
	var golden struct {
		Today string           `json:"today"`
		Store []memoryDateCase `json:"store"`
	}
	readGolden(t, "memory_dates.json", &golden)
	verdict := map[string]memoryDateCase{}
	for _, c := range golden.Store {
		verdict[c.In] = c
	}
	app := harness.New(t, harness.Options{})
	c, _ := signedIn(t, app)
	token := c.Token("/memories/create")
	post := func(date string) *harness.Response {
		req, err := http.NewRequest(http.MethodPost, app.BaseURL+"/memories",
			strings.NewReader(url.Values{"_token": {token}, "title": {"Dated"}, "memory_date": {date}}.Encode()))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Referer", app.BaseURL+"/memories/create")
		return c.Do(req)
	}
	check := func(in string, errors []string, stored string) {
		t.Helper()
		before := app.SQL("SELECT count(*) FROM memories")
		r := post(in)
		if stored != "" {
			if r.Status != http.StatusFound || r.Location() != "/" {
				t.Errorf("%q: status %d to %q, want stored", in, r.Status, r.Location())
				return
			}
			got := app.Rows("SELECT memory_date, typeof(memory_date) AS t FROM memories ORDER BY id DESC LIMIT 1")
			if len(got) != 1 || got[0]["memory_date"] != stored || got[0]["t"] != "text" {
				t.Errorf("%q: stored %v, want %q as text", in, got, stored)
			}
			return
		}
		if r.Status != http.StatusFound || r.Location() != "/memories/create" {
			t.Errorf("%q: status %d to %q, want refused", in, r.Status, r.Location())
			return
		}
		page := c.Get("/memories/create")
		for _, msg := range errors {
			if !strings.Contains(page.Text(), msg) {
				t.Errorf("%q: the form lacks %q", in, msg)
			}
		}
		if after := app.SQL("SELECT count(*) FROM memories"); after != before {
			t.Errorf("%q: %s memories after a refusal, %s before", in, after, before)
		}
	}

	ran := 0
	for _, gc := range golden.Store {
		// Over HTTP the middleware runs first (TrimStrings,
		// ConvertEmptyStringsToNull): the verdict is that of what it leaves.
		v := gc
		if gc.AfterMiddleware == nil {
			v = memoryDateCase{Errors: []string{"The memory date field is required."}}
		} else if *gc.AfterMiddleware != gc.In {
			var ok bool
			if v, ok = verdict[*gc.AfterMiddleware]; !ok {
				continue
			}
		}
		// A verdict that hangs on the golden's "today" may differ today.
		if slices.Contains(v.Errors, "The memory date field must be a date before or equal to today.") {
			continue
		}
		stored := ""
		if v.Stored != nil {
			stored = v.Stored.Value
		}
		check(gc.In, v.Errors, stored)
		ran++
	}
	if ran < 50 {
		t.Errorf("only %d cases ran", ran)
	}
	check(time.Now().UTC().AddDate(0, 0, 2).Format(time.DateOnly), []string{"The memory date field must be a date before or equal to today."}, "")
	check(time.Now().UTC().AddDate(0, 0, -1).Format(time.DateOnly), nil, time.Now().UTC().AddDate(0, 0, -1).Format(time.DateOnly)+" 00:00:00")
}

// D59: old input of the wrong shape never breaks the create form after a
// failed submit; the strings in a list still come back.
func TestMemories_OldInputWrongShapeRenders(t *testing.T) {
	harness.GoFrom(t, 5)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	c, _ := signedIn(t, app)
	insertChild(t, app, "Ada")
	if _, err := app.Fixtures.Exec("INSERT INTO tags (name, slug, created_at, updated_at) VALUES ('beach', 'beach', '2026-01-01 00:00:00', '2026-01-01 00:00:00');"); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name  string
		input url.Values
		drop  string // the base field the case replaces with a list
		kept  string
	}{
		// The dropped field comes back empty: neither the list nor today.
		{"title array", url.Values{"title[0]": {"x"}}, "title", ""},
		{"memory_date array", url.Values{"memory_date[0]": {"2026-02-15"}}, "memory_date", ""},
		{"content array", url.Values{"content[0]": {"x"}}, "", ""},
		{"children string", url.Values{"children": {"x"}}, "", ""},
		{"children empty", url.Values{"children": {""}}, "", ""},
		{"tags string", url.Values{"tags": {"1"}}, "", ""},
		{"tags empty", url.Values{"tags": {""}}, "", ""},
		{"new_children string", url.Values{"new_children": {"x"}}, "", ""},
		{"new_children empty", url.Values{"new_children": {""}}, "", ""},
		{"new_children nested", url.Values{"new_children[0]": {"Dee"}, "new_children[1][0]": {"x"}}, "", `value="Dee"`},
		{"new_tags string", url.Values{"new_tags": {"x"}}, "", ""},
		{"new_tags empty", url.Values{"new_tags": {""}}, "", ""},
		{"new_tags nested", url.Values{"new_tags[0]": {"sun"}, "new_tags[1][0]": {"x"}}, "", `value="sun"`},
	}
	for _, tc := range cases {
		form := url.Values{"title": {strings.Repeat("a", 256)}, "memory_date": {"2026-02-15"}}
		if tc.drop != "" {
			form.Del(tc.drop)
		}
		for k, v := range tc.input {
			form[k] = v
		}
		wantRedirect(t, c.Submit("/memories/create", http.MethodPost, "/memories", form), "/memories/create")
		page := c.Get("/memories/create")
		if page.Status != 200 {
			t.Errorf("%s: the form is %d", tc.name, page.Status)
			continue
		}
		if !strings.Contains(page.Text(), "There were problems with some of the memory info") {
			t.Errorf("%s: no banner", tc.name)
		}
		if tc.kept != "" && !strings.Contains(page.Body, tc.kept) {
			t.Errorf("%s: the form lacks %s", tc.name, tc.kept)
		}
		if tc.drop != "" {
			if got := inputValues(page.Body, tc.drop); len(got) != 1 || got[0].value != "" {
				t.Errorf("%s: %s inputs %+v, want one empty", tc.name, tc.drop, got)
			}
		}
	}
	if got := app.SQL("SELECT count(*) FROM memories"); got != "0" {
		t.Errorf("%s memories stored", got)
	}
}

// D44 as fixed: an empty list field (null after ConvertEmptyStringsToNull)
// means none and the memory is stored; a scalar one is a validation
// message, never a 500.
func TestMemories_StoreNullListFields(t *testing.T) {
	harness.GoFrom(t, 5)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	c, _ := signedIn(t, app)
	yesterday := time.Now().UTC().AddDate(0, 0, -1).Format(time.DateOnly)

	empty := url.Values{"title": {"Empty lists"}, "memory_date": {yesterday}}
	for _, f := range []string{"clippings", "uploads", "new_children", "new_tags", "children", "tags"} {
		empty.Set(f, "")
	}
	wantRedirect(t, c.Submit("/memories/create", http.MethodPost, "/memories", empty), "/")
	for _, f := range []string{"new_children", "new_tags"} {
		alone := url.Values{"title": {"Only " + f}, "memory_date": {yesterday}, f: {""}}
		wantRedirect(t, c.Submit("/memories/create", http.MethodPost, "/memories", alone), "/")
	}
	counts := tableCounts(app)
	for table, want := range map[string]string{"memories": "3", "memories_fts": "3", "media": "0", "web_clippings": "0", "tags": "0", "memory_tag": "0", "children": "0", "child_memory": "0"} {
		if counts[table] != want {
			t.Errorf("%s: %s rows, want %s", table, counts[table], want)
		}
	}

	scalar := url.Values{"title": {"Scalars"}, "memory_date": {yesterday}, "clippings": {"x"}, "uploads": {"x"}, "new_children": {"x"}, "new_tags": {"x"}, "children": {"x"}, "tags": {"x"}}
	wantRedirect(t, c.Submit("/memories/create", http.MethodPost, "/memories", scalar), "/memories/create")
	page := c.Get("/memories/create")
	wantStatus(t, page, 200)
	for _, msg := range []string{"The clippings field must be an array.", "The children field must be an array.", "The tags field must be an array."} {
		wantText(t, page, msg)
	}
	// The form has no @error for these three, so PHP prints no message.
	for _, msg := range []string{"The uploads field must be an array.", "The new children field must be an array.", "The new tags field must be an array."} {
		wantNoText(t, page, msg)
	}
	if got := app.SQL("SELECT count(*) FROM memories"); got != "3" {
		t.Errorf("%s memories after the scalar submit, want 3", got)
	}
}
