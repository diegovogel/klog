package cron

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
	"time"
)

type golden struct {
	Data struct {
		Times  []string `json:"times"`
		Fixed  []cronCase
		Random []cronCase
	}
}

type cronCase struct {
	Expr     string
	Accepted bool
	Times    []string
	Due      string
}

// smallerGrammar are the golden's expressions PHP takes and Parse refuses
// (D133): names, ?, L, W, #, signs, long numbers, steps past the field,
// extra slashes and ranges the library turns into other ones.
var smallerGrammar = []string{
	"0 0 * JAN *", "0 0 * jan,MAR *", "0 0 * * MON", "0 0 * * mon-fri", "0 0 * * SUN", "0 0 * * SUN-SAT",
	"0 0 ? * *", "0 0 * * ?", "0 0 L * *", "0 0 15W * *", "0 0 * * 5#2", "0 0 * * 5L",
	"0 0 * * 7-7", "0 0 * * 0-0", "0 0 29 2 MON", "0 0 31 2 MON",
	"5-1 * * * *", "59-0 * * * *", "0 0 * * 5-1",
	"*/60 * * * *", "*/61 * * * *", "*/100 * * * *", "0 */25 * * *",
	"*/+5 * * * *", "*/-1 * * * *", "*/5/2 * * * *", "007 * * * *", "+1 * * * *",
	"0 0 1 * MON", "0 0 */2 * MON", "0 0 1-31 * MON", "0 0 *,5 * MON",
}

func minute(t *testing.T, s string) time.Time {
	t.Helper()
	at, err := time.Parse("2006-01-02 15:04", s)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

func due(t *testing.T, s Schedule, times []string) string {
	t.Helper()
	b := make([]byte, len(times))
	for i, at := range times {
		b[i] = '0'
		if s.Match(minute(t, at)) {
			b[i] = '1'
		}
	}
	return string(b)
}

// TestParse_SameAsPHP: where Parse takes an expression, PHP takes it and
// both name the same minutes; what PHP refuses, Parse refuses.
func TestParse_SameAsPHP(t *testing.T) {
	b, err := os.ReadFile("../../testdata/golden/cron.json")
	if err != nil {
		t.Fatal(err)
	}
	var g golden
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	if len(g.Data.Random) < 300 || len(g.Data.Fixed) < 100 {
		t.Fatalf("the golden has %d random and %d fixed cases", len(g.Data.Random), len(g.Data.Fixed))
	}
	for _, c := range g.Data.Random {
		s, err := Parse(c.Expr)
		if err != nil {
			t.Errorf("%q: %v", c.Expr, err)
			continue
		}
		if got := due(t, s, c.Times); got != c.Due {
			t.Errorf("%q: due %s, PHP %s at %v", c.Expr, got, c.Due, c.Times)
		}
	}
	refused := map[string]bool{}
	for _, c := range g.Data.Fixed {
		s, err := Parse(c.Expr)
		switch {
		case err != nil && c.Accepted:
			refused[c.Expr] = true
			if !slices.Contains(smallerGrammar, c.Expr) {
				t.Errorf("%q: PHP takes it: %v", c.Expr, err)
			}
		case err == nil && !c.Accepted:
			t.Errorf("%q: PHP refuses it", c.Expr)
		case err == nil:
			if got := due(t, s, g.Data.Times); got != c.Due {
				t.Errorf("%q: due %s, PHP %s", c.Expr, got, c.Due)
			}
		}
	}
	if len(refused) != len(smallerGrammar) {
		t.Errorf("%d cases are PHP's only, smallerGrammar lists %d", len(refused), len(smallerGrammar))
	}
}

func TestMatch(t *testing.T) {
	for _, c := range []struct {
		expr, at string
		want     bool
	}{
		{"0 */2 * * *", "2026-12-22 04:00", true},
		{"0 */2 * * *", "2026-12-22 05:00", false},
		// Both day fields named: either one is enough.
		{"0 0 1 * 1", "2027-01-01 00:00", true},
		{"0 0 1 * 1", "2027-01-04 00:00", true},
		{"0 0 1 * 1", "2027-01-05 00:00", false},
		{"0 0 */2 * 1", "2027-01-03 00:00", true},
		// One of them *: both must match.
		{"0 0 * * 1", "2027-01-01 00:00", false},
	} {
		s, err := Parse(c.expr)
		if err != nil {
			t.Fatal(err)
		}
		if got := s.Match(minute(t, c.at)); got != c.want {
			t.Errorf("%q at %s: %v", c.expr, c.at, got)
		}
	}
	s, err := Parse("30 3 * * *")
	if err != nil {
		t.Fatal(err)
	}
	// Read in UTC, whatever zone the time is in.
	if !s.Match(minute(t, "2026-12-22 03:30").In(time.FixedZone("x", 5*3600))) {
		t.Error("another zone's time did not match")
	}
}

// TestParse_Refuses: what neither grammar takes and the golden does not list.
func TestParse_Refuses(t *testing.T) {
	for _, expr := range []string{"1-2/0 * * * *", "* * * * 1 2", "*/1000 * * * *", "0 0 * * 8-9", "0\u00a00 * * *"} {
		if _, err := Parse(expr); err == nil {
			t.Errorf("%q was accepted", expr)
		}
	}
}

func FuzzCron(f *testing.F) {
	for _, s := range []string{"0 */2 * * *", "@daily", "1-5,7/2 0 1 1 0-7", "*/", "- - - - -", "\t", ",,,, , , ,",
		"*/0 * * * *", "*/99999999999999999999 * * * *", "5-1 * * * *", "60 24 32 13 8", "-1 * * * *",
		"1-2-3 * * * *", "* * L * 5#3", "0 0 * jan-dec sun-sat", "@nope"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, expr string) {
		s, err := Parse(expr)
		if err != nil {
			return
		}
		s.Match(time.Date(2026, 12, 31, 23, 59, 0, 0, time.UTC))
	})
}
