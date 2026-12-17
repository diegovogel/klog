package memories_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// loadGolden decodes the data block of testdata/golden/name into data,
// refusing fields data does not name.
func loadGolden(t testing.TB, name string, data any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "testdata", "golden", name))
	if err != nil {
		t.Fatal(err)
	}
	var g struct {
		Meta struct {
			Generator   string            `json:"generator"`
			Script      string            `json:"script"`
			PHPVersion  string            `json:"php_version"`
			PCREVersion string            `json:"pcre_version"`
			LCCtype     string            `json:"lc_ctype"`
			Packages    map[string]string `json:"packages"`
			Sources     map[string]string `json:"sources"`
		} `json:"meta"`
		Data any `json:"data"`
	}
	g.Data = data
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&g); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if g.Meta.LCCtype != "C" || g.Meta.PHPVersion == "" || len(g.Meta.Sources) == 0 {
		t.Fatalf("%s: incomplete meta block %+v", name, g.Meta)
	}
}

// gstr is a golden string (lib.php): a JSON string, or {"b64": ...} for
// bytes that are not UTF-8.
type gstr string

func (g *gstr) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '"' {
		return json.Unmarshal(b, (*string)(g))
	}
	var o struct {
		B64 *string `json:"b64"`
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&o); err != nil {
		return err
	}
	if o.B64 == nil {
		return fmt.Errorf("unknown golden string %s", b)
	}
	raw, err := base64.StdEncoding.DecodeString(*o.B64)
	*g = gstr(raw)
	return err
}
