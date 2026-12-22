package clippings

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// goldenString is a golden string (go/tools/golden/php/lib.php): a JSON
// string, or {"b64": ...} for bytes that are not UTF-8.
type goldenString string

func (g *goldenString) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '"' {
		return json.Unmarshal(b, (*string)(g))
	}
	var o struct{ B64 string }
	if err := json.Unmarshal(b, &o); err != nil {
		return err
	}
	raw, err := base64.StdEncoding.DecodeString(o.B64)
	*g = goldenString(raw)
	return err
}

// What the browser is given for a stored URL, or why it is given nothing, is
// what ScreenshotService and its library give and say.
func TestBrowserURL_AsPHP(t *testing.T) {
	var g struct {
		Data struct {
			Cases []struct {
				URL   goldenString
				Opens *goldenString
				Error goldenString
			}
		}
	}
	b, err := os.ReadFile(filepath.Join("..", "..", "testdata", "golden", "php_url.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	opened, failed := 0, 0
	for _, c := range g.Data.Cases {
		got, err := browserURL(string(c.URL))
		switch {
		case c.Opens != nil && err == nil && got == string(*c.Opens):
			opened++
			continue
		case c.Opens == nil && err != nil && err.Error() == string(c.Error):
			continue
		}
		t.Errorf("browserURL(%q) = %q, %v", c.URL, got, err)
		if failed++; failed == 30 {
			t.Fatal("too many differences")
		}
	}
	if opened < 200 || len(g.Data.Cases)-opened < 200 {
		t.Errorf("%d of %d cases open", opened, len(g.Data.Cases))
	}
}
