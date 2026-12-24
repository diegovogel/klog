package sanitize

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

type entitiesGolden struct {
	Numeric struct {
		Dec [][2]int64 `json:"dec"`
		Hex [][2]int64 `json:"hex"`
	} `json:"numeric"`
	Named           [][2]string `json:"named"`
	NamedNotDecoded []string    `json:"named_not_decoded"`
	DecodeCases     [][2]gstr   `json:"decode_cases"`
	SpecialChars    [][3]gstr   `json:"specialchars_cases"`
	TrimCases       [][2]gstr   `json:"trim_cases"`
	Lower           struct {
		Map       [][2]any    `json:"map"`
		Cased     [][2]rune   `json:"cased"`
		Ignorable [][2]rune   `json:"ignorable"`
		Cases     [][2]string `json:"cases"`
	} `json:"lower"`
}

func loadEntities(t *testing.T) entitiesGolden {
	t.Helper()
	var g entitiesGolden
	loadGolden(t, "entities.json", &g)
	return g
}

func inInt64Ranges(n int64, ranges [][2]int64) bool {
	for _, r := range ranges {
		if n >= r[0] && n <= r[1] {
			return true
		}
	}
	return false
}

// Every numeric reference up to past U+10FFFF, in both forms.
func TestHTMLEntityDecode_GoldenNumeric(t *testing.T) {
	t.Parallel()
	g := loadEntities(t)
	bad := 0
	for n := int64(0); n <= 0x110010; n++ {
		for _, f := range []struct {
			ref    string
			ranges [][2]int64
		}{{fmt.Sprintf("&#%d;", n), g.Numeric.Dec}, {fmt.Sprintf("&#x%x;", n), g.Numeric.Hex}} {
			want := f.ref
			if inInt64Ranges(n, f.ranges) {
				want = string(rune(n))
			}
			if got := HTMLEntityDecode(f.ref); got != want {
				bad++
				if bad <= 10 {
					t.Errorf("%s: got %q, want %q", f.ref, got, want)
				}
			}
		}
	}
	if bad > 10 {
		t.Errorf("%d numeric references differ", bad)
	}
}

// tables.go must be what gen_tables.go makes of the current golden.
func TestEntityTable_MatchesGolden(t *testing.T) {
	g := loadEntities(t)
	if len(g.NamedNotDecoded) > 0 {
		t.Errorf("PHP does not decode %v; the table has no such rows", g.NamedNotDecoded)
	}
	if len(g.Named) != len(entityTable) {
		t.Errorf("golden has %d names, tables.go %d: run go generate ./internal/sanitize", len(g.Named), len(entityTable))
	}
	for _, e := range g.Named {
		if entityTable[e[0]] != e[1] {
			t.Errorf("&%s;: tables.go has %q, PHP decodes %q", e[0], entityTable[e[0]], e[1])
		}
		ref := "&" + e[0] + ";"
		if got := HTMLEntityDecode(ref); got != e[1] {
			t.Errorf("%s: got %q, want %q", ref, got, e[1])
		}
		if got := HTMLEntityDecode("&" + e[0] + " x"); got != "&"+e[0]+" x" {
			t.Errorf("&%s without its semicolon decoded to %q", e[0], got)
		}
	}
}

func TestHTMLEntityDecode_Golden(t *testing.T) {
	g := loadEntities(t)
	m := &mismatches{t: t, label: "html_entity_decode"}
	for i, c := range g.DecodeCases {
		m.check(fmt.Sprint(i), c[0].s, HTMLEntityDecode(c[0].s), c[1].s)
	}
	m.done()
	if len(g.DecodeCases) < 1000 {
		t.Errorf("only %d decode cases", len(g.DecodeCases))
	}
}

func TestHTMLSpecialCharsAndEscape_Golden(t *testing.T) {
	g := loadEntities(t)
	special := &mismatches{t: t, label: "htmlspecialchars"}
	escape := &mismatches{t: t, label: "e()"}
	for i, c := range g.SpecialChars {
		special.check(fmt.Sprint(i), c[0].s, HTMLSpecialChars(c[0].s), c[1].s)
		escape.check(fmt.Sprint(i), c[0].s, Escape(c[0].s).String(), c[2].s)
	}
	special.done()
	escape.done()
}

func TestTrim_Golden(t *testing.T) {
	g := loadEntities(t)
	m := &mismatches{t: t, label: "trim"}
	for i, c := range g.TrimCases {
		m.check(fmt.Sprint(i), c[0].s, Trim(c[0].s), c[1].s)
	}
	m.done()
}

func TestMBStrToLower_Golden(t *testing.T) {
	t.Parallel()
	g := loadEntities(t)
	if len(g.Lower.Map) != len(lowerMap) {
		t.Errorf("golden maps %d code points, tables.go %d: run go generate ./internal/sanitize", len(g.Lower.Map), len(lowerMap))
	}
	for _, e := range g.Lower.Map {
		cp, want := rune(e[0].(float64)), e[1].(string)
		if lowerMap[cp] != want {
			t.Errorf("U+%04X: tables.go has %q, PHP %q", cp, lowerMap[cp], want)
		}
	}
	if fmt.Sprint(g.Lower.Cased) != fmt.Sprint(casedRanges) || fmt.Sprint(g.Lower.Ignorable) != fmt.Sprint(ignorableRanges) {
		t.Error("the case sets in tables.go differ from the golden: run go generate ./internal/sanitize")
	}
	// Every code point on its own, then the seeded strings around U+03A3.
	bad := 0
	for cp := rune(0); cp <= utf8.MaxRune; cp++ {
		if !utf8.ValidRune(cp) {
			continue
		}
		want := string(cp)
		if l, ok := lowerMap[cp]; ok {
			want = l
		}
		if got := MBStrToLower(string(cp)); got != want {
			bad++
			if bad <= 10 {
				t.Errorf("U+%04X: got %q, want %q", cp, got, want)
			}
		}
	}
	m := &mismatches{t: t, label: "mb_strtolower"}
	for i, c := range g.Lower.Cases {
		m.check(fmt.Sprint(i), c[0], MBStrToLower(c[0]), c[1])
	}
	m.done()
	if !strings.Contains(MBStrToLower("ΑΣ"), "ς") {
		t.Error("final sigma lost")
	}
}

func TestLowerASCII(t *testing.T) {
	for in, want := range map[string]string{"": "", "ABC": "abc", "aBc": "abc", "ÀBC": "Àbc", "HREF\xff": "href\xff", "already": "already", "Z": "z"} {
		if got := LowerASCII(in); got != want {
			t.Errorf("LowerASCII(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestPHPInt_Table: PHP 8.5's (int) of a string, as checked with php -r.
func TestPHPInt_Table(t *testing.T) {
	for in, want := range map[string]int64{
		"1e3": 1000, " 5": 5, "5 ": 5, "5abc": 5, "abc": 0, "12.9": 12, "-3": -3, "+4": 4,
		"99999999999999999999": 9223372036854775807, "-99999999999999999999": -9223372036854775808,
		"1e400": 0, "-1e400": 0, "0x1A": 0, "  1.5e1x": 15, "\n7": 7, "": 0, "0": 0, ".5": 0, "1e": 1,
		"1.": 1, "+.5e1": 5, "9223372036854775807": 9223372036854775807, "9223372036854775808": 9223372036854775807,
		"-9223372036854775808": -9223372036854775808, "1e18": 1000000000000000000, "\f3": 3, "\v3": 3,
		"\x003": 0, " - 3": 0, "3\x00": 3, "１": 0, "0.9999999999999999999": 1, "-0.5": 0,
		"9.2233720368547758e18": 9223372036854775807, "1e308": 9223372036854775807,
		"10": 10, "9007199254740993": 9007199254740993, "4611686018427387905": 4611686018427387905,
		"5.e3": 5000, "1x5": 1,
		strings.Repeat("9", 400): 0, ".": 0, "-": 0, "e5": 0, "3e+2": 300, "3e-1": 0,
	} {
		if got := PHPInt(in); got != want {
			t.Errorf("(int)%q = %d, want %d", in, got, want)
		}
	}
}
