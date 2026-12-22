package web_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/memories"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
	"github.com/diegovogel/klog/internal/validate"
	"github.com/diegovogel/klog/internal/web"
)

// The memories.store form against validation.json, and the store and
// create behaviors the design names beyond the PHP tests' ports.

// TestValidation_MemoriesStoreForm runs every memories.store case of
// validation.json through ParseStoreMemory over the golden's database
// (children 1 and 2, child 3 trashed; tag 1, tag 2 trashed) at its clock.
// The cases' input is the prepared one; the cleaned raw input of a form
// case must give the same errors, which checks prepareForValidation.
func TestValidation_MemoriesStoreForm(t *testing.T) {
	var g struct {
		Forms map[string]struct {
			Bag   string
			Cases []struct {
				Name   string
				JSON   bool
				Raw    validate.Input
				Input  validate.Input
				Errors validate.Errors
			}
		}
	}
	golden(t, "validation.json", &g)
	form, ok := g.Forms["memories.store"]
	if !ok || len(form.Cases) == 0 {
		t.Fatal(`validation.json has no "memories.store" form`)
	}

	a := testkit.New(t)
	for i, name := range []string{"Ana", "Ben", "Cal"} {
		if c := a.CreateChild(t, name, i == 2); c.ID != int64(i+1) {
			t.Fatalf("child %s has id %d", name, c.ID)
		}
	}
	for i, name := range []string{"one", "two"} {
		if tag := a.CreateTag(t, name, name, i == 1); tag.ID != int64(i+1) {
			t.Fatalf("tag %s has id %d", name, tag.ID)
		}
	}
	ctx := context.Background()
	lookups := web.StoreLookups{
		Child: func(raw any) (bool, error) { return store.ChildExistsWithTrashed(ctx, a.Store.Read(), raw) },
		Tag:   func(raw any) (bool, error) { return store.TagExists(ctx, a.Store.Read(), raw) },
	}
	clock := time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)

	parsed := map[string]memories.CreateInput{}
	for _, c := range form.Cases {
		t.Run(c.Name, func(t *testing.T) {
			inputs := map[string]validate.Input{"input": c.Input}
			if !c.JSON {
				inputs["cleaned raw"] = validate.Clean(c.Raw)
			}
			for which, in := range inputs {
				got, err := web.ParseStoreMemory(in, lookups, 500<<20, clock)
				var ve *web.ValidationError
				if c.Errors.Empty() {
					if err != nil {
						t.Errorf("%s: valid input refused: %v", which, err)
					}
					parsed[c.Name] = got
					continue
				}
				if !errors.As(err, &ve) {
					t.Fatalf("%s: got %v, want a validation error", which, err)
				}
				if ve.Bag != form.Bag {
					t.Errorf("%s: bag %q, want %q", which, ve.Bag, form.Bag)
				}
				gotJSON, _ := json.Marshal(ve.Errors)
				wantJSON, _ := json.Marshal(c.Errors)
				if string(gotJSON) != string(wantJSON) {
					t.Errorf("%s: errors %s\n want %s", which, gotJSON, wantJSON)
				}
			}
		})
	}

	// What the route reads from the valid cases.
	okCase := parsed["ok"]
	if okCase.Title.V != "Day" || okCase.Content.V != "<p>x</p>" || okCase.MemoryDate != "2026-01-15" ||
		!slices.Equal(okCase.Clippings, []string{"https://example.com"}) ||
		!slices.Equal(okCase.Uploads, []string{"0d6f7b3e-1c2a-4b5d-8e9f-0a1b2c3d4e5f"}) ||
		!slices.Equal(okCase.ChildIDs, []int64{1, 3}) || !slices.Equal(okCase.NewChildren, []string{"Dee"}) ||
		!slices.Equal(okCase.TagIDs, []int64{1}) || !slices.Equal(okCase.NewTags, []string{"sun"}) {
		t.Errorf("ok: %+v", okCase)
	}
	if got := parsed["clippings keyed"].Clippings; !slices.Equal(got, []string{"https://ok.com"}) {
		t.Errorf("clippings keyed: %q", got)
	}
	var names []string
	for _, f := range parsed["media keyed"].Files {
		names = append(names, f.ClientName+" "+f.Detected)
	}
	if !slices.Equal(names, []string{"a.png image/png", "b.jpg image/jpeg"}) {
		t.Errorf("media keyed files %q", names)
	}
	for _, name := range []string{"clippings null", "uploads null", "new_children null", "new_tags null"} {
		in := parsed[name]
		if in.Clippings != nil || in.Uploads != nil || in.NewChildren != nil || in.NewTags != nil || in.Title.Valid {
			t.Errorf("%s: %+v", name, in)
		}
	}
}

// A database error in an exists lookup is returned as it is: a 500, never
// a validation message.
func TestValidation_MemoriesStoreLookupErrorIsReturned(t *testing.T) {
	var in validate.Input
	in.Set("memory_date", validate.StringValue("2026-01-15"))
	var tags validate.Input
	tags.Set("0", validate.StringValue("1"))
	in.Set("tags", validate.MapValue(tags))
	boom := errors.New("database is locked")
	_, err := web.ParseStoreMemory(in, web.StoreLookups{
		Child: func(any) (bool, error) { return true, nil },
		Tag:   func(any) (bool, error) { return false, boom },
	}, 500<<20, time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC))
	if !errors.Is(err, boom) {
		t.Errorf("got %v, want the lookup's error", err)
	}
}

// postNoAjaxJSON posts a JSON body as a page's script without
// X-Requested-With would: expectsJson is false, so a refusal goes back
// with the old input flashed.
func postNoAjaxJSON(t *testing.T, cl *testkit.Client, body any) *testkit.Response {
	t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	token := cl.Token()
	r := cl.Request(http.MethodPost, "/memories", bytes.NewReader(b))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", htmlAccept)
	r.Header.Set("X-CSRF-TOKEN", token)
	r.Header.Set("Referer", "http://localhost/memories/create")
	return cl.Do(r)
}

// 13.6: after a refused store the form shows the title, the date, the
// content, the clipping addresses, the children, the tags and the new ones
// again; files are never restored. Children and tags match their old ids as
// PHP's loose == does.
func TestMemoriesCreate_OldInputRestored(t *testing.T) {
	a, cl, _ := storeApp(t)
	ada := a.CreateChild(t, "Ada", false)
	bo := a.CreateChild(t, "Bo", false)
	beach := a.CreateTag(t, "beach", "beach", false)
	park := a.CreateTag(t, "park", "park", false)

	postMultipart(cl, url.Values{
		"title": {"Picnic & <friends>"}, "memory_date": {"2026-03-01"}, "content": {"<p>Hi</p>"},
		"children[]": {fmt.Sprint(ada.ID)}, "new_children[]": {"Dee"},
		"tags[]": {fmt.Sprint(park.ID)}, "new_tags[]": {"sun"},
		"clippings[]": {"not-a-clipping-url"},
	}, filePart("media[]", "secret-file-name.jpg", "image/jpeg", sample(t, "jpeg jfif")))
	body := cl.Get("/memories/create").Status(200).Text()
	for _, want := range []string{
		errorBanner,
		`value="Picnic &amp; &lt;friends&gt;"`,
		`value="2026-03-01"`,
		`<textarea name="content" hidden>&lt;p&gt;Hi&lt;/p&gt;</textarea>`,
		fmt.Sprintf(`<label class="child-selector__btn child-selector__btn--active">
                    <input
                        type="checkbox"
                        name="children[]"
                        value="%d"`, ada.ID),
		fmt.Sprintf(`<label class="child-selector__btn">
                    <input
                        type="checkbox"
                        name="children[]"
                        value="%d"`, bo.ID),
		`name="new_children[]"
                        value="Dee"`,
		fmt.Sprintf(`<input type="hidden" name="tags[]" value="%d">`, park.ID),
		`<input type="hidden" name="new_tags[]" value="sun">`,
		`<p class="form-error">Each clipping must be a valid URL.</p>`,
		`<data value="not-a-clipping-url" data-web-clippings-old hidden></data>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the form lacks %q", want)
		}
	}
	for _, gone := range []string{"secret-file-name", fmt.Sprintf(`name="tags[]" value="%d"`, beach.ID)} {
		if strings.Contains(body, gone) {
			t.Errorf("the form shows %q", gone)
		}
	}

	t.Run("loose ids", func(t *testing.T) {
		for _, c := range []struct {
			name           string
			old            map[string]any
			checked, pills int
		}{
			{"numeric strings with whitespace", map[string]any{"children": []any{" 1"}, "tags": []any{"1 "}}, 1, 1},
			{"numeric strings as floats", map[string]any{"children": []any{"1.0e0"}, "tags": []any{"+1"}}, 1, 1},
			{"json ints", map[string]any{"children": []any{1}, "tags": []any{1, 1}}, 1, 2},
			{"json floats are skipped", map[string]any{"children": []any{1.5, json.Number("1.0")}, "tags": []any{json.Number("1.0")}}, 0, 0},
			{"other strings", map[string]any{"children": []any{"1abc", "0x1", ""}, "tags": []any{"one", true}}, 0, 0},
		} {
			t.Run(c.name, func(t *testing.T) {
				a, cl, _ := storeApp(t)
				a.CreateChild(t, "Ada", false)
				a.CreateTag(t, "beach", "beach", false)
				body := map[string]any{"title": strings.Repeat("a", 256), "memory_date": storeDate}
				for k, v := range c.old {
					body[k] = v
				}
				postNoAjaxJSON(t, cl, body).RedirectsTo("/memories/create")
				page := cl.Get("/memories/create").Status(200).Text()
				if n := strings.Count(page, "child-selector__btn--active"); n != c.checked {
					t.Errorf("%d children checked, want %d", n, c.checked)
				}
				if n := strings.Count(page, `name="tags[]"`); n != c.pills {
					t.Errorf("%d tag pills, want %d", n, c.pills)
				}
			})
		}
	})
}

// An old new_children or new_tags int prints as json_decode gave it, so a
// JSON -0 is 0.
func TestMemoriesCreate_OldIntsPrintAsPHPInts(t *testing.T) {
	_, cl, _ := storeApp(t)
	postNoAjaxJSON(t, cl, map[string]any{
		"title": strings.Repeat("a", 256), "memory_date": storeDate,
		"new_children": []any{json.Number("-0")}, "new_tags": []any{json.Number("-0")},
	}).RedirectsTo("/memories/create")
	page := cl.Get("/memories/create").Status(200).Text()
	for _, want := range []string{
		`name="new_children[]"
                        value="0"`,
		`<input type="hidden" name="new_tags[]" value="0">`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the form lacks %q", want)
		}
	}
	if strings.Contains(page, `value="-0"`) {
		t.Error("the form prints -0")
	}
}

// A refused store flashes the input of the base request. prepareForValidation
// dropped the blank clippings from the FormRequest's own copy of a form
// body, so they are flashed; a JSON body's json() bag is shared, so its
// flashed clippings are the prepared ones.
func TestMemoriesStore_FlashedClippingsAsLaravelFlashesThem(t *testing.T) {
	fields := map[string]any{"title": strings.Repeat("a", 256), "memory_date": storeDate}
	clippings := func(t *testing.T, cl *testkit.Client) int {
		t.Helper()
		old := cl.Session().OldInput()
		v, ok := old.Get("clippings")
		if !ok || v.Kind != validate.KindMap {
			t.Fatalf("old clippings %+v", v)
		}
		return v.Map.Len()
	}
	t.Run("form", func(t *testing.T) {
		_, cl, _ := storeApp(t)
		cl.Post("/memories", url.Values{
			"title": {fields["title"].(string)}, "memory_date": {storeDate},
			"clippings[]": {"", "https://example.com/", " "},
		}, "Referer", "http://localhost/memories/create").RedirectsTo("/memories/create")
		if n := clippings(t, cl); n != 3 {
			t.Errorf("%d old clippings, want 3", n)
		}
	})
	t.Run("json", func(t *testing.T) {
		_, cl, _ := storeApp(t)
		body := map[string]any{"clippings": []any{"", "https://example.com/", " "}}
		for k, v := range fields {
			body[k] = v
		}
		postNoAjaxJSON(t, cl, body).RedirectsTo("/memories/create")
		if n := clippings(t, cl); n != 1 {
			t.Errorf("%d old clippings, want 1", n)
		}
	})
}

// D28: the stored type comes from the bytes, never the client's claim. Every
// sample of mimetypes.json goes through the form: what PHP's rule accepts
// is stored as PHP stored it, the rest is refused with the format message
// and leaves no file.
func TestMemoriesStore_FileTypeIsSniffed(t *testing.T) {
	t.Run("png claimed as jpeg", func(t *testing.T) {
		a, cl, _ := storeApp(t)
		postMultipart(cl, url.Values{"memory_date": {storeDate}}, filePart("media[]", "photo.jpg", "image/jpeg", sample(t, "png"))).
			RedirectsTo("/")
		m := memoryMedia(t, a, soleMemory(t, a).ID)
		if len(m) != 1 || m[0].MimeType != "image/png" || m[0].Type != "image" || path.Ext(m[0].Path) != ".png" {
			t.Errorf("media %+v", m)
		}
	})
	t.Run("playlist named mov", func(t *testing.T) {
		a, cl, _ := storeApp(t)
		postMultipart(cl, url.Values{"memory_date": {storeDate}},
			filePart("media[]", "clip.mov", "video/quicktime", sample(t, "hls playlist named mov"))).Status(302)
		if got := cl.Session().Errors("default").Get("media.0"); !slices.Equal(got, []string{"Each file must be a supported image, video, or audio format."}) {
			t.Errorf("media.0 errors %q", got)
		}
		if n := memoryCount(t, a); n != 0 {
			t.Errorf("%d memories", n)
		}
	})
	for _, s := range mimeSamples(t) {
		t.Run("sample "+s.Name, func(t *testing.T) {
			a, cl, _ := storeApp(t)
			ct := "application/octet-stream"
			if s.ClientType != nil {
				ct = *s.ClientType
			}
			res := postMultipart(cl, url.Values{"memory_date": {storeDate}}, filePart("media[]", s.ClientName, ct, s.Bytes))
			if !s.PassesRule {
				res.Status(302).SessionHasErrors("default", "media.0")
				if n := memoryCount(t, a); n != 0 {
					t.Errorf("%d memories", n)
				}
				if files := uploadedFiles(t, a); len(files) != 0 {
					t.Errorf("files %q", files)
				}
				return
			}
			res.SessionHasNoErrors("default").RedirectsTo("/")
			m := memoryMedia(t, a, soleMemory(t, a).ID)
			if len(m) != 1 || s.Stored == nil {
				t.Fatalf("media %+v, PHP stored %+v", m, s.Stored)
			}
			want := *s.Stored
			if m[0].MimeType != want.MimeType || m[0].Type != want.Type || m[0].Status != want.ProcessingStatus ||
				m[0].Order != want.Order || m[0].OriginalFilename != want.OriginalFilename || m[0].Size != want.Size ||
				path.Ext(m[0].Path) != path.Ext(want.Path) {
				t.Errorf("stored %+v, PHP %+v", m[0], want)
			}
		})
	}
}

// http_errors.json's "404 unknown upload on the memory store (json)":
// firstOrFail's message names no id.
func TestMemoriesStore_UnknownUploadJSON404(t *testing.T) {
	type goldenCase struct {
		Name            string
		Status          int
		Headers         map[string]string
		SecurityHeaders bool `json:"security_headers"`
		Body            string
	}
	var g struct{ Cases []goldenCase }
	golden(t, "http_errors.json", &g)
	i := slices.IndexFunc(g.Cases, func(c goldenCase) bool { return c.Name == "404 unknown upload on the memory store (json)" })
	if i < 0 {
		t.Fatal("http_errors.json has no unknown upload case")
	}
	c := g.Cases[i]
	a, cl, _ := storeApp(t)
	res := cl.Post("/memories", url.Values{"memory_date": {"2026-01-15"}, "uploads[]": {unknownUpload}}, "Accept", jsonAccept)
	res.Status(c.Status)
	for k, v := range c.Headers {
		if got := res.Header.Get(k); got != v {
			t.Errorf("%s: %q, want %q", k, got, v)
		}
	}
	if hasSecurityHeaders(res.Header) != c.SecurityHeaders {
		t.Errorf("security headers %v, want %v", hasSecurityHeaders(res.Header), c.SecurityHeaders)
	}
	if res.Text() != c.Body {
		t.Errorf("body %q\nwant %q", res.Text(), c.Body)
	}
	if n := memoryCount(t, a); n != 0 {
		t.Errorf("%d memories", n)
	}
}

// Demo mode caps uploads at 25 MB, and the no-JS path honours the same cap
// (StoreMemoryRequest's min(max_file_size / 1024, 102400)); the form tells
// the script the same size.
func TestDemoMode_MultipartUploadCap_RejectsAMultipartFileLargerThanTheConfiguredMaxFileSize(t *testing.T) {
	a, cl, _ := storeApp(t, testkit.WithDemo())
	cl.Get("/memories/create").Status(200).Contains(`data-upload-max-file-size="26214400"`)
	big := append(slices.Clone(sample(t, "jpeg jfif")), make([]byte, 25<<20)...)
	postMultipart(cl, url.Values{"memory_date": {storeDate}}, filePart("media[]", "big.jpg", "image/jpeg", big)).Status(302)
	if got := cl.Session().Errors("default").Get("media.0"); !slices.Equal(got, []string{"Each file must be 25 MB or smaller."}) {
		t.Errorf("media.0 errors %q", got)
	}
	if n := memoryCount(t, a); n != 0 {
		t.Errorf("%d memories", n)
	}
}

func TestDemoMode_MultipartUploadCap_AcceptsAMultipartFileWithinTheConfiguredMaxFileSize(t *testing.T) {
	a, cl, _ := storeApp(t, testkit.WithDemo())
	file := append(slices.Clone(sample(t, "jpeg jfif")), make([]byte, 5<<20)...)
	postMultipart(cl, url.Values{"memory_date": {storeDate}}, filePart("media[]", "ok.jpg", "image/jpeg", file)).
		SessionHasNoErrors("default").RedirectsTo("/")
	if n := memoryCount(t, a); n != 1 {
		t.Errorf("%d memories", n)
	}
}

// D44: new_children and new_tags sent empty, alone, are none.
func TestMemoriesStore_NullListFieldsAreNone(t *testing.T) {
	for _, field := range []string{"new_children", "new_tags"} {
		t.Run(field, func(t *testing.T) {
			a, cl, _ := storeApp(t)
			cl.Post("/memories", url.Values{"memory_date": {storeDate}, field: {""}}).SessionHasNoErrors("default").RedirectsTo("/")
			if n := memoryCount(t, a); n != 1 {
				t.Errorf("%d memories", n)
			}
			for _, table := range []string{"children", "tags", "child_memory", "memory_tag"} {
				if n := countRows(t, a, "SELECT count(*) FROM "+table); n != 0 {
					t.Errorf("%d %s rows", n, table)
				}
			}
		})
	}
}

// The create page's latest-date hint: Carbon::parse of the latest live
// memory_date as Y-m-d, nothing without one, and a 500 for a stored value
// Carbon cannot parse.
func TestMemoriesCreate_LatestMemoryDate(t *testing.T) {
	t.Run("none", func(t *testing.T) {
		a, cl, _ := storeApp(t)
		a.CreateMemory(t, testkit.MemoryDate("2026-03-01 00:00:00"), testkit.Trashed())
		if strings.Contains(cl.Get("/memories/create").Status(200).Text(), "data-latest-memory-date") {
			t.Error("the hint is printed with no live memory")
		}
	})
	t.Run("latest live", func(t *testing.T) {
		a, cl, _ := storeApp(t)
		a.CreateMemory(t, testkit.MemoryDate("2026-02-01 00:00:00"))
		a.CreateMemory(t, testkit.MemoryDate("2026-03-01 00:00:00"))
		a.CreateMemory(t, testkit.MemoryDate("2026-03-10 00:00:00"), testkit.Trashed())
		cl.Get("/memories/create").Status(200).Contains(` data-latest-memory-date="2026-03-01" `)
	})
	t.Run("unparsable", func(t *testing.T) {
		a, cl, _ := storeApp(t)
		m := a.CreateMemory(t)
		execSQL(t, a, `UPDATE memories SET memory_date = 'not a date' WHERE id = ?`, m.ID)
		cl.Get("/memories/create").Status(500)
	})
}
