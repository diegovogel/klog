package mail

import (
	"bytes"
	"compress/flate"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
)

// gstr is a golden string (go/tools/golden/php/lib.php): a JSON string,
// {"b64": ...} for bytes that are not UTF-8, or {"deflate": ...} for a long
// one.
type gstr struct{ s string }

func (g *gstr) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '"' {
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

// loadGolden decodes testdata/golden/name into data, refusing unknown
// fields.
func loadGolden(t testing.TB, name string, data any) {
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
	dec.DisallowUnknownFields()
	if err := dec.Decode(&g); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if g.Meta.LCCtype != "C" || g.Meta.PHPVersion == "" || len(g.Meta.Sources) == 0 {
		t.Fatalf("%s: incomplete meta block %+v", name, g.Meta)
	}
}
