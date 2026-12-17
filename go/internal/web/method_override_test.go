package web_test

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// overrideMemory is the setup of MethodOverrideTest's beforeEach: a
// signed-in member and a memory whose DELETE /memories/{memory} row the
// override reaches. deleted reports whether the memory is soft-deleted.
type overrideMemory struct {
	cl  *testkit.Client
	uri string // "/memories/<id>"
	a   *testkit.App
	id  int64
}

func overrideClient(t *testing.T) *overrideMemory {
	t.Helper()
	a := testkit.New(t)
	cl := a.Client(t)
	cl.ActingAs(a.CreateUser(t, "ana@example.test", store.RoleMember))
	m := a.CreateMemory(t)
	return &overrideMemory{cl: cl, uri: "/memories/" + strconv.FormatInt(m.ID, 10), a: a, id: m.ID}
}

func (o *overrideMemory) deleted(t *testing.T) bool {
	t.Helper()
	return o.a.Memory(t, o.id).DeletedAt.Valid
}

// route is the URI as Laravel names it in a 405 message.
func (o *overrideMemory) route() string { return strings.TrimPrefix(o.uri, "/") }

func expectMessage(t *testing.T, res *testkit.Response, want string) {
	t.Helper()
	var body struct{ Message string }
	res.JSON(&body)
	if body.Message != want {
		t.Errorf("message %q, want %q", body.Message, want)
	}
}

func TestMethodOverride_MethodOverride_TurnsAPOSTIntoTheDELETEItNamesInAUrlencodedBody(t *testing.T) {
	for _, c := range []struct{ name, method string }{
		{"DELETE", "DELETE"},
		{"lower case", "delete"},
		{"mixed case", "DeLeTe"},
		{"padded with spaces (%20DELETE%20)", " DELETE "},
		{"padded with tabs and line breaks", "\t\nDELETE\r\n"},
		{"padded with Unicode spaces", "\u00A0DELETE\u2003"},
		{"padded with NUL and invisible characters", "\x00\uFEFFDELETE\u200B\u200E\x00"},
	} {
		t.Run(c.name, func(t *testing.T) {
			o := overrideClient(t)
			o.cl.Post(o.uri, url.Values{"_method": {c.method}}).RedirectsTo("/")
			if !o.deleted(t) {
				t.Error("the memory is not soft-deleted")
			}
		})
	}
}

func TestMethodOverride_MethodOverride_TurnsAPOSTIntoPATCHOrPUT(t *testing.T) {
	for _, m := range []string{"PATCH", "PUT"} {
		t.Run("('"+m+"')", func(t *testing.T) {
			o := overrideClient(t)
			res := o.cl.Post(o.uri, url.Values{"_method": {m}}, "Accept", jsonAccept).Status(405)
			expectMessage(t, res, "The "+m+" method is not supported for route "+o.route()+". Supported methods: DELETE.")
		})
	}
}

func TestMethodOverride_MethodOverride_KeepsAPOSTAPOSTForAnyOtherValue(t *testing.T) {
	for _, c := range []struct {
		name string
		form url.Values
	}{
		{"GET", url.Values{"_method": {"GET"}}},
		{"HEAD", url.Values{"_method": {"HEAD"}}},
		{"OPTIONS", url.Values{"_method": {"OPTIONS"}}},
		{"CONNECT", url.Values{"_method": {"CONNECT"}}},
		{"TRACE", url.Values{"_method": {"TRACE"}}},
		{"POST", url.Values{"_method": {"POST"}}},
		{"an unknown verb", url.Values{"_method": {"x"}}},
		{"a verb with a space inside", url.Values{"_method": {"DE LETE"}}},
		{"a verb with punctuation", url.Values{"_method": {"DELETE!"}}},
		{"empty", url.Values{"_method": {""}}},
		{"an array", url.Values{"_method[0][0]": {"x"}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			o := overrideClient(t)
			res := o.cl.Post(o.uri, c.form, "Accept", jsonAccept).Status(405)
			expectMessage(t, res, "The POST method is not supported for route "+o.route()+". Supported methods: DELETE.")
			if o.deleted(t) {
				t.Error("the memory was soft-deleted")
			}
		})
	}
}

func TestMethodOverride_MethodOverride_ReadsMethodFromAJSONBody(t *testing.T) {
	o := overrideClient(t)
	o.cl.PostJSON(o.uri, map[string]string{"_method": " delete "}).RedirectsTo("/")
	if !o.deleted(t) {
		t.Error("the memory is not soft-deleted")
	}
}

func TestMethodOverride_MethodOverride_IgnoresMethodAnywhereButAStringFieldOfAUrlencodedOrJSONBody(t *testing.T) {
	for _, c := range []struct {
		name string
		send func(cl *testkit.Client, uri string) *testkit.Response
	}{
		{"in the query string", func(cl *testkit.Client, uri string) *testkit.Response {
			return cl.Post(uri+"?_method=DELETE", nil, "Accept", jsonAccept)
		}},
		{"the X-HTTP-Method-Override header", func(cl *testkit.Client, uri string) *testkit.Response {
			return cl.Post(uri, nil, "Accept", jsonAccept, "X-HTTP-Method-Override", "DELETE")
		}},
		{"in a multipart body", func(cl *testkit.Client, uri string) *testkit.Response {
			body, ct := testkit.Multipart(testkit.Part{Name: "_token", Body: []byte(cl.Token())}, testkit.Part{Name: "_method", Body: []byte("DELETE")})
			r := cl.Request(http.MethodPost, uri, strings.NewReader(string(body)))
			r.Header.Set("Content-Type", ct)
			r.Header.Set("Accept", jsonAccept)
			return cl.Do(r)
		}},
		{"a JSON value that is not a string", func(cl *testkit.Client, uri string) *testkit.Response {
			return cl.PostJSON(uri, map[string][]string{"_method": {"DELETE"}})
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			o := overrideClient(t)
			c.send(o.cl, o.uri).Status(405)
			if o.deleted(t) {
				t.Error("the memory was soft-deleted")
			}
		})
	}
}

func TestMethodOverride_MethodOverride_OverridesOnlyAPOST(t *testing.T) {
	o := overrideClient(t)
	form := url.Values{"_method": {"DELETE"}, "_token": {o.cl.Token()}}
	r := o.cl.Request(http.MethodPatch, o.uri, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Accept", jsonAccept)
	res := o.cl.Do(r).Status(405)
	expectMessage(t, res, "The PATCH method is not supported for route "+o.route()+". Supported methods: DELETE.")
}

func TestMethodOverride_MethodOverride_Answers405ToAnOverriddenMethodTheRouteDoesNotHave(t *testing.T) {
	o := overrideClient(t)
	res := o.cl.Post("/memories", url.Values{"_method": {"DELETE"}}, "Accept", jsonAccept).Status(405)
	var body struct{ Message string }
	res.JSON(&body)
	if !strings.HasPrefix(body.Message, "The DELETE method is not supported for route memories.") {
		t.Errorf("message %q", body.Message)
	}
}

func TestMethodOverride_MethodOverride_CannotSkipTheCSRFTokenWithMethodGET(t *testing.T) {
	cl := testkit.New(t).Client(t)
	cl.Post("/login", url.Values{"_method": {"GET"}, "_token": {""}}).Status(419)
}

// TestMethodOverride_FixedRule is 13.6's summary of D22 on the real routes:
// _method=GET stays a POST and still needs the token, _method=DELETE on
// POST /memories is a 405 answered before any session starts, a value that
// is not all letters is ignored, and the query string and a multipart part
// never override.
func TestMethodOverride_FixedRule(t *testing.T) {
	a := testkit.New(t)

	t.Run("_method=GET stays a POST and needs the token", func(t *testing.T) {
		cl := a.Client(t)
		cl.Post("/login", url.Values{"_method": {"GET"}, "_token": {"wrong"}}).Status(419)
	})
	t.Run("_method=DELETE on POST /memories is 405 with no session cookie", func(t *testing.T) {
		cl := a.Client(t)
		r := cl.Request(http.MethodPost, "/memories", strings.NewReader("_method=DELETE"))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		res := cl.Do(r).Status(405)
		if ck := res.Header.Values("Set-Cookie"); len(ck) != 0 {
			t.Errorf("the 405 sets cookies: %v", ck)
		}
	})
	t.Run("a value that is not all letters, the query string and a multipart part are ignored", func(t *testing.T) {
		o := overrideClient(t)
		o.cl.Post(o.uri, url.Values{"_method": {"DEL-ETE"}}).Status(405)
		o.cl.Post(o.uri+"?_method=DELETE", nil).Status(405)
		o.cl.PostMultipart(o.uri, testkit.Part{Name: "_method", Body: []byte("DELETE")}).Status(405)
		if o.deleted(t) {
			t.Error("the memory was soft-deleted")
		}
	})
}
