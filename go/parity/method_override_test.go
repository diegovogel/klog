package parity

import (
	"bytes"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/url"
	"strings"
	"testing"

	"github.com/diegovogel/klog/parity/harness"
)

// Ports of tests/Feature/MethodOverrideTest.php against a running app
// (D22): _method overrides only a POST, only from a urlencoded or JSON body,
// and only to PATCH, PUT or DELETE once trimmed. The app's one DELETE row
// is memories.destroy.

// overrideFixture signs a user in and gives a memory to delete per case.
type overrideFixture struct {
	app   *harness.Instance
	c     *harness.Client
	uid   int64
	token string
}

func newOverrideFixture(t *testing.T) *overrideFixture {
	t.Helper()
	app := harness.New(t, harness.Options{})
	c, uid := signedIn(t, app)
	return &overrideFixture{app: app, c: c, uid: uid, token: c.Token("/memories/create")}
}

func (f *overrideFixture) memory(t *testing.T) (int64, string) {
	t.Helper()
	id := f.app.CreateMemory(harness.Memory{UserID: f.uid, Title: "To delete"})
	return id, fmt.Sprintf("/memories/%d", id)
}

func (f *overrideFixture) deleted(t *testing.T, id int64) bool {
	t.Helper()
	rows := f.app.Rows(fmt.Sprintf("SELECT deleted_at FROM memories WHERE id = %d", id))
	if len(rows) != 1 {
		t.Fatalf("memory %d: %d rows", id, len(rows))
	}
	return rows[0]["deleted_at"] != nil
}

// want405 checks a 405 JSON answer and its message.
func want405(t *testing.T, r *harness.Response, method, path string) {
	t.Helper()
	want := fmt.Sprintf("The %s method is not supported for route %s. Supported methods: DELETE.", method, strings.TrimPrefix(path, "/"))
	var body struct{ Message string }
	if r.Status != 405 || json.Unmarshal([]byte(r.Body), &body) != nil || body.Message != want {
		t.Errorf("got %d %.200s, want 405 %q", r.Status, r.Body, want)
	}
	wantHeader(t, r, "Allow", "DELETE")
}

func TestMethodOverride_MethodOverride_TurnsAPOSTIntoTheDELETEItNamesInAUrlencodedBody(t *testing.T) {
	harness.GoFrom(t, 5)
	t.Parallel()
	f := newOverrideFixture(t)

	for name, method := range map[string]string{
		"DELETE":                                   "DELETE",
		"lower case":                               "delete",
		"mixed case":                               "DeLeTe",
		"padded with spaces (%20DELETE%20)":        " DELETE ",
		"padded with tabs and line breaks":         "\t\nDELETE\r\n",
		"padded with Unicode spaces":               "\u00A0DELETE\u2003",
		"padded with NUL and invisible characters": "\x00\uFEFFDELETE\u200B\u200E\x00",
	} {
		t.Run(name, func(t *testing.T) {
			id, path := f.memory(t)
			r := send(t, f.app, f.c, call{method: "POST", path: path, form: url.Values{"_token": {f.token}, "_method": {method}}})
			wantRedirect(t, r, "/")
			if !f.deleted(t, id) {
				t.Error("the memory was not deleted")
			}
		})
	}
	// PHP turns "." in a top-level field name into "_" ($_POST), so
	// .method reaches the override as _method.
	t.Run("a .method field, which PHP's name mangling turns into _method", func(t *testing.T) {
		id, path := f.memory(t)
		r := send(t, f.app, f.c, call{method: "POST", path: path, form: url.Values{"_token": {f.token}, ".method": {"DELETE"}}})
		wantRedirect(t, r, "/")
		if !f.deleted(t, id) {
			t.Error("the memory was not deleted")
		}
	})
}

func TestMethodOverride_MethodOverride_TurnsAPOSTIntoPATCHOrPUT(t *testing.T) {
	harness.GoFrom(t, 5)
	t.Parallel()
	f := newOverrideFixture(t)
	for _, method := range []string{"PATCH", "PUT"} {
		t.Run("('"+method+"')", func(t *testing.T) {
			_, path := f.memory(t)
			r := send(t, f.app, f.c, call{method: "POST", path: path, header: map[string]string{"Accept": acceptJSON},
				form: url.Values{"_token": {f.token}, "_method": {method}}})
			want405(t, r, method, path)
		})
	}
}

func TestMethodOverride_MethodOverride_KeepsAPOSTAPOSTForAnyOtherValue(t *testing.T) {
	harness.GoFrom(t, 5)
	t.Parallel()
	f := newOverrideFixture(t)
	for name, value := range map[string]url.Values{
		"GET":                        {"_method": {"GET"}},
		"HEAD":                       {"_method": {"HEAD"}},
		"OPTIONS":                    {"_method": {"OPTIONS"}},
		"CONNECT":                    {"_method": {"CONNECT"}},
		"TRACE":                      {"_method": {"TRACE"}},
		"POST":                       {"_method": {"POST"}},
		"an unknown verb":            {"_method": {"x"}},
		"a verb with a space inside": {"_method": {"DE LETE"}},
		"a verb with punctuation":    {"_method": {"DELETE!"}},
		"empty":                      {"_method": {""}},
		"an array":                   {"_method[0][0]": {"x"}},
	} {
		t.Run(name, func(t *testing.T) {
			id, path := f.memory(t)
			form := url.Values{"_token": {f.token}}
			for k, v := range value {
				form[k] = v
			}
			r := send(t, f.app, f.c, call{method: "POST", path: path, header: map[string]string{"Accept": acceptJSON}, form: form})
			want405(t, r, "POST", path)
			if f.deleted(t, id) {
				t.Error("the memory was deleted")
			}
		})
	}
}

func TestMethodOverride_MethodOverride_ReadsMethodFromAJSONBody(t *testing.T) {
	harness.GoFrom(t, 5)
	t.Parallel()
	f := newOverrideFixture(t)
	id, path := f.memory(t)
	body, _ := json.Marshal(map[string]string{"_token": f.token, "_method": " delete "})
	r := send(t, f.app, f.c, call{method: "POST", path: path, body: bytes.NewReader(body),
		header: map[string]string{"Content-Type": "application/json", "Accept": acceptJSON}})
	wantRedirect(t, r, "/")
	if !f.deleted(t, id) {
		t.Error("the memory was not deleted")
	}
}

func TestMethodOverride_MethodOverride_IgnoresMethodAnywhereButAStringFieldOfAUrlencodedOrJSONBody(t *testing.T) {
	harness.GoFrom(t, 5)
	t.Parallel()
	f := newOverrideFixture(t)

	multipartBody := func() (string, *bytes.Buffer) {
		var b bytes.Buffer
		w := multipart.NewWriter(&b)
		w.WriteField("_token", f.token)
		w.WriteField("_method", "DELETE")
		w.Close()
		return w.FormDataContentType(), &b
	}
	cases := map[string]func(path string) call{
		"in the query string": func(path string) call {
			return call{method: "POST", path: path + "?_method=DELETE", form: url.Values{"_token": {f.token}}}
		},
		"the X-HTTP-Method-Override header": func(path string) call {
			return call{method: "POST", path: path, form: url.Values{"_token": {f.token}},
				header: map[string]string{"X-HTTP-Method-Override": "DELETE"}}
		},
		"in a multipart body": func(path string) call {
			ct, b := multipartBody()
			return call{method: "POST", path: path, body: b, header: map[string]string{"Content-Type": ct}}
		},
		"a JSON value that is not a string": func(path string) call {
			body, _ := json.Marshal(map[string]any{"_token": f.token, "_method": []string{"DELETE"}})
			return call{method: "POST", path: path, body: bytes.NewReader(body), header: map[string]string{"Content-Type": "application/json"}}
		},
	}
	for name, build := range cases {
		t.Run(name, func(t *testing.T) {
			id, path := f.memory(t)
			k := build(path)
			if k.header == nil {
				k.header = map[string]string{}
			}
			k.header["Accept"] = acceptJSON
			want405(t, send(t, f.app, f.c, k), "POST", path)
			if f.deleted(t, id) {
				t.Error("the memory was deleted")
			}
		})
	}
}

func TestMethodOverride_MethodOverride_OverridesOnlyAPOST(t *testing.T) {
	harness.GoFrom(t, 5)
	t.Parallel()
	f := newOverrideFixture(t)
	id, path := f.memory(t)
	r := send(t, f.app, f.c, call{method: "PATCH", path: path, header: map[string]string{"Accept": acceptJSON},
		form: url.Values{"_token": {f.token}, "_method": {"DELETE"}}})
	want405(t, r, "PATCH", path)
	if f.deleted(t, id) {
		t.Error("the memory was deleted")
	}
}

func TestMethodOverride_MethodOverride_Answers405ToAnOverriddenMethodTheRouteDoesNotHave(t *testing.T) {
	harness.GoFrom(t, 5)
	t.Parallel()
	f := newOverrideFixture(t)
	r := send(t, f.app, f.c, call{method: "POST", path: "/memories", header: map[string]string{"Accept": acceptJSON},
		form: url.Values{"_token": {f.token}, "_method": {"DELETE"}}})
	wantStatus(t, r, 405)
	if !strings.Contains(r.Body, "The DELETE method is not supported for route memories.") {
		t.Errorf("body %.200s", r.Body)
	}
	wantHeader(t, r, "Allow", "POST")
}

// _method=GET used to route a POST as a GET, which skips CSRF.
func TestMethodOverride_MethodOverride_CannotSkipTheCSRFTokenWithMethodGET(t *testing.T) {
	harness.GoFrom(t, 3)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	c := app.NewClient(t)
	c.Get("/login")
	wantStatus(t, send(t, app, c, call{method: "POST", path: "/login", form: url.Values{"_method": {"GET"}}}), 419)
}
