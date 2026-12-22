package harness

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// phpWriter writes Laravel's schema. It goes through the sqlite3 command
// line tool (CI installs it) because the harness uses the standard library
// only; the app's own driver arrives in phase 3.
type phpWriter struct {
	dbPath  string
	appKey  string
	repo    string
	sqlite3 string
}

func newPHPWriter(dbPath, appKey, repo string) (*phpWriter, error) {
	bin := os.Getenv("KLOG_SQLITE3")
	if bin == "" {
		var err error
		if bin, err = exec.LookPath("sqlite3"); err != nil {
			return nil, fmt.Errorf("the PHP fixture writer needs the sqlite3 command line tool: %w", err)
		}
	}
	return &phpWriter{dbPath: dbPath, appKey: appKey, repo: repo, sqlite3: bin}, nil
}

func (w *phpWriter) run(sql string, args ...string) (string, error) {
	// -init os.DevNull keeps a user's ~/.sqliterc from changing the output
	// format or running commands (-noinit is missing from older sqlite3 builds).
	argv := append([]string{"-init", os.DevNull, "-batch", "-bail", "-noheader", "-cmd", ".timeout 5000"}, args...)
	argv = append(argv, w.dbPath)
	cmd := exec.Command(w.sqlite3, argv...)
	cmd.Stdin = strings.NewReader("PRAGMA foreign_keys=ON;\n" + sql)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("sqlite3: %v\n%s\nSQL: %s", err, out, sql)
	}
	return strings.TrimSpace(string(out)), nil
}

// Exec runs SQL and returns what it printed.
func (w *phpWriter) Exec(sql string) (string, error) { return w.run(sql) }

// Rows runs a query and returns its rows as column maps.
func (w *phpWriter) Rows(query string) ([]map[string]any, error) {
	out, err := w.run(query, "-json")
	if err != nil {
		return nil, err
	}
	if out == "" {
		return nil, nil
	}
	var rows []map[string]any
	dec := json.NewDecoder(strings.NewReader(out))
	dec.UseNumber()
	if err := dec.Decode(&rows); err != nil {
		return nil, fmt.Errorf("sqlite3 -json printed %q: %v", out, err)
	}
	return rows, nil
}

// CreateUser inserts a user and returns its id.
func (w *phpWriter) CreateUser(u User) (int64, error) {
	if u.Email == "" {
		return 0, fmt.Errorf("CreateUser: Email is required")
	}
	if u.Password == "" {
		u.Password = "password"
	}
	if u.Role == "" {
		u.Role = "member"
	}
	if u.Name == "" {
		u.Name = "Test User"
	}
	if u.TwoFactor != "" && u.TwoFactor != "email" {
		return 0, fmt.Errorf("CreateUser: TwoFactor %q: only \"email\" is supported", u.TwoFactor)
	}
	hash, err := bcryptHash(u.Password, BcryptCost)
	if err != nil {
		return 0, err
	}
	now := time.Now()
	row := map[string]any{
		"name": u.Name, "email": u.Email, "password": hash,
		"role": u.Role, "created_at": now, "updated_at": now,
	}
	if u.TwoFactor != "" {
		row["two_factor_method"] = u.TwoFactor
		row["two_factor_confirmed_at"] = now
	}
	if len(u.RecoveryCodes) > 0 {
		hashes := make([]string, len(u.RecoveryCodes))
		for i, c := range u.RecoveryCodes {
			if hashes[i], err = bcryptHash(strings.ToUpper(c), BcryptCost); err != nil {
				return 0, err
			}
		}
		j, _ := json.Marshal(hashes)
		if row["two_factor_recovery_codes"], err = LaravelEncrypt(w.appKey, string(j)); err != nil {
			return 0, err
		}
	}
	if u.Deactivated {
		row["deactivated_at"] = now
		row["session_invalidated_at"] = now
	}
	return w.insert("users", row)
}

func (w *phpWriter) insert(table string, row map[string]any) (int64, error) {
	stmt, err := insertSQL(table, row)
	if err != nil {
		return 0, err
	}
	out, err := w.run(stmt + " SELECT last_insert_rowid();")
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(out, 10, 64)
}

// insertSQL renders one INSERT statement, columns in name order.
func insertSQL(table string, row map[string]any) (string, error) {
	cols := sortedKeys(row)
	vals := make([]string, len(cols))
	quoted := make([]string, len(cols))
	for i, c := range cols {
		v, err := lit(row[c])
		if err != nil {
			return "", fmt.Errorf("%s.%s: %w", table, c, err)
		}
		vals[i] = v
		quoted[i] = `"` + c + `"`
	}
	return fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s);", table, strings.Join(quoted, ","), strings.Join(vals, ",")), nil
}

// CreateMemory inserts what the create form stores: the memory row, its tags
// (found by slug or created, as Tag::findOrCreateByName does), the pivot
// rows and the search index row. A tag whose slug belongs to a trashed tag
// is refused, as appView refuses values the form would store differently:
// the form would restore it and reindex its other memories (D21), which a
// test does through the form itself.
func (w *phpWriter) CreateMemory(m Memory) (int64, error) {
	if m.UserID == 0 {
		return 0, fmt.Errorf("CreateMemory: UserID is required")
	}
	app, err := w.appView(m)
	if err != nil {
		return 0, err
	}
	if len(m.Tags) > 0 {
		slugs := make([]string, len(m.Tags))
		for i, tag := range m.Tags {
			if slugs[i], err = lit(tag.Slug); err != nil {
				return 0, err
			}
		}
		trashed, err := w.run("SELECT slug FROM tags WHERE deleted_at IS NOT NULL AND slug IN (" + strings.Join(slugs, ", ") + ");")
		if err != nil {
			return 0, err
		}
		if trashed != "" {
			return 0, fmt.Errorf("CreateMemory: the tag slug %q belongs to a trashed tag, which the form would restore", trashed)
		}
	}
	now := time.Now()
	if m.Date.IsZero() {
		m.Date = now.UTC().AddDate(0, 0, -1)
	}
	var title, content any
	if m.Title != "" {
		title = m.Title
	}
	if m.Content != "" {
		content = m.Content
	}
	var sql strings.Builder
	sql.WriteString("BEGIN;\nCREATE TEMP TABLE fixture_id (id INTEGER);\n")
	stmt, err := insertSQL("memories", map[string]any{
		"user_id": m.UserID, "title": title, "content": content,
		"memory_date": m.Date.UTC().Format(time.DateOnly) + " 00:00:00",
		"created_at":  now, "updated_at": now,
	})
	if err != nil {
		return 0, err
	}
	sql.WriteString(stmt + "\n")
	sql.WriteString("INSERT INTO fixture_id SELECT last_insert_rowid();\n")
	ts, _ := lit(now)
	for _, tag := range m.Tags {
		name, err := lit(tag.Name)
		if err != nil {
			return 0, err
		}
		slug, err := lit(tag.Slug)
		if err != nil {
			return 0, err
		}
		fmt.Fprintf(&sql, "INSERT INTO tags (name, slug, created_at, updated_at) SELECT %s, %s, %s, %s WHERE NOT EXISTS (SELECT 1 FROM tags WHERE slug = %s);\n",
			name, slug, ts, ts, slug)
		fmt.Fprintf(&sql, "INSERT OR IGNORE INTO memory_tag (memory_id, tag_id, created_at, updated_at) SELECT (SELECT id FROM fixture_id), id, %s, %s FROM tags WHERE slug = %s;\n",
			ts, ts, slug)
	}
	ftsTitle, _ := lit(m.Title)
	ftsText, err := lit(app.Text)
	if err != nil {
		return 0, err
	}
	// The tag list comes from the same query Laravel's tags relation runs,
	// so stored names and their order match SearchIndexer::index.
	fmt.Fprintf(&sql, `INSERT INTO memories_fts (rowid, title, content, tag_names, clipping_urls) VALUES ((SELECT id FROM fixture_id), %s, %s,
  coalesce((SELECT group_concat(name, ' ') FROM (SELECT tags.name FROM tags INNER JOIN memory_tag ON tags.id = memory_tag.tag_id
    WHERE memory_tag.memory_id = (SELECT id FROM fixture_id) AND tags.deleted_at IS NULL)), ''), '');
SELECT id FROM fixture_id;
COMMIT;`, ftsTitle, ftsText)
	out, err := w.run(sql.String())
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(out, 10, 64)
}

// appView is what the app itself makes of a memory's fields, computed by
// the real PHP code (TrimStrings, HtmlSanitizer, SearchIndexer::extractText,
// Str::slug), so the writer cannot drift from the app.
type appView struct {
	Title     string   `json:"title"`
	Content   string   `json:"content"`
	Sanitized *string  `json:"sanitized"`
	Text      string   `json:"text"`
	TagNames  []string `json:"tag_names"`
	Slugs     []string `json:"slugs"`
}

const appViewScript = `
require $argv[1];
$in = json_decode(stream_get_contents(STDIN), true, 512, JSON_THROW_ON_ERROR);
$sanitized = (new App\Services\HtmlSanitizer())->sanitize(Illuminate\Support\Str::trim($in['content']));
echo json_encode([
    'title'     => Illuminate\Support\Str::trim($in['title']),
    'content'   => Illuminate\Support\Str::trim($in['content']),
    'sanitized' => $sanitized,
    'text'      => App\Services\SearchIndexer::extractText((string) $sanitized),
    'tag_names' => array_map(fn ($n) => trim(Illuminate\Support\Str::trim($n)), $in['tags']),
    'slugs'     => array_map(fn ($n) => Illuminate\Support\Str::slug(trim(Illuminate\Support\Str::trim($n))), $in['tags']),
], JSON_THROW_ON_ERROR);`

var appViewCache sync.Map // input JSON -> *appView

// appView runs the fixture's values through the app's code and refuses any
// value the create form would have stored differently.
func (w *phpWriter) appView(m Memory) (*appView, error) {
	tags := make([]string, len(m.Tags))
	for i, t := range m.Tags {
		tags[i] = t.Name
	}
	in, err := json.Marshal(map[string]any{"title": m.Title, "content": m.Content, "tags": tags})
	if err != nil {
		return nil, err
	}
	var v *appView
	if cached, ok := appViewCache.Load(string(in)); ok {
		v = cached.(*appView)
	} else {
		cmd := exec.Command(PHPBin(), "-r", appViewScript, "--", filepath.Join(w.repo, "vendor", "autoload.php"))
		cmd.Dir = filepath.Dir(w.dbPath)
		cmd.Env = EnvList(InheritedEnv())
		cmd.Stdin = bytes.NewReader(in)
		out, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("running the app's sanitizer: %v\n%s", err, out)
		}
		v = &appView{}
		if err := json.Unmarshal(out, v); err != nil {
			return nil, fmt.Errorf("sanitizer printed %q: %v", out, err)
		}
		appViewCache.Store(string(in), v)
	}
	if v.Title != m.Title {
		return nil, fmt.Errorf("CreateMemory: title %q would be stored as %q (TrimStrings)", m.Title, v.Title)
	}
	if v.Content != m.Content {
		return nil, fmt.Errorf("CreateMemory: content %q would be stored as %q (TrimStrings)", m.Content, v.Content)
	}
	if m.Content != "" && (v.Sanitized == nil || *v.Sanitized != m.Content) {
		got := "NULL"
		if v.Sanitized != nil {
			got = strconv.Quote(*v.Sanitized)
		}
		return nil, fmt.Errorf("CreateMemory: the sanitizer would store content %q as %s", m.Content, got)
	}
	for i, t := range m.Tags {
		if v.TagNames[i] != t.Name {
			return nil, fmt.Errorf("CreateMemory: tag name %q would be stored as %q", t.Name, v.TagNames[i])
		}
		if v.Slugs[i] != t.Slug {
			return nil, fmt.Errorf("CreateMemory: tag %q has slug %q in the app, not %q", t.Name, v.Slugs[i], t.Slug)
		}
	}
	return v, nil
}

// lit renders a Go value as an SQLite literal.
func lit(v any) (string, error) {
	switch x := v.(type) {
	case nil:
		return "NULL", nil
	case string:
		// The sqlite3 tool stops at a NUL and drops a CR before a newline, so
		// such a string goes in as hex.
		if strings.ContainsAny(x, "\x00\r") {
			return fmt.Sprintf("CAST(X'%X' AS TEXT)", x), nil
		}
		return "'" + strings.ReplaceAll(x, "'", "''") + "'", nil
	case int:
		return strconv.Itoa(x), nil
	case int64:
		return strconv.FormatInt(x, 10), nil
	case time.Time:
		return "'" + stamp(x) + "'", nil
	default:
		return "", fmt.Errorf("lit: unsupported %T", v)
	}
}

// stamp is Laravel's storage format for timestamps (UTC).
func stamp(t time.Time) string { return t.UTC().Format(time.DateTime) }

var hashCache sync.Map

// bcryptHash returns a "$2y$" hash from PHP's password_hash, cached per
// password and cost for the life of the test process. Laravel refuses "$2a$"
// hashes (the parity spike's finding F2), which is what Go's x/crypto writes.
func bcryptHash(password string, cost int) (string, error) {
	key := strconv.Itoa(cost) + ":" + password
	if h, ok := hashCache.Load(key); ok {
		return h.(string), nil
	}
	cmd := exec.Command(PHPBin(), "-r",
		`echo password_hash($argv[1], PASSWORD_BCRYPT, ["cost" => (int) $argv[2]]);`,
		"--", password, strconv.Itoa(cost))
	cmd.Env = EnvList(InheritedEnv())
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("password_hash: %v", err)
	}
	if !strings.HasPrefix(string(out), "$2y$") {
		return "", fmt.Errorf("password_hash returned %q", out)
	}
	hashCache.Store(key, string(out))
	return string(out), nil
}

// CreateMedia inserts a media row of a memory or a clipping, mediable_type
// naming Laravel's model class.
func (w *phpWriter) CreateMedia(m Media) (int64, error) {
	return w.insertMedia(m, `App\Models\Memory`, `App\Models\WebClipping`)
}

// insertMedia inserts a media row of a memory or a clipping, with the
// mediable_type of the one m names.
func (w *phpWriter) insertMedia(m Media, memoryType, clippingType string) (int64, error) {
	if (m.MemoryID == 0) == (m.ClippingID == 0) || m.Filename == "" || m.MimeType == "" || m.Type == "" || m.Path == "" {
		return 0, fmt.Errorf("CreateMedia: MemoryID or ClippingID, Filename, MimeType, Type and Path are required")
	}
	if m.Status == "" {
		m.Status = "complete"
	}
	if m.Size == 0 {
		m.Size = int64(len(m.File))
	}
	mediableType, mediableID := memoryType, m.MemoryID
	if m.ClippingID != 0 {
		mediableType, mediableID = clippingType, m.ClippingID
	}
	now := time.Now()
	row := map[string]any{
		"mediable_type": mediableType, "mediable_id": mediableID, "filename": m.Filename,
		"original_filename": m.OriginalFilename, "mime_type": m.MimeType, "size": m.Size, "path": m.Path, "type": m.Type,
		"order": m.Order, "processing_status": m.Status, "created_at": now, "updated_at": now,
	}
	if m.Metadata != "" {
		row["metadata"] = m.Metadata
	}
	if m.Trashed {
		row["deleted_at"] = now
	}
	stmt, err := insertSQL("media", row)
	if err != nil {
		return 0, err
	}
	out, err := w.run(stmt + " SELECT last_insert_rowid();")
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(out, 10, 64)
}
