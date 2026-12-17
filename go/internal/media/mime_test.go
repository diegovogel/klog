package media

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

// gstr is a golden string (go/tools/golden/php/lib.php): a JSON string or
// {"b64": ...} for bytes that are not UTF-8. mimetypes.json has no null or
// deflated strings where gstr is used.
type gstr string

func (g *gstr) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '"' {
		return json.Unmarshal(b, (*string)(g))
	}
	var o struct {
		B64 string `json:"b64"`
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&o); err != nil {
		return err
	}
	raw, err := base64.StdEncoding.DecodeString(o.B64)
	*g = gstr(raw)
	return err
}

// mimeGolden is testdata/golden/mimetypes.json (tools/golden/php/mimetypes.php).
type mimeGolden struct {
	Table []struct {
		Name, Value, Label string
		MediaType          string `json:"media_type"`
		Extensions         []string
		Extension          string
	}
	AcceptedValues    []string        `json:"accepted_values"`
	AcceptAttribute   string          `json:"accept_attribute"`
	LabelsByMediaType json.RawMessage `json:"labels_by_media_type"`
	Probes            []string
	Normalize         [][2]string
	Resolve           [][3]*string
	NeedsOptimization []needsRow `json:"needs_optimization"`
	Extensions        [][2]*string
	Samples           []struct {
		Name             string
		Bytes            gstr
		ClientName       string  `json:"client_name"`
		ClientType       *string `json:"client_type"`
		Finfo            string
		Detected         string
		GuessedExtension *string `json:"guessed_extension"`
		PassesRule       bool    `json:"passes_rule"`
		Stored           *struct {
			MimeType         string `json:"mime_type"`
			Type             string
			ProcessingStatus string `json:"processing_status"`
			Order            int
			OriginalFilename gstr `json:"original_filename"`
			Size             int
			Path             string
		}
		StoreError *string `json:"store_error"`
	}
	Sniff []struct {
		Name  string
		Bytes gstr
		Finfo string
	}
	ID3Reach []struct {
		TagSize int `json:"tag_size"`
		Finfo   string
	} `json:"id3_reach"`
	ID3Nesting []struct {
		N           int
		Finfo       json.RawMessage
		GetMimeType json.RawMessage `json:"get_mime_type"`
	} `json:"id3_nesting"`
	Realistic []struct {
		Kind   string
		Count  int
		SHA256 string `json:"sha256"`
		Finfo  string
		Others []realisticOther
	}
}

// realisticOther is a realistic row's [index, finfo] for a file whose
// answer is not the kind's usual one.
type realisticOther struct {
	Index int
	Finfo string
}

func (o *realisticOther) UnmarshalJSON(b []byte) error {
	return json.Unmarshal(b, &[]any{&o.Index, &o.Finfo})
}

// needsRow is a needs_optimization row, [mime, bool].
type needsRow struct {
	Mime  string
	Needs bool
}

func (n *needsRow) UnmarshalJSON(b []byte) error {
	return json.Unmarshal(b, &[]any{&n.Mime, &n.Needs})
}

func loadMimeGolden(t testing.TB) mimeGolden {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "testdata", "golden", "mimetypes.json"))
	if err != nil {
		t.Fatal(err)
	}
	var g struct {
		Meta json.RawMessage `json:"meta"`
		Data json.RawMessage `json:"data"`
	}
	var meta struct {
		PHPVersion string            `json:"php_version"`
		LCCtype    string            `json:"lc_ctype"`
		Sources    map[string]string `json:"sources"`
	}
	var data mimeGolden
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatalf("mimetypes.json: %v", err)
	}
	if err := json.Unmarshal(g.Meta, &meta); err != nil || meta.LCCtype != "C" || meta.PHPVersion == "" || len(meta.Sources) == 0 {
		t.Fatalf("mimetypes.json: incomplete meta block %+v, %v", meta, err)
	}
	dec := json.NewDecoder(bytes.NewReader(g.Data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&data); err != nil {
		t.Fatalf("mimetypes.json: %v", err)
	}
	return data
}

// TestMimeTypes_Golden: the enum table, accepted values, accept attribute,
// labels, normalize, resolve, needs optimization and guess extension, each
// against PHP's answer for every probe (and every probe pair).
func TestMimeTypes_Golden(t *testing.T) {
	g := loadMimeGolden(t)

	got := Types()
	if len(got) != len(g.Table) {
		t.Fatalf("%d types, golden has %d", len(got), len(g.Table))
	}
	for i, want := range g.Table {
		m := got[i]
		if m.Name != want.Name || m.Value != want.Value || m.Label != want.Label || string(m.MediaType) != want.MediaType ||
			!slices.Equal(m.Extensions, want.Extensions) || m.Extension() != want.Extension {
			t.Errorf("case %d: got %+v (extension %q), want %+v", i, m, m.Extension(), want)
		}
	}
	if av := AcceptedValues(); !slices.Equal(av, g.AcceptedValues) {
		t.Errorf("AcceptedValues = %q\nwant %q", av, g.AcceptedValues)
	}
	if aa := AcceptAttribute(); aa != g.AcceptAttribute {
		t.Errorf("AcceptAttribute = %q, want %q", aa, g.AcceptAttribute)
	}
	if lb, want := LabelsByMediaType(), orderedLabels(t, g.LabelsByMediaType); !reflect.DeepEqual(lb, want) {
		t.Errorf("LabelsByMediaType = %+v, want %+v", lb, want)
	}

	values := map[string]bool{}
	for _, m := range g.Table {
		values[m.Value] = true
	}
	for _, p := range g.Probes {
		m, ok := Lookup(p)
		if ok != values[p] || (ok && m.Value != p) {
			t.Errorf("Lookup(%q) = %+v, %v; tryFrom finds it: %v", p, m, ok, values[p])
		}
	}
	for _, row := range g.Normalize {
		if n := Normalize(row[0]); n != row[1] {
			t.Errorf("Normalize(%q) = %q, want %q", row[0], n, row[1])
		}
	}
	if len(g.Resolve) != len(g.Probes)*len(g.Probes) {
		t.Fatalf("%d resolve rows for %d probes", len(g.Resolve), len(g.Probes))
	}
	bad := 0
	for _, row := range g.Resolve {
		m, ok := Resolve(*row[0], *row[1])
		want := row[2]
		if ok != (want != nil) || (ok && m.Value != *want) {
			if bad++; bad <= 10 {
				t.Errorf("Resolve(%q, %q) = %q, %v; want %v", *row[0], *row[1], m.Value, ok, deref(want))
			}
		}
	}
	for _, row := range g.NeedsOptimization {
		if n := NeedsOptimization(row.Mime); n != row.Needs {
			t.Errorf("NeedsOptimization(%q) = %v, want %v", row.Mime, n, row.Needs)
		}
	}
	for _, row := range g.Extensions {
		if e := GuessExtension(*row[0]); e != deref(row[1]) {
			t.Errorf("GuessExtension(%q) = %q, want %q", *row[0], e, deref(row[1]))
		}
	}
}

// TestTypes_ReturnsCopies: callers cannot change the table.
func TestTypes_ReturnsCopies(t *testing.T) {
	ts := Types()
	ts[0].Extensions[0] = "exe"
	ts[0].Value = "x"
	m, _ := Lookup("image/jpeg")
	m.Extensions[0] = "exe"
	if again := Types(); again[0].Value != "image/jpeg" || again[0].Extensions[0] != "jpg" {
		t.Fatalf("the table changed: %+v", again[0])
	}
}

// orderedLabels reads labels_by_media_type keeping the object's key order.
func orderedLabels(t *testing.T, raw json.RawMessage) []TypeLabels {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	var out []TypeLabels
	if _, err := dec.Token(); err != nil {
		t.Fatal(err)
	}
	for dec.More() {
		k, err := dec.Token()
		if err != nil {
			t.Fatal(err)
		}
		var labels []string
		if err := dec.Decode(&labels); err != nil {
			t.Fatal(err)
		}
		out = append(out, TypeLabels{Type: fmt.Sprint(k), Labels: labels})
	}
	return out
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
