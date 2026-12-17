package parity

import (
	"testing"
	"time"

	"github.com/diegovogel/klog/parity/harness"
)

// memory:delete over its options and answers: the question is asked unless
// -n, whatever stdin is, and the end of the input answers no; --before
// filters only when PHP-truthy, a number matches nothing (D65) and other
// text compares as text, so it selects every memory.
func TestMemories_DeleteCommand(t *testing.T) {
	harness.GoFrom(t, 5)
	t.Parallel()
	for _, c := range []struct {
		name, stdin string
		args        []string
		line        string
		live, rows  string
	}{
		{"end of input", "", nil, "Cancelled.", "3", "3"},
		{"no", "no\n", nil, "Cancelled.", "3", "3"},
		{"yes", "yes\n", nil, "Done. 3 memories deleted.", "0", "3"},
		{"no interaction", "", []string{"--no-interaction"}, "Done. 3 memories deleted.", "0", "3"},
		{"before a date", "", []string{"-n", "--before=2024-06-01"}, "  Deleted: January (2024-01-15)\n  Deleted: May (2024-05-01)\nDone. 2 memories deleted.", "1", "3"},
		{"before as a separate argument", "", []string{"-n", "--before", "2024-06-01"}, "Done. 2 memories deleted.", "1", "3"},
		{"before a number", "", []string{"-n", "--before=2024"}, "No memories found matching the criteria.", "3", "3"},
		{"before zero", "", []string{"-n", "--before=0"}, "Done. 3 memories deleted.", "0", "3"},
		{"before text", "", []string{"-n", "--before=garbage"}, "Done. 3 memories deleted.", "0", "3"},
		{"force, confirmed", "y\n", []string{"--force"}, "This will permanently delete 3 memories (all) and their media/clippings. Continue?", "0", "0"},
		{"force before a date", "", []string{"-n", "--force", "--before=2024-03-01"}, "  Deleted: January (2024-01-15)\nDone. 1 memories deleted.", "2", "2"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			app := harness.New(t, harness.Options{})
			uid := app.CreateUser(harness.User{Email: "ana@example.test"})
			// Deleted in id order (D61), which is this order.
			for _, m := range []struct {
				title string
				date  time.Time
			}{
				{"January", time.Date(2024, time.January, 15, 0, 0, 0, 0, time.UTC)},
				{"May", time.Date(2024, time.May, 1, 0, 0, 0, 0, time.UTC)},
				{"July", time.Date(2024, time.July, 1, 0, 0, 0, 0, time.UTC)},
			} {
				app.CreateMemory(harness.Memory{UserID: uid, Title: m.title, Date: m.date})
			}
			out, errOut, code := app.CommandInput(c.stdin, append([]string{"memory:delete"}, c.args...)...)
			wantCommand(t, c.name, out, errOut, code, 0, c.line)
			if got := app.SQL("SELECT count(*) FROM memories WHERE deleted_at IS NULL"); got != c.live {
				t.Errorf("%s live memories, want %s", got, c.live)
			}
			if got := app.SQL("SELECT count(*) FROM memories"); got != c.rows {
				t.Errorf("%s memory rows, want %s", got, c.rows)
			}
		})
	}
}
