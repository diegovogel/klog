package web_test

import (
	"bytes"
	"compress/flate"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/diegovogel/klog/internal/config"
	"github.com/diegovogel/klog/internal/testkit"
	"github.com/diegovogel/klog/internal/validate"
	"github.com/diegovogel/klog/internal/web"
)

// TestInput_PHPArrayShape sends every case of input_shape.json through the
// server and compares the input a handler gets with Laravel's
// $request->all() (2.4, 13.6). internal/validate holds the parsers to the
// same golden; this holds the server's choice of parser (by method and
// Content-Type), the query merge and the file parts to it.
func TestInput_PHPArrayShape(t *testing.T) {
	var g struct {
		Cases []struct {
			Name        string          `json:"name"`
			Kind        string          `json:"kind"`
			Method      string          `json:"method"`
			Query       json.RawMessage `json:"query"`
			Raw         json.RawMessage `json:"raw"`
			ContentType string          `json:"content_type"`
			All         json.RawMessage `json:"all"`
		} `json:"cases"`
	}
	golden(t, "input_shape.json", &g)
	if len(g.Cases) < 100 {
		t.Fatalf("golden too small: %d cases", len(g.Cases))
	}

	// The golden's php -S runs with upload_max_filesize=2M.
	a := testkit.New(t, testkit.WithConfig(func(c *config.Config) { c.Uploads.PartMaxSize = 2 << 20 }))
	var got validate.Input
	record := func(w http.ResponseWriter, rq *web.Request) error {
		got = rq.Input.Clone()
		_, err := w.Write([]byte("ok"))
		return err
	}
	var rows []web.Route
	for _, m := range []string{"GET", "POST", "PUT", "PATCH", "DELETE"} {
		body := web.AnyBody
		if m == "GET" {
			body = web.NoBody
		}
		rows = append(rows, web.Route{Method: m, Pattern: "/shape", Access: web.Public, Body: body, Handle: record})
	}
	cl := client(t, a, rows...)
	token := cl.Token()

	compared := 0
	for _, c := range g.Cases {
		if bytes.Equal(bytes.TrimSpace(c.All), []byte("null")) {
			continue
		}
		var body []byte
		if c.Kind != "query" {
			body = []byte(goldenText(t, c.Raw))
		}
		r := cl.Request(c.Method, "/shape", bytes.NewReader(body))
		if q := goldenText(t, c.Query); q != "" {
			r.URL.RawQuery = q
			r.RequestURI = "/shape?" + q
		}
		if c.ContentType != "" {
			r.Header.Set("Content-Type", c.ContentType)
		}
		r.Header.Set("X-CSRF-TOKEN", token)
		got = validate.Input{}
		res := cl.Do(r)
		if strings.Contains(string(c.All), `["_token",`) {
			// The case's own _token is checked before X-CSRF-TOKEN
			// (VerifyCsrfToken::getTokenFromRequest) and is not this
			// session's: 419 on both apps, before any handler.
			if res.Code != 419 {
				t.Errorf("%s: status %d, want 419", c.Name, res.Code)
			}
			continue
		}
		if res.Code != http.StatusOK {
			t.Errorf("%s: status %d", c.Name, res.Code)
			continue
		}
		var want any
		if err := json.Unmarshal(c.All, &want); err != nil {
			t.Fatal(err)
		}
		if diff := sameShape(t, inputView(got), goldenView(t, want), ""); diff != "" {
			t.Errorf("%s: %s", c.Name, diff)
		}
		compared++
	}
	t.Logf("%d of %d cases compared", compared, len(g.Cases))
}

// number is a number as both sides can state it: PHP prints floats with
// precision 14 in the golden, so values compare within that.
type number struct {
	v     float64
	float bool
}

type file struct {
	name, typ string
	size      int64
	failed    bool
}

func inputView(in validate.Input) []any {
	out := []any{}
	for _, e := range in.Entries() {
		out = append(out, [2]any{e.Key, valueView(e.Value)})
	}
	return out
}

func valueView(v validate.Value) any {
	switch v.Kind {
	case validate.KindString:
		return v.Str
	case validate.KindBool:
		return v.Bool
	case validate.KindNumber:
		f, _ := strconv.ParseFloat(v.Str, 64)
		_, intErr := strconv.ParseInt(v.Str, 10, 64)
		return number{v: f, float: intErr != nil}
	case validate.KindMap:
		return inputView(*v.Map)
	case validate.KindFile:
		return file{name: v.File.ClientName, typ: v.File.ClientType, size: v.File.Size, failed: v.File.Err != nil}
	}
	return nil
}

// goldenView reads the golden's pair format into inputView's form.
func goldenView(t *testing.T, v any) any {
	switch x := v.(type) {
	case []any:
		out := []any{}
		for _, e := range x {
			pair := e.([]any)
			out = append(out, [2]any{goldenString(t, pair[0]), goldenView(t, pair[1])})
		}
		return out
	case map[string]any:
		if n, ok := x["number"].(string); ok {
			f, _ := strconv.ParseFloat(n, 64)
			return number{v: f, float: x["float"] == true}
		}
		if f, ok := x["file"].(map[string]any); ok {
			code, _ := f["error"].(float64)
			size, _ := f["size"].(float64)
			return file{name: goldenString(t, f["client_name"]), typ: goldenString(t, f["client_type"]), size: int64(size), failed: code != 0}
		}
		return goldenString(t, x)
	}
	return v
}

// goldenString is a golden string: plain, {"b64"} or {"deflate"}.
func goldenString(t *testing.T, v any) string {
	t.Helper()
	switch x := v.(type) {
	case string:
		return x
	case map[string]any:
		if s, ok := x["b64"].(string); ok {
			b, err := base64.StdEncoding.DecodeString(s)
			if err != nil {
				t.Fatal(err)
			}
			return string(b)
		}
		if s, ok := x["deflate"].(string); ok {
			packed, err := base64.StdEncoding.DecodeString(s)
			if err != nil {
				t.Fatal(err)
			}
			b, err := io.ReadAll(flate.NewReader(bytes.NewReader(packed)))
			if err != nil {
				t.Fatal(err)
			}
			return string(b)
		}
	}
	t.Fatalf("not a golden string: %v", v)
	return ""
}

func goldenText(t *testing.T, raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	return goldenString(t, v)
}

// sameShape reports the first difference between got and want, or "".
func sameShape(t *testing.T, got, want any, at string) string {
	switch w := want.(type) {
	case []any:
		g, ok := got.([]any)
		if !ok {
			return fmt.Sprintf("%s: got %v, want an array", at, got)
		}
		if len(g) != len(w) {
			return fmt.Sprintf("%s: %d entries, want %d (got %v)", at, len(g), len(w), keysOf(g))
		}
		for i := range w {
			gp, wp := g[i].([2]any), w[i].([2]any)
			if gp[0] != wp[0] {
				return fmt.Sprintf("%s: entry %d is %q, want %q", at, i, gp[0], wp[0])
			}
			if d := sameShape(t, gp[1], wp[1], at+"."+wp[0].(string)); d != "" {
				return d
			}
		}
		return ""
	case number:
		g, ok := got.(number)
		if !ok || g.float != w.float || math.Abs(g.v-w.v) > 1e-13*math.Max(1, math.Abs(w.v)) {
			return fmt.Sprintf("%s: got %v, want %v", at, got, w)
		}
		return ""
	}
	if got != want {
		return fmt.Sprintf("%s: got %#v, want %#v", at, got, want)
	}
	return ""
}

func keysOf(pairs []any) string {
	var ks []string
	for _, p := range pairs {
		ks = append(ks, fmt.Sprint(p.([2]any)[0]))
	}
	return strings.Join(ks, ",")
}
