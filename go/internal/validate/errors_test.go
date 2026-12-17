package validate

import "testing"

// Str::is, as MessageBag::first matches a wildcard key.
func TestStrIs(t *testing.T) {
	for _, c := range []struct {
		pattern, value string
		want           bool
	}{
		{"media.*", "media.0", true},
		{"media.*", "media.0.1", true},
		{"media.*", "media", false},
		{"media.*", "medias.0", false},
		{"*", "anything", true},
		{"a*b*c", "aXbYc", true},
		{"a*b*c", "aXbY", false},
		{"title", "title", true},
		{"title", "titles", false},
		{"tags.*", "tags.\xff", false},
		{"*", "tags.\xff", true},
		{"tags.\xff", "tags.\xff", true},
		{"tags.*", "tags.\u00e9", true},
	} {
		if got := strIs(c.pattern, c.value); got != c.want {
			t.Errorf("Str::is(%q, %q) = %v, want %v", c.pattern, c.value, got, c.want)
		}
	}
}
