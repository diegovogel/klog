package cli

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// reindex runs `klog search reindex` on a's data folder.
func reindex(t *testing.T, a *testkit.App) string {
	t.Helper()
	code, out, errOut := run(t, backupEnv(a), "search", "reindex")
	if code != 0 || errOut != "" {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errOut)
	}
	return out
}

func TestReindexSearchCommand_RebuildsTheIndexForEveryMemory(t *testing.T) {
	a := testkit.New(t)
	for range 3 {
		a.CreateMemory(t, testkit.Title("word"))
	}
	execOn(t, a, `DELETE FROM memories_fts`)
	execOn(t, a, `INSERT INTO memories_fts (rowid, title, content, tag_names, clipping_urls) VALUES (99, 'x', '', '', '')`)
	if out := reindex(t, a); out != "Rebuilding search index...\nIndexed 3 memories.\n" {
		t.Errorf("output %q", out)
	}
	if n := countOf(t, a, `SELECT count(*) FROM memories_fts`); n != 3 {
		t.Errorf("%d rows", n)
	}
	if err := store.CheckSearchIndex(context.Background(), a.Store.Read()); err != nil {
		t.Error(err)
	}
}

func TestReindexSearchCommand_ReportsZeroWhenThereAreNoMemoriesToIndex(t *testing.T) {
	a := testkit.New(t)
	execOn(t, a, `DELETE FROM memories_fts`)
	if out := reindex(t, a); !strings.Contains(out, "Indexed 0 memories.") {
		t.Errorf("output %q", out)
	}
}

// observedReindex is `klog search reindex` with seen called before each of
// its statements.
func observedReindex(ctx context.Context, a *testkit.App, seen func(query string)) (int, string, string) {
	var out, errOut bytes.Buffer
	code := Main(store.ObserveStatements(ctx, seen), []string{"search", "reindex"},
		IO{In: strings.NewReader(""), Out: &out, Err: &errOut, Env: backupEnv(a)})
	return code, out.String(), errOut.String()
}

// The new rows are read back and compared before they are committed.
func TestSearchReindex_ChecksTheNewIndex(t *testing.T) {
	a := testkit.New(t)
	a.CreateMemory(t, testkit.Title("word"))
	var statements []string
	if code, _, errOut := observedReindex(context.Background(), a, func(q string) { statements = append(statements, q) }); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	insert := slices.IndexFunc(statements, func(q string) bool { return strings.HasPrefix(q, "INSERT INTO memories_fts") })
	if insert < 0 || !slices.ContainsFunc(statements[insert:], func(q string) bool {
		return strings.HasPrefix(q, "SELECT") && strings.Contains(q, "FROM memories_fts")
	}) {
		t.Errorf("no read of the index after the rebuild: %q", statements)
	}
}

// A reindex that fails after it deleted the old rows exits 1 and leaves the
// index as it was.
func TestSearchReindex_FailureKeepsTheOldIndex(t *testing.T) {
	a := testkit.New(t)
	testkit.AllowStaleIndex(t)
	a.CreateMemory(t, testkit.Title("word"))
	execOn(t, a, `UPDATE memories_fts SET title = 'old'`)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	deleted := false
	code, out, errOut := observedReindex(ctx, a, func(q string) {
		switch {
		case strings.HasPrefix(q, "DELETE FROM memories_fts"):
			deleted = true
		case strings.HasPrefix(q, "INSERT INTO memories_fts"):
			cancel()
		}
	})
	if !deleted || code != 1 || out != "Rebuilding search index...\n" || !strings.Contains(errOut, "klog search:") {
		t.Errorf("deleted %v, exit %d, stdout %q, stderr %q", deleted, code, out, errOut)
	}
	if n := countOf(t, a, `SELECT count(*) FROM memories_fts WHERE title = 'old'`); n != 1 {
		t.Errorf("the old index is gone: %d rows", n)
	}
}

func TestSearchReindex_Usage(t *testing.T) {
	env, _ := testEnv(t)
	for _, args := range [][]string{{"search"}, {"search", "memories"}, {"search", "reindex", "now"}} {
		if code, _, errOut := run(t, env, args...); code != 2 || !strings.Contains(errOut, "search reindex") {
			t.Errorf("%v: exit %d, stderr %q", args, code, errOut)
		}
	}
}
