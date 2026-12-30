package importer

// What the importer refuses, and what it leaves behind when it does: a
// cutover that stops has to say why and leave a target that the next try can
// use, with the Laravel folder untouched.

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/sqlite"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/storetest"
)

// edit changes the seeded Laravel database with foreign keys off, as rows
// written before them, or by hand, can break them.
func (a *laravelApp) edit(t *testing.T, queries ...string) {
	t.Helper()
	db := openRaw(t, a.db)
	defer db.Close()
	exec(t, db, `PRAGMA journal_mode = DELETE`)
	exec(t, db, `PRAGMA foreign_keys = OFF`)
	for _, q := range queries {
		exec(t, db, q)
	}
}

// refused runs an import that must stop with an error holding want, before
// any database is left in the target or anything changes in the source.
func refused(t *testing.T, a *laravelApp, o Options, want string) {
	t.Helper()
	before := treeHashes(t, a.root)
	rep, err := Run(context.Background(), o)
	if err == nil {
		var out bytes.Buffer
		rep.Print(&out)
		t.Fatalf("imported:\n%s", out.String())
	}
	if !strings.Contains(err.Error(), want) {
		t.Errorf("error %q, want one naming %q", err, want)
	}
	wantDatabases(t, o.To)
	if after := treeHashes(t, a.root); !maps.Equal(before, after) {
		t.Error("the Laravel folder changed")
	}
}

func TestImport_StopsAtARowItCannotCopy(t *testing.T) {
	const ts = "'2026-01-10 09:30:00'"
	for name, c := range map[string]struct {
		edit []string
		want string
	}{
		"an unknown role":              {[]string{`UPDATE users SET role = 'owner' WHERE id = 2`}, "user 2"},
		"an unknown two-factor method": {[]string{`UPDATE users SET two_factor_method = 'sms' WHERE id = 3`}, "user 3"},
		"an unknown media type":        {[]string{`UPDATE media SET type = 'document' WHERE id = 2`}, "media 2"},
		"an unknown processing status": {[]string{`UPDATE media SET processing_status = 'queued' WHERE id = 2`}, "media 2"},

		// A number column holding text, which SQLite allows.
		"a user's epoch":            {[]string{`UPDATE users SET session_epoch = 'x' WHERE id = 1`}, "session_epoch"},
		"an invite's user":          {[]string{`UPDATE user_invites SET user_id = 'x'`}, "user_id"},
		"a memory's user":           {[]string{`UPDATE memories SET user_id = 'x' WHERE id = 1`}, "user_id"},
		"a media size":              {[]string{`UPDATE media SET size = 'x' WHERE id = 1`}, "size"},
		"a clipping's tries":        {[]string{`UPDATE web_clippings SET fetch_attempts = 'x'`}, "fetch_attempts"},
		"a tag link":                {[]string{`UPDATE memory_tag SET tag_id = 'x'`}, "tag_id"},
		"a child link":              {[]string{`UPDATE child_memory SET child_id = 'x'`}, "child_id"},
		"an upload's chunks":        {[]string{`UPDATE upload_sessions SET total_chunks = 'x'`}, "total_chunks"},
		"a sequence":                {[]string{`UPDATE sqlite_sequence SET seq = 'x' WHERE name = 'users'`}, `"seq"`},
		"a table the report counts": {[]string{`DROP TABLE memories_fts`}, "counting the Laravel memories_fts"},

		// A column holding no text where Go needs one.
		"a tag without a name":    {[]string{`ALTER TABLE tags RENAME COLUMN name TO was`, `ALTER TABLE tags ADD COLUMN name TEXT`}, "CAST(name AS TEXT)"},
		"a child without a name":  {[]string{`ALTER TABLE children RENAME COLUMN name TO was`, `ALTER TABLE children ADD COLUMN name TEXT`}, "CAST(name AS TEXT)"},
		"a setting without a key": {[]string{`ALTER TABLE app_settings RENAME COLUMN key TO was`, `ALTER TABLE app_settings ADD COLUMN key TEXT`}, "CAST(key AS TEXT)"},

		// A row whose parent is gone: Go's schema enforces the reference.
		"a clipping of text tries": {[]string{`UPDATE web_clippings SET screenshot_attempts = 'x'`}, "screenshot_attempts"},
		"an invite of no user":     {[]string{`UPDATE user_invites SET user_id = 99`}, "invite 1"},
		"a memory of no user":      {[]string{`UPDATE memories SET user_id = 99 WHERE id = 1`}, "memory 1"},
		"a tag of no memory":       {[]string{`UPDATE memory_tag SET memory_id = 99`}, "memory_tag 1"},
		"a child of no memory":     {[]string{`UPDATE child_memory SET memory_id = 99`}, "child_memory 1"},
		"an upload of no user":     {[]string{`UPDATE upload_sessions SET user_id = 99`}, "upload session "},
		"two settings of one name": {[]string{`DROP INDEX IF EXISTS app_settings_key_unique`, `INSERT INTO app_settings (id, key, created_at) VALUES (2, 'maintainer_email', ` + ts + `)`}, "setting maintainer_email"},
		"two tags of one name":     {[]string{`DROP INDEX IF EXISTS tags_name_unique`, `INSERT INTO tags (id, name, slug) VALUES (2, 'Birthday', 'other')`}, "tag 2"},
		"two children of one name": {[]string{`DROP INDEX IF EXISTS children_name_unique`, `INSERT INTO children (id, name) VALUES (2, 'Ada')`}, "child 2"},
		"two users of one address": {[]string{`DROP INDEX IF EXISTS users_email_unique`, `UPDATE users SET email = 'admin@example.com' WHERE id = 3`}, "user 3"},
	} {
		t.Run(name, func(t *testing.T) {
			a := newLaravelApp(t, laravelMigrations)
			a.seed(t)
			a.edit(t, c.edit...)
			refused(t, a, options(t, a, filepath.Join(t.TempDir(), "data")), c.want)
		})
	}
}

func TestImport_RefusesASourceItCannotRead(t *testing.T) {
	key := "base64:" + base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{9}, 32))
	for name, c := range map[string]struct {
		change func(t *testing.T, a *laravelApp, o *Options)
		want   string
	}{
		"no .env": {func(t *testing.T, a *laravelApp, _ *Options) {
			if err := os.Remove(filepath.Join(a.root, ".env")); err != nil {
				t.Fatal(err)
			}
		}, "reading the Laravel .env"},
		"no APP_KEY": {func(t *testing.T, a *laravelApp, _ *Options) {
			a.write(t, ".env", "APP_NAME=Klog\n")
		}, "APP_KEY"},
		"an old key that is no key": {func(t *testing.T, a *laravelApp, _ *Options) {
			a.write(t, ".env", "APP_KEY="+key+"\nAPP_PREVIOUS_KEYS=base64:short\n")
		}, "previous key"},
		"a cookie setting that is neither": {func(t *testing.T, a *laravelApp, _ *Options) {
			a.write(t, ".env", "APP_KEY="+key+"\nSESSION_SECURE_COOKIE=maybe\n")
		}, "SESSION_SECURE_COOKIE"},
		"no database": {func(t *testing.T, a *laravelApp, _ *Options) {
			a.write(t, ".env", "APP_KEY="+key+"\nDB_DATABASE=gone.sqlite\n")
		}, "the Laravel database"},
		"a file that is no database": {func(t *testing.T, a *laravelApp, _ *Options) {
			a.write(t, "storage/database.sqlite", strings.Repeat("not a database\n", 100))
		}, "reading the Laravel migrations table"},
		"a write-ahead log beside the database": {func(t *testing.T, a *laravelApp, _ *Options) {
			a.write(t, "storage/database.sqlite-wal", "")
		}, "-wal exists"},
		"an artisan process still running": {func(t *testing.T, a *laravelApp, o *Options) {
			proc := t.TempDir()
			dir := filepath.Join(proc, "4321")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			real, err := filepath.EvalSymlinks(a.root)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(real, filepath.Join(dir, "cwd")); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "cmdline"), []byte("php\x00artisan\x00queue:work\x00"), 0o600); err != nil {
				t.Fatal(err)
			}
			o.ProcRoot = proc
		}, "process 4321 runs artisan"},
		"processes that cannot be listed": {func(t *testing.T, _ *laravelApp, o *Options) {
			o.ProcRoot = filepath.Join(t.TempDir(), "gone")
		}, "gone"},
		"no key to seal with": {func(_ *testing.T, _ *laravelApp, o *Options) {
			o.Box = nil
		}, "required"},
		"no clock": {func(_ *testing.T, _ *laravelApp, o *Options) {
			o.Now = nil
		}, "required"},
		"no driver": {func(_ *testing.T, _ *laravelApp, o *Options) {
			o.Driver.Open = nil
		}, "required"},
	} {
		t.Run(name, func(t *testing.T) {
			a := newLaravelApp(t, laravelMigrations)
			a.seed(t)
			o := options(t, a, filepath.Join(t.TempDir(), "data"))
			c.change(t, a, &o)
			refused(t, a, o, c.want)
		})
	}
}

// A file that cannot be copied comes after the rows are committed, so it
// goes into the report, which never reads as complete, and the rest is
// still copied.
func TestImport_ReportsFilesItCannotCopy(t *testing.T) {
	private := filepath.Join("storage", "app", "private")
	const chunked = "0190a1b2-0000-7000-8000-000000000001"
	for name, c := range map[string]struct {
		change func(t *testing.T, a *laravelApp)
		want   string // in the printed report
	}{
		"a media file that is gone": {func(t *testing.T, a *laravelApp) {
			if err := os.Remove(filepath.Join(a.root, private, "screenshots", "s.png")); err != nil {
				t.Fatal(err)
			}
		}, "media 2: screenshots/s.png"},
		"a path out of the folder": {func(t *testing.T, a *laravelApp) {
			a.edit(t, `UPDATE media SET path = '../../.env' WHERE id = 2`)
		}, `media 2: path "../../.env" leaves the media folder`},
		"a path with a backslash": {func(t *testing.T, a *laravelApp) {
			a.edit(t, `UPDATE media SET path = 'screenshots\s.png' WHERE id = 2`)
		}, "leaves the media folder"},
		"an upload id with a slash": {func(t *testing.T, a *laravelApp) {
			a.edit(t, `UPDATE upload_sessions SET id = 'a/b' WHERE id = '`+chunked+`'`)
		}, `upload session "a/b": the id is not a folder name`},
		"an upload id that is the folder above": {func(t *testing.T, a *laravelApp) {
			a.edit(t, `UPDATE upload_sessions SET id = '..' WHERE id = '`+chunked+`'`)
		}, `upload session "..": the id is not a folder name`},
		"two names of one file": {func(t *testing.T, a *laravelApp) {
			a.edit(t, `UPDATE media SET path = 'screenshots//s.png' WHERE id = 1`)
		}, "file exists"},
		"no private disk, with files named": {func(t *testing.T, a *laravelApp) {
			a.edit(t, `DELETE FROM upload_sessions`)
			if err := os.RemoveAll(filepath.Join(a.root, private)); err != nil {
				t.Fatal(err)
			}
		}, "the Laravel private disk"},
		"no private disk, with an unfinished upload": {func(t *testing.T, a *laravelApp) {
			a.edit(t, `DELETE FROM media`, `DELETE FROM upload_sessions WHERE path IS NOT NULL`)
			if err := os.RemoveAll(filepath.Join(a.root, private)); err != nil {
				t.Fatal(err)
			}
		}, "the Laravel private disk"},
		"a private disk that is a file, with no files named": {func(t *testing.T, a *laravelApp) {
			a.edit(t, `DELETE FROM media`, `DELETE FROM upload_sessions`)
			if err := os.RemoveAll(filepath.Join(a.root, private)); err != nil {
				t.Fatal(err)
			}
			a.write(t, private, "not a folder")
		}, "the Laravel private disk"},
		"an upload id that is a path": {func(t *testing.T, a *laravelApp) {
			a.edit(t, `UPDATE upload_sessions SET id = '../../..' WHERE id = '`+chunked+`'`)
		}, `upload session "../../..": the id is not a folder name`},
		"a file that links out of the folder": {func(t *testing.T, a *laravelApp) {
			shot := filepath.Join(a.root, private, "screenshots", "s.png")
			if err := os.Remove(shot); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(a.root, ".env"), shot); err != nil {
				t.Fatal(err)
			}
		}, "copying files: media 2"},
		"a chunk folder that is a file": {func(t *testing.T, a *laravelApp) {
			dir := filepath.Join(a.root, private, "uploads", "chunks", chunked)
			if err := os.RemoveAll(dir); err != nil {
				t.Fatal(err)
			}
			a.write(t, filepath.Join(private, "uploads", "chunks", chunked), "not a folder")
		}, "upload session " + chunked + " chunks"},
		"a private disk that is a file": {func(t *testing.T, a *laravelApp) {
			if err := os.RemoveAll(filepath.Join(a.root, private)); err != nil {
				t.Fatal(err)
			}
			a.write(t, private, "not a folder")
		}, "the Laravel private disk"},
	} {
		t.Run(name, func(t *testing.T) {
			a := newLaravelApp(t, laravelMigrations)
			a.seed(t)
			c.change(t, a)
			to := filepath.Join(t.TempDir(), "data")
			rep, err := Run(context.Background(), options(t, a, to))
			if err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			rep.Print(&out)
			if rep.OK() || !strings.Contains(out.String(), c.want) || !strings.Contains(out.String(), "Import FAILED") {
				t.Errorf("OK %v, want the report to fail naming %q:\n%s", rep.OK(), c.want, out.String())
			}
			// Nothing from outside the private disk reached the target.
			env, err := os.ReadFile(filepath.Join(a.root, ".env"))
			if err != nil {
				t.Fatal(err)
			}
			for path, sum := range treeHashes(t, to) {
				if b, err := os.ReadFile(path); err == nil && bytes.Equal(b, env) {
					t.Errorf("%s is a copy of .env (%s)", path, sum)
				}
			}
		})
	}
}

// Two rows can name one file: it is copied, and counted, once.
func TestImport_CopiesAFileTwoRowsNameOnce(t *testing.T) {
	a := newLaravelApp(t, laravelMigrations)
	a.seed(t)
	a.edit(t, `UPDATE media SET path = 'screenshots/s.png' WHERE id = 1`)
	rep, err := Run(context.Background(), options(t, a, filepath.Join(t.TempDir(), "data")))
	if err != nil {
		t.Fatal(err)
	}
	if !rep.OK() || rep.CopiedFiles != 3 || !slices.Contains(rep.ExtraFiles, "uploads/2026/01/a.heic") {
		t.Errorf("OK %v, copied %d, extra %v; want 3 copies and the file no row names listed", rep.OK(), rep.CopiedFiles, rep.ExtraFiles)
	}
}

// Production's database had both on the rehearsal of 2026-12-30: a finished
// upload whose .mov became a .mp4, and an upload that left an empty folder.
func TestImport_LeftoverUploadsDoNotFail(t *testing.T) {
	const id = "0190a1b2-0000-7000-8000-00000000000"
	a := newLaravelApp(t, laravelMigrations)
	a.seed(t)
	private := filepath.Join(a.root, "storage", "app", "private", "uploads")
	for _, path := range []string{filepath.Join(private, "2026", "01", "done.jpg"), filepath.Join(private, "chunks", id+"1", "0.part")} {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	rep, err := Run(context.Background(), options(t, a, filepath.Join(t.TempDir(), "data")))
	if err != nil {
		t.Fatal(err)
	}
	if !rep.OK() || !slices.Equal(rep.MissingUploads, []string{"upload session " + id + "3: uploads/2026/01/done.jpg"}) ||
		!slices.Contains(rep.MissingChunks, id+"1") {
		t.Errorf("OK %v, uploads %v, chunks %v, failures %v", rep.OK(), rep.MissingUploads, rep.MissingChunks, rep.Failures)
	}
}

// The same missing file fails the import when a media row names it as well,
// whichever row is read first.
func TestCopyFiles_AMissingFileOfAMediaRowFails(t *testing.T) {
	media, upload := fileRef{owner: "media 1", path: "gone"}, fileRef{owner: "upload session s", path: "gone", upload: true}
	for _, files := range [][]fileRef{{media, upload}, {upload, media}} {
		rep := &Report{}
		if err := copyFiles(context.Background(), t.TempDir(), t.TempDir(), files, nil, rep); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(rep.MissingFiles, []string{"media 1: gone"}) {
			t.Errorf("%s first: missing files %v", files[0].owner, rep.MissingFiles)
		}
	}
}

// An app that never stored a file has no private disk.
func TestImport_AnAppWithoutFiles(t *testing.T) {
	a := newLaravelApp(t, laravelMigrations)
	rep, err := Run(context.Background(), options(t, a, filepath.Join(t.TempDir(), "data")))
	if err != nil {
		t.Fatal(err)
	}
	if !rep.OK() || rep.CopiedFiles != 0 {
		var out bytes.Buffer
		rep.Print(&out)
		t.Errorf("an empty app:\n%s", out.String())
	}
}

// A count that differs fails the import and is marked, whatever else went
// right; the tables that are not copied are only listed.
func TestReport_CountMismatchFails(t *testing.T) {
	r := &Report{Counts: []TableCount{
		{Table: "memories", Source: 2, Target: 2},
		{Table: "memories_fts", Source: 3, Target: 2, Note: "rebuilt"},
	}}
	if !r.OK() {
		t.Fatal("matching counts do not pass")
	}
	r.Counts = append(r.Counts, TableCount{Table: "media", Source: 5, Target: 4})
	var out bytes.Buffer
	r.Print(&out)
	if r.OK() || !strings.Contains(out.String(), "MISMATCH") || !strings.Contains(out.String(), "Import FAILED") {
		t.Errorf("a missing row: OK %v\n%s", r.OK(), out.String())
	}
	if (&Report{}).OK() {
		t.Error("a report with no counts passes")
	}
	if !(&Report{Counts: r.Counts[:1]}).OK() {
		t.Error("one matching count does not pass")
	}
}

// The report is what the person at the cutover reads: every part of it is
// printed, and a part with nothing in it is left out.
func TestReport_Print(t *testing.T) {
	var out bytes.Buffer
	(&Report{
		ConfigLine: "the config line", SourceDB: "/the/source.sqlite",
		Counts: []TableCount{
			{Table: "memories", Source: 2, Target: 2},
			{Table: "media", Source: 5, Target: 4},
			{Table: "memories_fts", Source: 3, Target: 2, Note: "rebuilt"},
		},
		DecryptFailures: []string{"a secret"}, TwoFactorUsers: []int64{2, 31}, JobsQueued: 1, CopiedFiles: 7,
		MissingFiles: []string{"a gone file"}, MismatchedFiles: []string{"a damaged file"}, ExtraFiles: []string{"a stray"},
		MissingChunks: []string{"a session"}, MissingUploads: []string{"an upload"}, UnsafeContent: []string{"memory 9", "memory 10"}, Failures: []string{"a failure"},
		OddDates: []string{"a date"},
	}).Print(&out)
	want := `Configuration:
  the config line
Laravel database read: /the/source.sqlite
Rows (Laravel, Go):
  memories                              2        2
  media                                 5        4  MISMATCH
  memories_fts                          3        2  rebuilt
2FA values that neither APP_KEY nor APP_PREVIOUS_KEYS of the Laravel .env decrypts (nothing was imported) (1):
  a secret
Files copied and verified: 7
Missing files (put each back under storage/app/private, or delete its row from the Laravel database) (1):
  a gone file
Files that did not match after copying (1):
  a damaged file
Files no row names (not copied) (1):
  a stray
Incomplete upload sessions without chunks (copied as they are) (1):
  a session
Finished uploads whose file is gone (copied as they are; no memory uses them) (1):
  an upload
Content that fails the stored-content check (copied; shown escaped, as text) (2):
  memory 9
  memory 10
Memories whose memory_date Klog reads differently from PHP (copied; correct memory_date in the Laravel database, as YYYY-MM-DD HH:MM:SS text, then import again) (1):
  a date
Users with 2FA: 2 (ids 2, 31)
Media conversions queued: 1
Failures (1):
  a failure
Import FAILED: fix the cause, delete everything in the new data folder and import again.
`
	if out.String() != want {
		t.Errorf("printed:\n%s\nwant:\n%s", out.String(), want)
	}

	out.Reset()
	(&Report{ConfigLine: "c", SourceDB: "db"}).Print(&out)
	want = "Configuration:\n  c\nLaravel database read: db\nFiles copied and verified: 0\nImport FAILED: fix the cause, delete everything in the new data folder and import again.\n"
	if out.String() != want {
		t.Errorf("an empty report printed:\n%s", out.String())
	}
}

func TestImport_RefusesPathsItCannotUse(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	locked := t.TempDir()
	if err := os.Chmod(locked, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	for name, c := range map[string]struct {
		change func(a *laravelApp, o *Options)
		want   string
	}{
		"--from that is not there":    {func(a *laravelApp, o *Options) { o.From = filepath.Join(a.root, "gone") }, "gone"},
		"--to that is a file":         {func(_ *laravelApp, o *Options) { o.To = file }, "not a directory"},
		"--to below a file":           {func(_ *laravelApp, o *Options) { o.To = filepath.Join(file, "data") }, "not a directory"},
		"--to that cannot be created": {func(_ *laravelApp, o *Options) { o.To = filepath.Join(locked, "data") }, "permission denied"},
		"a database that is a folder": {func(a *laravelApp, o *Options) {
			a.write(t, ".env", "APP_KEY=base64:"+base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{9}, 32))+"\nDB_DATABASE=storage\n")
		}, "the Laravel database"},
	} {
		t.Run(name, func(t *testing.T) {
			a := newLaravelApp(t, laravelMigrations)
			o := options(t, a, filepath.Join(t.TempDir(), "data"))
			c.change(a, &o)
			rep, err := Run(context.Background(), o)
			if err == nil || rep != nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("report %v, error %v; want a refusal naming %q", rep != nil, err, c.want)
			}
		})
	}
}

// What goes wrong after the rows are committed fails the report: a copy
// that is damaged, a source that came back up, a folder that will not sync,
// files that cannot be read.
func TestImport_ReportsWhatFailsAfterTheRows(t *testing.T) {
	const chunked = "0190a1b2-0000-7000-8000-000000000001"
	private := filepath.Join("storage", "app", "private")
	for name, c := range map[string]struct {
		change func(t *testing.T, a *laravelApp, o *Options)
		want   string
	}{
		"a damaged database": {func(t *testing.T, _ *laravelApp, o *Options) {
			path := filepath.Join(o.To, unfinishedName)
			o.afterCopy = func() {
				// Every page after the first is overwritten.
				f, err := os.OpenFile(path, os.O_WRONLY, 0)
				if err != nil {
					t.Fatal(err)
				}
				defer f.Close()
				st, err := f.Stat()
				if err != nil {
					t.Fatal(err)
				}
				if _, err := f.WriteAt(bytes.Repeat([]byte{0x5a}, int(st.Size())-4096), 4096); err != nil {
					t.Fatal(err)
				}
			}
		}, "malformed"},
		"an app that came back up": {func(t *testing.T, a *laravelApp, o *Options) {
			o.afterCopy = func() {
				if err := os.Remove(filepath.Join(a.root, "storage", "framework", "down")); err != nil {
					t.Fatal(err)
				}
			}
		}, "artisan down"},
		"a folder that will not sync": {func(t *testing.T, _ *laravelApp, _ *Options) {
			syncPath = func(string) error { return errors.New("sync: no space left") }
		}, "copying files: sync: no space left"},
		"a chunk that cannot be read": {func(t *testing.T, a *laravelApp, _ *Options) {
			unreadable(t, filepath.Join(a.root, private, "uploads", "chunks", chunked, "0.part"))
		}, "upload session " + chunked},
		"a folder that cannot be listed": {func(t *testing.T, a *laravelApp, _ *Options) {
			a.write(t, filepath.Join(private, "other", "x"), "x")
			unreadable(t, filepath.Join(a.root, private, "other"))
		}, "copying files"},
	} {
		t.Run(name, func(t *testing.T) {
			a := newLaravelApp(t, laravelMigrations)
			a.seed(t)
			o := options(t, a, filepath.Join(t.TempDir(), "data"))
			t.Cleanup(func() { syncPath = store.SyncPath })
			c.change(t, a, &o)
			rep, err := Run(context.Background(), o)
			if err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			rep.Print(&out)
			if rep.OK() || !strings.Contains(out.String(), c.want) || !strings.Contains(out.String(), "Import FAILED") {
				t.Errorf("OK %v, want the report to fail naming %q:\n%s", rep.OK(), c.want, out.String())
			}
		})
	}
}

// The helpers that look before anything is written say what they could not
// look at, rather than passing it for a later step to trip over.
func TestImport_HelpersReportWhatTheyCannotRead(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkTarget(file); err == nil {
		t.Error("checkTarget took a file")
	}
	if err := checkOutside(filepath.Join(dir, "gone"), filepath.Join(dir, "to")); err == nil {
		t.Error("checkOutside took a missing source")
	}
	if err := checkOutside(dir, filepath.Join(file, "below")); err == nil {
		t.Error("checkOutside took a target below a file")
	}
	if _, err := fingerprintFile(dir); err == nil {
		t.Error("fingerprintFile took a folder")
	}
	for _, name := range []string{"media", "chunks"} {
		to := t.TempDir()
		if err := os.WriteFile(filepath.Join(to, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := copyFiles(context.Background(), dir, to, nil, nil, &Report{}); err == nil {
			t.Errorf("copied into a target whose %s is a file", name)
		}
	}
}

// The fingerprint is of the content: a change that keeps the size and the
// time is still a change.
func TestImport_FingerprintReadsTheContent(t *testing.T) {
	p := filepath.Join(t.TempDir(), "db")
	at := time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)
	print := func(content string) fingerprint {
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, at, at); err != nil {
			t.Fatal(err)
		}
		f, err := fingerprintFile(p)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	if print("aaaa") == print("aaab") {
		t.Error("two contents, one fingerprint")
	}
}

// A statement that fails part way through its rows is an error, never a
// shorter table.
func TestImport_EachRowReportsAFailureBetweenRows(t *testing.T) {
	a := newLaravelApp(t, laravelMigrations)
	db := openRaw(t, a.db)
	defer db.Close()
	seen := 0
	// abs() of the smallest integer overflows, on the second row only.
	err := eachRow(context.Background(), db, `SELECT abs(column1) FROM (VALUES (1), (-9223372036854775807 - 1))`,
		func(*sql.Rows) error { seen++; return nil })
	if err == nil || seen != 1 {
		t.Errorf("%d rows, error %v", seen, err)
	}
}

// unreadable takes every permission from path until the test ends.
func unreadable(t *testing.T, path string) {
	t.Helper()
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, st.Mode().Perm()) })
}

// A clipping's content that fails the stored-content check is copied and
// listed, like a memory's; a chunk folder's subfolders are not chunks.
func TestImport_ListsUnsafeClippingsAndSkipsSubfolders(t *testing.T) {
	a := newLaravelApp(t, laravelMigrations)
	a.seed(t)
	a.edit(t, `UPDATE web_clippings SET content = '<p onclick="x()">x</p>' WHERE id = 1`)
	a.write(t, "storage/app/private/uploads/chunks/0190a1b2-0000-7000-8000-000000000001/sub/1.part", "x")
	to := filepath.Join(t.TempDir(), "data")
	rep, err := Run(context.Background(), options(t, a, to))
	if err != nil {
		t.Fatal(err)
	}
	if !rep.OK() || !slices.Contains(rep.UnsafeContent, "web clipping 1") {
		t.Errorf("OK %v, unsafe content %v", rep.OK(), rep.UnsafeContent)
	}
	if _, err := os.Stat(filepath.Join(to, "chunks", "0190a1b2-0000-7000-8000-000000000001", "sub")); err == nil {
		t.Error("a folder inside a chunk folder was copied")
	}
}

// Recovery codes that decrypt to something other than a list of strings
// are reported like a value that does not decrypt: nothing is imported.
func TestImport_RecoveryCodesThatAreNoList(t *testing.T) {
	a := newLaravelApp(t, laravelMigrations)
	a.seed(t)
	a.edit(t, `UPDATE users SET two_factor_recovery_codes = two_factor_secret WHERE id = 2`)
	to := filepath.Join(t.TempDir(), "data")
	rep, err := Run(context.Background(), options(t, a, to))
	if err != nil {
		t.Fatal(err)
	}
	if rep.OK() || len(rep.DecryptFailures) != 1 || !strings.Contains(rep.DecryptFailures[0], "two_factor_recovery_codes") {
		t.Errorf("OK %v, decrypt failures %v", rep.OK(), rep.DecryptFailures)
	}
	wantDatabases(t, to)
}

// A destination folder that cannot be made is an error, never a file taken
// for copied.
func TestCopyVerified_BlockedFolderIsAnError(t *testing.T) {
	from, to := t.TempDir(), t.TempDir()
	for _, name := range []string{filepath.Join(from, "a"), filepath.Join(to, "d")} {
		if err := os.WriteFile(name, []byte("a"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	src, err := os.OpenRoot(from)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	dst, err := os.OpenRoot(to)
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()
	if err := copyVerified(src, "a", dst, "d/a"); err == nil {
		t.Error("no error, and nothing was copied")
	}
}

// A copy keeps its source's modification time, which is the date an archive
// shows for a file and its Last-Modified.
func TestCopyFiles_KeepsModificationTimes(t *testing.T) {
	private, to := t.TempDir(), t.TempDir()
	taken := time.Date(2019, 3, 4, 5, 6, 7, 0, time.UTC)
	files := map[string]string{"a": "media/a", "uploads/chunks/s1/0.part": "chunks/s1/0.part"}
	for name := range files {
		path := filepath.Join(private, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("a"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, taken, taken); err != nil {
			t.Fatal(err)
		}
	}
	rep := &Report{}
	err := copyFiles(context.Background(), private, to, []fileRef{{owner: "media 1", path: "a"}},
		[]chunkSession{{id: "s1", indices: `["0"]`}}, rep)
	if err != nil || rep.CopiedFiles != 2 {
		t.Fatalf("error %v, %d copied", err, rep.CopiedFiles)
	}
	for _, name := range files {
		st, err := os.Stat(filepath.Join(to, filepath.FromSlash(name)))
		if err != nil || !st.ModTime().Equal(taken) {
			t.Errorf("%s: %v, %v", name, st, err)
		}
	}
}

func TestCopyFiles_StopsWhenCancelled(t *testing.T) {
	private, to := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(private, "a"), []byte("a"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rep := &Report{}
	err := copyFiles(ctx, private, to, []fileRef{{owner: "media 1", path: "a"}}, nil, rep)
	if !errors.Is(err, context.Canceled) || rep.CopiedFiles != 0 {
		t.Errorf("error %v, %d copied", err, rep.CopiedFiles)
	}
}

// A process that cannot be inspected (another user's) is skipped, and a
// source that cannot be resolved is an error, not an empty list.
func TestArtisanProcesses_Unreadable(t *testing.T) {
	proc, from := t.TempDir(), t.TempDir()
	real, err := filepath.EvalSymlinks(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(proc, "7"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(proc, "7", "cwd")); err != nil {
		t.Fatal(err)
	}
	if pids, err := artisanProcesses(proc, from); err != nil || len(pids) != 0 {
		t.Errorf("without a command line: %v, %v", pids, err)
	}
	if _, err := artisanProcesses(proc, filepath.Join(from, "gone")); err == nil {
		t.Error("a missing source was accepted")
	}
}

// Only Linux has the /proc the importer looks in.
func TestDefaultProcRoot(t *testing.T) {
	want := ""
	if runtime.GOOS == "linux" {
		want = "/proc"
	}
	if got := DefaultProcRoot(); got != want {
		t.Errorf("DefaultProcRoot() = %q, want %q", got, want)
	}
}

// Fields of the wrong JSON type are an invalid payload, and a stored null
// list reads as an empty one, as PHP's array cast gives.
func TestLaravelDecrypt_OddShapes(t *testing.T) {
	kr, err := newKeyring("base64:"+base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32)), "")
	if err != nil {
		t.Fatal(err)
	}
	payload := base64.StdEncoding.EncodeToString([]byte(`{"iv":5,"value":"x","mac":"y"}`))
	if _, err := kr.decrypt(payload); !errors.Is(err, errCryptPayload) {
		t.Errorf("a numeric iv: %v", err)
	}
	if list, err := parseStringList([]byte("null")); err != nil || list == nil || len(list) != 0 {
		t.Errorf("null: %#v, %v", list, err)
	}
}

// Every database call of an import, on the Laravel database and the new
// one, failed in turn: the import never reports success, and when it
// returns an error instead of a report it leaves no database for the next
// try to refuse.
func TestImport_AFailedCallNeverReportsSuccess(t *testing.T) {
	a := newLaravelApp(t, laravelMigrations)
	a.seed(t)
	before := treeHashes(t, a.root)
	faults := &storetest.Faults{}
	for n := 1; ; n++ {
		o := options(t, a, filepath.Join(t.TempDir(), "data"))
		o.Driver = faults.Driver()
		faults.FailCall(n)
		rep, err := Run(context.Background(), o)
		if !faults.Disarm() {
			if err != nil || !rep.OK() {
				t.Fatalf("with no failure: %v", err)
			}
			break
		}
		if err != nil {
			wantDatabases(t, o.To)
		} else if rep.OK() {
			t.Errorf("call %d failed and the report says the import is complete", n)
		} else {
			// A report means the rows were committed: all of them.
			for _, c := range rep.Counts {
				if c.Note == "" && c.Source != c.Target {
					t.Errorf("call %d failed and %d of %d %s rows were committed", n, c.Target, c.Source, c.Table)
				}
			}
		}
		if t.Failed() {
			return
		}
	}
	if after := treeHashes(t, a.root); !maps.Equal(before, after) {
		t.Error("the Laravel folder changed")
	}
}

// A source database the driver cannot name or open is an error.
func TestImport_ReportsADriverThatFails(t *testing.T) {
	for _, step := range []string{"DSN", "Open"} {
		a := newLaravelApp(t, laravelMigrations)
		a.seed(t)
		o := options(t, a, filepath.Join(t.TempDir(), "data"))
		if step == "DSN" {
			o.Driver.DSN = func(string, sqlite.Mode) (string, error) { return "", errors.New("no such mode") }
		} else {
			o.Driver.Open = func(string) (*sql.DB, error) { return nil, errors.New("no such driver") }
		}
		if rep, err := Run(context.Background(), o); err == nil || rep != nil {
			t.Errorf("%s: report %v, error %v", step, rep, err)
		}
	}
}

// A target that gained a file since the first look is refused under the lock.
func TestImport_ChecksTheTargetAgainUnderTheLock(t *testing.T) {
	a := newLaravelApp(t, laravelMigrations)
	a.seed(t)
	to := filepath.Join(t.TempDir(), "data")
	o := options(t, a, to)
	open := o.Driver.Open
	o.Driver.Open = func(dsn string) (*sql.DB, error) {
		if err := os.MkdirAll(to, 0o700); err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(to, "klog.sqlite"), []byte("a server's"), 0o600); err != nil {
			return nil, err
		}
		o.Driver.Open = open
		return open(dsn)
	}
	rep, err := Run(context.Background(), o)
	if err == nil || rep != nil {
		t.Fatalf("report %v, error %v", rep, err)
	}
	if b, _ := os.ReadFile(filepath.Join(to, "klog.sqlite")); string(b) != "a server's" {
		t.Errorf("the database is now %q", b)
	}
}

// Where a path leads must be known before it can be called outside.
func TestCheckOutside_UnknownPath(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkOutside(filepath.Join(file, "x"), filepath.Join(dir, "to")); err == nil {
		t.Error("a source through a file passed")
	}
	if err := checkOutside(dir+"-from", filepath.Join(file, "x")); err == nil {
		t.Error("a target through a file passed")
	}
}

// A migration row that does not read stops the reading.
func TestReadMigrations_UnreadableRow(t *testing.T) {
	a := newLaravelApp(t, laravelMigrations)
	a.edit(t, `DROP TABLE migrations`, `CREATE TABLE migrations (id INTEGER PRIMARY KEY, migration TEXT)`, `INSERT INTO migrations (migration) VALUES (NULL)`)
	db := openRaw(t, a.db)
	defer db.Close()
	if names, err := readMigrations(context.Background(), db); err == nil || !strings.Contains(err.Error(), "Scan") {
		t.Errorf("read %v, %v", names, err)
	}
}

// One table and one user with 2FA are listed too.
func TestReport_PrintOne(t *testing.T) {
	var out bytes.Buffer
	(&Report{ConfigLine: "c", SourceDB: "db", Counts: []TableCount{{Table: "users", Source: 1, Target: 1}}, TwoFactorUsers: []int64{2}}).Print(&out)
	want := "Configuration:\n  c\nLaravel database read: db\nRows (Laravel, Go):\n  users                                 1        1\n" +
		"Files copied and verified: 0\nUsers with 2FA: 1 (ids 2)\nImport complete.\n"
	if out.String() != want {
		t.Errorf("printed:\n%s", out.String())
	}
}
