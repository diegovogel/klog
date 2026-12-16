package web_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/diegovogel/klog/internal/testkit"
	"github.com/diegovogel/klog/internal/web"
)

// overrideClient serves a test-only DELETE row at /mo/{id}, standing in for
// memories.destroy (phase 5): it records the method and redirects to /.
func overrideClient(t *testing.T) (*testkit.Client, *[]string) {
	t.Helper()
	var hits []string
	a := testkit.New(t)
	var srv *web.Server
	row := web.Route{Method: "DELETE", Pattern: "/mo/{id}", Access: web.Public, Body: web.AnyBody, Handle: func(w http.ResponseWriter, rq *web.Request) error {
		hits = append(hits, rq.R.Method)
		return srv.Redirect(w, rq, "/")
	}}
	srv = server(t, a, row)
	return testkit.NewClient(t, a, srv), &hits
}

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
			cl, hits := overrideClient(t)
			cl.Post("/mo/1", url.Values{"_method": {c.method}}).RedirectsTo("/")
			if len(*hits) != 1 || (*hits)[0] != "DELETE" {
				t.Errorf("handler saw %v", *hits)
			}
		})
	}
}

func TestMethodOverride_MethodOverride_TurnsAPOSTIntoPATCHOrPUT(t *testing.T) {
	for _, m := range []string{"PATCH", "PUT"} {
		t.Run("('"+m+"')", func(t *testing.T) {
			cl, _ := overrideClient(t)
			res := cl.Post("/mo/1", url.Values{"_method": {m}}, "Accept", jsonAccept).Status(405)
			expectMessage(t, res, "The "+m+" method is not supported for route mo/1. Supported methods: DELETE.")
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
			cl, hits := overrideClient(t)
			res := cl.Post("/mo/1", c.form, "Accept", jsonAccept).Status(405)
			expectMessage(t, res, "The POST method is not supported for route mo/1. Supported methods: DELETE.")
			if len(*hits) != 0 {
				t.Errorf("handler ran: %v", *hits)
			}
		})
	}
}

func TestMethodOverride_MethodOverride_ReadsMethodFromAJSONBody(t *testing.T) {
	cl, hits := overrideClient(t)
	cl.PostJSON("/mo/1", map[string]string{"_method": " delete "}).RedirectsTo("/")
	if len(*hits) != 1 {
		t.Errorf("handler saw %v", *hits)
	}
}

func TestMethodOverride_MethodOverride_IgnoresMethodAnywhereButAStringFieldOfAUrlencodedOrJSONBody(t *testing.T) {
	for _, c := range []struct {
		name string
		send func(cl *testkit.Client) *testkit.Response
	}{
		{"in the query string", func(cl *testkit.Client) *testkit.Response {
			return cl.Post("/mo/1?_method=DELETE", nil, "Accept", jsonAccept)
		}},
		{"the X-HTTP-Method-Override header", func(cl *testkit.Client) *testkit.Response {
			return cl.Post("/mo/1", nil, "Accept", jsonAccept, "X-HTTP-Method-Override", "DELETE")
		}},
		{"in a multipart body", func(cl *testkit.Client) *testkit.Response {
			body, ct := testkit.Multipart(testkit.Part{Name: "_token", Body: []byte(cl.Token())}, testkit.Part{Name: "_method", Body: []byte("DELETE")})
			r := cl.Request(http.MethodPost, "/mo/1", strings.NewReader(string(body)))
			r.Header.Set("Content-Type", ct)
			r.Header.Set("Accept", jsonAccept)
			return cl.Do(r)
		}},
		{"a JSON value that is not a string", func(cl *testkit.Client) *testkit.Response {
			return cl.PostJSON("/mo/1", map[string][]string{"_method": {"DELETE"}})
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			cl, hits := overrideClient(t)
			c.send(cl).Status(405)
			if len(*hits) != 0 {
				t.Errorf("handler ran: %v", *hits)
			}
		})
	}
}

func TestMethodOverride_MethodOverride_OverridesOnlyAPOST(t *testing.T) {
	cl, _ := overrideClient(t)
	form := url.Values{"_method": {"DELETE"}, "_token": {cl.Token()}}
	r := cl.Request(http.MethodPatch, "/mo/1", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Accept", jsonAccept)
	res := cl.Do(r).Status(405)
	expectMessage(t, res, "The PATCH method is not supported for route mo/1. Supported methods: DELETE.")
}

func TestMethodOverride_MethodOverride_Answers405ToAnOverriddenMethodTheRouteDoesNotHave(t *testing.T) {
	cl, _ := overrideClient(t)
	res := cl.Post("/memories", url.Values{"_method": {"DELETE"}}, "Accept", jsonAccept).Status(405)
	var body struct{ Message string }
	res.JSON(&body)
	if !strings.HasPrefix(body.Message, "The DELETE method is not supported for route memories.") {
		t.Errorf("message %q", body.Message)
	}
}

func TestMethodOverride_MethodOverride_CannotSkipTheCSRFTokenWithMethodGET(t *testing.T) {
	cl, _ := overrideClient(t)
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
		cl, hits := overrideClient(t)
		cl.Post("/mo/1", url.Values{"_method": {"DEL-ETE"}}).Status(405)
		cl.Post("/mo/1?_method=DELETE", nil).Status(405)
		cl.PostMultipart("/mo/1", testkit.Part{Name: "_method", Body: []byte("DELETE")}).Status(405)
		if len(*hits) != 0 {
			t.Errorf("handler ran: %v", *hits)
		}
	})
}
