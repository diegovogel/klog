package web_test

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/config"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// Ports of CreateMemoryTest (GET /memories/create, POST /memories) and the
// helpers of the memory store tests.

// storeDate is the memory_date the PHP tests post. storeApp's clock is
// past it, as PHP's real clock is.
const storeDate = "2026-02-15"

var storeNow = time.Date(2026, 3, 20, 12, 0, 0, 0, time.UTC)

// fromCreate is ->from(route('memories.create')): back() goes there.
var fromCreate = []string{"Referer", "http://localhost/memories/create"}

// storeApp is an app at storeNow with a signed-in member.
func storeApp(t *testing.T, opts ...testkit.Option) (*testkit.App, *testkit.Client, store.User) {
	t.Helper()
	a := testkit.New(t, opts...)
	a.Clock().Set(storeNow)
	u := a.CreateUser(t, "member@example.test", store.RoleMember)
	cl := a.Client(t)
	cl.ActingAs(u)
	return a, cl, u
}

// postMultipart posts fields (in key order) then files to /memories, as
// a browser submits the form.
func postMultipart(cl *testkit.Client, fields url.Values, files ...testkit.Part) *testkit.Response {
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []testkit.Part
	for _, k := range keys {
		for _, v := range fields[k] {
			parts = append(parts, testkit.Part{Name: k, Body: []byte(v)})
		}
	}
	return cl.PostMultipart("/memories", append(parts, files...)...)
}

// filePart is a file part of a multipart body.
func filePart(field, name, contentType string, data []byte) testkit.Part {
	return testkit.Part{Name: field, Filename: name, ContentType: contentType, Body: data}
}

// sample is the bytes of a sample of testdata/golden/mimetypes.json.
func sample(t *testing.T, name string) []byte {
	t.Helper()
	for _, s := range mimeSamples(t) {
		if s.Name == name {
			return s.Bytes
		}
	}
	t.Fatalf("mimetypes.json has no sample %q", name)
	return nil
}

type mimeSample struct {
	Name, ClientName, Detected string
	ClientType                 *string
	PassesRule                 bool
	Bytes                      []byte
	Stored                     *struct {
		MimeType         string `json:"mime_type"`
		Type             string
		ProcessingStatus string `json:"processing_status"`
		Order            int64
		OriginalFilename string `json:"original_filename"`
		Size             int64
		Path             string
	}
}

func mimeSamples(t *testing.T) []mimeSample {
	t.Helper()
	var g struct {
		Samples []struct {
			Name       string
			Bytes      any
			ClientName string  `json:"client_name"`
			ClientType *string `json:"client_type"`
			Detected   string
			PassesRule bool `json:"passes_rule"`
			Stored     *struct {
				MimeType         string `json:"mime_type"`
				Type             string
				ProcessingStatus string `json:"processing_status"`
				Order            int64
				OriginalFilename string `json:"original_filename"`
				Size             int64
				Path             string
			}
		}
	}
	golden(t, "mimetypes.json", &g)
	out := make([]mimeSample, 0, len(g.Samples))
	for _, s := range g.Samples {
		var b []byte
		switch v := s.Bytes.(type) {
		case string:
			b = []byte(v)
		case map[string]any:
			raw, err := base64.StdEncoding.DecodeString(fmt.Sprint(v["b64"]))
			if err != nil {
				t.Fatalf("sample %s: %v", s.Name, err)
			}
			b = raw
		default:
			t.Fatalf("sample %s: bytes of type %T", s.Name, s.Bytes)
		}
		out = append(out, mimeSample{Name: s.Name, ClientName: s.ClientName, Detected: s.Detected, ClientType: s.ClientType,
			PassesRule: s.PassesRule, Bytes: b, Stored: s.Stored})
	}
	return out
}

// queryStrings runs a query of one text column.
func queryStrings(t *testing.T, a *testkit.App, query string, args ...any) []string {
	t.Helper()
	rows, err := a.Store.Read().QueryContext(context.Background(), query, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// soleMemory is Memory::sole(): the one memory row, trashed or not.
func soleMemory(t *testing.T, a *testkit.App) store.Memory {
	t.Helper()
	ids := queryStrings(t, a, `SELECT id FROM memories`)
	if len(ids) != 1 {
		t.Fatalf("%d memories, want 1", len(ids))
	}
	var id int64
	fmt.Sscan(ids[0], &id)
	return a.Memory(t, id)
}

// mediaRow is the part of a media row the tests check.
type mediaRow struct {
	OriginalFilename, MimeType, Type, Path, Status string
	Order, Size                                    int64
}

// memoryMedia lists a memory's media rows by id.
func memoryMedia(t *testing.T, a *testkit.App, memoryID int64) []mediaRow {
	t.Helper()
	rows, err := a.Store.Read().QueryContext(context.Background(),
		`SELECT original_filename, mime_type, type, path, processing_status, "order", size FROM media
		  WHERE mediable_type = ? AND mediable_id = ? ORDER BY id`, string(store.MediableMemory), memoryID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []mediaRow
	for rows.Next() {
		var m mediaRow
		if err := rows.Scan(&m.OriginalFilename, &m.MimeType, &m.Type, &m.Path, &m.Status, &m.Order, &m.Size); err != nil {
			t.Fatal(err)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// uploadedFiles lists the files under the data folder's media/, relative
// to it.
func uploadedFiles(t *testing.T, a *testkit.App) []string {
	t.Helper()
	var out []string
	err := fs.WalkDir(a.Data.FS(), "media", func(p string, e fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) && p == "media" {
			return fs.SkipDir
		}
		if err != nil {
			return err
		}
		if !e.IsDir() {
			out = append(out, strings.TrimPrefix(p, "media/"))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(out)
	return out
}

// memoryCount is Memory::count() (live memories).
func memoryCount(t *testing.T, a *testkit.App) int {
	t.Helper()
	return countRows(t, a, `SELECT count(*) FROM memories WHERE deleted_at IS NULL`)
}

func TestCreateMemory_CreateMemory_ShowsTheCreateFormToAuthenticatedUsers(t *testing.T) {
	_, cl, _ := storeApp(t)
	cl.Get("/memories/create").Status(200).Contains("New Memory").Contains("Title")
}

func TestCreateMemory_CreateMemory_RedirectsGuestsToLogin(t *testing.T) {
	a := testkit.New(t)
	a.Client(t).Get("/memories/create").RedirectsTo("/login")
}

func TestCreateMemory_CreateMemory_StoresAMemoryWithATitle(t *testing.T) {
	a, cl, _ := storeApp(t)
	cl.Post("/memories", url.Values{"title": {"Beach day"}, "memory_date": {storeDate}}).RedirectsTo("/")
	if countRows(t, a, `SELECT count(*) FROM memories WHERE title = 'Beach day'`) != 1 {
		t.Error("no memory titled Beach day")
	}
}

func TestCreateMemory_CreateMemory_AttributesNewMemoriesToTheAuthenticatedUser(t *testing.T) {
	a, cl, u := storeApp(t)
	a.CreateUser(t, "other@example.test", store.RoleMember)
	cl.Post("/memories", url.Values{"title": {"Mine"}, "memory_date": {storeDate}}).RedirectsTo("/")
	if got := soleMemory(t, a).UserID; got != u.ID {
		t.Errorf("user_id %d, want %d", got, u.ID)
	}
}

func TestCreateMemory_CreateMemory_StoresAMemoryWithoutATitle(t *testing.T) {
	a, cl, _ := storeApp(t)
	cl.Post("/memories", url.Values{"title": {""}, "memory_date": {storeDate}}).RedirectsTo("/")
	if m := soleMemory(t, a); m.Title.Valid {
		t.Errorf("title %q, want NULL", m.Title.V)
	}
}

func TestCreateMemory_CreateMemory_RejectsATitleLongerThan255Characters(t *testing.T) {
	a, cl, _ := storeApp(t)
	cl.Post("/memories", url.Values{"title": {strings.Repeat("a", 256)}, "memory_date": {storeDate}}).SessionHasErrors("default", "title")
	if n := memoryCount(t, a); n != 0 {
		t.Errorf("%d memories", n)
	}
}

func TestCreateMemory_CreateMemory_StoresTheSubmittedMemoryDate(t *testing.T) {
	a, cl, _ := storeApp(t)
	cl.Post("/memories", url.Values{"title": {"Sunset"}, "memory_date": {"2025-06-15"}}).RedirectsTo("/")
	if got := soleMemory(t, a).MemoryDate.V; got != "2025-06-15 00:00:00" {
		t.Errorf("memory_date %q", got)
	}
}

func TestCreateMemory_CreateMemory_DefaultsMemoryDateToTodayOnTheCreateForm(t *testing.T) {
	_, cl, _ := storeApp(t)
	cl.Get("/memories/create").Status(200).Contains(`name="memory_date"`).Contains(`value="2026-03-20"`)
}

func TestCreateMemory_CreateMemory_RequiresMemoryDate(t *testing.T) {
	a, cl, _ := storeApp(t)
	cl.Post("/memories", url.Values{"title": {"No date"}}).SessionHasErrors("default", "memory_date")
	if n := memoryCount(t, a); n != 0 {
		t.Errorf("%d memories", n)
	}
}

func TestCreateMemory_CreateMemory_RejectsAFutureMemoryDate(t *testing.T) {
	a, cl, _ := storeApp(t)
	cl.Post("/memories", url.Values{"title": {"Future"}, "memory_date": {"2026-03-21"}}).SessionHasErrors("default", "memory_date")
	if n := memoryCount(t, a); n != 0 {
		t.Errorf("%d memories", n)
	}
}

// D67: only the form's Y-m-d is a memory_date.
func TestCreateMemory_CreateMemory_AcceptsOnlyAYMDMemoryDate(t *testing.T) {
	for name, date := range map[string]string{
		"no leading zeros": "2026-1-5",
		"compact":          "20260114",
		"month name":       "10 January 2026",
		"unix timestamp":   "@1700000000",
	} {
		t.Run(name, func(t *testing.T) {
			a, cl, _ := storeApp(t)
			cl.Post("/memories", url.Values{"title": {"Odd date"}, "memory_date": {date}}).Status(302)
			if got := cl.Session().Errors("default").Get("memory_date"); !slices.Equal(got, []string{"The memory date field must match the format Y-m-d."}) {
				t.Errorf("memory_date errors %q", got)
			}
			if n := memoryCount(t, a); n != 0 {
				t.Errorf("%d memories", n)
			}
		})
	}
}

func TestCreateMemory_CreateMemory_StoresAMemoryWithContent(t *testing.T) {
	a, cl, _ := storeApp(t)
	cl.Post("/memories", url.Values{"title": {"Formatted note"}, "content": {"<strong>Bold</strong> and <em>italic</em>"},
		"memory_date": {storeDate}}).RedirectsTo("/")
	if got := soleMemory(t, a).Content.V; got != "<strong>Bold</strong> and <em>italic</em>" {
		t.Errorf("content %q", got)
	}
}

func TestCreateMemory_CreateMemory_StoresAMemoryWithContentButNoTitle(t *testing.T) {
	a, cl, _ := storeApp(t)
	cl.Post("/memories", url.Values{"content": {"Just a thought."}, "memory_date": {storeDate}}).RedirectsTo("/")
	m := soleMemory(t, a)
	if m.Title.Valid || m.Content.V != "Just a thought." {
		t.Errorf("title %v %q, content %q", m.Title.Valid, m.Title.V, m.Content.V)
	}
}

func TestCreateMemory_CreateMemory_RejectsContentLongerThan65535Characters(t *testing.T) {
	a, cl, _ := storeApp(t)
	cl.Post("/memories", url.Values{"content": {strings.Repeat("a", 65536)}, "memory_date": {storeDate}}).SessionHasErrors("default", "content")
	if n := memoryCount(t, a); n != 0 {
		t.Errorf("%d memories", n)
	}
}

func TestCreateMemory_CreateMemory_SanitizesHTMLContentBeforeStoring(t *testing.T) {
	a, cl, _ := storeApp(t)
	cl.Post("/memories", url.Values{"title": {"XSS test"}, "content": {"<strong>safe</strong><script>alert(1)</script>"},
		"memory_date": {storeDate}}).RedirectsTo("/")
	if got := soleMemory(t, a).Content.V; got != "<strong>safe</strong>alert(1)" {
		t.Errorf("content %q", got)
	}
}

func TestCreateMemory_CreateMemory_ShowsTheContentEditorOnTheCreateForm(t *testing.T) {
	_, cl, _ := storeApp(t)
	cl.Get("/memories/create").Status(200).Contains("Content").Contains("data-rich-editor")
}

func TestCreateMemory_CreateMemory_RendersAccessibleRichEditorAttributes(t *testing.T) {
	_, cl, _ := storeApp(t)
	res := cl.Get("/memories/create").Status(200)
	for _, want := range []string{`role="textbox"`, `aria-multiline="true"`, `aria-label="Content"`, `role="toolbar"`,
		`aria-pressed="false"`, `aria-label="Bold"`, `aria-label="Italic"`, `aria-label="Link"`} {
		res.Contains(want)
	}
}

func TestCreateMemory_CreateMemory_ShowsTheMediaUploadOnTheCreateForm(t *testing.T) {
	_, cl, _ := storeApp(t)
	cl.Get("/memories/create").Status(200).Contains("Media").Contains("data-media-upload")
}

func TestCreateMemory_CreateMemory_ListsTheM4aExtensionInTheMediaInputAcceptAttribute(t *testing.T) {
	_, cl, _ := storeApp(t)
	cl.Get("/memories/create").Status(200).Contains(".m4a")
}

// Go sniffs the bytes, so the file is the m4a sample, which finfo reads as
// audio/x-m4a (PHP's fake file reports the type it was given).
func TestCreateMemory_CreateMemory_StoresAMemoryWithAnM4aFileDetectedAsAudioXM4a(t *testing.T) {
	a, cl, _ := storeApp(t)
	postMultipart(cl, url.Values{"memory_date": {storeDate}}, filePart("media[]", "Voice memo.m4a", "audio/x-m4a", sample(t, "m4a"))).
		SessionHasNoErrors("default").RedirectsTo("/")
	m := memoryMedia(t, a, soleMemory(t, a).ID)
	if len(m) != 1 || m[0].MimeType != "audio/mp4" || m[0].Type != "audio" {
		t.Errorf("media %+v", m)
	}
}

func TestCreateMemory_CreateMemory_StoresAMemoryWithAnUploadedImage(t *testing.T) {
	a, cl, _ := storeApp(t)
	jpeg := sample(t, "jpeg jfif")
	postMultipart(cl, url.Values{"title": {"Beach day"}, "memory_date": {storeDate}}, filePart("media[]", "beach.jpg", "image/jpeg", jpeg)).
		RedirectsTo("/")
	m := memoryMedia(t, a, soleMemory(t, a).ID)
	if len(m) != 1 {
		t.Fatalf("%d media", len(m))
	}
	if m[0].OriginalFilename != "beach.jpg" || m[0].MimeType != "image/jpeg" || m[0].Type != "image" || m[0].Order != 0 ||
		m[0].Size != int64(len(jpeg)) {
		t.Errorf("media %+v", m[0])
	}
	if files := uploadedFiles(t, a); !slices.Equal(files, []string{m[0].Path}) {
		t.Errorf("files %q, want the media path %q", files, m[0].Path)
	}
}

func TestCreateMemory_CreateMemory_StoresMultipleMediaFilesWithCorrectOrdering(t *testing.T) {
	a, cl, _ := storeApp(t)
	postMultipart(cl, url.Values{"title": {"Mixed media"}, "memory_date": {storeDate}},
		filePart("media[]", "photo.jpg", "image/jpeg", sample(t, "jpeg jfif")),
		filePart("media[]", "song.mp3", "audio/mpeg", sample(t, "mp3 frames"))).RedirectsTo("/")
	m := memoryMedia(t, a, soleMemory(t, a).ID)
	if len(m) != 2 || m[0].OriginalFilename != "photo.jpg" || m[0].Order != 0 || m[1].OriginalFilename != "song.mp3" || m[1].Order != 1 {
		t.Errorf("media %+v", m)
	}
}

func TestCreateMemory_CreateMemory_StoresFilesInTheUploadsPath(t *testing.T) {
	a, cl, _ := storeApp(t)
	postMultipart(cl, url.Values{"memory_date": {storeDate}}, filePart("media[]", "test.jpg", "image/jpeg", sample(t, "jpeg jfif"))).
		RedirectsTo("/")
	m := memoryMedia(t, a, soleMemory(t, a).ID)
	if len(m) != 1 || !strings.HasPrefix(m[0].Path, "uploads/2026/03/") {
		t.Errorf("media %+v", m)
	}
}

func TestCreateMemory_CreateMemory_RejectsFilesWithUnsupportedMIMETypes(t *testing.T) {
	a, cl, _ := storeApp(t)
	postMultipart(cl, url.Values{"title": {"Bad file"}, "memory_date": {storeDate}}, filePart("media[]", "doc.pdf", "application/pdf", sample(t, "pdf"))).
		SessionHasErrors("default", "media.0")
	if n := memoryCount(t, a); n != 0 {
		t.Errorf("%d memories", n)
	}
}

// PHP sends a 101 MiB fake file against the 100 MB cap; Go lowers the cap
// instead, which also lowers the rule (min(max_file_size / 1024, 102400)).
func TestCreateMemory_CreateMemory_RejectsFilesExceedingTheMaximumSize(t *testing.T) {
	a, cl, _ := storeApp(t, testkit.WithConfig(func(c *config.Config) { c.Uploads.MaxFileSize = 1 << 20 }))
	big := append(slices.Clone(sample(t, "jpeg jfif")), make([]byte, 1<<20+1024)...)
	postMultipart(cl, url.Values{"title": {"Too big"}, "memory_date": {storeDate}}, filePart("media[]", "huge.jpg", "image/jpeg", big)).
		SessionHasErrors("default", "media.0")
	if got := cl.Session().Errors("default").Get("media.0"); !slices.Equal(got, []string{"Each file must be 1 MB or smaller."}) {
		t.Errorf("media.0 errors %q", got)
	}
	if n := memoryCount(t, a); n != 0 {
		t.Errorf("%d memories", n)
	}
	if files := uploadedFiles(t, a); len(files) != 0 {
		t.Errorf("files %q left", files)
	}
}

func TestCreateMemory_CreateMemory_RejectsMoreThan20Files(t *testing.T) {
	a, cl, _ := storeApp(t)
	png := sample(t, "png")
	var files []testkit.Part
	for range 21 {
		files = append(files, filePart("media[]", "photo.jpg", "image/jpeg", png))
	}
	postMultipart(cl, url.Values{"title": {"Too many"}, "memory_date": {storeDate}}, files...).SessionHasErrors("default", "media")
	if n := memoryCount(t, a); n != 0 {
		t.Errorf("%d memories", n)
	}
}

func TestCreateMemory_CreateMemory_StoresAMemoryWithoutMediaFiles(t *testing.T) {
	a, cl, _ := storeApp(t)
	cl.Post("/memories", url.Values{"title": {"Text only"}, "memory_date": {storeDate}}).RedirectsTo("/")
	if m := memoryMedia(t, a, soleMemory(t, a).ID); len(m) != 0 {
		t.Errorf("media %+v", m)
	}
}

func TestCreateMemory_CreateMemory_DerivesCorrectMediaTypeFromVideoMIME(t *testing.T) {
	a, cl, _ := storeApp(t)
	postMultipart(cl, url.Values{"memory_date": {storeDate}}, filePart("media[]", "clip.mp4", "video/mp4", sample(t, "mp4 isom"))).
		RedirectsTo("/")
	if m := memoryMedia(t, a, soleMemory(t, a).ID); len(m) != 1 || m[0].Type != "video" {
		t.Errorf("media %+v", m)
	}
}

func TestCreateMemory_CreateMemory_StoresACapturedWebMVideo(t *testing.T) {
	a, cl, _ := storeApp(t)
	postMultipart(cl, url.Values{"title": {"Recorded moment"}, "memory_date": {storeDate}},
		filePart("media[]", "video-20260209-143000.webm", "video/webm", sample(t, "webm"))).RedirectsTo("/")
	m := memoryMedia(t, a, soleMemory(t, a).ID)
	if len(m) != 1 || m[0].MimeType != "video/webm" || m[0].Type != "video" {
		t.Fatalf("media %+v", m)
	}
	if files := uploadedFiles(t, a); !slices.Equal(files, []string{m[0].Path}) {
		t.Errorf("files %q", files)
	}
}

func TestCreateMemory_CreateMemory_StoresACapturedWebMAudioRecording(t *testing.T) {
	a, cl, _ := storeApp(t)
	postMultipart(cl, url.Values{"title": {"Voice note"}, "memory_date": {storeDate}},
		filePart("media[]", "audio-20260209-143000.webm", "audio/webm", sample(t, "webm"))).RedirectsTo("/")
	m := memoryMedia(t, a, soleMemory(t, a).ID)
	if len(m) != 1 || m[0].MimeType != "audio/webm" || m[0].Type != "audio" {
		t.Fatalf("media %+v", m)
	}
	if files := uploadedFiles(t, a); !slices.Equal(files, []string{m[0].Path}) {
		t.Errorf("files %q", files)
	}
}

func TestCreateMemory_CreateMemory_ShowsTheWebClippingsRepeaterOnTheCreateForm(t *testing.T) {
	_, cl, _ := storeApp(t)
	cl.Get("/memories/create").Status(200).Contains("Web Clippings").Contains("data-web-clippings")
}

func TestCreateMemory_CreateMemory_StoresAMemoryWithWebClippings(t *testing.T) {
	a, cl, _ := storeApp(t)
	cl.Post("/memories", url.Values{"title": {"Bookmarks"}, "memory_date": {storeDate},
		"clippings[]": {"https://example.com/article", "https://laravel.com/docs"}}).RedirectsTo("/")
	got := queryStrings(t, a, `SELECT url FROM web_clippings WHERE memory_id = ? ORDER BY id`, soleMemory(t, a).ID)
	if !slices.Equal(got, []string{"https://example.com/article", "https://laravel.com/docs"}) {
		t.Errorf("clippings %q", got)
	}
}

func TestCreateMemory_CreateMemory_StoresAMemoryWithoutClippings(t *testing.T) {
	a, cl, _ := storeApp(t)
	cl.Post("/memories", url.Values{"title": {"No links"}, "memory_date": {storeDate}}).RedirectsTo("/")
	if n := countRows(t, a, `SELECT count(*) FROM web_clippings`); n != 0 {
		t.Errorf("%d clippings", n)
	}
}

func TestCreateMemory_CreateMemory_RejectsInvalidClippingURLs(t *testing.T) {
	a, cl, _ := storeApp(t)
	cl.Post("/memories", url.Values{"title": {"Bad URL"}, "memory_date": {storeDate}, "clippings[]": {"not-a-url"}}).
		SessionHasErrors("default", "clippings.0")
	if n := memoryCount(t, a); n != 0 {
		t.Errorf("%d memories", n)
	}
}

func TestCreateMemory_CreateMemory_RejectsClippingURLsExceeding2048Characters(t *testing.T) {
	a, cl, _ := storeApp(t)
	cl.Post("/memories", url.Values{"title": {"Long URL"}, "memory_date": {storeDate},
		"clippings[]": {"https://example.com/" + strings.Repeat("a", 2040)}}).SessionHasErrors("default", "clippings.0")
	if n := memoryCount(t, a); n != 0 {
		t.Errorf("%d memories", n)
	}
}

// PHP's null row is a JSON null here, since a form cannot send one.
func TestCreateMemory_CreateMemory_StripsEmptyClippingRowsBeforeValidation(t *testing.T) {
	for _, c := range []struct {
		name string
		send func(cl *testkit.Client) *testkit.Response
	}{
		{"form", func(cl *testkit.Client) *testkit.Response {
			return cl.Post("/memories", url.Values{"title": {"With blanks"}, "memory_date": {storeDate},
				"clippings[]": {"", "https://example.com", " "}})
		}},
		{"json", func(cl *testkit.Client) *testkit.Response {
			return cl.PostJSON("/memories", map[string]any{"title": "With blanks", "memory_date": storeDate,
				"clippings": []any{"", "https://example.com", "", nil}}, "Accept", htmlAccept)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, cl, _ := storeApp(t)
			c.send(cl).RedirectsTo("/")
			got := queryStrings(t, a, `SELECT url FROM web_clippings WHERE memory_id = ?`, soleMemory(t, a).ID)
			if !slices.Equal(got, []string{"https://example.com"}) {
				t.Errorf("clippings %q", got)
			}
		})
	}
}

func TestCreateMemory_CreateMemory_SucceedsWhenAllClippingRowsAreEmpty(t *testing.T) {
	a, cl, _ := storeApp(t)
	cl.Post("/memories", url.Values{"title": {"All blank clippings"}, "memory_date": {storeDate}, "clippings[]": {"", "", ""}}).
		RedirectsTo("/")
	soleMemory(t, a)
	if n := countRows(t, a, `SELECT count(*) FROM web_clippings`); n != 0 {
		t.Errorf("%d clippings", n)
	}
}

const errorBanner = "There were problems with some of the memory info. Please see below."

func TestCreateMemory_CreateMemory_ShowsAGlobalErrorBannerWhenValidationFails(t *testing.T) {
	_, cl, _ := storeApp(t)
	cl.Post("/memories", url.Values{"title": {strings.Repeat("a", 256)}, "memory_date": {storeDate}}, fromCreate...).
		RedirectsTo("/memories/create").SessionHasErrors("default", "title")
	cl.Get("/memories/create").Status(200).Contains(errorBanner).
		Contains(`<p class="form-error">The title field must not be greater than 255 characters.</p>`)
}

func TestCreateMemory_CreateMemory_DoesNotShowTheErrorBannerOnAFreshCreateForm(t *testing.T) {
	_, cl, _ := storeApp(t)
	if body := cl.Get("/memories/create").Status(200).Text(); strings.Contains(body, "There were problems") || strings.Contains(body, "form-error") {
		t.Error("a fresh form shows an error")
	}
}

func TestCreateMemory_CreateMemory_StoresAMemoryWithClippingsAndMediaTogether(t *testing.T) {
	a, cl, _ := storeApp(t)
	postMultipart(cl, url.Values{"title": {"Full memory"}, "content": {"<p>Great day</p>"}, "memory_date": {storeDate},
		"clippings[]": {"https://example.com"}}, filePart("media[]", "photo.jpg", "image/jpeg", sample(t, "jpeg jfif"))).RedirectsTo("/")
	m := soleMemory(t, a)
	if n := len(memoryMedia(t, a, m.ID)); n != 1 {
		t.Errorf("%d media", n)
	}
	if n := countRows(t, a, `SELECT count(*) FROM web_clippings WHERE memory_id = ?`, m.ID); n != 1 {
		t.Errorf("%d clippings", n)
	}
	if m.Content.V == "" {
		t.Error("no content")
	}
}

// D59: a list field the view takes only as an array of strings and ints,
// and a string field only as a string, so no old input breaks the page.
func TestCreateMemory_CreateMemory_RendersTheCreateFormWhenOldInputHasTheWrongShape(t *testing.T) {
	for _, c := range []struct {
		name  string
		input url.Values
		// field is the list field whose string element the form keeps:
		// its one input, with value.
		field, value string
	}{
		{"title array", url.Values{"title[]": {"x"}}, "", ""},
		{"memory_date array", url.Values{"memory_date[]": {storeDate}}, "", ""},
		{"content array", url.Values{"content[]": {"x"}}, "", ""},
		{"children string", url.Values{"children": {"x"}}, "", ""},
		{"children empty", url.Values{"children": {""}}, "", ""},
		{"tags string", url.Values{"tags": {"1"}}, "", ""},
		{"tags empty", url.Values{"tags": {""}}, "", ""},
		{"new_children string", url.Values{"new_children": {"x"}}, "", ""},
		{"new_children empty", url.Values{"new_children": {""}}, "", ""},
		{"new_children nested", url.Values{"new_children[0]": {"Dee"}, "new_children[1][]": {"x"}}, `name="new_children[]"`, `value="Dee"`},
		{"new_tags string", url.Values{"new_tags": {"x"}}, "", ""},
		{"new_tags empty", url.Values{"new_tags": {""}}, "", ""},
		{"new_tags nested", url.Values{"new_tags[0]": {"sun"}, "new_tags[1][]": {"x"}}, `name="new_tags[]"`, `value="sun"`},
		{"uploads string", url.Values{"uploads": {"x"}}, "", ""},
		{"uploads nested", url.Values{"uploads[0][]": {"x"}}, "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, cl, _ := storeApp(t)
			a.CreateChild(t, "Ada", false)
			a.CreateTag(t, "beach", "beach", false)
			form := url.Values{"title": {strings.Repeat("a", 256)}}
			if _, ok := c.input["memory_date[]"]; !ok {
				form.Set("memory_date", storeDate)
			}
			for k, v := range c.input {
				form[k] = v
			}
			cl.Post("/memories", form, fromCreate...).RedirectsTo("/memories/create")
			body := cl.Get("/memories/create").Status(200).Contains(errorBanner).Text()
			if c.field != "" {
				if n := strings.Count(body, c.field); n != 1 {
					t.Errorf("%d inputs %s, want 1 (the nested element is dropped)", n, c.field)
				}
				if !strings.Contains(body, c.value) {
					t.Errorf("the form lacks %s", c.value)
				}
			}
			if n := memoryCount(t, a); n != 0 {
				t.Errorf("%d memories", n)
			}
		})
	}
}

// D62: media and uploads are each numbered from 0 in the order sent,
// whatever their keys.
func TestCreateMemory_CreateMemory_NumbersMediaFromZeroWhateverTheFieldKeys(t *testing.T) {
	a, cl, u := storeApp(t)
	ids := []string{"0d6f7b3e-1c2a-4b5d-8e9f-0a1b2c3d4e5f", "1d6f7b3e-1c2a-4b5d-8e9f-0a1b2c3d4e5f"}
	for i, name := range []string{"upload-a.jpg", "upload-b.jpg"} {
		completedUploadNamed(t, a, ids[i], u.ID, name, "image/jpeg", fmt.Sprintf("uploads/2026/03/%s.jpg", ids[i]))
	}
	jpeg := sample(t, "jpeg jfif")
	cl.PostMultipart("/memories",
		testkit.Part{Name: "memory_date", Body: []byte(storeDate)},
		filePart("media[foo]", "first.jpg", "image/jpeg", jpeg), filePart("media[5]", "second.jpg", "image/jpeg", jpeg),
		testkit.Part{Name: "uploads[bar]", Body: []byte(ids[0])}, testkit.Part{Name: "uploads[7]", Body: []byte(ids[1])},
	).RedirectsTo("/")
	var got []string
	for _, m := range memoryMedia(t, a, soleMemory(t, a).ID) {
		got = append(got, fmt.Sprintf("%s=%d", m.OriginalFilename, m.Order))
	}
	if want := []string{"upload-a.jpg=0", "upload-b.jpg=1", "first.jpg=0", "second.jpg=1"}; !slices.Equal(got, want) {
		t.Errorf("orders %q, want %q", got, want)
	}
}

// completedUploadNamed writes a completed upload session of userID.
func completedUploadNamed(t *testing.T, a *testkit.App, id string, userID int64, name, mime, path string) {
	t.Helper()
	stamp := store.NewText(store.FormatTime(a.Clock().Now()))
	err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
		return store.ImportUploadSession(tx.Context(), tx, store.UploadSession{ID: id, UserID: userID, OriginalFilename: name,
			MimeType: mime, TotalSize: 15, TotalChunks: 1, ReceivedChunks: 1, ReceivedChunkIndices: "[0]",
			Path: store.NewText(path), CompletedAt: stamp, CreatedAt: stamp, UpdatedAt: stamp})
	})
	if err != nil {
		t.Fatal(err)
	}
}

// writeDataFile writes a file under the data folder.
func writeDataFile(t *testing.T, a *testkit.App, path string, data []byte) {
	t.Helper()
	if err := a.Data.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := a.Data.WriteFile(path, data, 0o600); err != nil && !errors.Is(err, os.ErrExist) {
		t.Fatal(err)
	}
}

// oldClipping is the element web-clippings.js turns into a row.
func oldClipping(value string) string {
	return `<data value="` + value + `" data-web-clippings-old hidden></data>`
}

func TestCreateMemory_CreateMemory_BringsBackTheTypedClippingAddressesAfterAValidationError(t *testing.T) {
	a, cl, _ := storeApp(t)
	cl.Post("/memories", url.Values{
		"title": {strings.Repeat("a", 256)}, "memory_date": {storeDate},
		"clippings[]": {"https://example.com/?a=1&b=2", "", "not a url", "ftp://example.com/file"},
	}, fromCreate...).RedirectsTo("/memories/create")
	body := cl.Get("/memories/create").Status(200).Contains(errorBanner).Text()
	for _, want := range []string{"https://example.com/?a=1&amp;b=2", "not a url", "ftp://example.com/file"} {
		if !strings.Contains(body, oldClipping(want)) {
			t.Errorf("the form lacks %q", want)
		}
	}
	if n := strings.Count(body, "data-web-clippings-old"); n != 3 {
		t.Errorf("%d old clippings, want 3", n)
	}
	if n := memoryCount(t, a); n != 0 {
		t.Errorf("%d memories", n)
	}
}

func TestCreateMemory_CreateMemory_BringsBackOnlyTextFromHostileClippingInput(t *testing.T) {
	_, cl, _ := storeApp(t)
	// With memory_date, max_input_vars' 1,000 fields.
	form := url.Values{"memory_date": {storeDate}, "clippings[0][nested][]": {"deeper"}, "clippings[1]": {`"><script>alert(1)</script>`}}
	for i := 2; i < 999; i++ {
		form.Set(fmt.Sprintf("clippings[%d]", i), "x")
	}
	cl.Post("/memories", form, fromCreate...).RedirectsTo("/memories/create")
	body := cl.Get("/memories/create").Status(200).Text()
	if !strings.Contains(body, oldClipping("&#34;&gt;&lt;script&gt;alert(1)&lt;/script&gt;")) || strings.Contains(body, "<script>alert(1)") {
		t.Error("the markup is not escaped")
	}
	if n := strings.Count(body, "data-web-clippings-old"); n != 998 {
		t.Errorf("%d old clippings, want 998", n)
	}
}

func TestCreateMemory_CreateMemory_SavesNothingWhenAFileSentWithTheFormCannotBeWritten(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permissions do not stop root")
	}
	a, cl, _ := storeApp(t)
	month := filepath.Join(a.Config.DataDir, "media", "uploads", "2026", "03")
	if err := os.MkdirAll(month, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(month, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(month, 0o700) })
	jpeg := sample(t, "jpeg jfif")
	for range 2 {
		postMultipart(cl, url.Values{"memory_date": {storeDate}}, filePart("media[]", "p.jpg", "image/jpeg", jpeg)).Status(500)
	}
	if n := memoryCount(t, a); n != 0 {
		t.Errorf("%d memories", n)
	}
	sameFiles(t, a)
	// The new name is not in the message, so the two are one mail.
	if mails := a.ErrorMails(t); len(mails) != 1 || !strings.Contains(mails[0].HTML, "media: placing the upload: renameat: permission denied") {
		t.Errorf("%d error mails: %v", len(mails), mails)
	}
}

const filesGone = `<p class="form-error">Some files are no longer on the server. Add them again.</p>`

func TestCreateMemory_CreateMemory_ListsTheFinishedUploadsAgainAfterAValidationError(t *testing.T) {
	a, cl, u := storeApp(t)
	photo := a.CreateUploadSession(t, testkit.UploadOpts{UserID: u.ID, ID: "0d6f7b3e-1c2a-4b5d-8e9f-0a1b2c3d4e5f",
		OriginalFilename: `"beach" <1>.jpg`, MimeType: "image/jpeg", TotalSize: 5000, TotalChunks: 1, CompletedAt: storeNow})
	memo := a.CreateUploadSession(t, testkit.UploadOpts{UserID: u.ID, ID: "1d6f7b3e-1c2a-4b5d-8e9f-0a1b2c3d4e5f",
		OriginalFilename: "memo.m4a", MimeType: "audio/mp4", TotalSize: 700, TotalChunks: 1, CompletedAt: storeNow})

	// An id sent twice is one upload.
	cl.Post("/memories", url.Values{"title": {strings.Repeat("a", 256)}, "memory_date": {storeDate},
		"uploads[]": {memo.ID, photo.ID, memo.ID}}, fromCreate...).RedirectsTo("/memories/create")

	body := cl.Get("/memories/create").Status(200).Text()
	first := `<data value="` + memo.ID + `" data-name="memo.m4a" data-type="audio/mp4" data-size="700" data-media-upload-old hidden></data>`
	second := `<data value="` + photo.ID + `" data-name="&#34;beach&#34; &lt;1&gt;.jpg" data-type="image/jpeg" data-size="5000" data-media-upload-old hidden></data>`
	i, j := strings.Index(body, first), strings.Index(body, second)
	if i < 0 || j < i || strings.Count(body, "data-media-upload-old") != 2 {
		t.Errorf("the uploads are at %d and %d:\n%s", i, j, body)
	}
	if strings.Contains(body, "no longer on the server") {
		t.Error("the form says files are gone")
	}
}

func TestCreateMemory_CreateMemory_SaysThatFilesAreGoneForAnOldUploadIdThatIsNoFinishedUploadOfYours(t *testing.T) {
	for _, name := range []string{"unknown", "unfinished", "another person's"} {
		t.Run(name, func(t *testing.T) {
			a, cl, u := storeApp(t)
			opts := testkit.UploadOpts{UserID: u.ID, OriginalFilename: "private-name.jpg", MimeType: "image/jpeg",
				TotalSize: 5000, TotalChunks: 1, CompletedAt: storeNow}
			if name == "unfinished" {
				opts.CompletedAt = time.Time{}
			}
			if name == "another person's" {
				opts.UserID = a.CreateUser(t, "other@example.test", store.RoleMember).ID
			}
			id := a.CreateUploadSession(t, opts).ID
			if name == "unknown" {
				id = "0190a1b2-0000-7000-8000-000000000000"
			}

			cl.Post("/memories", url.Values{"title": {strings.Repeat("a", 256)}, "memory_date": {storeDate}, "uploads[]": {id}}, fromCreate...).
				RedirectsTo("/memories/create")

			body := cl.Get("/memories/create").Status(200).Contains(filesGone).Text()
			if strings.Contains(body, "private-name") || strings.Contains(body, "data-media-upload-old") {
				t.Errorf("the form shows the upload:\n%s", body)
			}
		})
	}
}

func TestCreateMemory_CreateMemory_SaysNothingAboutUploadsOnAFreshCreateForm(t *testing.T) {
	_, cl, _ := storeApp(t)
	body := cl.Get("/memories/create").Status(200).Text()
	if strings.Contains(body, "no longer on the server") || strings.Contains(body, "data-media-upload-old") {
		t.Errorf("a fresh form speaks of uploads:\n%s", body)
	}
}
