package parity

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/diegovogel/klog/parity/harness"
)

// The importer end to end (architecture 14, plan "Rendered page comparison"
// and "Importer tests"): PHP builds a source with its own code
// (testdata/import_source.php), the built binary imports it, PHP serves the
// original and Go the import, and the two are compared: every row, every file,
// every login and every page.
//
// Both apps run whatever -target says, so it is one run of the pair, with
// -target=go. KLOG_PARITY_PICTURES=DIR also draws every page of both in a
// headless browser (browser/pictures.cjs) and lists where the pictures differ.

type sourceFacts struct {
	Password   string              `json:"password"`
	TOTPSecret string              `json:"totp_secret"`
	Recovery   map[string][]string `json:"recovery"`
	Invites    map[string]string   `json:"invites"`
	Users      map[string]int64    `json:"users"`
	RawMemory  int64               `json:"raw_memory"`
	RawClip    int64               `json:"raw_clipping"`
	OddDates   map[string]int64    `json:"odd_dates"`
}

func TestImport_EveryPageMatchesPHP(t *testing.T) {
	harness.GoFrom(t, 10)
	if target, err := harness.Target(); err != nil || target != harness.TargetGo {
		t.Skip("compares the two apps in one run: -target=go")
	}
	t.Parallel()
	fixtures := importFixtures(t)

	php := harness.New(t, harness.Options{Target: harness.TargetPHP, ErrorsExpected: true})
	var facts sourceFacts
	if out := php.PHPScript("import_source.php", fixtures); json.Unmarshal([]byte(out), &facts) != nil {
		t.Fatalf("the seed script printed %q", out)
	}
	sessions := sourceUploads(t, php, facts, fixtures)
	distinctTimes(php)
	private := php.MediaDir()
	writeFile(t, filepath.Join(private, "stray.txt"), []byte("no row names this"))
	oldFileTimes(t, private)

	// The cutover: the source app is stopped, then imported. The .env the
	// importer reads holds a new APP_KEY with the one PHP sealed the 2FA
	// values under as a previous key, and a relative database path. (The PHP
	// server takes its settings from the harness, not from this file.)
	php.Command("down", "--retry=5")
	env := func(keys string) {
		writeFile(t, filepath.Join(php.Root, ".env"), []byte("APP_NAME=Klog\n"+keys+
			"\nSESSION_SECURE_COOKIE=false\nDB_DATABASE=klog.sqlite\n"))
	}
	otherKey := "base64:" + base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))
	var before map[string]string
	goApp := harness.New(t, harness.Options{Target: harness.TargetGo, ErrorsExpected: true, Prepare: func(app *harness.Instance) {
		// Without the key, nothing is imported.
		env("APP_KEY=" + otherKey)
		wrong := filepath.Join(app.Root, "wrong-key")
		report, code := app.Klog("import-laravel", "--from="+php.Root, "--to="+wrong)
		unread := fmt.Sprintf("user %d", facts.Users["ann"])
		if _, err := os.Stat(filepath.Join(wrong, "klog.sqlite")); code != 1 || !strings.Contains(report, unread) || !os.IsNotExist(err) {
			t.Errorf("an import without the key exited %d, database %v:\n%s", code, err, report)
		}

		env("APP_KEY=" + otherKey + "\nAPP_PREVIOUS_KEYS=" + php.AppKey())
		before = sourceTree(t, php.Root)
		args := []string{"import-laravel", "--from=" + php.Root, "--to=" + filepath.Join(app.Root, "data")}
		report, code = app.Klog(args...)
		if code != 0 {
			t.Fatalf("import-laravel exited %d:\n%s", code, report)
		}
		wantReport(t, report, facts, sessions)
		if again, code := app.Klog(args...); code != 1 || !strings.Contains(again, "already has a database") {
			t.Errorf("a second import exited %d:\n%s", code, again)
		}
		compareRows(t, php, app, facts)
		compareFiles(t, php, app)
		// The server's worker would convert the imported pending media at once
		// and change their pages: hold the jobs until the pages are compared.
		app.SQL("UPDATE jobs SET run_after = run_after + 1000000000000")
	}})
	if after := sourceTree(t, php.Root); !maps.Equal(before, after) {
		t.Errorf("the import changed the Laravel folder:\nbefore %v\nafter  %v", before, after)
	}
	php.Command("up")

	demo := func(target string) *harness.Instance {
		return harness.New(t, harness.Options{Demo: true, Target: target})
	}
	phpPages := browse(t, php, demo(harness.TargetPHP), facts, sessions)
	goPages := browse(t, goApp, demo(harness.TargetGo), facts, sessions)
	comparePages(t, phpPages, goPages)
	compareMedia(t, php, goApp, facts)
	compareSecondFactors(t, php, goApp, facts)
	finishUploads(t, php, goApp, facts, sessions)
	wantOnlyExpectedLogs(t, php, goApp)
	drawPages(t, phpPages, goPages)

	// Released, the queued conversions finish what the old app had not.
	goApp.SQL("UPDATE jobs SET run_after = 0 WHERE state = 'queued'")
	goApp.WaitForMedia(90 * time.Second)
	got := goApp.SQL("SELECT filename || ' ' || mime_type || ' ' || processing_status FROM media " +
		"WHERE filename IN ('pending', 'processing', 'pending-image') ORDER BY filename")
	if want := "pending video/mp4 complete\npending-image image/jpeg complete\nprocessing video/mp4 complete"; got != want {
		t.Errorf("after the queued conversions:\n%s\nwant\n%s", got, want)
	}
}

// importFixtures writes the small real media files the seed script stores.
func importFixtures(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	img := image.NewRGBA(image.Rect(0, 0, 48, 32))
	for x := range 48 {
		for y := range 32 {
			img.Set(x, y, color.RGBA{uint8(x * 5), uint8(y * 7), 120, 255})
		}
	}
	var j, p, g bytes.Buffer
	if err := jpeg.Encode(&j, img, nil); err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(&p, img); err != nil {
		t.Fatal(err)
	}
	if err := gif.Encode(&g, img, nil); err != nil {
		t.Fatal(err)
	}
	// A tenth of a second of silence: 8 kHz mono 16-bit PCM.
	samples := make([]byte, 1600)
	wav := []byte("RIFF....WAVEfmt \x10\x00\x00\x00\x01\x00\x01\x00\x40\x1f\x00\x00\x80\x3e\x00\x00\x02\x00\x10\x00data....")
	binary.LittleEndian.PutUint32(wav[4:], uint32(36+len(samples)))
	binary.LittleEndian.PutUint32(wav[40:], uint32(len(samples)))
	wav = append(wav, samples...)

	h264 := []string{"-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p"}
	mov := mediaFixture(t, slices.Concat(testSource("64x48", 1), h264, []string{"-f", "mov"})...)
	for name, data := range map[string][]byte{
		"photo.jpg": j.Bytes(), "photo.png": p.Bytes(), "anim.gif": g.Bytes(), "tone.wav": wav,
		"tone.m4a": mediaFixture(t, "-f", "lavfi", "-i", "sine=duration=0.2", "-c:a", "aac", "-f", "ipod"),
		"clip.mp4": mediaFixture(t, slices.Concat(testSource("64x48", 1), h264, []string{"-f", "mp4"})...),
		"clip.mov": mov, "pending.mov": mov, "processing.mov": mov, "failed.mov": mov,
	} {
		writeFile(t, filepath.Join(dir, name), data)
	}
	return dir
}

func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// importSessions are the upload sessions of the source: one half sent, one
// whose chunk folder is gone, one finished and never attached.
type importSessions struct {
	half, lost, done string
	rest             []byte // the half sent upload's second chunk
}

// sourceUploads makes them as the upload script does, signed in as the admin.
func sourceUploads(t *testing.T, php *harness.Instance, facts sourceFacts, fixtures string) importSessions {
	t.Helper()
	sound := readFile(t, filepath.Join(fixtures, "tone.wav"))
	c := php.NewClient(t)
	wantRedirect(t, c.Login("ada@example.test", facts.Password), "/")
	u := &uploader{t: t, app: php, c: c, token: c.Token("/memories/create")}
	s := importSessions{
		half: u.start("half sent.wav", "audio/wav", len(sound), 2),
		lost: u.start("lost.mov", "video/quicktime", 40, 3),
		done: u.start("waiting.wav", "audio/wav", len(sound), 1),
		rest: sound[len(sound)/2:],
	}
	wantStatus(t, u.chunk(s.half, "0", sound[:len(sound)/2]), http.StatusOK)
	// Two chunks received, so the count is not one that another column holds.
	wantStatus(t, u.chunk(s.lost, "0", []byte("01234567890123456789")), http.StatusOK)
	wantStatus(t, u.chunk(s.lost, "1", []byte("0123456789")), http.StatusOK)
	wantStatus(t, u.chunk(s.done, "0", sound), http.StatusOK)
	if err := os.RemoveAll(filepath.Join(php.ChunksDir(), s.lost)); err != nil {
		t.Fatal(err)
	}
	return s
}

// finishUploads sends the missing chunk of the half sent upload to both apps
// and attaches it, with the finished one, to a new memory: an upload in flight
// at the cutover resumes.
func finishUploads(t *testing.T, php, goApp *harness.Instance, facts sourceFacts, s importSessions) {
	t.Helper()
	var stored []string
	for _, app := range []*harness.Instance{php, goApp} {
		c := app.NewClient(t)
		wantRedirect(t, c.Login("ada@example.test", facts.Password), "/")
		u := &uploader{t: t, app: app, c: c, token: c.Token("/memories/create")}
		r := u.chunk(s.half, "1", s.rest)
		if wantStatus(t, r, http.StatusOK); !strings.Contains(r.Body, `"complete":true`) {
			t.Errorf("%s: the resumed upload answered %s", app.Target, r.Body)
		}
		wantRedirect(t, c.Submit("/memories/create", "POST", "/memories", url.Values{
			"title": {"Resumed"}, "memory_date": {"2026-02-20"}, "uploads[]": {s.half, s.done}}), "/")
		var rows []string
		for _, row := range app.Rows("SELECT m.original_filename, m.mime_type, m.size, m.type, m.path FROM media m " +
			"JOIN memories x ON x.id = m.mediable_id WHERE x.title = 'Resumed' ORDER BY m.original_filename") {
			sum := sha256.Sum256(readFile(t, filepath.Join(app.MediaDir(), filepath.FromSlash(fmt.Sprint(row["path"])))))
			rows = append(rows, fmt.Sprintf("%v %v %v %v %x", row["original_filename"], row["mime_type"], row["size"], row["type"], sum))
		}
		stored = append(stored, strings.Join(rows, "\n"))
	}
	if stored[0] != stored[1] || strings.Count(stored[0], "\n") != 1 {
		t.Errorf("the attached uploads:\nPHP %s\nGo  %s", stored[0], stored[1])
	}
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// sourceTree is every file of the Laravel folder with its hash, but the
// server's own output, which is the harness's.
func sourceTree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || p == filepath.Join(root, "server.log") {
			return err
		}
		b, err := os.ReadFile(p)
		out[p] = fmt.Sprintf("%x", sha256.Sum256(b))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// wantReport checks what the import says of this source (architecture 14,
// step 7).
func wantReport(t *testing.T, report string, facts sourceFacts, s importSessions) {
	t.Helper()
	for _, want := range []string{
		"KLOG_SESSION_SECURE_COOKIE=false",
		"Incomplete upload sessions without chunks (copied as they are) (1):\n  " + s.lost,
		"Files no row names (not copied) (1):\n  stray.txt",
		fmt.Sprintf("(copied; shown escaped, as text) (2):\n  memory %d\n  web clipping %d", facts.RawMemory, facts.RawClip),
		fmt.Sprintf("Users with 2FA: 2 (ids %d, %d)", facts.Users["eve"], facts.Users["ann"]),
		"Media conversions queued: 3",
		fmt.Sprintf("memory %d: no memory_date", facts.OddDates["null"]),
		fmt.Sprintf("memory %d: memory_date is stored as a number, not as text", facts.OddDates["number"]),
		fmt.Sprintf("memory %d: memory_date is in a form Klog does not read", facts.OddDates["words"]),
		"Import complete.",
	} {
		if !strings.Contains(report, want) {
			t.Errorf("the report does not say %q:\n%s", want, report)
		}
	}
}

// distinctTimes gives every timestamp of the source a value of its own. The
// seed script makes its rows within a second, where created_at, updated_at and
// the other times would hide an importer that swapped two of them or left one
// out. Expiry times only move by hours, so what was expired stays so, and every
// second picture keeps having no capture time. memory_date is the seed's.
func distinctTimes(php *harness.Instance) {
	n := 0
	for _, table := range domainTables {
		for _, r := range php.Rows("SELECT name FROM pragma_table_info('" + table + "') " +
			"WHERE type = 'datetime' AND name <> 'memory_date' ORDER BY name") {
			n++
			column := fmt.Sprint(r["name"])
			from, where := "'2024-01-01'", column+" IS NOT NULL"
			switch column {
			case "expires_at":
				from = column
			case "captured_at":
				where = "rowid % 2 = 0"
			}
			php.SQL(fmt.Sprintf("UPDATE %s SET %s = datetime(%s, '+' || (rowid * 100 + %d) || ' seconds') WHERE %s",
				table, column, from, n, where))
		}
	}
}

// oldFileTimes gives every file under dir an old modification time of its own.
func oldFileTimes(t *testing.T, dir string) {
	t.Helper()
	at := time.Date(2019, 3, 4, 5, 6, 7, 0, time.UTC)
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		at = at.Add(time.Hour)
		return os.Chtimes(p, at, at)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// domainTables are the tables the import copies, each with its order.
var domainTables = []string{"users", "user_invites", "memories", "media", "web_clippings", "tags", "memory_tag",
	"children", "child_memory", "upload_sessions", "app_settings"}

// compareRows compares every column of every row of the two databases, as
// SQLite quotes it, so a value of another type differs too. The differences
// the import is meant to make are applied to PHP's side first.
func compareRows(t *testing.T, php, goApp *harness.Instance, facts sourceFacts) {
	t.Helper()
	columns := func(app *harness.Instance, table string) []string {
		var out []string
		for _, r := range app.Rows("SELECT name FROM pragma_table_info('" + table + "') ORDER BY name") {
			out = append(out, fmt.Sprint(r["name"]))
		}
		return out
	}
	for _, table := range domainTables {
		cols := columns(php, table)
		// media.disk and upload_sessions.disk are dropped: always "local".
		cols = slices.DeleteFunc(cols, func(c string) bool { return c == "disk" })
		if got := columns(goApp, table); !slices.Equal(got, cols) {
			t.Errorf("%s: Go's columns %v, Laravel's %v", table, got, cols)
			continue
		}
		list := make([]string, len(cols))
		for i, c := range cols {
			list[i] = `quote("` + c + `") AS "` + c + `"`
		}
		query := "SELECT " + strings.Join(list, ", ") + " FROM " + table + " ORDER BY id"
		want, got := php.Rows(query), goApp.Rows(query)
		if len(want) == 0 || len(got) != len(want) {
			t.Errorf("%s: %d rows in Go, %d in Laravel (the source must have some)", table, len(got), len(want))
			continue
		}
		// A column the importer left out or filled from another must show.
		held := map[string]string{}
		for _, c := range cols {
			values, null := "", true
			for _, w := range want {
				v := fmt.Sprint(w[c])
				values, null = values+v+"\x00", null && v == "NULL"
			}
			if null {
				t.Errorf("%s.%s: the source has only NULL", table, c)
			} else if other, ok := held[values]; ok {
				t.Errorf("%s: the source's %s and %s hold the same values", table, other, c)
			}
			held[values] = c
		}
		for i, w := range want {
			g := got[i]
			for _, c := range cols {
				from, to := fmt.Sprint(w[c]), fmt.Sprint(g[c])
				switch {
				case table == "media" && c == "mediable_type":
					from = map[string]string{`'App\Models\Memory'`: "'memory'", `'App\Models\WebClipping'`: "'web_clipping'"}[from]
				case table == "users" && (c == "two_factor_secret" || c == "two_factor_recovery_codes") && from != "NULL":
					// Sealed again under KLOG_SECRET; the logins prove the value.
					if !strings.HasPrefix(to, "'k1:") {
						t.Errorf("users %v: %s is %.20s, not sealed by Klog", w["id"], c, to)
					}
					continue
				case table == "memories" && c == "memory_date" && from == "20260114":
					from = "'20260114'" // D70: Go's column is TEXT
				}
				if from != to {
					t.Errorf("%s id %v: %s is %s in Go, %s in Laravel", table, w["id"], c, to, from)
				}
			}
		}
	}
	// The search index is rebuilt; where PHP's was kept by its observer, the
	// two are the same.
	const fts = "SELECT rowid, quote(title) AS t, quote(content) AS c, quote(tag_names) AS n, quote(clipping_urls) AS u FROM memories_fts ORDER BY rowid"
	if want, got := php.Rows(fts), goApp.Rows(fts); len(want) == 0 || fmt.Sprint(want) != fmt.Sprint(got) {
		t.Errorf("search index:\nGo  %v\nPHP %v", got, want)
	}
	// An id Laravel used is never given out again.
	seq := "SELECT name, seq FROM sqlite_sequence WHERE name IN ('" + strings.Join(domainTables, "','") + "') ORDER BY name"
	if want, got := php.Rows(seq), goApp.Rows(seq); len(want) == 0 || fmt.Sprint(want) != fmt.Sprint(got) {
		t.Errorf("sqlite_sequence:\nGo  %v\nPHP %v", got, want)
	}
	for _, table := range []string{"sessions", "two_factor_remembered_devices"} {
		if got := goApp.SQL("SELECT count(*) FROM " + table); got != "0" {
			t.Errorf("%s: %s rows were imported", table, got)
		}
	}
}

// compareFiles checks that every file a row names is at its new path with the
// same bytes, and the chunks of an unfinished upload with them.
func compareFiles(t *testing.T, php, goApp *harness.Instance) {
	t.Helper()
	same := func(from, to string) {
		t.Helper()
		a, errA := os.ReadFile(from)
		b, errB := os.ReadFile(to)
		if errA != nil || errB != nil || !bytes.Equal(a, b) {
			t.Errorf("%s was not copied to %s: %v %v", from, to, errA, errB)
			return
		}
		source, errA := os.Stat(from)
		copied, errB := os.Stat(to)
		if errA != nil || errB != nil || !source.ModTime().Equal(copied.ModTime()) {
			t.Errorf("%s has another modification time than %s: %v %v", to, from, errA, errB)
		}
	}
	rows := php.Rows("SELECT path FROM media UNION SELECT path FROM upload_sessions WHERE path IS NOT NULL")
	if len(rows) < 15 {
		t.Fatalf("the source names only %d files", len(rows))
	}
	for _, r := range rows {
		rel := filepath.FromSlash(fmt.Sprint(r["path"]))
		same(filepath.Join(php.MediaDir(), rel), filepath.Join(goApp.MediaDir(), rel))
	}
	chunks := 0
	for _, r := range php.Rows("SELECT id FROM upload_sessions WHERE completed_at IS NULL") {
		id := fmt.Sprint(r["id"])
		parts, _ := filepath.Glob(filepath.Join(php.ChunksDir(), id, "*.part"))
		for _, p := range parts {
			chunks++
			same(p, filepath.Join(goApp.ChunksDir(), id, filepath.Base(p)))
		}
	}
	if chunks == 0 {
		t.Error("the source has no chunk to copy")
	}
}

// page is one answer of one app, under a name both runs give it.
type page struct {
	// origin is the instance's URL, which PHP writes into its links.
	name, origin, path, location, kind, body string
	status                                   int
	header                                   http.Header
	cookies                                  []*http.Cookie
}

// browse walks one app through every page and state the source can show, the
// same requests in the same order on both, and then demo, an instance in demo
// mode, through what only that mode shows.
//
// Left out: the 500 and 413 pages (both need a fault or a huge body), the
// search of an app without memories, the challenge after mail that could not be
// sent, a remembered device, screenshots that passed their check and the
// authenticator setup with its QR code, which this PHP checkout cannot show.
func browse(t *testing.T, app, demo *harness.Instance, facts sourceFacts, s importSessions) []page {
	t.Helper()
	var pages []page
	var c *harness.Client
	seen := map[string]bool{}
	keep := func(name, path string, r *harness.Response) *harness.Response {
		t.Helper()
		if seen[name] {
			t.Fatalf("two pages named %q", name)
		}
		seen[name] = true
		location := r.Location()
		kind, _, _ := strings.Cut(r.Header.Get("Content-Type"), ";")
		// A step named as saved shows that it was.
		if strings.HasSuffix(name, ", saved") && r.Status == http.StatusOK && !strings.Contains(r.Body, "alert--success") {
			t.Errorf("%s: %q shows no success message", app.Target, name)
		}
		pages = append(pages, page{name: name, origin: app.BaseURL, path: path, status: r.Status, location: location,
			kind: kind, body: r.Body, header: r.Header, cookies: c.Cookies()})
		return r
	}
	get := func(name, path string) *harness.Response {
		t.Helper()
		return keep(name, path, c.Get(path))
	}
	// submit posts from a page and keeps the page it lands on, errors, old
	// input and flash message with it.
	submit := func(name, from, method, to string, form url.Values) {
		t.Helper()
		r := c.Submit(from, method, to, form)
		if strings.HasSuffix(name, ", saved") && r.Status != http.StatusFound {
			t.Errorf("%s: %q answered %d, not a redirect", app.Target, name, r.Status)
		}
		keep(name+" (answer)", to, r)
		if r.Status == http.StatusFound {
			get(name, r.Location())
		}
	}
	visitor := func() { c = app.NewClient(t) }
	signIn := func(email string) {
		t.Helper()
		visitor()
		r := c.Login(email, facts.Password)
		keep(email+" signs in", "/login", r)
	}

	visitor()
	get("guest login", "/login")
	submit("guest login, wrong password", "/login", "POST", "/login", url.Values{"email": {"ada@example.test"}, "password": {"nope"}})
	submit("guest login, empty form", "/login", "POST", "/login", url.Values{"email": {""}, "password": {""}})
	submit("guest login, deactivated user", "/login", "POST", "/login", url.Values{"email": {"dana@example.test"}, "password": {facts.Password}})
	for _, state := range []string{"pending", "expired", "accepted", "blocked"} {
		get("guest invite "+state, "/invites/"+facts.Invites[state])
	}
	get("guest invite unknown", "/invites/"+strings.Repeat("z", 64))
	submit("guest invite, errors", "/invites/"+facts.Invites["pending"], "POST", "/invites/"+facts.Invites["pending"],
		url.Values{"name": {""}, "password": {"short"}, "password_confirmation": {"other"}})
	for _, path := range []string{"/", "/search?q=cake", "/settings", "/memories/create", "/two-factor/challenge", "/media/missing.jpg",
		"/offline", "/nothing-here", "/logout", "/manifest.webmanifest", "/up"} {
		get("guest "+path, path)
	}
	keep("guest post without a token", "/login", c.Post("/login", url.Values{"email": {"a@example.test"}}))

	signIn("ben@example.test")
	for _, path := range []string{"/", "/?page=2", "/?page=3", "/?page=4", "/?page=0", "/?page=two", "/login", "/nothing-here",
		"/settings/screenshots/status", "/settings/two-factor/authenticator/setup"} {
		get("member "+path, path)
	}
	for _, q := range searches(facts) {
		if r := get("member /search"+q, "/search"+q); r.Status == http.StatusFound {
			get("member /search"+q+" (followed)", r.Location())
		}
	}
	// Addresses neither app asks the network about.
	for _, address := range []string{"", "not an address", "http://10.255.255.1/x"} {
		get("member /url-check "+address, "/url-check?url="+url.QueryEscape(address))
	}
	get("member create", "/memories/create")
	submit("member create, errors", "/memories/create", "POST", "/memories", url.Values{
		"title": {strings.Repeat("t", 300)}, "content": {"<p>Kept after the error</p>"}, "memory_date": {"not a date"},
		"clippings[]": {"not a url"}, "new_tags[]": {"typed tag"}, "new_children[]": {"Typed Child"}, "tags[]": {"1"}, "children[]": {"2"}})
	// Another person's finished upload reads as one that is gone (D147).
	submit("member create, upload gone", "/memories/create", "POST", "/memories", url.Values{
		"memory_date": {""}, "uploads[]": {s.done, s.half}})
	get("member settings", "/settings")
	submit("member settings, account errors", "/settings", "PATCH", "/settings/account", url.Values{"name": {""}, "email": {"ada@example.test"}})
	submit("member settings, password errors", "/settings", "PATCH", "/settings/password",
		url.Values{"current_password": {"nope"}, "password": {"short"}, "password_confirmation": {"other"}})
	submit("member settings, enable without password", "/settings", "POST", "/settings/two-factor/enable", url.Values{"method": {"email"}})
	submit("member settings, admin form", "/settings", "POST", "/settings/users/invite", url.Values{})
	password := url.Values{"password": {facts.Password}}
	submit("member settings, account, saved", "/settings", "PATCH", "/settings/account",
		url.Values{"name": {"Ben Member"}, "email": {"ben@example.test"}})
	submit("member settings, password, saved", "/settings", "PATCH", "/settings/password", url.Values{
		"current_password": {facts.Password}, "password": {facts.Password}, "password_confirmation": {facts.Password}})
	submit("member settings, other devices, saved", "/settings", "POST", "/settings/log-out-other-devices", password)
	submit("member settings, email 2FA on, saved", "/settings", "POST", "/settings/two-factor/enable",
		url.Values{"method": {"email"}, "password": {facts.Password}})
	submit("member settings, new recovery codes, saved", "/settings", "POST", "/settings/two-factor/recovery-codes", password)
	submit("member settings, email 2FA off, saved", "/settings", "POST", "/settings/two-factor/disable", password)
	submit("member signs out", "/settings", "POST", "/logout", url.Values{})

	signIn("ada@example.test")
	for _, path := range []string{"/", "/?page=2", "/settings", "/settings/screenshots/status", "/memories/create"} {
		get("admin "+path, path)
	}
	get("admin /search?user_id", "/search?user_id="+strconv.FormatInt(facts.Users["ben"], 10))
	submit("admin create, finished upload", "/memories/create", "POST", "/memories", url.Values{
		"memory_date": {""}, "uploads[]": {s.done}})
	submit("admin settings, invite errors", "/settings", "POST", "/settings/users/invite",
		url.Values{"name": {""}, "email": {"ben@example.test"}, "role": {"owner"}})
	submit("admin settings, deactivate self", "/settings", "POST", fmt.Sprintf("/settings/users/%d/deactivate", facts.Users["ada"]), url.Values{})
	submit("admin settings, demote self", "/settings", "PATCH", fmt.Sprintf("/settings/users/%d/role", facts.Users["ada"]), url.Values{"role": {"owner"}})
	submit("admin settings, resend to a user never invited", "/settings", "POST",
		fmt.Sprintf("/settings/users/%d/resend-invite", facts.Users["ben"]), url.Values{})
	submit("admin settings, maintainer errors", "/settings", "PATCH", "/settings/maintainer-email", url.Values{"maintainer_email": {"nobody"}})
	submit("admin settings, expiration errors", "/settings", "PATCH", "/settings/two-factor-expiration", url.Values{"remember_days": {"0"}})
	submit("admin settings, expiration, saved", "/settings", "PATCH", "/settings/two-factor-expiration", url.Values{"remember_days": {"45"}})
	submit("admin settings, maintainer, saved", "/settings", "PATCH", "/settings/maintainer-email",
		url.Values{"maintainer_email": {harness.MaintainerEmail}})
	submit("admin settings, invite, saved", "/settings", "POST", "/settings/users/invite",
		url.Values{"name": {"New Person"}, "email": {"new@example.test"}, "role": {"member"}})
	invited := "/settings/users/" + app.SQL("SELECT id FROM users WHERE email = 'new@example.test'")
	submit("admin settings, invite resent, saved", "/settings", "POST", invited+"/resend-invite", url.Values{})
	submit("admin settings, role, saved", "/settings", "PATCH", invited+"/role", url.Values{"role": {"admin"}})
	submit("admin settings, deactivate, saved", "/settings", "POST", invited+"/deactivate", url.Values{})
	submit("admin settings, reactivate, saved", "/settings", "POST", invited+"/reactivate", url.Values{})
	for _, state := range []struct {
		name, state, message string
		age                  time.Duration
	}{
		{"running", "running", "Checking the browser", 0},
		{"failed", "failed", "no <browser>", 0},
		{"stuck", "running", "Checking the browser", time.Hour},
	} {
		markScreenshotStatusAt(app, state.state, state.message, time.Now().Add(-state.age))
		get("admin settings, screenshots "+state.name, "/settings")
	}
	markScreenshotStatusAt(app, "idle", "", time.Now())
	app.SQL("UPDATE app_settings SET value = 'true' WHERE key = 'screenshots_enabled'")
	get("admin settings, screenshots warning", "/settings")
	app.SQL("UPDATE app_settings SET value = 'false' WHERE key = 'screenshots_enabled'")

	signIn("eve@example.test")
	get("email 2FA, not yet passed", "/")
	get("email 2FA challenge", "/two-factor/challenge")
	submit("email 2FA, empty code", "/two-factor/challenge", "POST", "/two-factor/challenge", url.Values{"code": {""}})
	submit("email 2FA, wrong code", "/two-factor/challenge", "POST", "/two-factor/challenge", url.Values{"code": {"000000x"}})
	submit("email 2FA, wrong recovery code", "/two-factor/challenge", "POST", "/two-factor/challenge",
		url.Values{"recovery": {"1"}, "code": {"WRONG-CODE0"}})
	submit("email 2FA, code resent, saved", "/two-factor/challenge", "POST", "/two-factor/resend", url.Values{})
	token := c.Token("/two-factor/challenge")
	var last *harness.Response
	for range 5 {
		last = c.Post("/two-factor/resend", url.Values{"_token": {token}})
	}
	keep("email 2FA, resent too often", "/two-factor/resend", last)
	submit("email 2FA, recovery code", "/two-factor/challenge", "POST", "/two-factor/challenge",
		url.Values{"recovery": {"1"}, "code": {strings.ToLower(facts.Recovery["eve@example.test"][0])}})
	get("email 2FA settings", "/settings")
	submit("email 2FA settings, wrong password", "/settings", "POST", "/settings/two-factor/disable", url.Values{"password": {"nope"}})
	submit("email 2FA settings, new codes with a wrong password", "/settings", "POST", "/settings/two-factor/recovery-codes",
		url.Values{"password": {"nope"}})

	signIn("ann@example.test")
	get("authenticator challenge", "/two-factor/challenge")
	submit("authenticator, wrong code", "/two-factor/challenge", "POST", "/two-factor/challenge", url.Values{"code": {"000000x"}})
	submit("authenticator, recovery code", "/two-factor/challenge", "POST", "/two-factor/challenge",
		url.Values{"recovery": {"1"}, "code": {facts.Recovery["ann@example.test"][0]}})
	get("authenticator settings", "/settings")

	signIn("uma@example.test")
	get("unconfirmed authenticator settings", "/settings")
	get("unconfirmed authenticator setup", "/settings/two-factor/authenticator/setup")
	signIn("al@example.test")
	get("invited user's feed", "/")

	app.Command("down", "--retry=5")
	get("maintenance, signed in", "/")
	visitor()
	get("maintenance, guest", "/login")
	app.Command("up")

	app = demo
	visitor()
	get("demo guest login", "/login")
	keep("demo signs in", "/demo/login", c.Post("/demo/login", url.Values{"_token": {c.Token("/login")}}))
	get("admin settings, in the demo", "/settings")
	submit("admin settings, refused in the demo", "/settings", "PATCH", "/settings/account",
		url.Values{"name": {"X"}, "email": {"x@example.test"}})
	return pages
}

// searches is the fixed list of queries: words, stems, prefixes, accents,
// tags, clipping addresses, every filter and filters that are refused.
func searches(facts sourceFacts) []string {
	list := []string{""}
	for _, q := range []string{"cake", "birth", "dishes", "dish", "cafe", "Zürich", "istanbul", "garden", "potatoes", "old tag",
		"pancakes", "gone.example", "example.com", "deleted", "typed by hand", `"Quotes`, "AND", "a*b", "nothingmatches"} {
		list = append(list, "?q="+url.QueryEscape(q))
	}
	for _, t := range []string{"photo", "video", "audio", "webclip", "text"} {
		list = append(list, "?types[]="+t)
	}
	return append(list, "?types[]=photo&types[]=audio", "?types[]=none", "?q=theo&types[]=video",
		"?from=2026-02-09", "?to=2025-01-03", "?from=2026-02-09&to=2026-02-13", "?from=2026-02-14&to=2026-02-01", "?from=junk",
		"?children[]=1", "?children[]=1&children[]=2", "?children[]=99", "?user_id=1", "?user_id=99",
		fmt.Sprintf("?q=memory&user_id=%d", facts.Users["ben"]), "?q=day", "?q=day&page=2", "?page=2")
}

// comparePages compares the two walks page by page: status, redirect, content
// type and the page's lines. Every difference must be an entry of
// testdata/page_differences.txt, and every entry must be met.
func comparePages(t *testing.T, want, got []page) {
	t.Helper()
	if len(want) != len(got) {
		t.Fatalf("PHP answered %d pages, Go %d", len(want), len(got))
	}
	entries := pageDifferences(t)
	unrecorded := map[string][]string{}
	for i, w := range want {
		g := got[i]
		if w.name != g.name {
			t.Fatalf("page %d is %q on PHP and %q on Go", i, w.name, g.name)
		}
		head := func(p page) []string {
			out := []string{fmt.Sprintf("status %d", p.status), strings.TrimSpace("location " + p.location), "type " + p.kind}
			for _, name := range []string{"Cache-Control", "Retry-After", "X-Frame-Options", "Content-Security-Policy",
				"X-Content-Type-Options", "Referrer-Policy", "Permissions-Policy"} {
				value := p.header.Get(name)
				if name == "Retry-After" && value != "" {
					value = "set"
				}
				out = append(out, strings.TrimSpace(name+" "+value))
			}
			return out
		}
		wantLines, gotLines := head(w), head(g)
		// Pages of two statuses have nothing else to compare, and a redirect's
		// body only repeats its Location.
		if w.status == g.status && w.status/100 != 3 {
			wantLines = append(wantLines, pageLines(w)...)
			gotLines = append(gotLines, pageLines(g)...)
		}
		for _, h := range diffLines(wantLines, gotLines) {
			if !allow(entries, w.name, h) {
				text := h.String()
				if names := unrecorded[text]; len(names) == 0 || names[len(names)-1] != w.name {
					unrecorded[text] = append(names, w.name)
				}
			}
		}
	}
	for _, text := range slices.Sorted(maps.Keys(unrecorded)) {
		t.Errorf("a difference nobody recorded, on %q:\n%s", unrecorded[text], text)
	}
	for _, a := range entries {
		if !a.used {
			t.Errorf("page_differences.txt: the entry %s %s met no difference", a.number, a.pages)
		}
	}
	t.Logf("compared %d pages", len(want))
}

// recoveryCodeRE is a code a page shows once, random in each app.
var recoveryCodeRE = regexp.MustCompile(`[A-Z0-9]{5}-[A-Z0-9]{5}`)

func pageLines(p page) []string {
	if p.kind != "text/html" {
		return strings.Split(normalizeValue(p.body, []string{p.origin}), "\n")
	}
	lines := domLines(p.body, p.origin)
	for i := range lines {
		lines[i] = recoveryCodeRE.ReplaceAllString(lines[i], "CODE")
	}
	return lines
}

// compareMedia asks both apps for every media file, the trashed ones too.
func compareMedia(t *testing.T, php, goApp *harness.Instance, facts sourceFacts) {
	t.Helper()
	clients := map[*harness.Instance]*harness.Client{}
	for _, app := range []*harness.Instance{php, goApp} {
		clients[app] = app.NewClient(t)
		wantRedirect(t, clients[app].Login("ben@example.test", facts.Password), "/")
	}
	rows := php.Rows("SELECT path FROM media ORDER BY id")
	served := 0
	for _, r := range rows {
		path := fmt.Sprint(r["path"])
		// The address of the card: /media/{filename}, the name on disk.
		u := "/media/" + path[strings.LastIndex(path, "/")+1:]
		for _, name := range []string{u, strings.TrimSuffix(u, filepath.Ext(u))} {
			w, g := clients[php].Get(name), clients[goApp].Get(name)
			if w.Status == http.StatusOK {
				served++
			}
			if w.Status != g.Status {
				t.Errorf("%s: status %d in Go, %d in PHP", name, g.Status, w.Status)
				continue
			}
			for _, h := range []string{"Content-Type", "Content-Length", "Content-Disposition", "Cache-Control", "Accept-Ranges", "Last-Modified"} {
				if w.Header.Get(h) != g.Header.Get(h) {
					t.Errorf("%s: %s is %q in Go, %q in PHP", name, h, g.Header.Get(h), w.Header.Get(h))
				}
			}
			if w.Status == http.StatusOK && w.Body != g.Body {
				t.Errorf("%s: the two apps serve different bytes", name)
			}
		}
	}
	if served < 12 {
		t.Errorf("only %d of %d media rows were served", served, len(rows))
	}
}

// totpCode is RFC 6238's code for the secret at now: SHA-1, six digits.
func totpCode(t *testing.T, secret string, now time.Time) string {
	t.Helper()
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(secret)
	if err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha1.New, key)
	mac.Write(binary.BigEndian.AppendUint64(nil, uint64(now.Unix()/30)))
	sum := mac.Sum(nil)
	n := binary.BigEndian.Uint32(sum[sum[19]&15:]) & 0x7fffffff
	return fmt.Sprintf("%06d", n%1000000)
}

// compareSecondFactors checks what the walk does not: a used recovery code
// stays used, an unused one works, the mailed code and the authenticator's
// code sign in.
func compareSecondFactors(t *testing.T, php, goApp *harness.Instance, facts sourceFacts) {
	t.Helper()
	challenge := func(app *harness.Instance, email, recovery, code string) bool {
		t.Helper()
		c := app.NewClient(t)
		c.Login(email, facts.Password)
		c.Submit("/two-factor/challenge", "POST", "/two-factor/challenge", url.Values{"recovery": {recovery}, "code": {code}})
		return c.Get("/settings").Status == http.StatusOK
	}
	for _, app := range []*harness.Instance{php, goApp} {
		for email, codes := range facts.Recovery {
			if challenge(app, email, "1", codes[0]) {
				t.Errorf("%s: %s's used recovery code signed in again", app.Target, email)
			}
			if !challenge(app, email, "1", codes[7]) {
				t.Errorf("%s: %s's recovery code did not sign in", app.Target, email)
			}
		}
		// The mailed code: the challenge page sends a new one.
		c := app.NewClient(t)
		c.Login("eve@example.test", facts.Password)
		before := app.Mail.Count()
		token := c.Token("/two-factor/challenge")
		waitMail(t, app, before+1)
		msg, _ := app.Mail.WaitFor("eve@example.test", 0)
		r := c.Post("/two-factor/challenge", url.Values{"_token": {token}, "code": {mailedCode(t, msg)}})
		wantRedirect(t, r, "/")
	}
	// Planned difference 1: authenticator codes work without the add-on
	// package, which this PHP checkout does not have.
	now := totpCode(t, facts.TOTPSecret, time.Now())
	if !challenge(goApp, "ann@example.test", "0", now) {
		t.Error("Go refused the authenticator's code for the imported secret")
	}
}

// wantOnlyExpectedLogs stands in for the harness's quiet check, which the raw
// rows rule out: both apps warn that they escaped them.
func wantOnlyExpectedLogs(t *testing.T, apps ...*harness.Instance) {
	t.Helper()
	for _, app := range apps {
		for _, line := range strings.Split(strings.TrimSpace(app.AppLog()), "\n") {
			// The walk also shows a screenshot check that got stuck.
			if line != "" && !strings.Contains(line, "stored-content check") && !strings.Contains(line, "appears stuck") {
				t.Errorf("%s logged: %.600s", app.Target, line)
			}
		}
		if _, ok := app.Mail.WaitFor(harness.MaintainerEmail, 0); ok {
			t.Errorf("%s mailed the maintainer", app.Target)
		}
	}
}

// drawPages renders each HTML page of both walks and lists the ones whose
// pictures differ. Only with KLOG_PARITY_PICTURES, which names the folder the
// pictures go to; it needs node and the installed Playwright.
func drawPages(t *testing.T, want, got []page) {
	t.Helper()
	dir := os.Getenv("KLOG_PARITY_PICTURES")
	if dir == "" {
		return
	}
	drawPictures(t, dir, map[string][]page{"php": want, "go": got})
}
