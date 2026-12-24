package netguard

import "testing"

// Guzzle's jar, at the edges of its limits and of what it reads.
func TestCookies_Golden(t *testing.T) {
	var g struct {
		Cases []struct {
			Name, From, To string
			Responses      [][]gstr
			Sent           gstr
		}
	}
	golden(t, "cookies.json", &g)
	if len(g.Cases) == 0 {
		t.Fatal("empty golden")
	}
	for _, c := range g.Cases {
		from, err := parseTarget(c.From)
		if err != nil {
			t.Fatal(err)
		}
		to, err := parseTarget(c.To)
		if err != nil {
			t.Fatal(err)
		}
		var jar cookieJar
		for _, response := range c.Responses {
			var fields []string
			for _, f := range response {
				fields = append(fields, string(f))
			}
			jar.extract(from, fields)
		}
		if got := jar.header(to); got != string(c.Sent) {
			t.Errorf("%s: sent %.200q (%d bytes), PHP sends %.200q (%d bytes)", c.Name, got, len(got), c.Sent, len(c.Sent))
		}
	}
}
