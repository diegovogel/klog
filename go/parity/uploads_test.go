package parity

import (
	"bytes"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/diegovogel/klog/parity/harness"
)

// Chunked uploads (phase 6), sent as resources/js/lib/chunked-upload.js
// sends them through resources/js/lib/http.js.

// uploadIDRE is an upload session id: a version 7 UUID on both apps.
var uploadIDRE = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// uploader is a signed-in browser with the create page's CSRF token, which
// the upload script sends as X-CSRF-TOKEN.
type uploader struct {
	t     *testing.T
	app   *harness.Instance
	c     *harness.Client
	token string
	uid   int64
}

func newUploader(t *testing.T, app *harness.Instance, email string) *uploader {
	t.Helper()
	uid := app.CreateUser(harness.User{Email: email, Password: "correct-horse"})
	c := app.NewClient(t)
	wantRedirect(t, c.Login(email, "correct-horse"), "/")
	return &uploader{t: t, app: app, c: c, token: c.Token("/memories/create"), uid: uid}
}

// ajaxHeader is what http.js sends with every request.
func (u *uploader) ajaxHeader() map[string]string {
	return map[string]string{
		"Accept":           "application/json, text/plain, */*",
		"X-Requested-With": "XMLHttpRequest",
		"X-CSRF-TOKEN":     u.token,
	}
}

// init posts the init request with fields as its JSON body.
func (u *uploader) init(fields map[string]any) *harness.Response {
	u.t.Helper()
	b, err := json.Marshal(fields)
	if err != nil {
		u.t.Fatal(err)
	}
	h := u.ajaxHeader()
	h["Content-Type"] = "application/json"
	return send(u.t, u.app, u.c, call{method: "POST", path: "/uploads/init", header: h, body: bytes.NewReader(b)})
}

// start inits an upload and returns its id.
func (u *uploader) start(name, mime string, size, chunks int) string {
	u.t.Helper()
	r := u.init(map[string]any{"original_filename": name, "mime_type": mime, "total_size": size, "total_chunks": chunks})
	wantStatus(u.t, r, http.StatusCreated)
	var body struct {
		UploadID string `json:"upload_id"`
	}
	if err := json.Unmarshal([]byte(r.Body), &body); err != nil || !uploadIDRE.MatchString(body.UploadID) {
		u.t.Fatalf("init answered %q (%v)", r.Body, err)
	}
	return body.UploadID
}

// chunk posts one chunk as FormData: the part as chunk.bin and its index.
func (u *uploader) chunk(id, index string, data []byte) *harness.Response {
	u.t.Helper()
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	h := textproto.MIMEHeader{}
	h.Set("Content-Disposition", `form-data; name="chunk"; filename="chunk.bin"`)
	h.Set("Content-Type", "application/octet-stream")
	part, err := w.CreatePart(h)
	if err != nil {
		u.t.Fatal(err)
	}
	part.Write(data)
	if err := w.WriteField("chunk_index", index); err != nil {
		u.t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		u.t.Fatal(err)
	}
	hdr := u.ajaxHeader()
	hdr["Content-Type"] = w.FormDataContentType()
	return send(u.t, u.app, u.c, call{method: "POST", path: "/uploads/" + id + "/chunk", header: hdr, body: &b})
}

// cancel sends the cancel request.
func (u *uploader) cancel(id string) *harness.Response {
	u.t.Helper()
	return send(u.t, u.app, u.c, call{method: "DELETE", path: "/uploads/" + id, header: u.ajaxHeader()})
}

// attach submits the create form with the upload ids, as the form does
// once the script has put them in hidden uploads[] inputs.
func (u *uploader) attach(title string, ids ...string) *harness.Response {
	u.t.Helper()
	yesterday := time.Now().UTC().AddDate(0, 0, -1).Format(time.DateOnly)
	return u.c.Submit("/memories/create", "POST", "/memories", url.Values{"title": {title}, "memory_date": {yesterday}, "uploads[]": ids})
}

// wantJSON compares a JSON answer's status and body, the upload id
// written as <id>.
func wantJSON(t *testing.T, r *harness.Response, status int, id, want string) {
	t.Helper()
	if r.Status != status {
		t.Fatalf("status %d, want %d\n%.400s", r.Status, status, r.Body)
	}
	var got, exp any
	body := r.Body
	if id != "" {
		body = strings.ReplaceAll(body, id, "<id>")
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("answer %q is not JSON: %v", r.Body, err)
	}
	if err := json.Unmarshal([]byte(want), &exp); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, exp) {
		t.Errorf("answer %s\nwant   %s", body, want)
	}
}

// sessionRow reads an upload session, or nil when it is gone.
func sessionRow(t *testing.T, app *harness.Instance, id string) map[string]any {
	t.Helper()
	rows := app.Rows("SELECT received_chunks, received_chunk_indices, path, mime_type, completed_at FROM upload_sessions WHERE id = '" + id + "'")
	if len(rows) == 0 {
		return nil
	}
	return rows[0]
}

func str(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

// mediaFile reports whether rel is a file under the app's media folder.
func mediaFile(app *harness.Instance, rel string) bool {
	_, err := os.Stat(filepath.Join(app.MediaDir(), filepath.FromSlash(rel)))
	return err == nil
}

// gonePart is the 404 a session id with no row gets on the chunk and
// cancel routes: the route binding's, naming the id.
func gonePart(id string) string {
	return `{"message":"No query results for model [App\\Models\\UploadSession] ` + id + `"}`
}

// The whole contract the upload script relies on: init, two chunks, the
// attach on memories.store and the media row it writes, a second attach
// and a cancel after the attach both 404 (D9), and the cancel of an upload
// no memory took (204, row and file gone).
func TestUploads_Contract(t *testing.T) {
	harness.GoFrom(t, 6)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	u := newUploader(t, app, "ana@example.test")
	pic := tinyPNG(t)
	half := len(pic) / 2

	id := u.start("photo.png", "image/png", len(pic), 2)
	if _, err := os.Stat(filepath.Join(app.ChunksDir(), id)); err != nil {
		t.Errorf("init made no chunk folder: %v", err)
	}
	wantJSON(t, u.chunk(id, "0", pic[:half]), 200, id, `{"received":1,"total":2,"complete":false,"upload_id":"<id>"}`)
	wantJSON(t, u.chunk(id, "1", pic[half:]), 200, id, `{"received":2,"total":2,"complete":true,"upload_id":"<id>"}`)
	s := sessionRow(t, app, id)
	month := time.Now().UTC().Format("2006/01")
	pathRE := regexp.MustCompile(`^uploads/` + month + `/([0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12})\.png$`)
	m := pathRE.FindStringSubmatch(str(s["path"]))
	if s == nil || m == nil || str(s["mime_type"]) != "image/png" || s["completed_at"] == nil || str(s["received_chunk_indices"]) != "[0,1]" {
		t.Fatalf("the session after assembly: %v", s)
	}
	if _, err := os.Stat(filepath.Join(app.ChunksDir(), id)); !os.IsNotExist(err) {
		t.Errorf("the chunk folder is still there: %v", err)
	}
	path := m[0]
	if b, err := os.ReadFile(filepath.Join(app.MediaDir(), filepath.FromSlash(path))); err != nil || !bytes.Equal(b, pic) {
		t.Fatalf("the assembled file: %v", err)
	}

	wantRedirect(t, u.attach("With an upload", id), "/")
	rows := app.Rows(`SELECT filename, original_filename, path, mime_type, size, type, "order", processing_status FROM media`)
	want := map[string]any{"filename": m[1], "original_filename": "photo.png", "path": path, "mime_type": "image/png",
		"size": json.Number(strconv.Itoa(len(pic))), "type": "image", "order": json.Number("0"), "processing_status": "complete"}
	if len(rows) != 1 || !reflect.DeepEqual(rows[0], want) {
		t.Fatalf("media rows %v\nwant %v", rows, want)
	}
	if sessionRow(t, app, id) != nil {
		t.Error("the attach left the session row (D9)")
	}

	wantStatus(t, u.attach("Same upload again", id), http.StatusNotFound)
	if got := app.SQL("SELECT count(*) || ' ' || (SELECT count(*) FROM media) FROM memories"); got != "1 1" {
		t.Errorf("memories and media after the second attach: %s, want 1 1", got)
	}
	wantJSON(t, u.cancel(id), 404, "", gonePart(id))
	if !mediaFile(app, path) {
		t.Error("the cancel after the attach removed the memory's file")
	}

	other := u.start("other.png", "image/png", len(pic), 1)
	wantJSON(t, u.chunk(other, "0", pic), 200, other, `{"received":1,"total":1,"complete":true,"upload_id":"<id>"}`)
	otherPath := str(sessionRow(t, app, other)["path"])
	r := u.cancel(other)
	if r.Status != http.StatusNoContent || r.Body != "" {
		t.Fatalf("cancel: %d %q, want 204 with no body", r.Status, r.Body)
	}
	if sessionRow(t, app, other) != nil || mediaFile(app, otherPath) {
		t.Errorf("the cancel left the row or the file %s", otherPath)
	}
}

// The answers of init, chunk and cancel to everything but the happy path.
func TestUploads_Answers(t *testing.T) {
	harness.GoFrom(t, 6)
	t.Parallel()
	app := harness.New(t, harness.Options{Env: map[string]string{"UPLOAD_CHUNK_SIZE": "65536", "UPLOAD_MAX_FILE_SIZE": "1"}})
	u := newUploader(t, app, "ana@example.test")
	pic := tinyPNG(t)

	t.Run("init refusals", func(t *testing.T) {
		for _, k := range []struct {
			name   string
			fields map[string]any
			want   string
		}{
			{"nothing", map[string]any{}, `{"message":"The original filename field is required. (and 3 more errors)","errors":{` +
				`"original_filename":["The original filename field is required."],"mime_type":["The mime type field is required."],` +
				`"total_size":["The total size field is required."],"total_chunks":["The total chunks field is required."]}}`},
			{"unsupported type", map[string]any{"original_filename": "a.pdf", "mime_type": "application/pdf", "total_size": 10, "total_chunks": 1},
				`{"message":"The file type is not supported.","errors":{"mime_type":["The file type is not supported."]}}`},
			{"too large", map[string]any{"original_filename": "a.png", "mime_type": "image/png", "total_size": 1048577, "total_chunks": 1},
				`{"message":"Each file must be 1 MB or smaller.","errors":{"total_size":["Each file must be 1 MB or smaller."]}}`},
			{"no type and an unknown extension", map[string]any{"original_filename": "a.xyz", "mime_type": "", "total_size": 10, "total_chunks": 1},
				`{"message":"The mime type field is required.","errors":{"mime_type":["The mime type field is required."]}}`},
			{"fields that are not strings", map[string]any{"original_filename": []int{1}, "mime_type": 5, "total_size": "x", "total_chunks": 0},
				`{"message":"The original filename field must be a string. (and 4 more errors)","errors":{` +
					`"original_filename":["The original filename field must be a string."],` +
					`"mime_type":["The mime type field must be a string.","The file type is not supported."],` +
					`"total_size":["The total size field must be an integer."],"total_chunks":["The total chunks field must be at least 1."]}}`},
		} {
			t.Run(k.name, func(t *testing.T) { wantJSON(t, u.init(k.fields), 422, "", k.want) })
		}
		t.Run("a form post goes back", func(t *testing.T) {
			r := send(t, app, u.c, call{method: "POST", path: "/uploads/init", header: map[string]string{"Referer": app.BaseURL + "/memories/create"},
				form: url.Values{"_token": {u.token}, "original_filename": {"a.pdf"}, "mime_type": {"application/pdf"}, "total_size": {"10"}, "total_chunks": {"1"}}})
			wantRedirect(t, r, "/memories/create")
		})
		if got := app.SQL("SELECT count(*) FROM upload_sessions"); got != "0" {
			t.Errorf("%s sessions after refused inits", got)
		}
	})

	t.Run("chunk refusals", func(t *testing.T) {
		id := u.start("photo.png", "image/png", len(pic), 2)
		other := newUploader(t, app, "bo@example.test")
		wantJSON(t, other.chunk(id, "0", pic[:4]), 403, "", `{"message":"This action is unauthorized."}`)
		wantJSON(t, other.cancel(id), 403, "", `{"message":"This action is unauthorized."}`)
		wantJSON(t, u.chunk(id, "0", make([]byte, 65537)), 422, "",
			`{"message":"The chunk field must not be greater than 64 kilobytes.","errors":{"chunk":["The chunk field must not be greater than 64 kilobytes."]}}`)
		for _, index := range []string{"01", "1.0", "2", "-1", "x", ""} {
			r := u.chunk(id, index, pic[:4])
			if r.Status != 422 || !strings.Contains(r.Body, `"chunk_index"`) {
				t.Errorf("chunk_index %q: %d %s", index, r.Status, r.Body)
			}
		}
		if s := sessionRow(t, app, id); str(s["received_chunk_indices"]) != "[]" {
			t.Errorf("refused chunks were recorded: %v", s)
		}
		missing := "0190a1b2-0000-7000-8000-00000000dead"
		wantJSON(t, u.chunk(missing, "0", pic[:4]), 404, "", gonePart(missing))
		wantJSON(t, u.cancel(missing), 404, "", gonePart(missing))
	})

	t.Run("signed indices name the same part (D74)", func(t *testing.T) {
		id := u.start("photo.png", "image/png", len(pic), 3)
		third := len(pic) / 3
		wantJSON(t, u.chunk(id, "+1", pic[third:2*third]), 200, id, `{"received":1,"total":3,"complete":false,"upload_id":"<id>"}`)
		wantJSON(t, u.chunk(id, " 1", pic[third:2*third]), 200, id, `{"received":1,"total":3,"complete":false,"upload_id":"<id>"}`)
		wantJSON(t, u.chunk(id, "-0", pic[:third]), 200, id, `{"received":2,"total":3,"complete":false,"upload_id":"<id>"}`)
		entries, err := os.ReadDir(filepath.Join(app.ChunksDir(), id))
		if err != nil || len(entries) != 2 || entries[0].Name() != "0.part" || entries[1].Name() != "1.part" {
			t.Errorf("the chunk folder holds %v (%v), want 0.part and 1.part", entries, err)
		}
		wantJSON(t, u.chunk(id, "2", pic[2*third:]), 200, id, `{"received":3,"total":3,"complete":true,"upload_id":"<id>"}`)
		wantJSON(t, u.chunk(id, "2", pic[2*third:]), 409, "", `{"error":"Upload already complete."}`)
		if p := str(sessionRow(t, app, id)["path"]); p == "" || !mediaFile(app, p) {
			t.Errorf("the assembled file %q", p)
		}
	})

	t.Run("chunks past the declared size (D6)", func(t *testing.T) {
		id := u.start("photo.png", "image/png", 10, 2)
		wantJSON(t, u.chunk(id, "0", make([]byte, 6)), 200, id, `{"received":1,"total":2,"complete":false,"upload_id":"<id>"}`)
		wantJSON(t, u.chunk(id, "1", make([]byte, 5)), 422, "",
			`{"message":"The uploaded chunks exceed the file's size.","errors":{"chunk":["The uploaded chunks exceed the file's size."]}}`)
		wantJSON(t, u.chunk(id, "0", make([]byte, 5)), 200, id, `{"received":1,"total":2,"complete":false,"upload_id":"<id>"}`)
		if s := sessionRow(t, app, id); str(s["received_chunk_indices"]) != "[0]" {
			t.Errorf("the session: %v", s)
		}
	})

	t.Run("contents that are no supported format", func(t *testing.T) {
		text := []byte("just some text, not a picture")
		id := u.start("photo.png", "image/png", len(text), 1)
		wantJSON(t, u.chunk(id, "0", text), 422, "",
			`{"message":"The file must be a supported image, video, or audio format.","errors":{"chunk":["The file must be a supported image, video, or audio format."]}}`)
		if sessionRow(t, app, id) != nil {
			t.Error("the session is still there")
		}
		wantJSON(t, u.chunk(id, "0", text), 404, "", gonePart(id))
	})
}

// The assembled size differs from the declared one: a 500 that keeps the
// parts and takes the last chunk back, so it is accepted again and
// assembles again (D146; its own instance, since the 500 logs the
// exception).
func TestUploads_SizeMismatch(t *testing.T) {
	harness.GoFrom(t, 6)
	t.Parallel()
	app := harness.New(t, harness.Options{ErrorsExpected: true})
	u := newUploader(t, app, "ana@example.test")
	png := tinyPNG(t)
	first, second := png[:10], png[10:]
	id := u.start("photo.png", "image/png", len(png), 2)
	wantJSON(t, u.chunk(id, "0", first), 200, id, `{"received":1,"total":2,"complete":false,"upload_id":"<id>"}`)
	wantJSON(t, u.chunk(id, "1", second[1:]), 500, "", `{"message":"Server Error"}`)
	if s := sessionRow(t, app, id); s == nil || s["completed_at"] != nil || str(s["received_chunk_indices"]) != "[0]" {
		t.Errorf("the session: %v", s)
	}
	wantJSON(t, u.chunk(id, "1", second), 200, id, `{"received":2,"total":2,"complete":true,"upload_id":"<id>"}`)
	if s := sessionRow(t, app, id); s == nil || s["completed_at"] == nil || str(s["received_chunk_indices"]) != "[0,1]" {
		t.Errorf("the session after the retry: %v", s)
	}
}

// Overlapping chunk requests (D37), replayed one after another: a retried
// chunk, chunks out of order and a retry after the set completed. Since
// D6's per-session lock in PHP both apps give exact outcomes; parallel
// cases stay native tests (php -S runs one request at a time).
func TestUploads_SequentialRetries(t *testing.T) {
	harness.GoFrom(t, 6)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	u := newUploader(t, app, "ana@example.test")
	pic := tinyPNG(t)
	third := len(pic) / 3
	parts := [][]byte{pic[:third], pic[third : 2*third], pic[2*third:]}

	for _, k := range []struct {
		name    string
		order   []int
		answers []string
		indices string
	}{
		{"a retried first chunk", []int{0, 0, 1, 2}, []string{
			`{"received":1,"total":3,"complete":false,"upload_id":"<id>"}`,
			`{"received":1,"total":3,"complete":false,"upload_id":"<id>"}`,
			`{"received":2,"total":3,"complete":false,"upload_id":"<id>"}`,
			`{"received":3,"total":3,"complete":true,"upload_id":"<id>"}`}, "[0,1,2]"},
		{"chunks out of order", []int{2, 0, 1}, []string{
			`{"received":1,"total":3,"complete":false,"upload_id":"<id>"}`,
			`{"received":2,"total":3,"complete":false,"upload_id":"<id>"}`,
			`{"received":3,"total":3,"complete":true,"upload_id":"<id>"}`}, "[2,0,1]"},
		{"a retry after the set completed", []int{0, 1, 2, 1}, []string{
			`{"received":1,"total":3,"complete":false,"upload_id":"<id>"}`,
			`{"received":2,"total":3,"complete":false,"upload_id":"<id>"}`,
			`{"received":3,"total":3,"complete":true,"upload_id":"<id>"}`,
			`409`}, "[0,1,2]"},
	} {
		t.Run(k.name, func(t *testing.T) {
			before := len(mediaFiles(t, app))
			id := u.start("photo.png", "image/png", len(pic), 3)
			for n, i := range k.order {
				r := u.chunk(id, strconv.Itoa(i), parts[i])
				if k.answers[n] == "409" {
					wantJSON(t, r, 409, "", `{"error":"Upload already complete."}`)
					continue
				}
				wantJSON(t, r, 200, id, k.answers[n])
			}
			s := sessionRow(t, app, id)
			if str(s["received_chunk_indices"]) != k.indices || str(s["received_chunks"]) != "3" || s["completed_at"] == nil {
				t.Errorf("the session: %v", s)
			}
			b, err := os.ReadFile(filepath.Join(app.MediaDir(), filepath.FromSlash(str(s["path"]))))
			if err != nil || !bytes.Equal(b, pic) {
				t.Errorf("the assembled file: %v", err)
			}
			if n := len(mediaFiles(t, app)) - before; n != 1 {
				t.Errorf("%d files assembled, want 1", n)
			}
		})
	}
}
