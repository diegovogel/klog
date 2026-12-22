package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/config"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// memoriesRun runs `klog memories delete ARGS` against the test app with
// stdin as the input, as Main would report it.
func memoriesRun(t *testing.T, a *testkit.App, stdin string, args ...string) (code int, out, errOut string) {
	t.Helper()
	var o, e bytes.Buffer
	stdio := IO{In: strings.NewReader(stdin), Out: &o, Err: &e}
	opts, err := parseDeleteArgs(args)
	if err == nil {
		err = memoriesDelete(context.Background(), a.App, stdio, opts)
	}
	code = exitCode(stdio, "memories", err)
	return code, o.String(), e.String()
}

func countOf(t *testing.T, a *testkit.App, query string, args ...any) int {
	t.Helper()
	var n int
	if err := a.Store.Read().QueryRowContext(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

func execOn(t *testing.T, a *testkit.App, query string, args ...any) {
	t.Helper()
	err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
		_, err := tx.ExecContext(tx.Context(), query, args...)
		return err
	})
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

// trashedIDs lists the ids of the trashed memories, in id order.
func trashedIDs(t *testing.T, a *testkit.App) []int64 {
	t.Helper()
	rows, err := a.Store.Read().QueryContext(context.Background(), `SELECT id FROM memories WHERE deleted_at IS NOT NULL ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return ids
}

// withMediaFile writes the file a media row names, under the data folder's
// media/.
func withMediaFile(t *testing.T, a *testkit.App, m store.Media) store.Media {
	t.Helper()
	p := "media/" + m.Path
	if err := a.Data.MkdirAll(path.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := a.Data.WriteFile(p, []byte("fake-image-data"), 0o600); err != nil {
		t.Fatal(err)
	}
	return m
}

const question2All = "\n This will delete 2 memories (all) and their media/clippings. Continue? (yes/no) [no]:\n > "

// Ports of tests/Feature/Commands/DeleteMemoriesTest.php.

func TestDeleteMemories_MemoryDelete_SoftDeletesAllMemoriesAndTheirRelations(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t)
	a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaImage())
	a.CreateClipping(t, m.ID, "https://example.com/")

	code, out, errOut := memoriesRun(t, a, "", "--no-interaction")
	wantRun(t, code, out, errOut, 0, "Done. 1 memories deleted.")
	for query, want := range map[string]int{
		`SELECT count(*) FROM memories WHERE deleted_at IS NULL`:      0,
		`SELECT count(*) FROM memories`:                               1,
		`SELECT count(*) FROM media WHERE deleted_at IS NULL`:         0,
		`SELECT count(*) FROM media`:                                  1,
		`SELECT count(*) FROM web_clippings WHERE deleted_at IS NULL`: 0,
		`SELECT count(*) FROM web_clippings`:                          1,
	} {
		if got := countOf(t, a, query); got != want {
			t.Errorf("%s = %d, want %d", query, got, want)
		}
	}
}

func TestDeleteMemories_MemoryDelete_FiltersMemoriesByBeforeDate(t *testing.T) {
	a := testkit.New(t)
	a.CreateMemory(t, testkit.MemoryDate("2024-01-15 00:00:00"))
	kept := a.CreateMemory(t, testkit.MemoryDate("2024-06-15 00:00:00"))

	code, out, errOut := memoriesRun(t, a, "", "--before=2024-06-01", "--no-interaction")
	wantRun(t, code, out, errOut, 0, "Done. 1 memories deleted.")
	if n := countOf(t, a, `SELECT count(*) FROM memories WHERE deleted_at IS NULL`); n != 1 {
		t.Errorf("%d live memories, want 1", n)
	}
	if n := countOf(t, a, `SELECT count(*) FROM memories WHERE deleted_at IS NULL AND id = ?`, kept.ID); n != 1 {
		t.Errorf("memory %d is not the one kept", kept.ID)
	}
}

func TestDeleteMemories_MemoryDelete_PermanentlyDeletesWithForceAndRemovesFilesFromDisk(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t)
	md := withMediaFile(t, a, a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaImage()))

	code, out, errOut := memoriesRun(t, a, "", "--force", "--no-interaction")
	wantRun(t, code, out, errOut, 0, "Done. 1 memories deleted.")
	if n := countOf(t, a, `SELECT count(*) FROM memories`); n != 0 {
		t.Errorf("%d memories rows, want 0", n)
	}
	if n := countOf(t, a, `SELECT count(*) FROM media`); n != 0 {
		t.Errorf("%d media rows, want 0", n)
	}
	if _, err := a.Data.Stat("media/" + md.Path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("media/%s still there: %v", md.Path, err)
	}
}

// A capture stores its screenshot in one Write, so one that commits just
// before the delete is found by it.
func TestDeleteMemories_MemoryDelete_RemovesAScreenshotStoredJustBeforeItsClippingIsDeleted(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t)
	c := a.CreateClipping(t, m.ID, "https://example.com/")
	shot := withMediaFile(t, a, a.CreateMedia(t, store.MediableWebClipping, c.ID, testkit.MediaImage()))

	code, out, errOut := memoriesRun(t, a, "", "--force", "--no-interaction")
	wantRun(t, code, out, errOut, 0, "Done. 1 memories deleted.")
	if n := countOf(t, a, `SELECT count(*) FROM media`); n != 0 {
		t.Errorf("%d media rows, want 0", n)
	}
	if _, err := a.Data.Stat("media/" + shot.Path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("media/%s still there: %v", shot.Path, err)
	}
}

func TestDeleteMemories_MemoryDelete_KeepsAClippingWithItsScreenshotWhenDeletingTheScreenshotFails(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t)
	c := a.CreateClipping(t, m.ID, "https://example.com/")
	withMediaFile(t, a, a.CreateMedia(t, store.MediableWebClipping, c.ID, testkit.MediaImage()))
	refuse := func(statement string) {
		if err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
			_, err := tx.ExecContext(tx.Context(), statement)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	refuse(`CREATE TRIGGER refused BEFORE DELETE ON media BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END`)

	if code, _, _ := memoriesRun(t, a, "", "--force", "--no-interaction"); code == 0 {
		t.Fatal("the failed delete exited 0")
	}
	if n := countOf(t, a, `SELECT count(*) FROM web_clippings`); n != 1 {
		t.Errorf("%d clippings, want 1", n)
	}

	// So it can be run again, and nothing is left behind.
	refuse(`DROP TRIGGER refused`)
	code, out, errOut := memoriesRun(t, a, "", "--force", "--no-interaction")
	wantRun(t, code, out, errOut, 0, "Done. 1 memories deleted.")
	if n := countOf(t, a, `SELECT (SELECT count(*) FROM web_clippings) + (SELECT count(*) FROM media)`); n != 0 {
		t.Errorf("%d rows left", n)
	}
}

func TestDeleteMemories_MemoryDelete_ShowsMessageWhenNoMemoriesMatch(t *testing.T) {
	a := testkit.New(t)
	code, out, errOut := memoriesRun(t, a, "", "--before=2020-01-01", "--no-interaction")
	if code != 0 || out != "No memories found matching the criteria.\n" || errOut != "" {
		t.Errorf("exit %d, out %q, err %q", code, out, errOut)
	}
}

func TestDeleteMemories_MemoryDelete_AsksForConfirmationInInteractiveMode(t *testing.T) {
	a := testkit.New(t)
	a.CreateMemory(t)
	code, out, errOut := memoriesRun(t, a, "no\n")
	want := "\n This will delete 1 memories (all) and their media/clippings. Continue? (yes/no) [no]:\n > \nCancelled.\n"
	if code != 0 || out != want || errOut != "" {
		t.Errorf("exit %d, err %q, out %q\nwant %q", code, errOut, out, want)
	}
	if n := countOf(t, a, `SELECT count(*) FROM memories WHERE deleted_at IS NULL`); n != 1 {
		t.Errorf("%d live memories, want 1", n)
	}
}

func TestDeleteMemories_MemoryDelete_ProceedsWhenConfirmationIsAccepted(t *testing.T) {
	a := testkit.New(t)
	a.CreateMemory(t)
	code, out, errOut := memoriesRun(t, a, "yes\n")
	if !strings.HasPrefix(out, "\n This will delete 1 memories (all) and their media/clippings. Continue? (yes/no) [no]:\n > \n") {
		t.Errorf("question: %q", out)
	}
	wantRun(t, code, out, errOut, 0, "Done. 1 memories deleted.")
	if n := countOf(t, a, `SELECT count(*) FROM memories WHERE deleted_at IS NULL`); n != 0 {
		t.Errorf("%d live memories, want 0", n)
	}
}

func TestDeleteMemories_MemoryDelete_DeletesEveryMatchingMemoryWhenMoreThanAThousandMatch(t *testing.T) {
	a := testkit.New(t)
	author := a.CreateUser(t, "author@example.com", store.RoleMember)
	for range 1001 {
		a.CreateMemory(t, testkit.Author(author.ID))
	}
	code, out, errOut := memoriesRun(t, a, "", "--no-interaction")
	wantRun(t, code, out, errOut, 0, "Done. 1001 memories deleted.")
	if n := countOf(t, a, `SELECT count(*) FROM memories WHERE deleted_at IS NULL`); n != 0 {
		t.Errorf("%d live memories, want 0", n)
	}
	if n := countOf(t, a, `SELECT count(*) FROM memories`); n != 1001 {
		t.Errorf("%d memories rows, want 1001", n)
	}
}

// TestMemoriesDelete_EndOfInputCancels: with nothing to read (cron,
// /dev/null) the question is still printed, the answer is the default, and
// "Cancelled." follows " > " on the same line, as Symfony's
// MissingInputException path prints it.
func TestMemoriesDelete_EndOfInputCancels(t *testing.T) {
	a := testkit.New(t)
	a.CreateMemory(t)
	a.CreateMemory(t)
	code, out, errOut := memoriesRun(t, a, "")
	if code != 0 || out != question2All+"Cancelled.\n" || errOut != "" {
		t.Errorf("exit %d, err %q, out %q", code, errOut, out)
	}
	if ids := trashedIDs(t, a); len(ids) != 0 {
		t.Errorf("deleted %v", ids)
	}
}

func TestMemoriesDelete_PipedYesDeletes(t *testing.T) {
	a := testkit.New(t)
	a.CreateMemory(t, testkit.Title("First"), testkit.MemoryDate("2024-01-15 00:00:00"))
	a.CreateMemory(t, testkit.Title(""), testkit.MemoryDate("2024-06-15"))
	code, out, errOut := memoriesRun(t, a, "yes\n")
	want := question2All + "\n  Deleted: First (2024-01-15)\n  Deleted:  (2024-06-15)\nDone. 2 memories deleted.\n"
	if code != 0 || out != want || errOut != "" {
		t.Errorf("exit %d, err %q, out %q\nwant %q", code, errOut, out, want)
	}
	if ids := trashedIDs(t, a); len(ids) != 2 {
		t.Errorf("deleted %v", ids)
	}
}

// TestMemoriesDelete_EmptyLineAndNoCancel: a line is trimmed as PHP's trim
// does and is yes only when it starts with y or Y; QuestionHelper reads it
// byte by byte up to "\n", with no length limit.
func TestMemoriesDelete_EmptyLineAndNoCancel(t *testing.T) {
	for _, c := range []struct {
		stdin string
		yes   bool
	}{
		{"\n", false},
		{"no\n", false},
		{"n\n", false},
		{" \t\n", false},
		{"nope yes\n", false},
		{"\x00yes\n", true},
		{"\x01yes\n", false},
		{strings.Repeat(" ", 4095) + "yes\n", true},
		{strings.Repeat(" ", 8000) + "yes\n", true},
		{strings.Repeat(" ", 4095) + "yes", true},
		{"y\n", true},
		{"Y\n", true},
		{"YES\r\n", true},
		{"  yeah  \n", true},
		{"\x0byes\n", true},
		{"yes", true},
		{"yes\nno\n", true},
		{strings.Repeat(" ", 4094) + "yes\n", true},
	} {
		a := testkit.New(t)
		a.CreateMemory(t)
		a.CreateMemory(t)
		code, out, errOut := memoriesRun(t, a, c.stdin)
		want := question2All + "\nCancelled.\n"
		if c.yes {
			want = question2All + "\n  Deleted: Test Memory (2026-01-14)\n  Deleted: Test Memory (2026-01-14)\nDone. 2 memories deleted.\n"
		}
		if code != 0 || out != want || errOut != "" {
			t.Errorf("stdin %q: exit %d, err %q, out %q\nwant %q", c.stdin, code, errOut, out, want)
		}
	}
}

// TestMemoriesDelete_BeforeFalsyMeansAll: --before= and --before=0 are
// false in PHP, so there is no filter and the scope is "all".
func TestMemoriesDelete_BeforeFalsyMeansAll(t *testing.T) {
	for _, before := range []string{"--before=", "--before=0"} {
		a := testkit.New(t)
		a.CreateMemory(t, testkit.MemoryDate("2024-01-15 00:00:00"))
		a.CreateMemory(t, testkit.MemoryDate("2030-01-15 00:00:00"))
		code, out, errOut := memoriesRun(t, a, "", before)
		if code != 0 || out != question2All+"Cancelled.\n" || errOut != "" {
			t.Errorf("%s: exit %d, err %q, out %q", before, code, errOut, out)
		}
		code, out, errOut = memoriesRun(t, a, "", before, "-n")
		wantRun(t, code, out, errOut, 0, "Done. 2 memories deleted.")
	}

	a := testkit.New(t)
	a.CreateMemory(t, testkit.MemoryDate("2024-01-15 00:00:00"))
	code, out, errOut := memoriesRun(t, a, "", "--force", "--before", "2025-01-01")
	want := "\n This will permanently delete 1 memories (before 2025-01-01) and their media/clippings. Continue? (yes/no) [no]:\n > Cancelled.\n"
	if code != 0 || out != want || errOut != "" {
		t.Errorf("--force --before: exit %d, err %q, out %q", code, errOut, out)
	}
}

// TestMemoriesDelete_NumericBeforeMatchesNothing: PHP's memory_date has
// NUMERIC affinity, so a --before SQLite reads as a number matches no text
// date (D65); Go's TEXT column would match every date below "2024".
func TestMemoriesDelete_NumericBeforeMatchesNothing(t *testing.T) {
	a := testkit.New(t)
	a.CreateMemory(t, testkit.MemoryDate("2023-05-01 00:00:00"))
	code, out, errOut := memoriesRun(t, a, "", "--before=2024", "-n")
	if code != 0 || out != "No memories found matching the criteria.\n" || errOut != "" {
		t.Errorf("exit %d, out %q, err %q", code, out, errOut)
	}
	if ids := trashedIDs(t, a); len(ids) != 0 {
		t.Errorf("deleted %v", ids)
	}
}

type memoryDatesGolden struct {
	Data struct {
		DeleteMemories []struct {
			N          int    `json:"n"`
			Title      string `json:"title"`
			MemoryDate string `json:"memory_date"`
		} `json:"delete_memories"`
		Delete []struct {
			Before  string   `json:"before"`
			Exit    int      `json:"exit"`
			Lines   []string `json:"lines"`
			Deleted []int    `json:"deleted"`
		} `json:"delete"`
	} `json:"data"`
}

// TestMemoriesDelete_BeforeGolden runs every delete case of
// memory_dates.json (memory:delete --before=V -n over its four memories):
// the same output lines, exit status and deleted memories.
func TestMemoriesDelete_BeforeGolden(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "testdata", "golden", "memory_dates.json"))
	if err != nil {
		t.Fatal(err)
	}
	var g memoryDatesGolden
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	if len(g.Data.Delete) < 20 || len(g.Data.DeleteMemories) != 4 {
		t.Fatalf("golden has %d cases over %d memories", len(g.Data.Delete), len(g.Data.DeleteMemories))
	}
	for _, c := range g.Data.Delete {
		a := testkit.New(t)
		ids := map[int]int64{}
		for _, m := range g.Data.DeleteMemories {
			ids[m.N] = a.CreateMemory(t, testkit.Title(m.Title), testkit.MemoryDate(m.MemoryDate)).ID
		}
		code, out, errOut := memoriesRun(t, a, "", "--before="+c.Before, "-n")
		want := strings.Join(c.Lines, "\n") + "\n"
		if code != c.Exit || out != want || errOut != "" {
			t.Errorf("--before=%q: exit %d, err %q, out %q\nwant exit %d, out %q", c.Before, code, errOut, out, c.Exit, want)
		}
		var wantIDs []int64
		for _, n := range c.Deleted {
			wantIDs = append(wantIDs, ids[n])
		}
		if got := trashedIDs(t, a); !slices.Equal(got, wantIDs) {
			t.Errorf("--before=%q: deleted %v, want %v", c.Before, got, wantIDs)
		}
	}
}

// TestMemoriesDelete_NullDateFailsAfterDeleting: PHP deletes the memory,
// then its line calls format() on null (D63): the earlier memories and that
// one are gone, the later ones stay, exit 1 with the Error's message.
func TestMemoriesDelete_NullDateFailsAfterDeleting(t *testing.T) {
	a := testkit.New(t)
	first := a.CreateMemory(t, testkit.Title("One"))
	null := a.CreateMemory(t, testkit.Title("Two"))
	a.CreateMemory(t, testkit.Title("Three"))
	execOn(t, a, `UPDATE memories SET memory_date = NULL WHERE id = ?`, null.ID)

	code, out, errOut := memoriesRun(t, a, "", "-n")
	want := "  Deleted: One (2026-01-14)\nCall to a member function format() on null\n"
	if code != 1 || out != want || errOut != "" {
		t.Errorf("exit %d, err %q, out %q\nwant %q", code, errOut, out, want)
	}
	if got := trashedIDs(t, a); !slices.Equal(got, []int64{first.ID, null.ID}) {
		t.Errorf("deleted %v, want %v", got, []int64{first.ID, null.ID})
	}
}

// TestMemoriesDelete_TitleIsConsoleMarkup: the "  Deleted:" line goes through
// Symfony's formatter, so a title's style tags are dropped and its escapes
// read; a close tag that matches nothing ends the command after that memory
// was deleted, as PHP's InvalidArgumentException does.
func TestMemoriesDelete_TitleIsConsoleMarkup(t *testing.T) {
	a := testkit.New(t)
	a.CreateMemory(t, testkit.Title(`<info>Hi</info> \<b\> <b>x</b>`))
	bad := a.CreateMemory(t, testkit.Title("<fg=red>x</info>"))
	a.CreateMemory(t, testkit.Title("Later"))

	code, out, errOut := memoriesRun(t, a, "", "-n")
	want := "  Deleted: Hi <b> <b>x</b> (2026-01-14)\nIncorrectly nested style tag found.\n"
	if code != 1 || out != want || errOut != "" {
		t.Errorf("exit %d, err %q, out %q\nwant %q", code, errOut, out, want)
	}
	if got := trashedIDs(t, a); len(got) != 2 || got[1] != bad.ID {
		t.Errorf("deleted %v", got)
	}
}

// TestMemoriesDelete_UsageErrors: an unknown option, a missing value, an
// operand or an unknown subcommand is a usage error (exit 2) before any
// database is opened.
func TestMemoriesDelete_UsageErrors(t *testing.T) {
	env, dir := testEnv(t)
	for _, args := range [][]string{
		{"memories"}, {"memories", "purge"}, {"memories", "delete", "--bogus"}, {"memories", "delete", "extra"},
		{"memories", "delete", "--before"}, {"memories", "delete", "-n", "x"}, {"memories", "delete", "--force=maybe"},
	} {
		code, out, errOut := run(t, env, args...)
		if code != 2 || out != "" || !strings.Contains(errOut, "usage:") || !strings.Contains(errOut, "memories delete [--before=DATE] [--force] [-n]") {
			t.Errorf("%v: exit %d, out %q, err %q", args, code, out, errOut)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "klog.sqlite")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a usage error opened the database: %v", err)
	}
}

// TestMemoriesDelete_ThroughMain runs the command as klog does, on a
// migrated data folder.
func TestMemoriesDelete_ThroughMain(t *testing.T) {
	env, dir := testEnv(t)
	migrate(t, filepath.Join(dir, "klog.sqlite"))
	code, out, errOut := run(t, env, "memories", "delete", "--before=2020-01-01", "-n")
	if code != 0 || out != "No memories found matching the criteria.\n" || errOut != "" {
		t.Errorf("exit %d, out %q, err %q", code, out, errOut)
	}
}

// readHook is stdin that runs fn before its first read: what happens while
// the question waits for its answer.
type readHook struct {
	fn   func()
	in   *strings.Reader
	done bool
}

func (r *readHook) Read(p []byte) (int, error) {
	if !r.done {
		r.done = true
		r.fn()
	}
	return r.in.Read(p)
}

// TestMemoriesDelete_ReadsTheMemoriesAgainAfterTheAnswer: the question
// counts the matches, then lazyById queries again, so a memory written
// while the question waited is deleted too, and the count asked about is
// not the count reported.
func TestMemoriesDelete_ReadsTheMemoriesAgainAfterTheAnswer(t *testing.T) {
	a := testkit.New(t)
	a.CreateMemory(t, testkit.Title("Before"))
	author := a.CreateUser(t, "meanwhile@example.test", store.RoleMember).ID
	var o, e bytes.Buffer
	// The hook runs on the prompter's reader goroutine, where t.Fatal would
	// leave the read unanswered: it records its error for after the run.
	var hookErr error
	stdin := &readHook{fn: func() {
		hookErr = a.Store.Write(context.Background(), func(tx *store.Tx) error {
			_, err := store.CreateMemory(tx.Context(), tx, store.NewMemory{
				UserID: author, Title: store.NewText("Meanwhile"), MemoryDate: store.NewText("2026-01-14 00:00:00"),
			}, a.Clock().Now())
			return err
		})
	}, in: strings.NewReader("yes\n")}
	stdio := IO{In: stdin, Out: &o, Err: &e}
	err := memoriesDelete(context.Background(), a.App, stdio, deleteOptions{})
	if hookErr != nil {
		t.Fatalf("creating the memory while the question waits: %v", hookErr)
	}
	want := "\n This will delete 1 memories (all) and their media/clippings. Continue? (yes/no) [no]:\n > \n" +
		"  Deleted: Before (2026-01-14)\n  Deleted: Meanwhile (2026-01-14)\nDone. 2 memories deleted.\n"
	if err != nil || o.String() != want || e.String() != "" {
		t.Errorf("err %v, stderr %q, out %q\nwant %q", err, e.String(), o.String(), want)
	}
}

// TestMemoriesDelete_ForceWaitsForAMediaBackup: a file removal that a
// media backup defers (it holds the removal lock exclusively) is done
// before the command ends, once the backup lets go (architecture 4.6).
func TestMemoriesDelete_ForceWaitsForAMediaBackup(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t)
	md := withMediaFile(t, a, a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaImage()))
	release, ok, err := config.TryFlock(a.Data, config.FileRemovalsLock, false)
	if err != nil || !ok {
		t.Fatalf("ok %v, %v", ok, err)
	}
	env := []string{
		"KLOG_URL=http://localhost",
		"KLOG_DATA_DIR=" + a.Config.DataDir,
		"KLOG_SECRET=" + testkit.Secret,
		"KLOG_MAIL_TRANSPORT=log",
	}
	type result struct {
		code     int
		out, err string
	}
	done := make(chan result, 1)
	go func() {
		code, out, errOut := run(t, env, "memories", "delete", "--force", "-n")
		done <- result{code, out, errOut}
	}()
	select {
	case r := <-done:
		release()
		t.Fatalf("the command ended while the backup held the lock: %+v", r)
	case <-time.After(300 * time.Millisecond):
	}
	if _, err := a.Data.Stat("media/" + md.Path); err != nil {
		t.Fatalf("the file went while the backup held the lock: %v", err)
	}
	release()
	var r result
	select {
	case r = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the command did not end after the backup let go")
	}
	if r.code != 0 || !strings.Contains(r.out, "Done. 1 memories deleted.") {
		t.Fatalf("%+v", r)
	}
	if _, err := a.Data.Stat("media/" + md.Path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("media/%s still there: %v", md.Path, err)
	}
}
