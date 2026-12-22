package memories_test

import (
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/diegovogel/klog/internal/memories"
	"github.com/diegovogel/klog/internal/validate"
)

// matchGolden is testdata/golden/search_match.json
// (go/tools/golden/php/search_match.php).
type matchGolden struct {
	LetterOrNumber [][2]int32 `json:"letter_or_number"`
	Space          [][2]int32 `json:"space"`
	Cases          []struct {
		ID  string `json:"id"`
		In  gstr   `json:"in"`
		Out gstr   `json:"out"`
	} `json:"cases"`
}

func inRanges(ranges [][2]int32) []bool {
	in := make([]bool, unicode.MaxRune+1)
	for _, r := range ranges {
		for c := r[0]; c <= r[1]; c++ {
			in[c] = true
		}
	}
	return in
}

// TestMatchQuery_Golden: every case PHP answered, and what MatchQuery keeps
// of every code point: exactly PHP's letters, numbers, spaces and "_".
func TestMatchQuery_Golden(t *testing.T) {
	var g matchGolden
	loadGolden(t, "search_match.json", &g)
	if len(g.Cases) < 600 {
		t.Fatalf("only %d cases", len(g.Cases))
	}
	for _, c := range g.Cases {
		if got := memories.MatchQuery(string(c.In)); got != string(c.Out) {
			t.Errorf("%s: MatchQuery(%q) = %q, want %q", c.ID, string(c.In), got, string(c.Out))
		}
	}

	letters, spaces := inRanges(g.LetterOrNumber), inRanges(g.Space)
	wrong := 0
	for r := rune(0); r <= unicode.MaxRune && wrong < 10; r++ {
		if !utf8.ValidRune(r) {
			continue
		}
		if validate.PCRESpace(r) != spaces[r] {
			t.Errorf("U+%04X: PCRESpace %v, PHP's \\s %v", r, !spaces[r], spaces[r])
			wrong++
		}
		// The character stands between two letters: dropped, it splits them.
		got := memories.MatchQuery("a" + string(r) + "b")
		split := got == "a* b*"
		asciiSpace := r == ' ' || '\t' <= r && r <= '\r'
		if keep := letters[r] || r == '_' || spaces[r] && !asciiSpace; keep == split {
			t.Errorf("U+%04X: MatchQuery gives %q, kept by PHP: %v", r, got, keep)
			wrong++
		}
	}
}

func TestSearchService_BuildMatchQuery_StripsFts5OperatorCharacters(t *testing.T) {
	wantQuery(t, `"birthday" (party):`, "birthday* party*")
}

func TestSearchService_BuildMatchQuery_AppendsPrefixMarkerToEachToken(t *testing.T) {
	wantQuery(t, "birth part", "birth* part*")
}

func TestSearchService_BuildMatchQuery_ReturnsEmptyStringForWhitespaceOnlyInput(t *testing.T) {
	wantQuery(t, "   ", "")
}

func TestSearchService_BuildMatchQuery_HandlesUnicodeLettersAndNumbers(t *testing.T) {
	wantQuery(t, "café 2026", "café* 2026*")
}

func TestSearchService_BuildMatchQuery_LowercasesTokensSoFts5ReservedWordsNeverBecomeOperators(t *testing.T) {
	wantQuery(t, "AND OR NOT hello", "and* or* not* hello*")
}

func TestSearchService_BuildMatchQuery_CountsARepeatedTermOnceKeepingTheFirstOfEachInOrder(t *testing.T) {
	wantQuery(t, "Part birth PART part Birth", "part* birth*")
	// Numbers PHP holds equal are still two terms.
	wantQuery(t, "1e3 1000 01 1", "1e3* 1000* 01* 1*")
}

func wantQuery(t *testing.T, in, want string) {
	t.Helper()
	if got := memories.MatchQuery(in); got != want {
		t.Errorf("MatchQuery(%q) = %q, want %q", in, got, want)
	}
}

// FuzzMatchQuery: whatever is typed, every token is lowercase ASCII or
// non-ASCII text ending in "*", so no quote, bracket or operator sign can
// reach FTS5 (the search tests run the queries).
func FuzzMatchQuery(f *testing.F) {
	for _, s := range []string{`"a" OR (b*)`, "NEAR(a b, 3)", "col:x ^y -z +w", "a\x00b", "İ ΟΔΟΣ\u00a0_", "caf\xc3"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		got := memories.MatchQuery(s)
		if !utf8.ValidString(s) && got != "" {
			t.Fatalf("MatchQuery(%q) = %q, want nothing", s, got)
		}
		if got == "" {
			return
		}
		for _, token := range strings.Split(got, " ") {
			word, ok := strings.CutSuffix(token, "*")
			if !ok || word == "" || strings.IndexFunc(word, func(r rune) bool {
				return r < utf8.RuneSelf && !(r == '_' || 'a' <= r && r <= 'z' || '0' <= r && r <= '9')
			}) >= 0 {
				t.Fatalf("MatchQuery(%q) = %q: token %q", s, got, token)
			}
		}
	})
}
