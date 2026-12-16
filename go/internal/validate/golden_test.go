package validate

import (
	"bytes"
	"compress/flate"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

// gstr is a golden string (go/tools/golden/php/lib.php): a JSON string,
// {"b64": ...} for bytes that are not UTF-8, or null.
type gstr struct {
	s    string
	null bool
}

func (g *gstr) UnmarshalJSON(b []byte) error {
	switch {
	case bytes.Equal(b, []byte("null")):
		*g = gstr{null: true}
		return nil
	case len(b) > 0 && b[0] == '"':
		return json.Unmarshal(b, &g.s)
	}
	var o struct {
		B64     *string `json:"b64"`
		Deflate *string `json:"deflate"`
		Len     int     `json:"len"`
		SHA256  string  `json:"sha256"`
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&o); err != nil {
		return err
	}
	switch {
	case o.B64 != nil:
		raw, err := base64.StdEncoding.DecodeString(*o.B64)
		g.s = string(raw)
		return err
	case o.Deflate != nil:
		packed, err := base64.StdEncoding.DecodeString(*o.Deflate)
		if err != nil {
			return err
		}
		raw, err := io.ReadAll(flate.NewReader(bytes.NewReader(packed)))
		if err != nil {
			return err
		}
		sum := sha256.Sum256(raw)
		if len(raw) != o.Len || hex.EncodeToString(sum[:]) != o.SHA256 {
			return fmt.Errorf("deflated string does not match its length and hash")
		}
		g.s = string(raw)
		return nil
	}
	return fmt.Errorf("unknown golden string %s", b)
}

type goldenMeta struct {
	Generator   string            `json:"generator"`
	Script      string            `json:"script"`
	PHPVersion  string            `json:"php_version"`
	PCREVersion string            `json:"pcre_version"`
	LCCtype     string            `json:"lc_ctype"`
	Packages    map[string]string `json:"packages"`
	Sources     map[string]string `json:"sources"`
}

func loadGolden(t testing.TB, name string, data any) { decodeGolden(t, name, data, true) }

// loadGoldenLoose reads only the fields data names, for fuzz seeds.
func loadGoldenLoose(t testing.TB, name string, data any) { decodeGolden(t, name, data, false) }

func decodeGolden(t testing.TB, name string, data any, strict bool) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "testdata", "golden", name))
	if err != nil {
		t.Fatal(err)
	}
	var g struct {
		Meta goldenMeta `json:"meta"`
		Data any        `json:"data"`
	}
	g.Data = data
	dec := json.NewDecoder(bytes.NewReader(raw))
	if strict {
		dec.DisallowUnknownFields()
	}
	if err := dec.Decode(&g); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if g.Meta.LCCtype != "C" || g.Meta.PHPVersion == "" || len(g.Meta.Sources) == 0 {
		t.Fatalf("%s: incomplete meta block %+v", name, g.Meta)
	}
}

// pairsFromGolden reads the golden pair form (the PHP scripts' *_pairs):
// a string, null, a bool, {"number": text[, "float": true]}, nested pairs,
// or {"file": {...}}.
func pairsFromGolden(t testing.TB, raw json.RawMessage) Input {
	t.Helper()
	var pairs [][2]json.RawMessage
	if err := json.Unmarshal(raw, &pairs); err != nil {
		t.Fatalf("pairs %s: %v", raw, err)
	}
	var in Input
	for _, p := range pairs {
		var k gstr
		if err := json.Unmarshal(p[0], &k); err != nil {
			t.Fatal(err)
		}
		in.Set(k.s, valueFromGolden(t, p[1]))
	}
	return in
}

type goldenFile struct {
	ClientName gstr   `json:"client_name"`
	ClientType gstr   `json:"client_type"`
	Size       int64  `json:"size"`
	Error      int    `json:"error"`
	Type       string `json:"type"`
}

func valueFromGolden(t testing.TB, raw json.RawMessage) Value {
	t.Helper()
	raw = bytes.TrimSpace(raw)
	switch raw[0] {
	case 'n':
		return Value{}
	case 't', 'f':
		return Value{Kind: KindBool, Bool: raw[0] == 't'}
	case '[':
		return MapValue(pairsFromGolden(t, raw))
	case '"':
		var s gstr
		if err := json.Unmarshal(raw, &s); err != nil {
			t.Fatal(err)
		}
		return StringValue(s.s)
	}
	var o struct {
		Number *string     `json:"number"`
		Float  bool        `json:"float"`
		File   *goldenFile `json:"file"`
	}
	if err := json.Unmarshal(raw, &o); err != nil {
		t.Fatal(err)
	}
	switch {
	case o.Number != nil:
		return Value{Kind: KindNumber, Str: *o.Number}
	case o.File != nil:
		f := &UploadedFile{ClientName: o.File.ClientName.s, ClientType: o.File.ClientType.s, Size: o.File.Size, Type: o.File.Type}
		if o.File.Error != 0 {
			f.Err = fmt.Errorf("upload error %d", o.File.Error)
		}
		return Value{Kind: KindFile, File: f}
	}
	var s gstr
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	return StringValue(s.s)
}

// phpView is an Input as the golden writes it, so the two compare with
// reflect.DeepEqual after a JSON round trip.
func phpView(in Input) any {
	out := []any{}
	for _, e := range in.Entries() {
		out = append(out, []any{goldenString(e.Key), phpValueView(e.Value)})
	}
	return out
}

func phpValueView(v Value) any {
	switch v.Kind {
	case KindString:
		return goldenString(v.Str)
	case KindBool:
		return v.Bool
	case KindNumber:
		n := parseNumber(v.Str)
		if n.isInt {
			return map[string]any{"number": n.String()}
		}
		return map[string]any{"number": n.String(), "float": true}
	case KindMap:
		return phpView(*v.Map)
	case KindFile:
		code := 0
		if v.File.Err != nil {
			code = -1
		}
		return map[string]any{"file": map[string]any{"client_name": goldenString(v.File.ClientName),
			"client_type": goldenString(v.File.ClientType), "size": v.File.Size, "error": code}}
	}
	return nil
}

func goldenString(s string) any {
	if utf8.ValidString(s) {
		return s
	}
	return map[string]any{"b64": base64.StdEncoding.EncodeToString([]byte(s))}
}

// sameAsGolden compares an Input with golden pairs. A file's PHP error code
// is compared only as zero or not.
func sameAsGolden(t testing.TB, got Input, want json.RawMessage) (string, string, bool) {
	t.Helper()
	g, _ := json.Marshal(phpView(got))
	var gv, wv any
	_ = json.Unmarshal(g, &gv)
	if err := json.Unmarshal(want, &wv); err != nil {
		t.Fatal(err)
	}
	wv = normalizeGolden(t, wv)
	return string(g), string(want), reflect.DeepEqual(gv, wv)
}

// normalizeGolden expands long (deflated) golden strings, so they compare
// with goldenString's form, and reduces a file's PHP error code to zero or
// not.
func normalizeGolden(t testing.TB, v any) any {
	switch x := v.(type) {
	case []any:
		for i, e := range x {
			x[i] = normalizeGolden(t, e)
		}
	case map[string]any:
		if _, ok := x["deflate"]; ok {
			raw, _ := json.Marshal(x)
			var s gstr
			if err := json.Unmarshal(raw, &s); err != nil {
				t.Fatal(err)
			}
			return goldenString(s.s)
		}
		if f, ok := x["file"].(map[string]any); ok {
			if code, ok := f["error"].(float64); ok && code != 0 {
				f["error"] = float64(-1)
			}
			delete(f, "type")
		}
		for k, e := range x {
			x[k] = normalizeGolden(t, e)
		}
	}
	return v
}

func TestTrim_SameAsPHP(t *testing.T) {
	var g struct {
		StrTrim []struct {
			In  gstr `json:"in"`
			Out gstr `json:"out"`
		} `json:"str_trim"`
		Middleware []struct {
			JSON bool            `json:"json"`
			In   json.RawMessage `json:"in"`
			Out  json.RawMessage `json:"out"`
		} `json:"middleware"`
	}
	loadGolden(t, "trim.json", &g)
	if len(g.StrTrim) < 100 || len(g.Middleware) == 0 {
		t.Fatalf("golden too small: %d, %d", len(g.StrTrim), len(g.Middleware))
	}
	for _, c := range g.StrTrim {
		if got := Trim(c.In.s); got != c.Out.s {
			t.Errorf("Trim(%q) = %q, PHP %q", c.In.s, got, c.Out.s)
		}
	}
	for i, c := range g.Middleware {
		in := pairsFromGolden(t, c.In)
		if got, want, ok := sameAsGolden(t, Clean(in), c.Out); !ok {
			t.Errorf("middleware case %d:\n got %s\nwant %s", i, got, want)
		}
	}
}

// requestAll is $request->all() for a raw request, put together from the
// package's parts the way Laravel and PHP do (the web package does the same
// for real requests): PHP parses a form or multipart body of a POST, and,
// through Symfony's request_parse_body, of a PUT, PATCH or DELETE; Laravel
// reads a JSON body instead when the type says JSON; GET and HEAD read only
// the query; TrimStrings and ConvertEmptyStringsToNull clean both bags;
// input() is the body with the query under it, and files merge last.
func requestAll(t testing.TB, method, query, contentType string, body []byte) (Input, bool) {
	t.Helper()
	q, qerr := ParseQuery(query, DefaultLimits)
	tooMany := qerr != nil
	var bodyIn, files Input
	if strings.Contains(contentType, "/json") || strings.Contains(contentType, "+json") {
		bodyIn = ParseJSON(body)
	} else if method != "GET" && method != "HEAD" {
		mediaType := strings.ToLower(contentType)
		if i := strings.IndexAny(mediaType, ";, "); i >= 0 {
			mediaType = mediaType[:i]
		}
		switch mediaType {
		case "application/x-www-form-urlencoded":
			var err error
			bodyIn, err = ParseForm(body, DefaultLimits)
			tooMany = tooMany || err != nil
		case "multipart/form-data":
			_, params, err := mime.ParseMediaType(contentType)
			if err != nil {
				t.Fatal(err)
			}
			b := NewBuilder(DefaultLimits)
			r := multipart.NewReader(bytes.NewReader(body), params["boundary"])
			for {
				p, err := r.NextRawPart()
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				_, disp, _ := mime.ParseMediaType(p.Header.Get("Content-Disposition"))
				data, _ := io.ReadAll(p)
				fileName, isFile := disp["filename"]
				if !isFile {
					if b.AddField(disp["name"], string(data)) != nil {
						tooMany = true
					}
					continue
				}
				f := &UploadedFile{Field: disp["name"], ClientName: fileName, ClientType: p.Header.Get("Content-Type"), Size: int64(len(data))}
				// The golden's php -S runs with upload_max_filesize=2M.
				if f.Size > 2<<20 {
					f.Err, f.Size = errors.New("over upload_max_filesize"), 0
				}
				_ = b.AddFile(disp["name"], f)
			}
			bodyIn, files = b.Fields(), b.Files()
		}
	}
	if method == "GET" || method == "HEAD" {
		if !strings.Contains(contentType, "/json") && !strings.Contains(contentType, "+json") {
			bodyIn = Input{}
		}
	}
	cleaned := Clean(bodyIn)
	return MergeFiles(cleaned.MergeUnder(Clean(q)), files), tooMany
}

func TestInputShape_SameAsPHP(t *testing.T) {
	var g struct {
		Cases []struct {
			Name         string          `json:"name"`
			Kind         string          `json:"kind"`
			Method       string          `json:"method"`
			Query        gstr            `json:"query"`
			Raw          gstr            `json:"raw"`
			ContentType  string          `json:"content_type"`
			MaxInputVars int             `json:"max_input_vars"`
			All          json.RawMessage `json:"all"`
			AllDepth     int             `json:"all_depth"`
			TooMany      bool            `json:"too_many"`
		} `json:"cases"`
	}
	loadGolden(t, "input_shape.json", &g)
	if len(g.Cases) < 50 {
		t.Fatalf("golden too small: %d cases", len(g.Cases))
	}
	compared := 0
	for _, c := range g.Cases {
		if c.MaxInputVars != DefaultLimits.MaxFields {
			t.Fatalf("%s: golden max_input_vars %d", c.Name, c.MaxInputVars)
		}
		var body []byte
		if c.Kind != "query" {
			body = []byte(c.Raw.s)
		}
		got, tooMany := requestAll(t, c.Method, c.Query.s, c.ContentType, body)
		if tooMany != c.TooMany {
			t.Errorf("%s: too many fields %v, PHP %v", c.Name, tooMany, c.TooMany)
		}
		if d := depth(got); d != c.AllDepth {
			t.Errorf("%s: nested %d deep, PHP %d", c.Name, d, c.AllDepth)
		}
		if bytes.Equal(bytes.TrimSpace(c.All), []byte("null")) {
			continue
		}
		compared++
		if gotJSON, want, ok := sameAsGolden(t, got, c.All); !ok {
			t.Errorf("%s:\n got %.600s\nwant %.600s", c.Name, gotJSON, want)
		}
	}
	t.Logf("%d of %d cases compared in full", compared, len(g.Cases))
}

// depth is how deeply in nests, counting in itself, as the golden's
// all_depth does.
func depth(in Input) int {
	d := 0
	for _, e := range in.Entries() {
		if e.Value.Kind == KindMap {
			d = max(d, depth(*e.Value.Map))
		}
	}
	return d + 1
}
