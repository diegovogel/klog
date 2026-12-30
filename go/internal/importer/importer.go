// Package importer is `klog import-laravel`: it copies a stopped Laravel
// Klog into a new Go data folder (architecture 14). It is deleted in the PR
// after cutover; the last version with it is tagged.
//
// Step 6 rebuilds the search index from the imported rows instead of
// copying PHP's, and checks it with store.CheckSearchIndex (architecture
// 4.5), in the transaction that copies the rows, so an import never commits
// an index the Go app would not have written.
package importer

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/diegovogel/klog/internal/config"
	"github.com/diegovogel/klog/internal/media"
	"github.com/diegovogel/klog/internal/sanitize"
	"github.com/diegovogel/klog/internal/secret"
	"github.com/diegovogel/klog/internal/sqlite"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/validate"
)

// Options is one import.
type Options struct {
	From, To string
	// Box seals the 2FA columns under KLOG_SECRET.
	Box    *secret.Box
	Now    func() time.Time
	Driver sqlite.Driver
	// ProcRoot is where running artisan processes are looked for; ""
	// skips the check (DefaultProcRoot is "" off Linux).
	ProcRoot string
	// afterCopy, when set, runs after the rows are committed and the files
	// copied, before the source is checked again (tests only).
	afterCopy func()
}

// Timeout bounds the one write transaction that copies every row.
const Timeout = time.Hour

// Run imports. A refusal or a failure before any row is written returns an
// error and no report; afterwards the report says what went wrong, and
// Report.OK is false.
func Run(ctx context.Context, o Options) (*Report, error) {
	if o.Box == nil || o.Now == nil || o.Driver.Open == nil {
		return nil, errors.New("importer: Box, Now and Driver are required")
	}
	from, err := filepath.Abs(o.From)
	if err != nil {
		return nil, err
	}
	to, err := filepath.Abs(o.To)
	if err != nil {
		return nil, err
	}
	if err := checkOutside(from, to); err != nil {
		return nil, err
	}

	env, err := readLaravelEnv(filepath.Join(from, ".env"))
	if err != nil {
		return nil, fmt.Errorf("reading the Laravel .env: %w", err)
	}
	rep := &Report{}
	if rep.ConfigLine, err = secureCookieLine(env); err != nil {
		return nil, err
	}
	keys, err := newKeyring(env.AppKey, env.PreviousKeys)
	if err != nil {
		return nil, fmt.Errorf("APP_KEY: %w", err)
	}
	srcPath := databasePath(from, env)
	rep.SourceDB = srcPath

	// A first look, before anything is written: a folder that is plainly
	// not new gets no lock file either.
	if err := checkTarget(to); err != nil {
		return nil, err
	}
	if err := checkSourceIdle(from, srcPath, o.ProcRoot); err != nil {
		return nil, err
	}
	before, err := fingerprintFile(srcPath)
	if err != nil {
		return nil, fmt.Errorf("the Laravel database: %w", err)
	}

	dsn, err := o.Driver.DSN(srcPath, sqlite.Immutable)
	if err != nil {
		return nil, err
	}
	src, err := o.Driver.Open(dsn)
	if err != nil {
		return nil, err
	}
	defer src.Close()
	migrations, err := readMigrations(ctx, src)
	if err != nil {
		return nil, fmt.Errorf("reading the Laravel migrations table: %w", err)
	}
	if err := checkMigrations(migrations); err != nil {
		return nil, err
	}

	if err := os.MkdirAll(to, 0o700); err != nil {
		return nil, err
	}
	// The target becomes KLOG_DATA_DIR, so it meets that rule now: an
	// existing folder others can write would let them replace imported
	// files, and serve would refuse it after a "successful" import.
	if err := config.CheckDataDir(to); err != nil {
		return nil, fmt.Errorf("--to: %w", err)
	}
	// The data folder's lock, held until Run returns (after the last close
	// and any cleanup): a server started on the target meanwhile refuses,
	// and the import refuses while one runs (architecture 12). The target
	// is checked again under it, as a server may have started and written
	// since the first look.
	root, err := os.OpenRoot(to)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	lock, err := config.LockDataDir(root, to)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	if err := checkTarget(to); err != nil {
		return nil, err
	}
	// The database gets its real name last, when the report is OK: a server
	// never finds the rows of an import that was cut off among its files.
	dbPath := filepath.Join(to, unfinishedName)
	dst, err := openStore(ctx, dbPath, o.Driver, store.Options{Migrate: true, Now: o.Now})
	if err != nil {
		// checkTarget found no database here, so whatever Open left (an
		// interrupted migration) is this run's: remove it, or every retry
		// is refused as a folder that already has one.
		removeDatabase(dbPath)
		return nil, err
	}
	c := &copier{src: src, box: o.Box, keys: keys, now: o.Now(), rep: rep}
	err = dst.WriteFor(ctx, Timeout, c.copyRows)
	if err == nil {
		err = rep.countTables(ctx, src, dst)
	}
	if err == nil {
		err = dst.Checkpoint(ctx)
	}
	if closeErr := dst.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		// Nothing was committed, or the counts could not be read: leave no
		// half-made database for the next attempt to refuse.
		removeDatabase(dbPath)
		if errors.Is(err, errDecrypt) {
			// Only what explains the failure: nothing was imported, so no
			// job was queued and no content copied.
			return &Report{SourceDB: srcPath, ConfigLine: rep.ConfigLine, DecryptFailures: rep.DecryptFailures}, nil
		}
		return nil, err
	}

	// The rows are committed: from here on every failure goes into the
	// report, so it never reads as complete.
	privateDir := filepath.Join(from, "storage", "app", "private")
	if err := copyFiles(ctx, privateDir, to, c.files, c.chunkSessions, rep); err != nil {
		rep.Failures = append(rep.Failures, "copying files: "+err.Error())
		return rep, nil
	}
	if o.afterCopy != nil {
		o.afterCopy()
	}

	if err := store.IntegrityCheck(ctx, dbPath, o.Driver); err != nil {
		rep.Failures = append(rep.Failures, err.Error())
	}
	after, err := fingerprintFile(srcPath)
	if err != nil || after != before {
		rep.Failures = append(rep.Failures, "the Laravel database changed during the import: stop every artisan process and import again into a new folder")
	}
	if err := checkSourceIdle(from, srcPath, o.ProcRoot); err != nil {
		rep.Failures = append(rep.Failures, err.Error())
	}
	if rep.OK() {
		finished := filepath.Join(to, "klog.sqlite")
		err := os.Rename(dbPath, finished)
		if err == nil {
			if err = syncPath(to); err != nil {
				err = errors.Join(err, os.Rename(finished, dbPath))
			}
		}
		if err != nil {
			rep.Failures = append(rep.Failures, "naming the finished database: "+err.Error())
		}
	}
	return rep, nil
}

// unfinishedName is the database's name in the data folder until its import
// is complete.
const unfinishedName = "importing.sqlite"

// checkTarget refuses a --to folder that already holds a database or
// anything else: a file left by an earlier attempt would only make the copy
// fail after the rows are committed. A missing or empty folder is fine, and
// so is one holding only the lock file (config.LockName), which an import
// or a server leaves behind.
func checkTarget(to string) error {
	for _, name := range []string{"klog.sqlite", "klog.sqlite-wal", "klog.sqlite-journal"} {
		if _, err := os.Lstat(filepath.Join(to, name)); err == nil {
			return fmt.Errorf("%s already has a database: import into a new, empty folder", to)
		}
	}
	entries, err := os.ReadDir(to)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	entries = slices.DeleteFunc(entries, func(e fs.DirEntry) bool {
		return e.Name() == config.LockName && e.Type().IsRegular()
	})
	if len(entries) > 0 {
		return fmt.Errorf("%s is not empty: import into a new, empty folder", to)
	}
	return nil
}

// checkOutside refuses a target inside the Laravel folder (or the Laravel
// folder itself): the import must leave that tree as it found it, and the
// new data would go with the PHP release when its folder is replaced. Both
// paths are compared with symlinks resolved; the target may not exist yet,
// so its nearest existing folder is resolved and the rest appended.
func checkOutside(from, to string) error {
	realFrom, err := filepath.EvalSymlinks(from)
	if err != nil {
		return err
	}
	realTo, err := resolveExisting(to)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(realFrom, realTo)
	if err != nil {
		return err
	}
	if rel == "." || filepath.IsLocal(rel) {
		return fmt.Errorf("%s is inside the Laravel folder %s: import into a folder outside it", to, from)
	}
	return nil
}

func resolveExisting(p string) (string, error) {
	var rest []string
	for {
		real, err := filepath.EvalSymlinks(p)
		if err == nil {
			return filepath.Join(append([]string{real}, rest...)...), nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(p)
		if parent == p {
			return "", err
		}
		rest = append([]string{filepath.Base(p)}, rest...)
		p = parent
	}
}

// openStore is store.Open; a test makes it fail after creating the file.
var openStore = store.Open

func removeDatabase(path string) {
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		_ = os.Remove(path + suffix)
	}
}

var errDecrypt = errors.New("importer: 2FA columns failed to decrypt")

type copier struct {
	src  *sql.DB
	box  *secret.Box
	keys *keyring
	now  time.Time
	rep  *Report
	// files are the media and upload paths to copy, by the row naming them.
	files []fileRef
	// chunkSessions are incomplete upload sessions, whose chunk folders
	// are copied.
	chunkSessions []chunkSession
}

// chunkSession is an incomplete upload session and the chunk indices its row
// says were received (received_chunk_indices, Laravel's json cast).
type chunkSession struct {
	id      string
	indices string
}

type fileRef struct {
	owner string // "media 12" or "upload session <id>"
	path  string // relative to storage/app/private and data/media
	// upload is the file of a finished upload, not of a media row. PHP leaves
	// such a row behind when the file is converted to another name.
	upload bool
}

func (c *copier) copyRows(tx *store.Tx) error {
	ctx := tx.Context()
	steps := []func(context.Context, *store.Tx) error{
		c.users, c.invites, c.memories, c.media, c.clippings, c.tags, c.memoryTags, c.children, c.childMemories,
		c.uploads, c.settings, c.sequences, c.searchIndex,
	}
	for _, step := range steps {
		if err := step(ctx, tx); err != nil {
			return err
		}
	}
	if len(c.rep.DecryptFailures) > 0 {
		return errDecrypt
	}
	return nil
}

func (c *copier) users(ctx context.Context, tx *store.Tx) error {
	return eachRow(ctx, c.src, srcUsersSQL, func(r *sql.Rows) error {
		var u store.User
		var role string
		if err := r.Scan(&u.ID, &u.Name, &u.Email, &u.EmailVerifiedAt, &u.Password, &u.RememberToken, &u.CreatedAt,
			&u.UpdatedAt, &u.TwoFactorMethod, &u.TwoFactorSecret, &u.TwoFactorRecoveryCodes, &u.TwoFactorConfirmedAt,
			&role, &u.DeactivatedAt, &u.SessionInvalidatedAt, &u.SessionEpoch); err != nil {
			return err
		}
		var err error
		if u.Role, err = store.ParseUserRole(role); err != nil {
			return fmt.Errorf("user %d: %w", u.ID, err)
		}
		if u.TwoFactorMethod.Valid {
			if _, err := store.ParseTwoFactorMethod(u.TwoFactorMethod.V); err != nil {
				return fmt.Errorf("user %d: %w", u.ID, err)
			}
			// User::hasTwoFactorEnabled: a method and a confirmation. A
			// method alone is a setup the user never finished.
			if u.TwoFactorConfirmedAt.Valid {
				c.rep.TwoFactorUsers = append(c.rep.TwoFactorUsers, u.ID)
			}
		}
		u.TwoFactorSecret = c.reseal(u.ID, "two_factor_secret", u.TwoFactorSecret, false)
		u.TwoFactorRecoveryCodes = c.reseal(u.ID, "two_factor_recovery_codes", u.TwoFactorRecoveryCodes, true)
		return store.ImportUser(ctx, tx, u)
	})
}

// reseal opens a Laravel-encrypted column and seals the same plaintext as
// k1 with AAD users.<column>:<id> (architecture 4.2). A failure is
// recorded and the import commits nothing.
func (c *copier) reseal(id int64, column string, v store.Text, list bool) store.Text {
	if !v.Valid {
		return v
	}
	fail := func(err error) store.Text {
		c.rep.DecryptFailures = append(c.rep.DecryptFailures, fmt.Sprintf("user %d %s: %v", id, column, err))
		return store.Text{}
	}
	plaintext, err := c.keys.decrypt(v.V)
	if err != nil {
		return fail(err)
	}
	if list {
		if _, err := parseStringList(plaintext); err != nil {
			return fail(err)
		}
	}
	sealed, err := c.box.Seal(plaintext, "users."+column+":"+strconv.FormatInt(id, 10))
	if err != nil {
		return fail(err)
	}
	return store.NewText(sealed)
}

func (c *copier) invites(ctx context.Context, tx *store.Tx) error {
	return eachRow(ctx, c.src, srcInvitesSQL, func(r *sql.Rows) error {
		var i store.UserInvite
		if err := r.Scan(&i.ID, &i.UserID, &i.Token, &i.ExpiresAt, &i.AcceptedAt, &i.CreatedAt, &i.UpdatedAt); err != nil {
			return err
		}
		return store.ImportUserInvite(ctx, tx, i)
	})
}

func (c *copier) memories(ctx context.Context, tx *store.Tx) error {
	return eachRow(ctx, c.src, srcMemoriesSQL, func(r *sql.Rows) error {
		var m store.Memory
		var dateType string
		if err := r.Scan(&m.ID, &m.Title, &m.Content, &m.CreatedAt, &m.UpdatedAt, &m.DeletedAt, &m.MemoryDate, &m.UserID, &dateType); err != nil {
			return err
		}
		if m.Content.Valid {
			if _, ok := sanitize.StoredMemory(m.Content.V); !ok {
				c.rep.UnsafeContent = append(c.rep.UnsafeContent, fmt.Sprintf("memory %d", m.ID))
			}
		}
		if odd := c.oddDate(m.MemoryDate.V, dateType); odd != "" {
			c.rep.OddDates = append(c.rep.OddDates, fmt.Sprintf("memory %d: %s", m.ID, odd))
		}
		return store.ImportMemory(ctx, tx, m)
	})
}

// mediableTypes maps Laravel's morph class names to Go's values.
var mediableTypes = map[string]store.MediableType{
	`App\Models\Memory`:      store.MediableMemory,
	`App\Models\WebClipping`: store.MediableWebClipping,
}

// oddDate says how Go reads a memory_date differently from PHP, or "".
// storedType is SQLite's typeof() of the value in Laravel's database: the
// column is text in Klog's, so a number would be compared as text (D70).
func (c *copier) oddDate(value, storedType string) string {
	switch storedType {
	case "null":
		return "no memory_date"
	case "integer", "real":
		return "memory_date is stored as a number, not as text"
	}
	if _, ok := validate.ParseStoredDateTime(value, c.now); !ok {
		return "memory_date is in a form Klog does not read"
	}
	return ""
}

func (c *copier) media(ctx context.Context, tx *store.Tx) error {
	return eachRow(ctx, c.src, srcMediaSQL, func(r *sql.Rows) error {
		var m store.Media
		var mediable, typ, status string
		if err := r.Scan(&m.ID, &mediable, &m.MediableID, &m.Filename, &m.OriginalFilename, &m.MimeType, &m.Size,
			&m.Path, &typ, &m.Metadata, &m.Order, &m.CreatedAt, &m.UpdatedAt, &m.DeletedAt, &m.CapturedAt, &status); err != nil {
			return err
		}
		var ok bool
		if m.MediableType, ok = mediableTypes[mediable]; !ok {
			return fmt.Errorf("media %d: unknown mediable_type %q", m.ID, mediable)
		}
		var err error
		if m.Type, err = store.ParseMediaType(typ); err != nil {
			return fmt.Errorf("media %d: %w", m.ID, err)
		}
		if m.ProcessingStatus, err = store.ParseProcessingStatus(status); err != nil {
			return fmt.Errorf("media %d: %w", m.ID, err)
		}
		if err := store.ImportMedia(ctx, tx, m); err != nil {
			return err
		}
		c.files = append(c.files, fileRef{owner: fmt.Sprintf("media %d", m.ID), path: m.Path})
		if m.ProcessingStatus == store.ProcessingPending || m.ProcessingStatus == store.ProcessingProcessing {
			if err := media.EnqueueOptimize(ctx, tx, m.ID, c.now); err != nil {
				return err
			}
			c.rep.JobsQueued++
		}
		return nil
	})
}

func (c *copier) clippings(ctx context.Context, tx *store.Tx) error {
	return eachRow(ctx, c.src, srcClippingsSQL, func(r *sql.Rows) error {
		var w store.WebClipping
		if err := r.Scan(&w.ID, &w.MemoryID, &w.URL, &w.CreatedAt, &w.UpdatedAt, &w.DeletedAt, &w.Title, &w.Content,
			&w.FetchAttempts, &w.ScreenshotAttempts); err != nil {
			return err
		}
		if w.Content.Valid {
			if _, ok := sanitize.StoredClipping(w.Content.V); !ok {
				c.rep.UnsafeContent = append(c.rep.UnsafeContent, fmt.Sprintf("web clipping %d", w.ID))
			}
		}
		return store.ImportWebClipping(ctx, tx, w)
	})
}

func (c *copier) tags(ctx context.Context, tx *store.Tx) error {
	return eachRow(ctx, c.src, srcTagsSQL, func(r *sql.Rows) error {
		var t store.Tag
		if err := r.Scan(&t.ID, &t.Name, &t.Slug, &t.CreatedAt, &t.UpdatedAt, &t.DeletedAt); err != nil {
			return err
		}
		return store.ImportTag(ctx, tx, t)
	})
}

func (c *copier) memoryTags(ctx context.Context, tx *store.Tx) error {
	return eachRow(ctx, c.src, srcMemoryTagSQL, func(r *sql.Rows) error {
		var p store.Pivot
		if err := r.Scan(&p.ID, &p.MemoryID, &p.OtherID, &p.CreatedAt, &p.UpdatedAt); err != nil {
			return err
		}
		return store.ImportMemoryTag(ctx, tx, p)
	})
}

func (c *copier) children(ctx context.Context, tx *store.Tx) error {
	return eachRow(ctx, c.src, srcChildrenSQL, func(r *sql.Rows) error {
		var ch store.Child
		if err := r.Scan(&ch.ID, &ch.Name, &ch.CreatedAt, &ch.UpdatedAt, &ch.DeletedAt); err != nil {
			return err
		}
		return store.ImportChild(ctx, tx, ch)
	})
}

func (c *copier) childMemories(ctx context.Context, tx *store.Tx) error {
	return eachRow(ctx, c.src, srcChildMemorySQL, func(r *sql.Rows) error {
		var p store.Pivot
		if err := r.Scan(&p.ID, &p.OtherID, &p.MemoryID, &p.CreatedAt, &p.UpdatedAt); err != nil {
			return err
		}
		return store.ImportChildMemory(ctx, tx, p)
	})
}

func (c *copier) uploads(ctx context.Context, tx *store.Tx) error {
	return eachRow(ctx, c.src, srcUploadsSQL, func(r *sql.Rows) error {
		var u store.UploadSession
		if err := r.Scan(&u.ID, &u.UserID, &u.OriginalFilename, &u.MimeType, &u.TotalSize, &u.TotalChunks,
			&u.ReceivedChunks, &u.ReceivedChunkIndices, &u.Path, &u.CompletedAt, &u.CreatedAt, &u.UpdatedAt); err != nil {
			return err
		}
		if err := store.ImportUploadSession(ctx, tx, u); err != nil {
			return err
		}
		if u.Path.Valid {
			c.files = append(c.files, fileRef{owner: "upload session " + u.ID, path: u.Path.V, upload: true})
		}
		if !u.CompletedAt.Valid {
			c.chunkSessions = append(c.chunkSessions, chunkSession{id: u.ID, indices: u.ReceivedChunkIndices})
		}
		return nil
	})
}

func (c *copier) settings(ctx context.Context, tx *store.Tx) error {
	return eachRow(ctx, c.src, srcSettingsSQL, func(r *sql.Rows) error {
		var s store.AppSetting
		if err := r.Scan(&s.ID, &s.Key, &s.Value, &s.CreatedAt, &s.UpdatedAt); err != nil {
			return err
		}
		return store.ImportAppSetting(ctx, tx, s)
	})
}

// searchIndex is step 6's rebuild: every live memory's search row is
// computed from the imported memory, tags and clippings, as store's
// mutators keep it from then on, and checked. PHP's own rows are not
// copied; one that drifted (a tag restored before D21 was fixed, a hand
// edit) is replaced.
func (c *copier) searchIndex(ctx context.Context, tx *store.Tx) error {
	if _, err := store.RebuildSearchIndex(ctx, tx); err != nil {
		return err
	}
	return store.CheckSearchIndex(ctx, tx)
}

// sequences carries AUTOINCREMENT positions over, so an id Laravel used
// and deleted is never given out again.
func (c *copier) sequences(ctx context.Context, tx *store.Tx) error {
	return eachRow(ctx, c.src, srcSequenceSQL, func(r *sql.Rows) error {
		var name string
		var seq int64
		if err := r.Scan(&name, &seq); err != nil {
			return err
		}
		if !slices.Contains(store.Tables, name) || notCopied[name] != "" {
			return nil
		}
		return store.ImportSequence(ctx, tx, name, seq)
	})
}

// notCopied are the tables whose rows are not copied on purpose, with the
// report's note: one left behind (step 4), and the search index, which
// step 6 rebuilds. Their counts are listed, not compared.
var notCopied = map[string]string{
	"two_factor_remembered_devices": "not copied: every device is challenged once after cutover (planned difference 8)",
	"memories_fts":                  "rebuilt from the imported memories (step 6), not copied",
}

// TableCount is one line of the count table.
type TableCount struct {
	Table          string
	Source, Target int64
	Note           string
}

// Report is what the import found (step 7).
type Report struct {
	ConfigLine      string
	SourceDB        string // the Laravel database read, which .env can put outside <from>
	Counts          []TableCount
	DecryptFailures []string
	TwoFactorUsers  []int64
	JobsQueued      int
	CopiedFiles     int
	MissingFiles    []string // by media row
	MissingUploads  []string // finished upload sessions whose file is gone
	MismatchedFiles []string // by owning row
	ExtraFiles      []string // not named by any row; listed, not copied
	MissingChunks   []string // incomplete upload sessions without their chunk folder
	// UnsafeContent are rows whose stored HTML fails the stored-content
	// check (architecture 3.3, D26): Go prints them escaped, as text. Listed
	// for review, not a failure.
	UnsafeContent []string
	// OddDates are the memories whose memory_date Go reads differently from
	// PHP (D63, D69, D70). Listed to be corrected in Laravel's database (PHP
	// cannot edit a memory), not a failure.
	OddDates []string
	Failures []string
}

func (r *Report) countTables(ctx context.Context, src *sql.DB, dst *store.DB) error {
	for _, table := range append(slices.Clone(store.Tables), "memories_fts") {
		var tc TableCount
		tc.Table = table
		// Laravel's tables have the same names, so store's counts run
		// unchanged on the source.
		n, err := store.CountRows(ctx, src, table)
		if err != nil {
			return fmt.Errorf("counting the Laravel %s: %w", table, err)
		}
		tc.Source = n
		n, err = store.CountRows(ctx, dst.Read(), table)
		if err != nil {
			return err
		}
		tc.Target = n
		tc.Note = notCopied[table]
		r.Counts = append(r.Counts, tc)
	}
	return nil
}

// OK is true when every count matches and nothing failed. Extra files and
// upload sessions without their chunks or file are listed but do not fail the
// import.
func (r *Report) OK() bool {
	for _, c := range r.Counts {
		if c.Note == "" && c.Source != c.Target {
			return false
		}
	}
	return len(r.Counts) > 0 && len(r.DecryptFailures) == 0 && len(r.MissingFiles) == 0 &&
		len(r.MismatchedFiles) == 0 && len(r.Failures) == 0
}

// Print writes the report.
func (r *Report) Print(w io.Writer) {
	fmt.Fprintln(w, "Configuration:")
	fmt.Fprintf(w, "  %s\n", r.ConfigLine)
	fmt.Fprintf(w, "Laravel database read: %s\n", r.SourceDB)
	if len(r.Counts) > 0 {
		fmt.Fprintln(w, "Rows (Laravel, Go):")
		for _, c := range r.Counts {
			line := fmt.Sprintf("  %-30s %8d %8d", c.Table, c.Source, c.Target)
			switch {
			case c.Note != "":
				line += "  " + c.Note
			case c.Source != c.Target:
				line += "  MISMATCH"
			}
			fmt.Fprintln(w, line)
		}
	}
	list := func(title string, items []string) {
		if len(items) == 0 {
			return
		}
		fmt.Fprintf(w, "%s (%d):\n", title, len(items))
		for _, it := range items {
			fmt.Fprintf(w, "  %s\n", it)
		}
	}
	list("2FA values that neither APP_KEY nor APP_PREVIOUS_KEYS of the Laravel .env decrypts (nothing was imported)", r.DecryptFailures)
	fmt.Fprintf(w, "Files copied and verified: %d\n", r.CopiedFiles)
	list("Missing files (put each back under storage/app/private, or delete its row from the Laravel database)", r.MissingFiles)
	list("Files that did not match after copying", r.MismatchedFiles)
	list("Files no row names (not copied)", r.ExtraFiles)
	list("Incomplete upload sessions without chunks (copied as they are)", r.MissingChunks)
	list("Finished uploads whose file is gone (copied as they are; no memory uses them)", r.MissingUploads)
	list("Content that fails the stored-content check (copied; shown escaped, as text)", r.UnsafeContent)
	list("Memories whose memory_date Klog reads differently from PHP (copied; correct memory_date in the Laravel database, as YYYY-MM-DD HH:MM:SS text, then import again)", r.OddDates)
	if len(r.TwoFactorUsers) > 0 {
		ids := make([]string, len(r.TwoFactorUsers))
		for i, id := range r.TwoFactorUsers {
			ids[i] = strconv.FormatInt(id, 10)
		}
		fmt.Fprintf(w, "Users with 2FA: %d (ids %s)\n", len(ids), strings.Join(ids, ", "))
	}
	if r.JobsQueued > 0 {
		fmt.Fprintf(w, "Media conversions queued: %d\n", r.JobsQueued)
	}
	list("Failures", r.Failures)
	if r.OK() {
		fmt.Fprintln(w, "Import complete.")
	} else {
		fmt.Fprintln(w, "Import FAILED: fix the cause, delete everything in the new data folder and import again.")
	}
}
