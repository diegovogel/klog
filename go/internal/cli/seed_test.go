package cli

import (
	"slices"
	"strings"
	"testing"

	"github.com/diegovogel/klog/internal/seed"
)

const rowCountsSQL = `SELECT (SELECT count(*) FROM users) || ' users, ' || (SELECT count(*) FROM memories) || ' memories'`

func TestSeed_AsksAndWritesNothingUnlessTheAnswerIsYes(t *testing.T) {
	env, dir := testEnv(t)
	for _, stdin := range []string{"", "no\n", "\n"} {
		code, out, errOut := runWith(t, env, stdin, "seed")
		if code != 1 || !strings.Contains(out, "Command cancelled.") || errOut != "" {
			t.Errorf("%q: exit %d, out %q, err %q", stdin, code, out, errOut)
		}
		for _, say := range []string{
			"an administrator with a published password", "klog.sqlite (0 users, 0 memories).",
			"Are you sure you want to run this command?",
		} {
			if !strings.Contains(out, say) {
				t.Errorf("%q: out %q lacks %q", stdin, out, say)
			}
		}
	}
	if got := column(t, openData(t, dir), rowCountsSQL); !slices.Equal(got, []string{"0 users, 0 memories"}) {
		t.Errorf("rows %q", got)
	}
}

func TestSeed_SeedsOnceThenRefuses(t *testing.T) {
	env, dir := testEnv(t)
	code, out, errOut := runWith(t, env, "yes\n", "seed")
	if code != 0 || !strings.Contains(out, "Seeding database.") {
		t.Fatalf("exit %d, out %q, err %q", code, out, errOut)
	}
	db := openData(t, dir)
	want := []string{"2 users, 400 memories"}
	if got := column(t, db, rowCountsSQL); !slices.Equal(got, want) {
		t.Errorf("rows %q", got)
	}
	if got := column(t, db, `SELECT email FROM users WHERE role = 'admin'`); !slices.Equal(got, []string{seed.AdminEmail}) {
		t.Errorf("administrators %q", got)
	}
	for _, args := range [][]string{{"seed"}, {"seed", "--force"}} {
		code, out, errOut := run(t, env, args...)
		if code != 1 || !strings.Contains(out, "Nothing was written.") || errOut != "" {
			t.Errorf("%v: exit %d, out %q, err %q", args, code, out, errOut)
		}
	}
	if got := column(t, db, rowCountsSQL); !slices.Equal(got, want) {
		t.Errorf("rows %q", got)
	}
}

func TestSeed_ForceDoesNotAsk(t *testing.T) {
	env, _ := testEnv(t)
	code, out, errOut := run(t, env, "seed", "--force")
	if code != 0 || strings.Contains(out, "Are you sure") || !strings.Contains(out, "Seeding database.") {
		t.Errorf("exit %d, out %q, err %q", code, out, errOut)
	}
}

func TestSeed_UsageErrors(t *testing.T) {
	env, _ := testEnv(t)
	for _, args := range [][]string{{"seed", "now"}, {"seed", "--yes"}, {"demo"}, {"demo", "wipe"}, {"demo", "reset", "--force"}} {
		if code, _, errOut := run(t, env, args...); code != 2 || !strings.Contains(errOut, "usage:") {
			t.Errorf("%v: exit %d, stderr %q", args, code, errOut)
		}
	}
}
