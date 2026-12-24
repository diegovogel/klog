package parity

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/diegovogel/klog/parity/harness"
)

// The browser flows (plan, test strategy 7): the pages' own scripts, run by
// browser/flows.cjs in the installed Playwright's headless shell against the
// app under test. Nothing else in the suite runs them. They are skipped where
// Playwright or its browser is missing, which includes CI.
//
//	go test ./parity -run TestBrowser -v            # PHP
//	go test ./parity -run TestBrowser -v -target=go

const browserPassword = "correct-horse"

// browserJob is what a flow is given.
type browserJob struct {
	Base     string   `json:"base"`
	Email    string   `json:"email"`
	Password string   `json:"password"`
	Files    []string `json:"files,omitempty"`
	Names    []string `json:"names,omitempty"`
	Late     string   `json:"late,omitempty"`
	TooLarge string   `json:"tooLarge,omitempty"`
	Dropped  string   `json:"dropped,omitempty"`
	Removed  string   `json:"removed,omitempty"`
	Chunks   int      `json:"chunks,omitempty"`
}

// flowRunner runs browser/flows.cjs.
type flowRunner struct {
	node, script string
	env          []string
}

// playwrightScript is how to run a script of browser/: node, the script's path
// and an environment in which it finds the globally installed Playwright.
func playwrightScript(t *testing.T, name string) (node, script string, env []string, err error) {
	t.Helper()
	if node, err = exec.LookPath("node"); err != nil {
		return "", "", nil, fmt.Errorf("node is not installed: %w", err)
	}
	root, err := exec.Command("npm", "root", "-g").Output()
	if err != nil {
		return "", "", nil, fmt.Errorf("npm root -g: %w", err)
	}
	mod, err := harness.ModuleDir()
	if err != nil {
		t.Fatal(err)
	}
	env = append(os.Environ(), "NODE_PATH="+strings.TrimSpace(string(root)))
	return node, filepath.Join(mod, "parity", "browser", name), env, nil
}

func newFlowRunner(t *testing.T) flowRunner {
	t.Helper()
	node, script, env, err := playwrightScript(t, "flows.cjs")
	if err != nil {
		t.Skip(err)
	}
	r := flowRunner{node: node, script: script, env: env}
	cmd := exec.Command(r.node, r.script, "--probe")
	cmd.Env = r.env
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 77 {
		t.Skip(strings.TrimSpace(string(out)))
	}
	if err != nil {
		t.Fatalf("flows.cjs --probe: %v\n%s", err, out)
	}
	return r
}

// run runs one flow. onStep is called for each step the flow waits at.
func (r flowRunner) run(t *testing.T, flow string, job browserJob, onStep func(name string)) {
	t.Helper()
	raw, err := json.Marshal(job)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "job.json")
	writeFile(t, file, raw)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, r.node, r.script, flow, file)
	cmd.Env = r.env
	cmd.WaitDelay = 10 * time.Second
	var errOut bytes.Buffer
	cmd.Stderr = &errOut
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waited := false
	// A step that fails the test closes stdin, so the script still closes its
	// browser.
	defer func() {
		if !waited {
			stdin.Close()
			cmd.Wait()
		}
	}()
	for lines := bufio.NewScanner(stdout); lines.Scan(); {
		if name, ok := strings.CutPrefix(lines.Text(), "STEP "); ok {
			if onStep == nil {
				t.Fatalf("flow %s waits at step %q", flow, name)
			}
			onStep(name)
			io.WriteString(stdin, "go\n")
		}
	}
	waited = true
	if err := cmd.Wait(); err != nil {
		t.Fatalf("flow %s: %v\n%s", flow, err, errOut.String())
	}
}

// browserApp starts an app with one admin and returns the job that signs in.
func browserApp(t *testing.T, opts harness.Options) (*harness.Instance, browserJob, int64) {
	t.Helper()
	app := harness.New(t, opts)
	id := app.CreateUser(harness.User{Email: "browser@example.test", Password: browserPassword, Role: "admin"})
	return app, browserJob{Base: app.BaseURL, Email: "browser@example.test", Password: browserPassword}, id
}

// browserFile writes a file for a flow to pick and returns its path.
func browserFile(t *testing.T, dir, name string, data []byte) string {
	t.Helper()
	path := filepath.Join(dir, name)
	writeFile(t, path, data)
	return path
}

// wavFile is a WAV file of size bytes of sound, no two stretches the same, so
// chunks put together wrongly would show.
func wavFile(size int) []byte {
	b := []byte("RIFF\x00\x00\x00\x00WAVEfmt \x10\x00\x00\x00\x01\x00\x01\x00\x40\x1f\x00\x00\x80\x3e\x00\x00\x02\x00\x10\x00data\x00\x00\x00\x00")
	binary.LittleEndian.PutUint32(b[4:], uint32(len(b)-8+size))
	binary.LittleEndian.PutUint32(b[len(b)-4:], uint32(size))
	for i := 0; i < size; i += 4 {
		b = binary.LittleEndian.AppendUint32(b, uint32(i))
	}
	return b
}

// pictureFile is a w by h picture, as a PNG or a JPEG.
func pictureFile(t *testing.T, format string, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.RGBA{uint8(x * 255 / w), uint8(y * 255 / h), 128, 255})
		}
	}
	var b bytes.Buffer
	var err error
	if format == "png" {
		err = png.Encode(&b, img)
	} else {
		err = jpeg.Encode(&b, img, nil)
	}
	if err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// animationFile is a w by h GIF of two frames.
func animationFile(t *testing.T, w, h int) []byte {
	t.Helper()
	anim := &gif.GIF{Delay: []int{10, 10}}
	for _, shade := range []uint8{0, 1} {
		frame := image.NewPaletted(image.Rect(0, 0, w, h), color.Palette{color.Black, color.White})
		for i := range frame.Pix {
			frame.Pix[i] = shade
		}
		anim.Image = append(anim.Image, frame)
	}
	var b bytes.Buffer
	if err := gif.EncodeAll(&b, anim); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// savedMemory is the id of the memory with a title.
func savedMemory(t *testing.T, app *harness.Instance, title string) string {
	t.Helper()
	id := app.SQL("SELECT id FROM memories WHERE title = '" + title + "' AND deleted_at IS NULL")
	if _, err := strconv.Atoi(id); err != nil {
		t.Fatalf("memory %q: %q", title, id)
	}
	return id
}

// column is one column of every row of a query, sorted.
func column(app *harness.Instance, query string) []string {
	out := app.SQL(query)
	if out == "" {
		return nil
	}
	lines := strings.Split(out, "\n")
	slices.Sort(lines)
	return lines
}

func wantColumn(t *testing.T, app *harness.Instance, query string, want ...string) {
	t.Helper()
	if got := column(app, query); !slices.Equal(got, want) {
		t.Errorf("%s = %q, want %q", query, got, want)
	}
}

func memoryTags(id string) string {
	return "SELECT name FROM tags JOIN memory_tag ON tag_id = tags.id WHERE memory_id = " + id
}

func memoryChildren(id string) string {
	return "SELECT name FROM children JOIN child_memory ON child_id = children.id WHERE memory_id = " + id
}

// storedMedia is each media file of a memory, by the name it was uploaded as.
func storedMedia(t *testing.T, app *harness.Instance, memory string) map[string][]byte {
	t.Helper()
	files := map[string][]byte{}
	for _, row := range app.Rows("SELECT original_filename, path, size FROM media WHERE deleted_at IS NULL AND mediable_id = " + memory) {
		data, err := os.ReadFile(filepath.Join(app.MediaDir(), filepath.FromSlash(fmt.Sprint(row["path"]))))
		if err != nil {
			t.Fatal(err)
		}
		if fmt.Sprint(row["size"]) != strconv.Itoa(len(data)) {
			t.Errorf("%v: row size %v, file %d bytes", row["original_filename"], row["size"], len(data))
		}
		files[fmt.Sprint(row["original_filename"])] = data
	}
	return files
}

func TestBrowser_Flows(t *testing.T) {
	harness.GoFrom(t, 10)
	flows := newFlowRunner(t)

	t.Run("upload", func(t *testing.T) {
		app, job, _ := browserApp(t, harness.Options{Env: map[string]string{"UPLOAD_MAX_FILE_SIZE": "20"}})
		insertChild(t, app, "Ada")
		dir := t.TempDir()
		sent := map[string][]byte{
			"big.wav":   wavFile(11 << 20),
			"small.png": pictureFile(t, "png", 90, 60),
			"late.wav":  wavFile(5 << 20),
			// A GIF is sent as it is, however wide, or it would stop moving.
			"wide.gif":    animationFile(t, 2600, 40),
			"dropped.wav": wavFile(4096),
		}
		// The order of job.Files: the first is picked twice, and the last is
		// taken off again.
		for _, f := range []struct {
			name string
			data []byte
		}{
			{"big.wav", sent["big.wav"]},
			{"photo.jpg", pictureFile(t, "jpeg", 3000, 2000)},
			{"wide.png", pictureFile(t, "png", 2600, 1300)},
			{"small.png", sent["small.png"]},
			{"wide.gif", sent["wide.gif"]},
			{"removed.png", pictureFile(t, "png", 40, 40)},
		} {
			job.Files = append(job.Files, browserFile(t, dir, f.name, f.data))
		}
		job.Removed = "removed.png"
		job.Late = browserFile(t, dir, "late.wav", sent["late.wav"])
		job.TooLarge = browserFile(t, dir, "too-large.wav", wavFile(21<<20))
		job.Dropped = browserFile(t, dir, "dropped.wav", sent["dropped.wav"])
		// 2 MiB a chunk: six for big.wav and one for each picture.
		job.Chunks = 11
		flows.run(t, "upload", job, nil)

		stored := storedMedia(t, app, savedMemory(t, app, "Uploaded by the browser"))
		for name, data := range sent {
			if !bytes.Equal(stored[name], data) {
				t.Errorf("%s: stored %d bytes that are not the %d sent", name, len(stored[name]), len(data))
			}
		}
		// Pictures over 2048 pixels were made smaller, as JPEG.
		for name, size := range map[string]image.Point{"photo.jpg": {X: 2048, Y: 1365}, "wide.jpg": {X: 2048, Y: 1024}} {
			c, err := jpeg.DecodeConfig(bytes.NewReader(stored[name]))
			if err != nil || c.Width != size.X || c.Height != size.Y {
				t.Errorf("%s: %dx%d (%v), want a JPEG of %dx%d", name, c.Width, c.Height, err, size.X, size.Y)
			}
		}
		if len(stored) != 7 {
			t.Errorf("%d files stored, want 7", len(stored))
		}
		wantColumn(t, app, "SELECT count(*) FROM upload_sessions", "0")
	})

	t.Run("editor", func(t *testing.T) {
		app, job, _ := browserApp(t, harness.Options{})
		insertChild(t, app, "Ada")
		flows.run(t, "editor", job, nil)

		const want = `Plain <strong>bold</strong>&nbsp;and <em>italic</em>&nbsp;then a ` +
			`<a href="https://example.invalid/other" target="_blank" rel="noopener noreferrer">link</a>`
		wantColumn(t, app, "SELECT content FROM memories", want)
	})

	t.Run("linebreaks", func(t *testing.T) {
		app, job, _ := browserApp(t, harness.Options{})
		insertChild(t, app, "Ada")
		flows.run(t, "linebreaks", job, nil)

		const link = `<a href="https://example.invalid/page" target="_blank" rel="noopener noreferrer">`
		const want = `first<br>second<br><br>after a blank<br>soft <strong>bold</strong><br><strong>still bold</strong><br>` +
			link + `one</a><br>` + link + `two</a><br>` +
			`a heading<br><br>para one<br><br>para two<br><br>item one<br>item two<br><br>left right<br>below`
		if got := app.SQL("SELECT content FROM memories"); got != want {
			t.Errorf("content = %q, want %q", got, want)
		}
	})

	t.Run("pickers", func(t *testing.T) {
		app, job, user := browserApp(t, harness.Options{})
		insertChild(t, app, "Ada")
		app.CreateMemory(harness.Memory{UserID: user, Title: "Earlier", Date: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC),
			Tags: []harness.Tag{{Name: "Holiday", Slug: "holiday"}}})
		flows.run(t, "pickers", job, nil)

		id := savedMemory(t, app, "Picked")
		wantColumn(t, app, memoryTags(id), "Beach", "Holiday", "Pending")
		wantColumn(t, app, memoryChildren(id), "Ada", "Bea")
		wantColumn(t, app, "SELECT name FROM tags", "Beach", "Holiday", "Pending")
		wantColumn(t, app, "SELECT name FROM children", "Ada", "Bea")
	})

	t.Run("urlcheck", func(t *testing.T) {
		_, job, _ := browserApp(t, harness.Options{})
		flows.run(t, "urlcheck", job, nil)
	})

	t.Run("delete", func(t *testing.T) {
		app, job, user := browserApp(t, harness.Options{})
		app.CreateMemory(harness.Memory{UserID: user, Title: "Delete me"})
		app.CreateMemory(harness.Memory{UserID: user, Title: "Keep me"})
		const deleted = "SELECT title FROM memories WHERE deleted_at IS NOT NULL"
		flows.run(t, "delete", job, func(string) { wantColumn(t, app, deleted) })
		wantColumn(t, app, deleted, "Delete me")
	})

	t.Run("restore", func(t *testing.T) {
		app, job, _ := browserApp(t, harness.Options{})
		insertChild(t, app, "Ada")
		dir := t.TempDir()
		job.Names = []string{"kept.png", "dropped.png"}
		kept := pictureFile(t, "png", 80, 50)
		job.Files = []string{
			browserFile(t, dir, job.Names[0], kept),
			browserFile(t, dir, job.Names[1], pictureFile(t, "png", 50, 80)),
		}
		flows.run(t, "restore", job, nil)

		id := savedMemory(t, app, "Restored and saved")
		stored := storedMedia(t, app, id)
		if len(stored) != 1 || !bytes.Equal(stored["kept.png"], kept) {
			t.Errorf("stored %d files, want kept.png alone", len(stored))
		}
		wantColumn(t, app, "SELECT url FROM web_clippings WHERE memory_id = "+id,
			"http://10.255.255.1/one", "https://klog-browser.localhost/two")
		wantColumn(t, app, "SELECT content FROM memories", "Kept text")
		wantColumn(t, app, memoryTags(id), "Restored")
		wantColumn(t, app, memoryChildren(id), "Ada")
		wantColumn(t, app, "SELECT count(*) FROM memories", "1")
	})

	t.Run("settings", func(t *testing.T) {
		app, job, _ := browserApp(t, harness.Options{})
		markScreenshotStatus(app, "running", "Checking")
		flows.run(t, "settings", job, func(string) { markScreenshotStatus(app, "failed", "failed for the browser test") })
	})

	t.Run("demo", func(t *testing.T) {
		app := harness.New(t, harness.Options{Demo: true})
		flows.run(t, "demo", browserJob{Base: app.BaseURL}, nil)
	})
}

// markScreenshotStatus writes the screenshot operation's status as each app
// stores it: PHP in its cache, serialized, and Go in kv, as JSON.
func markScreenshotStatus(app *harness.Instance, state, message string) {
	markScreenshotStatusAt(app, state, message, time.Now())
}

// markScreenshotStatusAt is the status as of when it last changed.
func markScreenshotStatusAt(app *harness.Instance, state, message string, at time.Time) {
	now := time.Now()
	if app.Target == harness.TargetPHP {
		value := "a:4:{"
		for _, s := range []string{"state", state, "message", message, "action", "install", "state_changed_at"} {
			value += fmt.Sprintf("s:%d:\"%s\";", len(s), s)
		}
		value += fmt.Sprintf("i:%d;}", at.Unix())
		app.SQL(fmt.Sprintf("REPLACE INTO cache (key, value, expiration) VALUES ('screenshots.install.status', '%s', %d)",
			value, now.Add(time.Hour).Unix()))
		return
	}
	app.SQL(fmt.Sprintf(`REPLACE INTO kv (key, value) VALUES ('screenshots.install.status', `+
		`'{"state":"%s","message":"%s","action":"install","state_changed_at":%d}')`, state, message, at.Unix()))
}
