package importer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/config"
	"github.com/diegovogel/klog/internal/secret"
	"github.com/diegovogel/klog/internal/sqlite"
	"github.com/diegovogel/klog/internal/store"
)

var importNow = time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)

type schemaGolden struct {
	Data struct {
		Migrations []string `json:"migrations"`
		Master     []struct {
			Type string `json:"type"`
			Name string `json:"name"`
			SQL  string `json:"sql"`
		} `json:"master"`
	} `json:"data"`
}

func readGolden(tb testing.TB, name string, v any) {
	tb.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "testdata", "golden", name))
	if err != nil {
		tb.Fatal(err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		tb.Fatal(err)
	}
}

// laravelApp is a stopped Laravel Klog in a temporary folder: its schema is
// the one PHP's migrations built (schema.json), its 2FA values are what PHP's
// casts stored (laravel_crypt.json).
type laravelApp struct {
	root, db string
	crypt    cryptGolden
	payload  map[string]string // golden case name to stored value
	plain    map[string][]byte
}

func newLaravelApp(t *testing.T, migrations []string) *laravelApp {
	t.Helper()
	a := &laravelApp{root: t.TempDir(), payload: map[string]string{}, plain: map[string][]byte{}}
	readGolden(t, "laravel_crypt.json", &a.crypt)
	for _, c := range a.crypt.Data.Encrypted {
		a.payload[c.Name] = c.Payload
		a.plain[c.Name], _ = base64.StdEncoding.DecodeString(c.PlaintextB64)
	}
	key := base64.StdEncoding.EncodeToString([]byte(a.crypt.Data.Keys.Current))
	a.write(t, ".env", "APP_NAME=Klog\nAPP_KEY=\"base64:"+key+"\"\nSESSION_SECURE_COOKIE=true\nDB_CONNECTION=sqlite\n")
	a.write(t, "storage/framework/down", "{}")
	a.db = filepath.Join(a.root, "storage", "database.sqlite")

	var schema schemaGolden
	readGolden(t, "schema.json", &schema)
	db := openRaw(t, a.db)
	defer db.Close()
	exec(t, db, `PRAGMA journal_mode = DELETE`)
	for _, kind := range []string{"table", "index", "trigger", "view"} {
		for _, m := range schema.Data.Master {
			if m.Type != kind || m.SQL == "" || strings.HasPrefix(m.Name, "sqlite_") || strings.HasPrefix(m.Name, "memories_fts_") {
				continue
			}
			exec(t, db, m.SQL)
		}
	}
	for i, m := range migrations {
		exec(t, db, `INSERT INTO migrations (id, migration, batch) VALUES (?, ?, 1)`, i+1, m)
	}
	return a
}

func (a *laravelApp) write(t *testing.T, rel, content string) {
	t.Helper()
	p := filepath.Join(a.root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func openRaw(t *testing.T, path string) *sql.DB {
	t.Helper()
	dsn, err := sqlite.Default.DSN(path, sqlite.Write)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sqlite.Default.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	return db
}

func exec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

// seed fills the Laravel database with one row of every kind, in the shapes
// PHP writes.
func (a *laravelApp) seed(t *testing.T) {
	db := openRaw(t, a.db)
	defer db.Close()
	exec(t, db, `PRAGMA journal_mode = DELETE`)
	ts := "2026-01-10 09:30:00"
	exec(t, db, `INSERT INTO users (id, name, email, password, created_at, updated_at, role) VALUES (1, 'Admin', 'admin@example.com', '$2y$12$abc', ?, ?, 'admin')`, ts, ts)
	exec(t, db, `INSERT INTO users (id, name, email, password, created_at, updated_at, role, two_factor_method, two_factor_secret, two_factor_recovery_codes, two_factor_confirmed_at, remember_token, session_epoch)
		VALUES (2, 'Member', 'member@example.com', '$2y$12$def', ?, ?, 'member', 'authenticator', ?, ?, ?, 'rt', 3)`, ts, ts, a.payload["base32 secret"], a.payload["recovery hashes"], ts)
	// An email 2FA setup never confirmed: not a 2FA user (User::hasTwoFactorEnabled).
	exec(t, db, `INSERT INTO users (id, name, email, password, created_at, updated_at, role, two_factor_method)
		VALUES (3, 'Unconfirmed', 'unconfirmed@example.com', '$2y$12$ghi', ?, ?, 'member', 'email')`, ts, ts)
	exec(t, db, `INSERT INTO users (id, name, email, password, role) VALUES (5, 'Gone', 'gone@example.com', 'x', 'member')`)
	exec(t, db, `DELETE FROM users WHERE id = 5`)
	exec(t, db, `INSERT INTO user_invites (id, user_id, token, expires_at, created_at, updated_at) VALUES (1, 2, ?, '2026-01-12 09:30:00', ?, ?)`, strings.Repeat("t", 64), ts, ts)
	exec(t, db, `INSERT INTO memories (id, title, content, created_at, updated_at, memory_date, user_id) VALUES (1, 'Café', '<p>Hi</p>', ?, ?, '2026-01-15 00:00:00', 1)`, ts, ts)
	exec(t, db, `INSERT INTO memories (id, title, content, created_at, updated_at, deleted_at, memory_date, user_id) VALUES (2, NULL, '<img src=x onerror=alert(1)>', ?, ?, ?, '2025-12-31 00:00:00', 2)`, ts, ts, ts)
	exec(t, db, `INSERT INTO media (id, mediable_type, mediable_id, filename, original_filename, mime_type, size, disk, path, type, metadata, "order", created_at, updated_at, processing_status)
		VALUES (1, 'App\Models\Memory', 1, 'a', 'IMG.HEIC', 'image/heic', 5, 'local', 'uploads/2026/01/a.heic', 'image', '{"width":1}', 0, ?, ?, 'pending')`, ts, ts)
	exec(t, db, `INSERT INTO web_clippings (id, memory_id, url, created_at, updated_at, title, content, fetch_attempts, screenshot_attempts)
		VALUES (1, 1, 'https://example.com/', ?, ?, 'Example', '<p>x</p>', 2, 14)`, ts, ts)
	exec(t, db, `INSERT INTO media (id, mediable_type, mediable_id, filename, original_filename, mime_type, size, disk, path, type, "order", created_at, updated_at, processing_status)
		VALUES (2, 'App\Models\WebClipping', 1, 's', 's.png', 'image/png', 3, 'local', 'screenshots/s.png', 'image', 0, ?, ?, 'complete')`, ts, ts)
	exec(t, db, `INSERT INTO tags (id, name, slug, created_at, updated_at) VALUES (1, 'Birthday', 'birthday', ?, ?)`, ts, ts)
	exec(t, db, `INSERT INTO memory_tag (id, memory_id, tag_id) VALUES (1, 1, 1)`)
	exec(t, db, `INSERT INTO children (id, name, created_at, updated_at) VALUES (1, 'Ada', ?, ?)`, ts, ts)
	exec(t, db, `INSERT INTO child_memory (id, child_id, memory_id) VALUES (1, 1, 1)`)
	exec(t, db, `INSERT INTO upload_sessions (id, user_id, original_filename, mime_type, total_size, total_chunks, received_chunks, received_chunk_indices, disk, created_at, updated_at)
		VALUES ('0190a1b2-0000-7000-8000-000000000001', 1, 'v.mov', 'video/quicktime', 10, 2, 1, '[0]', 'local', ?, ?)`, ts, ts)
	exec(t, db, `INSERT INTO upload_sessions (id, user_id, original_filename, mime_type, total_size, total_chunks, received_chunks, received_chunk_indices, disk, created_at, updated_at)
		VALUES ('0190a1b2-0000-7000-8000-000000000002', 1, 'lost.jpg', 'image/jpeg', 10, 2, 2, '[0,1]', 'local', ?, ?)`, ts, ts)
	exec(t, db, `INSERT INTO upload_sessions (id, user_id, original_filename, mime_type, total_size, total_chunks, received_chunks, received_chunk_indices, disk, path, completed_at, created_at, updated_at)
		VALUES ('0190a1b2-0000-7000-8000-000000000003', 1, 'done.jpg', 'image/jpeg', 4, 1, 1, '[0]', 'local', 'uploads/2026/01/done.jpg', ?, ?, ?)`, ts, ts, ts)
	exec(t, db, `INSERT INTO app_settings (id, key, value, created_at, updated_at) VALUES (1, 'maintainer_email', NULL, ?, ?)`, ts, ts)
	exec(t, db, `INSERT INTO two_factor_remembered_devices (id, user_id, token_hash, expires_at) VALUES (1, 2, 'h', ?)`, ts)
	exec(t, db, `INSERT INTO memories_fts (rowid, title, content, tag_names, clipping_urls) VALUES (1, 'Café', 'Hi', 'Birthday', 'https://example.com/')`)

	a.write(t, "storage/app/private/uploads/2026/01/a.heic", "heic!")
	a.write(t, "storage/app/private/screenshots/s.png", "png")
	a.write(t, "storage/app/private/uploads/2026/01/done.jpg", "jpeg")
	a.write(t, "storage/app/private/uploads/chunks/0190a1b2-0000-7000-8000-000000000001/0.part", "chunk0")
	a.write(t, "storage/app/private/stray.txt", "nobody")
}

func testBox(t *testing.T) (*secret.Box, secret.Key) {
	t.Helper()
	k, err := secret.ParseKey(secret.New(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{3}, 32))))
	if err != nil {
		t.Fatal(err)
	}
	box, err := secret.NewBox(rand.NewChaCha8([32]byte{1}), k)
	if err != nil {
		t.Fatal(err)
	}
	return box, k
}

func options(t *testing.T, a *laravelApp, to string) Options {
	box, _ := testBox(t)
	return Options{From: a.root, To: to, Box: box, Now: func() time.Time { return importNow }, Driver: sqlite.Default}
}

// treeHashes lists every file under root with its SHA-256.
func treeHashes(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(b)
		out[p] = hex.EncodeToString(sum[:])
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestImport_CopiesEverything(t *testing.T) {
	a := newLaravelApp(t, laravelMigrations)
	a.seed(t)
	before := treeHashes(t, a.root)
	// An existing folder that others may read: the files made in it are
	// still the owner's alone.
	to := filepath.Join(t.TempDir(), "data")
	if err := os.Mkdir(to, 0o755); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	rep, err := Run(ctx, options(t, a, to))
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	rep.Print(&out)
	if !rep.OK() {
		t.Fatalf("import not OK:\n%s", out.String())
	}
	if rep.ConfigLine != "KLOG_SESSION_SECURE_COOKIE=true" {
		t.Errorf("config line %q", rep.ConfigLine)
	}
	if !slices.Equal(rep.TwoFactorUsers, []int64{2}) || rep.JobsQueued != 1 || rep.CopiedFiles != 4 {
		t.Errorf("report: 2FA users %v, jobs %d, files %d\n%s", rep.TwoFactorUsers, rep.JobsQueued, rep.CopiedFiles, out.String())
	}
	if !slices.Equal(rep.ExtraFiles, []string{"stray.txt"}) || !slices.Equal(rep.MissingChunks, []string{"0190a1b2-0000-7000-8000-000000000002"}) {
		t.Errorf("extra %v, missing chunks %v", rep.ExtraFiles, rep.MissingChunks)
	}
	if !slices.Equal(rep.UnsafeContent, []string{"memory 2"}) || !strings.Contains(out.String(), "memory 2") {
		t.Errorf("content failing the stored-content check: %v\n%s", rep.UnsafeContent, out.String())
	}
	// A stopped data folder is one database file (architecture 4.6, 8.3).
	wantDatabases(t, to, "klog.sqlite")
	if st, err := os.Stat(filepath.Join(to, "klog.sqlite")); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("imported database: %v, %v; want mode 0600", st, err)
	}
	if after := treeHashes(t, a.root); !maps.Equal(before, after) {
		t.Fatalf("the Laravel folder changed:\nbefore %v\nafter  %v", before, after)
	}

	db, err := store.Open(ctx, filepath.Join(to, "klog.sqlite"), sqlite.Default, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	q := db.Read()
	text := func(query string, args ...any) string {
		t.Helper()
		var s sql.Null[string]
		if err := q.QueryRowContext(ctx, query, args...).Scan(&s); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		return s.V
	}
	for query, want := range map[string]string{
		`SELECT memory_date FROM memories WHERE id = 1`:                   "2026-01-15 00:00:00",
		`SELECT created_at FROM memories WHERE id = 1`:                    "2026-01-10 09:30:00",
		`SELECT deleted_at FROM memories WHERE id = 2`:                    "2026-01-10 09:30:00",
		`SELECT title FROM memories WHERE id = 1`:                         "Café",
		`SELECT mediable_type FROM media WHERE id = 1`:                    "memory",
		`SELECT mediable_type FROM media WHERE id = 2`:                    "web_clipping",
		`SELECT metadata FROM media WHERE id = 1`:                         `{"width":1}`,
		`SELECT password FROM users WHERE id = 2`:                         "$2y$12$def",
		`SELECT remember_token FROM users WHERE id = 2`:                   "rt",
		`SELECT session_epoch FROM users WHERE id = 2`:                    "3",
		`SELECT token FROM user_invites WHERE id = 1`:                     strings.Repeat("t", 64),
		`SELECT received_chunk_indices FROM upload_sessions WHERE id = ?`: "[0]",
		`SELECT payload FROM jobs WHERE kind = 'optimize_media'`:          `{"media_id":1}`,
		`SELECT clipping_urls FROM memories_fts WHERE rowid = 1`:          "https://example.com/",
	} {
		var args []any
		if strings.Contains(query, "?") {
			args = []any{"0190a1b2-0000-7000-8000-000000000001"}
		}
		if got := text(query, args...); got != want {
			t.Errorf("%s = %q, want %q", query, got, want)
		}
	}
	var seq int64
	if err := q.QueryRowContext(ctx, `SELECT seq FROM sqlite_sequence WHERE name = 'users'`).Scan(&seq); err != nil || seq != 5 {
		t.Errorf("users sequence %d, %v; want 5 (a deleted id is never reused)", seq, err)
	}

	box, _ := testBox(t)
	for column, golden := range map[string]string{"two_factor_secret": "base32 secret", "two_factor_recovery_codes": "recovery hashes"} {
		sealed := text(`SELECT ` + column + ` FROM users WHERE id = 2`)
		got, err := box.Open(sealed, "users."+column+":2")
		if err != nil || !bytes.Equal(got, a.plain[golden]) {
			t.Errorf("%s opens to %q, %v; want %q", column, got, err, a.plain[golden])
		}
		if _, err := box.Open(sealed, "users."+column+":1"); err == nil {
			t.Errorf("%s opens for another row", column)
		}
	}

	for rel, want := range map[string]string{
		"media/uploads/2026/01/a.heic":                       "heic!",
		"media/screenshots/s.png":                            "png",
		"media/uploads/2026/01/done.jpg":                     "jpeg",
		"chunks/0190a1b2-0000-7000-8000-000000000001/0.part": "chunk0",
	} {
		p := filepath.Join(to, rel)
		b, err := os.ReadFile(p)
		if err != nil || string(b) != want {
			t.Errorf("%s: %q, %v", rel, b, err)
			continue
		}
		if st, _ := os.Stat(p); st.Mode().Perm() != 0o600 {
			t.Errorf("%s mode %v", rel, st.Mode().Perm())
		}
	}
	// Every folder the import made is the owner's alone.
	err = filepath.WalkDir(to, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() || p == to {
			return err
		}
		if info, err := d.Info(); err != nil || info.Mode().Perm() != 0o700 {
			t.Errorf("%s: %v, %v; want mode 0700", p, info.Mode().Perm(), err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// An id position is carried only for a table whose rows are.
	if got := text(`SELECT group_concat(name) FROM sqlite_sequence WHERE name IN ('two_factor_remembered_devices', 'migrations')`); got != "" {
		t.Errorf("sequences carried over for %s", got)
	}
	if _, err := os.Stat(filepath.Join(to, "media", "stray.txt")); err == nil {
		t.Error("a file no row names was copied")
	}

	// Running twice refuses: the target has a database.
	if _, err := Run(ctx, options(t, a, to)); err == nil || !strings.Contains(err.Error(), "already has a database") {
		t.Errorf("second run: %v", err)
	}
}

// TestImport_SourceChangedDuringImport: a write to the Laravel database
// while the import runs (a task that started before `artisan down`) fails
// the import (architecture 14, step 2).
func TestImport_SourceChangedDuringImport(t *testing.T) {
	a := newLaravelApp(t, laravelMigrations)
	a.seed(t)
	o := options(t, a, filepath.Join(t.TempDir(), "data"))
	o.afterCopy = func() {
		db := openRaw(t, a.db)
		defer db.Close()
		exec(t, db, `PRAGMA journal_mode = DELETE`)
		exec(t, db, `UPDATE web_clippings SET fetch_attempts = fetch_attempts + 1`)
	}
	rep, err := Run(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	rep.Print(&out)
	if rep.OK() || !slices.ContainsFunc(rep.Failures, func(f string) bool { return strings.Contains(f, "changed during the import") }) {
		t.Fatalf("a source written during the import: OK %v, failures %v\n%s", rep.OK(), rep.Failures, out.String())
	}
	wantDatabases(t, o.To, unfinishedName)
}

// The database has its real name only once everything else is done, so an
// import that is cut off (a dropped connection, a reboot) leaves none that a
// server would open.
func TestImport_NamesTheDatabaseLast(t *testing.T) {
	a := newLaravelApp(t, laravelMigrations)
	a.seed(t)
	o := options(t, a, filepath.Join(t.TempDir(), "data"))
	looked := false
	o.afterCopy = func() {
		looked = true
		wantDatabases(t, o.To, unfinishedName)
	}
	rep, err := Run(context.Background(), o)
	if err != nil || !rep.OK() || !looked {
		t.Fatalf("import: %v, looked %v", err, looked)
	}
	wantDatabases(t, o.To, "klog.sqlite")
}

// An import that fails while it names the database is a failed one: the name
// is taken back.
// Not parallel: it swaps the package's syncPath.
func TestImport_TakesTheNameBackWhenItCannotSync(t *testing.T) {
	a := newLaravelApp(t, laravelMigrations)
	a.seed(t)
	o := options(t, a, filepath.Join(t.TempDir(), "data"))
	syncPath = func(p string) error {
		if _, err := os.Stat(filepath.Join(p, "klog.sqlite")); err == nil {
			return errors.New("no space left")
		}
		return store.SyncPath(p)
	}
	t.Cleanup(func() { syncPath = store.SyncPath })
	rep, err := Run(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	if rep.OK() || len(rep.Failures) != 1 || !strings.Contains(rep.Failures[0], "no space left") {
		t.Errorf("OK %v, failures %v", rep.OK(), rep.Failures)
	}
	wantDatabases(t, o.To, unfinishedName)
}

// wantDatabases checks the names of every database file in a data folder,
// SQLite's own companions included.
func wantDatabases(t *testing.T, dir string, want ...string) {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "*.sqlite*"))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range paths {
		got = append(got, filepath.Base(p))
	}
	if !slices.Equal(got, want) {
		t.Errorf("databases in the data folder: %v, want %v", got, want)
	}
}

// searchRows reads a memories_fts table as text, by rowid.
func searchRows(t *testing.T, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}) []string {
	t.Helper()
	rows, err := q.QueryContext(context.Background(), `SELECT rowid, CAST(title AS TEXT), CAST(content AS TEXT),
CAST(tag_names AS TEXT), CAST(clipping_urls AS TEXT) FROM memories_fts ORDER BY rowid`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id int64
		var title, content, tags, urls sql.Null[string]
		if err := rows.Scan(&id, &title, &content, &tags, &urls); err != nil {
			t.Fatal(err)
		}
		out = append(out, strconv.FormatInt(id, 10)+"|"+title.V+"|"+content.V+"|"+tags.V+"|"+urls.V)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestImport_SearchIndexRebuilt: step 6 rebuilds the search index from the
// imported rows and checks it. Where PHP's index is right, the rows equal
// PHP's; where it drifted (a stale title and tag list, a row of a trashed
// memory and one of no memory, a live memory without a row), the import
// writes what the Go app would (no trashed tag or clipping), and
// the count line says the table was rebuilt rather than failing on it.
func TestImport_SearchIndexRebuilt(t *testing.T) {
	ctx := context.Background()
	importSearch := func(t *testing.T, a *laravelApp) ([]string, *Report) {
		t.Helper()
		to := filepath.Join(t.TempDir(), "data")
		rep, err := Run(ctx, options(t, a, to))
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		rep.Print(&out)
		if !rep.OK() {
			t.Fatalf("import not OK:\n%s", out.String())
		}
		if !strings.Contains(out.String(), "rebuilt from the imported memories (step 6), not copied") {
			t.Errorf("the count table does not say the index was rebuilt:\n%s", out.String())
		}
		db, err := store.Open(ctx, filepath.Join(to, "klog.sqlite"), sqlite.Default, store.Options{})
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if err := store.CheckSearchIndex(ctx, db.Read()); err != nil {
			t.Errorf("imported index: %v", err)
		}
		return searchRows(t, db.Read()), rep
	}

	t.Run("equal to PHP's", func(t *testing.T) {
		a := newLaravelApp(t, laravelMigrations)
		a.seed(t)
		src := openRaw(t, a.db)
		want := searchRows(t, src)
		src.Close()
		got, _ := importSearch(t, a)
		if !slices.Equal(got, want) || len(want) != 1 {
			t.Errorf("search rows %q, want PHP's %q", got, want)
		}
	})

	t.Run("drifted", func(t *testing.T) {
		a := newLaravelApp(t, laravelMigrations)
		a.seed(t)
		src := openRaw(t, a.db)
		exec(t, src, `PRAGMA journal_mode = DELETE`)
		ts := "2026-01-11 09:30:00"
		exec(t, src, `INSERT INTO memories (id, title, content, created_at, updated_at, memory_date, user_id) VALUES (3, 'Later', '<p>Dishes</p>', ?, ?, '2026-01-12 00:00:00', 1)`, ts, ts)
		exec(t, src, `INSERT INTO tags (id, name, slug, created_at, updated_at, deleted_at) VALUES (2, 'Old', 'old', ?, ?, ?)`, ts, ts, ts)
		exec(t, src, `INSERT INTO memory_tag (id, memory_id, tag_id) VALUES (2, 1, 2)`)
		exec(t, src, `INSERT INTO memory_tag (id, memory_id, tag_id) VALUES (3, 3, 1)`)
		exec(t, src, `INSERT INTO web_clippings (id, memory_id, url, created_at, updated_at, deleted_at, fetch_attempts, screenshot_attempts)
			VALUES (2, 1, 'https://gone.example/', ?, ?, ?, 0, 0)`, ts, ts, ts)
		exec(t, src, `UPDATE memories_fts SET tag_names = 'Stale', title = 'Old title' WHERE rowid = 1`)
		exec(t, src, `INSERT INTO memories_fts (rowid, title, content, tag_names, clipping_urls) VALUES (2, '', 'trashed', '', '')`)
		exec(t, src, `INSERT INTO memories_fts (rowid, title, content, tag_names, clipping_urls) VALUES (4, 'Nobody', '', '', '')`)
		src.Close()

		got, rep := importSearch(t, a)
		want := []string{"1|Café|Hi|Birthday|https://example.com/", "3|Later|Dishes|Birthday|"}
		if !slices.Equal(got, want) {
			t.Errorf("search rows %q, want %q", got, want)
		}
		found := false
		for _, c := range rep.Counts {
			if c.Table == "memories_fts" {
				found = true
				if c.Source != 3 || c.Target != 2 {
					t.Errorf("memories_fts counted %d, %d; want 3, 2", c.Source, c.Target)
				}
			}
		}
		if !found {
			t.Error("the report has no memories_fts count line")
		}
	})
}

// TestLaravelReads_Prepare prepares every statement the importer runs on
// the Laravel database (each const named ...SQL in the package, and store's
// counts, which the report runs on it too) against a database built from Laravel's own schema (schema.json).
// They read Laravel's schema, so store's TestQueries_Prepare cannot.
func TestLaravelReads_Prepare(t *testing.T) {
	a := newLaravelApp(t, laravelMigrations)
	db := openRaw(t, a.db)
	defer db.Close()
	queries := map[string]string{}
	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range paths {
		if strings.HasSuffix(p, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			g, ok := d.(*ast.GenDecl)
			if !ok || g.Tok != token.CONST {
				continue
			}
			for _, spec := range g.Specs {
				vs := spec.(*ast.ValueSpec)
				for i, name := range vs.Names {
					if !strings.HasSuffix(name.Name, "SQL") {
						continue
					}
					lit, ok := vs.Values[i].(*ast.BasicLit)
					if !ok {
						t.Fatalf("%s: %s is not a string literal", p, name.Name)
					}
					queries[name.Name], _ = strconv.Unquote(lit.Value)
				}
			}
		}
	}
	if len(queries) < 13 {
		t.Fatalf("found only %d statements: the scan is broken", len(queries))
	}
	for name, q := range queries {
		stmt, err := db.Prepare(q)
		if err != nil {
			t.Errorf("%s does not prepare on Laravel's schema: %v", name, err)
			continue
		}
		stmt.Close()
	}
	// The report counts the source with store's own statements.
	for _, table := range append(slices.Clone(store.Tables), "memories_fts") {
		if _, err := store.CountRows(context.Background(), db, table); err != nil {
			t.Errorf("counting Laravel's %s: %v", table, err)
		}
	}
}

// The importer refuses a Laravel database that lacks any of these
// migrations; the list must stay Laravel's.
func TestLaravelMigrations_MatchSchemaGolden(t *testing.T) {
	var want schemaGolden
	readGolden(t, "schema.json", &want)
	if !slices.Equal(laravelMigrations, want.Data.Migrations) {
		t.Fatalf("laravelMigrations differs from schema.json:\n got %v\nwant %v", laravelMigrations, want.Data.Migrations)
	}
}

func TestImport_RefusesUnmigratedSource(t *testing.T) {
	strip := "2026_12_14_234722_strip_attributes_from_web_clipping_content"
	if !slices.Contains(laravelMigrations, strip) {
		t.Fatalf("%s is not a Laravel migration any more", strip)
	}
	without := slices.DeleteFunc(slices.Clone(laravelMigrations), func(m string) bool { return m == strip })
	a := newLaravelApp(t, without)
	to := filepath.Join(t.TempDir(), "data")
	_, err := Run(context.Background(), options(t, a, to))
	if err == nil || !strings.Contains(err.Error(), strip) {
		t.Fatalf("unmigrated source: %v", err)
	}
	wantDatabases(t, to)

	b := newLaravelApp(t, append(slices.Clone(laravelMigrations), "2099_01_01_000000_from_the_future"))
	if _, err := Run(context.Background(), options(t, b, filepath.Join(t.TempDir(), "d"))); err == nil || !strings.Contains(err.Error(), "does not know") {
		t.Fatalf("source with an unknown migration: %v", err)
	}
}

func TestImport_RefusesARunningSource(t *testing.T) {
	ctx := context.Background()
	a := newLaravelApp(t, laravelMigrations)
	if err := os.Remove(filepath.Join(a.root, "storage", "framework", "down")); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(ctx, options(t, a, filepath.Join(t.TempDir(), "d"))); err == nil || !strings.Contains(err.Error(), "artisan down") {
		t.Errorf("without the down marker: %v", err)
	}
	a.write(t, "storage/framework/down", "{}")
	a.write(t, "storage/database.sqlite-journal", "")
	if _, err := Run(ctx, options(t, a, filepath.Join(t.TempDir(), "d"))); err == nil || !strings.Contains(err.Error(), "-journal") {
		t.Errorf("beside a journal: %v", err)
	}
}

func TestImport_RefusesANonEmptyTarget(t *testing.T) {
	a := newLaravelApp(t, laravelMigrations)
	to := t.TempDir()
	if err := os.WriteFile(filepath.Join(to, "klog.sqlite"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(context.Background(), options(t, a, to)); err == nil {
		t.Fatal("imported onto an existing database")
	}

	// A file an earlier attempt left, with no database: refused before any
	// row is written, not after the copy trips over it.
	a.seed(t)
	leftover := t.TempDir()
	if err := os.MkdirAll(filepath.Join(leftover, "media", "uploads", "2026", "01"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(leftover, "media", "uploads", "2026", "01", "a.heic"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(context.Background(), options(t, a, leftover)); err == nil || !strings.Contains(err.Error(), "not empty") {
		t.Fatalf("a target holding a leftover file: %v", err)
	}
	wantDatabases(t, leftover)
}

// A file anyone left in the target, not only a database or a folder, refuses
// it: only the lock file is expected there.
func TestImport_RefusesATargetWithAStrayFile(t *testing.T) {
	a := newLaravelApp(t, laravelMigrations)
	to := t.TempDir()
	if err := os.WriteFile(filepath.Join(to, "notes.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(context.Background(), options(t, a, to)); err == nil || !strings.Contains(err.Error(), "not empty") {
		t.Fatalf("a target holding a stray file: %v", err)
	}
}

// The sealed 2FA columns open only for their own row, whose id is written in
// decimal, as the app asks for it (ids below nine read the same in any base).
func TestImport_SealsForTheRowsOwnID(t *testing.T) {
	a := newLaravelApp(t, laravelMigrations)
	a.seed(t)
	db := openRaw(t, a.db)
	exec(t, db, `INSERT INTO users (id, name, email, password, role, two_factor_method, two_factor_secret, two_factor_confirmed_at)
		VALUES (12, 'Twelfth', 'twelfth@example.com', 'x', 'member', 'authenticator', ?, '2026-01-10 09:30:00')`, a.payload["base32 secret"])
	db.Close()
	to := filepath.Join(t.TempDir(), "data")
	if rep, err := Run(context.Background(), options(t, a, to)); err != nil || !rep.OK() {
		t.Fatalf("import: %v", err)
	}
	stored := openRaw(t, filepath.Join(to, "klog.sqlite"))
	defer stored.Close()
	var sealed string
	if err := stored.QueryRow(`SELECT two_factor_secret FROM users WHERE id = 12`).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	box, _ := testBox(t)
	if got, err := box.Open(sealed, "users.two_factor_secret:12"); err != nil || !bytes.Equal(got, a.plain["base32 secret"]) {
		t.Errorf("opens to %q, %v", got, err)
	}
}

// Every copy is read back and compared: one that differs fails the import,
// named, and is not counted.
func TestImport_ADamagedCopyFailsTheReport(t *testing.T) {
	a := newLaravelApp(t, laravelMigrations)
	a.seed(t)
	// Not parallel: it swaps the package's openCopy.
	t.Cleanup(func() { openCopy = (*os.Root).Open })
	openCopy = func(dst *os.Root, name string) (*os.File, error) {
		// The same length, one byte changed; and the chunk cut short.
		content, err := dst.ReadFile(name)
		if err != nil {
			return nil, err
		}
		switch filepath.Base(name) {
		case "s.png":
			content[0]++
		case "0.part":
			content = content[1:]
		}
		if err := dst.WriteFile(name, content, 0o600); err != nil {
			return nil, err
		}
		return dst.Open(name)
	}
	rep, err := Run(context.Background(), options(t, a, filepath.Join(t.TempDir(), "data")))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"media 2: screenshots/s.png", "upload session 0190a1b2-0000-7000-8000-000000000001: uploads/chunks/0190a1b2-0000-7000-8000-000000000001/0.part"}
	if rep.OK() || !slices.Equal(rep.MismatchedFiles, want) || rep.CopiedFiles != 2 {
		t.Errorf("OK %v, %d copied, mismatched %q", rep.OK(), rep.CopiedFiles, rep.MismatchedFiles)
	}
}

// A copy that cannot be read back was not verified, and the import fails.
func TestImport_ACopyThatCannotBeReadBackFails(t *testing.T) {
	for name, open := range map[string]func(*os.Root, string) (*os.File, error){
		"no open": func(*os.Root, string) (*os.File, error) { return nil, errors.New("no open") },
		// A finished upload's file may be missing in Laravel, never in the copy.
		"gone": func(dst *os.Root, name string) (*os.File, error) {
			if strings.HasSuffix(name, "done.jpg") {
				return nil, fs.ErrNotExist
			}
			return dst.Open(name)
		},
		// A folder opens and does not read.
		"no read": func(dst *os.Root, _ string) (*os.File, error) { return dst.Open(".") },
	} {
		t.Run(name, func(t *testing.T) {
			a := newLaravelApp(t, laravelMigrations)
			a.seed(t)
			// Not parallel: it swaps the package's openCopy.
			t.Cleanup(func() { openCopy = (*os.Root).Open })
			openCopy = open
			rep, err := Run(context.Background(), options(t, a, filepath.Join(t.TempDir(), "data")))
			if err == nil && rep.OK() {
				t.Errorf("imported: %d files verified", rep.CopiedFiles)
			}
		})
	}
}

// TestImport_FileCopyErrorFailsTheReport: an error while copying files comes
// after the rows are committed, so it is a failure in the report, never a
// report that reads "Import complete."
func TestImport_FileCopyErrorFailsTheReport(t *testing.T) {
	a := newLaravelApp(t, laravelMigrations)
	a.seed(t)
	// A folder where media 2's file should be: not a regular file.
	shot := filepath.Join(a.root, "storage", "app", "private", "screenshots", "s.png")
	if err := os.Remove(shot); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(shot, 0o700); err != nil {
		t.Fatal(err)
	}
	rep, err := Run(context.Background(), options(t, a, filepath.Join(t.TempDir(), "data")))
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	rep.Print(&out)
	if !strings.Contains(out.String(), "screenshots/s.png is not a regular file") {
		t.Errorf("the report does not say why:\n%s", out.String())
	}
	if rep.OK() || !strings.Contains(out.String(), "Import FAILED") || strings.Contains(out.String(), "Import complete") {
		t.Fatalf("a file copy error: OK %v, failures %v\n%s", rep.OK(), rep.Failures, out.String())
	}
}

func TestImport_DecryptFailureImportsNothing(t *testing.T) {
	a := newLaravelApp(t, laravelMigrations)
	a.seed(t)
	other := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{9}, 32))
	a.write(t, ".env", "APP_KEY=base64:"+other+"\n")
	to := filepath.Join(t.TempDir(), "data")
	rep, err := Run(context.Background(), options(t, a, to))
	if err != nil {
		t.Fatal(err)
	}
	if rep.OK() || len(rep.DecryptFailures) != 2 {
		t.Fatalf("OK %v, failures %v", rep.OK(), rep.DecryptFailures)
	}
	// Nothing was imported, so the report claims no queued job, 2FA user or
	// copied content.
	if rep.JobsQueued != 0 || len(rep.TwoFactorUsers) != 0 || len(rep.UnsafeContent) != 0 {
		t.Errorf("report of an import that wrote nothing: jobs %d, 2FA users %v, unsafe content %v",
			rep.JobsQueued, rep.TwoFactorUsers, rep.UnsafeContent)
	}
	if rep.ConfigLine != "SESSION_SECURE_COOKIE is unset: leave KLOG_SESSION_SECURE_COOKIE unset" {
		t.Errorf("config line %q", rep.ConfigLine)
	}
	if rep.SourceDB != a.db {
		t.Errorf("source database %q, want %q", rep.SourceDB, a.db)
	}
	wantDatabases(t, to)
}

// The .env can name a database outside the folder imported: the report says
// which one was read, or a copy imported beside its original reads as its own.
func TestImport_ReportNamesTheDatabaseRead(t *testing.T) {
	a := newLaravelApp(t, laravelMigrations)
	elsewhere := filepath.Join(t.TempDir(), "other.sqlite")
	if err := os.Rename(a.db, elsewhere); err != nil {
		t.Fatal(err)
	}
	env, err := os.ReadFile(filepath.Join(a.root, ".env"))
	if err != nil {
		t.Fatal(err)
	}
	a.write(t, ".env", string(env)+"DB_DATABASE="+elsewhere+"\n")
	rep, err := Run(context.Background(), options(t, a, filepath.Join(t.TempDir(), "data")))
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	rep.Print(&out)
	if !strings.Contains(out.String(), "\nLaravel database read: "+elsewhere+"\n") {
		t.Errorf("printed:\n%s", out.String())
	}
}

func TestImport_UnknownMediableTypeStops(t *testing.T) {
	a := newLaravelApp(t, laravelMigrations)
	db := openRaw(t, a.db)
	exec(t, db, `PRAGMA journal_mode = DELETE`)
	exec(t, db, `INSERT INTO media (id, mediable_type, mediable_id, filename, original_filename, mime_type, size, disk, path, type, "order", processing_status)
		VALUES (1, 'App\Models\Other', 1, 'a', 'a', 'image/png', 1, 'local', 'a.png', 'image', 0, 'complete')`)
	db.Close()
	_, err := Run(context.Background(), options(t, a, filepath.Join(t.TempDir(), "d")))
	if err == nil || !strings.Contains(err.Error(), "mediable_type") {
		t.Fatalf("unknown mediable_type: %v", err)
	}
}

func TestSecureCookieLine(t *testing.T) {
	for v, want := range map[string]string{"true": "KLOG_SESSION_SECURE_COOKIE=true", "(false)": "KLOG_SESSION_SECURE_COOKIE=false", "null": "SESSION_SECURE_COOKIE is empty: leave KLOG_SESSION_SECURE_COOKIE unset"} {
		got, err := secureCookieLine(laravelEnv{SecureCookie: v, HasSecure: true})
		if err != nil || got != want {
			t.Errorf("%q: %q, %v", v, got, err)
		}
	}
	if _, err := secureCookieLine(laravelEnv{SecureCookie: "yes", HasSecure: true}); err == nil {
		t.Error("an unclear value was accepted")
	}
}

func TestReadLaravelEnv(t *testing.T) {
	p := filepath.Join(t.TempDir(), ".env")
	content := "# c\nexport APP_KEY='base64:abc'\nAPP_PREVIOUS_KEYS=k1,k2 # old\nDB_DATABASE=\"/srv/db.sqlite\"\nMAIL_PASSWORD=ignored\n"
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	e, err := readLaravelEnv(p)
	if err != nil {
		t.Fatal(err)
	}
	// Empty quotes are an empty value, and a long line (a certificate, say)
	// does not end the reading; one past 1 MiB is an error, not a short file.
	for content, want := range map[string]string{
		"APP_KEY=\"\"\n": "",
		"APP_KEY=''\n":   "",
		// As phpdotenv reads a comment: after an empty value, glued to one,
		// and not inside quotes.
		"APP_KEY= # none\n":   "",
		"APP_KEY=#none\n":     "",
		"APP_KEY=a#c\n":       "a",
		"APP_KEY='a#c' # c\n": "a#c",
		// A byte order mark on the first line, which phpdotenv drops.
		"\ufeffAPP_KEY=bom\n": "bom",
		"X=" + strings.Repeat("x", 600<<10) + "\nAPP_KEY=after\n": "after",
		"X=" + strings.Repeat("x", 100<<10) + "\nAPP_KEY=after\n": "after",
	} {
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if got, err := readLaravelEnv(p); err != nil || got.AppKey != want {
			t.Errorf("%.20q: APP_KEY %q, %v; want %q", content, got.AppKey, err, want)
		}
	}
	if err := os.WriteFile(p, []byte("X="+strings.Repeat("x", 1<<20)+"\nAPP_KEY=after\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readLaravelEnv(p); err == nil {
		t.Error("a line past 1 MiB was passed over")
	}
	if e.AppKey != "base64:abc" || e.PreviousKeys != "k1,k2" || e.DBDatabase != "/srv/db.sqlite" || e.HasSecure {
		t.Fatalf("%+v", e)
	}
	if databasePath("/app", e) != "/srv/db.sqlite" || databasePath("/app", laravelEnv{}) != "/app/storage/database.sqlite" ||
		databasePath("/app", laravelEnv{DBDatabase: "db/x.sqlite"}) != "/app/db/x.sqlite" {
		t.Fatal("databasePath")
	}
}

func TestArtisanProcesses(t *testing.T) {
	proc := t.TempDir()
	from := t.TempDir()
	mk := func(pid, cwd, cmdline string) {
		dir := filepath.Join(proc, pid)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(cwd, filepath.Join(dir, "cwd")); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "cmdline"), []byte(cmdline), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	real, _ := filepath.EvalSymlinks(from)
	mk("12", real, "php\x00artisan\x00clippings:screenshot\x00")
	mk("13", real, "php-fpm\x00")
	mk("14", "/elsewhere", "php\x00artisan\x00")
	if err := os.MkdirAll(filepath.Join(proc, "self"), 0o700); err != nil {
		t.Fatal(err)
	}
	pids, err := artisanProcesses(proc, from)
	if err != nil || !slices.Equal(pids, []string{"12"}) {
		t.Fatalf("pids %v, %v", pids, err)
	}
}

// Codex review: only the deepest folder of uploads/2026/01/a.heic was synced,
// so a power cut after the import could lose the uploads or 2026 entry.
// Not parallel: it swaps the package's syncPath.
func TestImport_SyncsEveryCreatedFolder(t *testing.T) {
	a := newLaravelApp(t, laravelMigrations)
	a.seed(t)
	to := filepath.Join(t.TempDir(), "data")
	// A deep chain of folders: the order below is no accident then.
	a.write(t, "storage/app/private/uploads/2025/12/a/b/c/d/deep.jpg", "deep")
	a.edit(t, `UPDATE media SET path = 'uploads/2025/12/a/b/c/d/deep.jpg', filename = 'deep.jpg', size = 4 WHERE id = 1`)

	var mu sync.Mutex
	synced := map[string]bool{}
	var order []string
	syncPath = func(p string) error {
		mu.Lock()
		synced[p] = true
		order = append(order, p)
		mu.Unlock()
		return store.SyncPath(p)
	}
	t.Cleanup(func() { syncPath = store.SyncPath })

	if _, err := Run(context.Background(), options(t, a, to)); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{
		"media/uploads", "media/uploads/2026", "media/uploads/2026/01", "media",
		"chunks/0190a1b2-0000-7000-8000-000000000001", "chunks", "",
	} {
		if !synced[filepath.Join(to, d)] {
			t.Errorf("%s was not synced; synced: %v", filepath.Join(to, d), synced)
		}
	}
	// The new data folder is its owner's alone.
	if fi, err := os.Stat(to); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("%s: %v, %v", to, fi, err)
	}
	// A folder is synced after the folders inside it, so its entries for
	// them are on disk when it is.
	for i, p := range order {
		for _, later := range order[i+1:] {
			if strings.HasPrefix(later, p+string(filepath.Separator)) {
				t.Errorf("%s was synced before %s", p, later)
			}
		}
	}
}

// Codex review: a session whose chunk folder exists but lacks a part its row
// records was not listed. Real rows hold the indices as strings, as
// UploadController.php stores the validated chunk_index.
func TestImport_ListsSessionsMissingARecordedChunk(t *testing.T) {
	a := newLaravelApp(t, laravelMigrations)
	a.seed(t)
	db := openRaw(t, a.db)
	ts := "2026-01-10 09:30:00"
	exec(t, db, `INSERT INTO upload_sessions (id, user_id, original_filename, mime_type, total_size, total_chunks, received_chunks, received_chunk_indices, disk, created_at, updated_at)
		VALUES ('0190a1b2-0000-7000-8000-000000000004', 1, 'half.mov', 'video/quicktime', 10, 3, 2, '["0","1"]', 'local', ?, ?)`, ts, ts)
	exec(t, db, `INSERT INTO upload_sessions (id, user_id, original_filename, mime_type, total_size, total_chunks, received_chunks, received_chunk_indices, disk, created_at, updated_at)
		VALUES ('0190a1b2-0000-7000-8000-000000000005', 1, 'ok.mov', 'video/quicktime', 10, 3, 2, '["0","1"]', 'local', ?, ?)`, ts, ts)
	db.Close()
	a.write(t, "storage/app/private/uploads/chunks/0190a1b2-0000-7000-8000-000000000004/0.part", "c0")
	a.write(t, "storage/app/private/uploads/chunks/0190a1b2-0000-7000-8000-000000000005/0.part", "c0")
	a.write(t, "storage/app/private/uploads/chunks/0190a1b2-0000-7000-8000-000000000005/1.part", "c1")

	rep, err := Run(context.Background(), options(t, a, filepath.Join(t.TempDir(), "data")))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"0190a1b2-0000-7000-8000-000000000002", "0190a1b2-0000-7000-8000-000000000004"}
	if got := slices.Sorted(slices.Values(rep.MissingChunks)); !slices.Equal(got, want) {
		t.Errorf("missing chunks %v, want %v", got, want)
	}
}

func TestHasEveryChunk(t *testing.T) {
	copied := map[string]bool{"0.part": true, "1.part": true}
	for indices, want := range map[string]bool{
		`[]`: true, `[0,1]`: true, `["0","1"]`: true, `["0",1]`: true,
		`[0,2]`: false, `["2"]`: false, `not json`: false, `[{}]`: false,
	} {
		if got := hasEveryChunk(indices, copied); got != want {
			t.Errorf("hasEveryChunk(%s) = %v, want %v", indices, got, want)
		}
	}
}

// Codex review: a target inside the Laravel folder was accepted, so the
// import wrote into the tree it must leave as it found it.
func TestImport_RefusesATargetInsideTheLaravelFolder(t *testing.T) {
	a := newLaravelApp(t, laravelMigrations)
	a.seed(t)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(filepath.Join(a.root, "storage"), link); err != nil {
		t.Fatal(err)
	}
	for _, to := range []string{
		a.root,
		filepath.Join(a.root, "data"),
		filepath.Join(a.root, "storage", "app", "private", "klog"),
		filepath.Join(link, "new", "data"),
	} {
		before := treeHashes(t, a.root)
		if _, err := Run(context.Background(), options(t, a, to)); err == nil || !strings.Contains(err.Error(), "inside the Laravel folder") {
			t.Errorf("--to=%s: err %v, want a refusal", to, err)
		}
		if after := treeHashes(t, a.root); !maps.Equal(before, after) {
			t.Errorf("--to=%s changed the Laravel folder", to)
		}
	}
	// A sibling whose name starts with the Laravel folder's is outside it.
	if _, err := Run(context.Background(), options(t, a, a.root+"-data")); err != nil {
		t.Errorf("a sibling folder was refused: %v", err)
	}
}

// Codex review: an existing target others could write was accepted, and
// serve refused it only after a "successful" import.
func TestImport_RefusesATargetOthersCanWrite(t *testing.T) {
	a := newLaravelApp(t, laravelMigrations)
	a.seed(t)
	to := filepath.Join(t.TempDir(), "data")
	if err := os.Mkdir(to, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(to, 0o777); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(context.Background(), options(t, a, to)); err == nil || !strings.Contains(err.Error(), "writable by group or others") {
		t.Fatalf("err %v, want a refusal", err)
	}
	if entries, _ := os.ReadDir(to); len(entries) != 0 {
		t.Errorf("the refused target got %d entries", len(entries))
	}
}

// Codex review: a failure inside store.Open after it created the database
// (an interrupted migration) left the file, so every retry was refused as
// a folder that already has a database.
// Not parallel: it swaps the package's openStore.
func TestImport_RemovesTheDatabaseWhenOpeningFails(t *testing.T) {
	a := newLaravelApp(t, laravelMigrations)
	a.seed(t)
	to := filepath.Join(t.TempDir(), "data")
	openStore = func(ctx context.Context, path string, drv sqlite.Driver, o store.Options) (*store.DB, error) {
		if db, err := store.Open(ctx, path, drv, o); err == nil {
			db.Close()
		}
		return nil, errors.New("migration interrupted")
	}
	t.Cleanup(func() { openStore = store.Open })
	if _, err := Run(context.Background(), options(t, a, to)); err == nil {
		t.Fatal("the failing open was not reported")
	}
	wantDatabases(t, to)
	// The cleanup never removes the lock file: a server started since may
	// hold it. It stays, and the retry below accepts it.
	if _, err := os.Stat(filepath.Join(to, config.LockName)); err != nil {
		t.Errorf("the lock file after the failed open: %v", err)
	}
	openStore = store.Open
	if rep, err := Run(context.Background(), options(t, a, to)); err != nil || !rep.OK() {
		t.Fatalf("the retry: %v", err)
	}
}

// lockTarget takes the target's lock as serve does (app.New with Lock).
func lockTarget(t *testing.T, to string) (*os.File, error) {
	t.Helper()
	root, err := os.OpenRoot(to)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	return config.LockDataDir(root, to)
}

// Codex review: only serve took klog.lock, so an import that passed its
// empty-target check as a server started on the same folder wrote the
// database beside it. A server holding the lock refuses the import before
// anything but the lock file is in the target; once it stops, the same
// target imports, the lock file it left counting as nothing.
func TestImport_RefusesATargetAServerHolds(t *testing.T) {
	a := newLaravelApp(t, laravelMigrations)
	a.seed(t)
	to := filepath.Join(t.TempDir(), "data")
	if err := os.Mkdir(to, 0o700); err != nil {
		t.Fatal(err)
	}
	server, err := lockTarget(t, to)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Run(context.Background(), options(t, a, to)); !errors.Is(err, config.ErrDataDirInUse) {
		t.Fatalf("import while a server holds the lock: %v, want ErrDataDirInUse", err)
	}
	if entries, _ := os.ReadDir(to); len(entries) != 1 || entries[0].Name() != config.LockName {
		t.Fatalf("the refused import left %v in the target", entries)
	}
	if err := server.Close(); err != nil {
		t.Fatal(err)
	}
	if rep, err := Run(context.Background(), options(t, a, to)); err != nil || !rep.OK() {
		t.Fatalf("the import once the server stopped: %v", err)
	}
}

// Codex review: the import holds klog.lock from before the database exists
// until Run returns, so a server started on the target at any point in
// between refuses instead of migrating the database or serving partial
// rows; Run releases it at the end.
// Not parallel: it swaps the package's openStore.
func TestImport_HoldsTheLockUntilItReturns(t *testing.T) {
	a := newLaravelApp(t, laravelMigrations)
	a.seed(t)
	to := filepath.Join(t.TempDir(), "data")
	var checks []string
	serveRefused := func(when string) {
		if f, err := lockTarget(t, to); !errors.Is(err, config.ErrDataDirInUse) {
			if f != nil {
				f.Close()
			}
			t.Errorf("a server started %s: %v, want ErrDataDirInUse", when, err)
		}
		checks = append(checks, when)
	}
	openStore = func(ctx context.Context, path string, drv sqlite.Driver, o store.Options) (*store.DB, error) {
		serveRefused("before the database is created")
		return store.Open(ctx, path, drv, o)
	}
	t.Cleanup(func() { openStore = store.Open })
	o := options(t, a, to)
	o.afterCopy = func() { serveRefused("after the rows and files are copied") }
	if rep, err := Run(context.Background(), o); err != nil || !rep.OK() {
		t.Fatalf("import: %v", err)
	}
	if len(checks) != 2 {
		t.Fatalf("checked %v", checks)
	}
	f, err := lockTarget(t, to)
	if err != nil {
		t.Fatalf("a server after the import: %v", err)
	}
	f.Close()
}

// The report lists, by id, every memory_date Go reads differently from PHP
// (architecture 14, step 7): none, a number where Laravel's column holds one,
// and a form only PHP's parser reads. They are copied and do not fail the
// import.
func TestImport_ListsDatesGoReadsDifferently(t *testing.T) {
	a := newLaravelApp(t, laravelMigrations)
	a.seed(t)
	db := openRaw(t, a.db)
	for id, date := range map[int]any{10: nil, 11: 20260114, 12: "15 January 2026", 13: 2460690.5, 14: "2026-01-15", 15: "2026-01-15 09:30:00"} {
		exec(t, db, `INSERT INTO memories (id, deleted_at, memory_date, user_id) VALUES (?, '2026-01-10 09:30:00', ?, 1)`, id, date)
	}
	db.Close()

	rep, err := Run(context.Background(), options(t, a, filepath.Join(t.TempDir(), "data")))
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	rep.Print(&out)
	want := "Memories whose memory_date Klog reads differently from PHP (copied; correct memory_date in the Laravel database, as YYYY-MM-DD HH:MM:SS text, then import again) (4):\n" +
		"  memory 10: no memory_date\n" +
		"  memory 11: memory_date is stored as a number, not as text\n" +
		"  memory 12: memory_date is in a form Klog does not read\n" +
		"  memory 13: memory_date is stored as a number, not as text\n"
	if !strings.Contains(out.String(), want) || !rep.OK() {
		t.Errorf("OK %v, printed:\n%s\nwant:\n%s", rep.OK(), out.String(), want)
	}
}
