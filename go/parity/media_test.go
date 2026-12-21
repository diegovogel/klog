package parity

import (
	"bytes"
	"compress/flate"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httputil"
	"net/textproto"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/diegovogel/klog/parity/harness"
)

// Media serving and the card's processing states (phase 6).

// goldenValue decodes a golden string: plain, {"b64": ...} for bytes that
// are not UTF-8, or {"deflate": ...} for long ones.
func goldenValue(t *testing.T, v any) string {
	t.Helper()
	switch x := v.(type) {
	case string:
		return x
	case map[string]any:
		if s, ok := x["b64"].(string); ok {
			b, err := base64.StdEncoding.DecodeString(s)
			if err != nil {
				t.Fatal(err)
			}
			return string(b)
		}
		if s, ok := x["deflate"].(string); ok {
			packed, err := base64.StdEncoding.DecodeString(s)
			if err != nil {
				t.Fatal(err)
			}
			b, err := io.ReadAll(flate.NewReader(bytes.NewReader(packed)))
			if err != nil {
				t.Fatal(err)
			}
			return string(b)
		}
	}
	t.Fatalf("not a golden string: %v", v)
	return ""
}

// mediaHeadersGolden is testdata/golden/media_headers.json.
type mediaHeadersGolden struct {
	Mtime time.Time
	Rows  []struct {
		Key, Filename, Path string
		MimeType            string `json:"mime_type"`
		OriginalFilename    any    `json:"original_filename"`
		File                any
		Trashed             bool
	}
	Responses []struct {
		Name, Method, Path string
		HeadersIn          map[string]string `json:"headers_in"`
		Status             int
		Headers            map[string]string
		Body               any
	}
}

// mediaServeHeaders are the headers TestMedia_ServeHeaders compares. The
// security headers are the pipeline's (compared elsewhere); Date and the
// session cookie differ by nature.
var mediaServeHeaders = []string{"Content-Type", "Content-Disposition", "Cache-Control", "Last-Modified",
	"Content-Length", "Content-Range", "Accept-Ranges"}

// mediaTypeOf is the media type a golden row's mime type stores.
func mediaTypeOf(mime string) string {
	switch {
	case strings.HasPrefix(mime, "video/"):
		return "video"
	case strings.HasPrefix(mime, "audio/"):
		return "audio"
	}
	return "image"
}

// sendRaw sends a request with c's cookies over its own connection and
// reads the answer by hand. net/http's client refuses both things these
// cases need: a body shorter than its Content-Length (a 416 sends the
// file's length with no body, as PHP does, D43) and a header value with a
// control byte (Content-Disposition carries a filename's tab and \x01 as
// they are, on both apps).
func sendRaw(t *testing.T, app *harness.Instance, c *harness.Client, method, path string, header map[string]string) *harness.Response {
	t.Helper()
	host := strings.TrimPrefix(app.BaseURL, "http://")
	conn, err := net.DialTimeout("tcp", host, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(60 * time.Second)); err != nil {
		t.Fatal(err)
	}
	var req strings.Builder
	fmt.Fprintf(&req, "%s %s HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n", method, path, host)
	for name, value := range header {
		fmt.Fprintf(&req, "%s: %s\r\n", name, value)
	}
	var cookies []string
	for _, ck := range c.Cookies() {
		cookies = append(cookies, ck.Name+"="+ck.Value)
	}
	if len(cookies) > 0 {
		fmt.Fprintf(&req, "Cookie: %s\r\n", strings.Join(cookies, "; "))
	}
	req.WriteString("\r\n")
	if _, err := io.WriteString(conn, req.String()); err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(conn)
	if err != nil {
		t.Fatal(err)
	}
	head, body, ok := strings.Cut(string(raw), "\r\n\r\n")
	if !ok {
		t.Fatalf("no header end in %q", raw)
	}
	lines := strings.Split(head, "\r\n")
	var status int
	if _, err := fmt.Sscanf(lines[0][min(len(lines[0]), len("HTTP/1.1 ")):], "%d", &status); err != nil || !strings.HasPrefix(lines[0], "HTTP/1.") {
		t.Fatalf("status line %q: %v", lines[0], err)
	}
	res := &harness.Response{Status: status, Header: http.Header{}}
	for _, l := range lines[1:] {
		name, value, _ := strings.Cut(l, ":")
		res.Header.Add(textproto.CanonicalMIMEHeaderKey(name), strings.TrimLeft(value, " "))
	}
	if strings.EqualFold(res.Header.Get("Transfer-Encoding"), "chunked") {
		dechunked, err := io.ReadAll(httputil.NewChunkedReader(strings.NewReader(body)))
		if err != nil {
			t.Fatalf("chunked body: %v", err)
		}
		body = string(dechunked)
	}
	if method != http.MethodHead {
		res.Body = body
	}
	return res
}

// The golden's main cases of GET /media/{filename} through the running
// server: the rows and files of media_headers.json (each file with the
// golden's time), then every request, comparing the status, the media
// headers (present or absent as in the golden) and the body of every
// answer but an HTML error page, whose layout the error suite compares.
func TestMedia_ServeHeaders(t *testing.T) {
	harness.GoFrom(t, 6)
	t.Parallel()
	var g mediaHeadersGolden
	readGolden(t, "media_headers.json", &g)
	if len(g.Rows) < 10 || len(g.Responses) < 30 || g.Mtime.IsZero() {
		t.Fatalf("media_headers.json has %d rows, %d responses, mtime %v", len(g.Rows), len(g.Responses), g.Mtime)
	}
	app := harness.New(t, harness.Options{})
	c, uid := signedIn(t, app)
	memory := app.CreateMemory(harness.Memory{UserID: uid, Title: "Media"})
	for n, r := range g.Rows {
		m := harness.Media{
			MemoryID: memory, Filename: r.Filename, OriginalFilename: goldenValue(t, r.OriginalFilename),
			MimeType: r.MimeType, Type: mediaTypeOf(r.MimeType), Path: r.Path, Order: n, Trashed: r.Trashed,
			Size: 1, ModTime: g.Mtime,
		}
		if r.File != nil {
			m.File, m.HasFile = []byte(goldenValue(t, r.File)), true
			m.Size = int64(len(m.File))
		}
		app.CreateMedia(m)
	}
	for _, k := range g.Responses {
		t.Run(k.Name, func(t *testing.T) {
			if app.Target == harness.TargetGo && k.Name == "encoded slash in the filename (json)" {
				t.Skip("Laravel routes the decoded path and answers the router's 404 message; Go's ServeMux routes the " +
					"escaped one and answers the model's (register row D78, the owner's to decide)")
			}
			r := sendRaw(t, app, c, k.Method, k.Path, k.HeadersIn)
			if r.Status != k.Status {
				t.Fatalf("status %d, golden %d\n%.300s", r.Status, k.Status, r.Body)
			}
			for _, name := range mediaServeHeaders {
				if name == "Content-Length" && k.Status == http.StatusNotFound {
					// An error page's length is the transport's: php -S and
					// PHP's test client send none, Go sends one.
					continue
				}
				want, kept := k.Headers[name]
				got := r.Header.Values(name)
				switch {
				case kept && (len(got) != 1 || got[0] != want):
					t.Errorf("%s: %q, golden %q", name, got, want)
				case !kept && len(got) > 0:
					t.Errorf("%s: %q, which the golden does not send", name, got)
				}
			}
			if strings.HasPrefix(k.Headers["Content-Type"], "text/html") {
				return
			}
			if want := goldenValue(t, k.Body); r.Body != want {
				t.Errorf("body %.200q, golden %.200q", r.Body, want)
			}
		})
	}
}

var (
	cardImagesRE = regexp.MustCompile(`(?s)<div class="memory-card__images">(.*?)</div>\s*<div class="memory-card__videos">`)
	cardVideosRE = regexp.MustCompile(`(?s)<div class="memory-card__videos">(.*?)</div>\s*<footer`)
	cardItemRE   = regexp.MustCompile(`(?s)<div class="memory-card__media-(processing|failed)">([^<]*)</div>|<(img|video) src="([^"]*)"`)
)

// cardMedia lists what a card block shows, in order: the processing and
// failure texts, and each img or video by the path of its src (PHP writes
// the request's host into the URL, Go KLOG_URL's).
func cardMedia(t *testing.T, app *harness.Instance, block string) []string {
	t.Helper()
	var out []string
	for _, m := range cardItemRE.FindAllStringSubmatch(block, -1) {
		if m[1] != "" {
			out = append(out, m[1]+": "+m[2])
			continue
		}
		p, err := app.LocalPath(m[4])
		if err != nil {
			t.Fatalf("%s src %q: %v", m[3], m[4], err)
		}
		out = append(out, m[3]+": "+p)
	}
	return out
}

// The card shows a placeholder for pending and processing media, a failure
// text for failed media, and the element for complete media, for images
// and videos, as written by the fixtures (MemoryCardProcessingTest).
func TestMedia_ProcessingStates(t *testing.T) {
	harness.GoFrom(t, 6)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	c, uid := signedIn(t, app)
	memory := app.CreateMemory(harness.Memory{UserID: uid, Title: "States"})
	for n, s := range []struct{ mime, status string }{
		{"image/heic", "pending"}, {"image/heic", "processing"}, {"image/heic", "failed"}, {"image/jpeg", "complete"},
		{"video/quicktime", "pending"}, {"video/quicktime", "processing"}, {"video/webm", "failed"}, {"video/mp4", "complete"},
	} {
		name := fmt.Sprintf("0190a1b2-0000-7000-8000-%012d", n+1)
		app.CreateMedia(harness.Media{MemoryID: memory, Filename: name, OriginalFilename: "file", MimeType: s.mime,
			Type: mediaTypeOf(s.mime), Path: "uploads/2026/01/" + name + ".bin", Size: 10, Status: s.status, Order: n})
	}
	page := c.Get("/")
	wantStatus(t, page, http.StatusOK)
	images := cardImagesRE.FindStringSubmatch(page.Body)
	videos := cardVideosRE.FindStringSubmatch(page.Body)
	if images == nil || videos == nil {
		t.Fatalf("the card has no images or videos block\n%.2000s", page.Body)
	}
	wantImages := []string{"processing: Processing image…", "processing: Processing image…",
		"failed: Image processing failed", "img: /media/0190a1b2-0000-7000-8000-000000000004"}
	wantVideos := []string{"processing: Processing video…", "processing: Processing video…",
		"failed: Video processing failed", "video: /media/0190a1b2-0000-7000-8000-000000000008"}
	if got := cardMedia(t, app, images[1]); !slices.Equal(got, wantImages) {
		t.Errorf("images %q, want %q", got, wantImages)
	}
	if got := cardMedia(t, app, videos[1]); !slices.Equal(got, wantVideos) {
		t.Errorf("videos %q, want %q", got, wantVideos)
	}
}

// inCI reports whether CI is set as testkit.RequireTool reads it: a tool a
// case needs skips the case locally and fails it in CI, where the job
// installs production's media tools.
func inCI() bool { ci := os.Getenv("CI"); return ci != "" && ci != "0" }

// requireTool returns name's path from PATH, which the app under test
// inherits too.
func requireTool(t *testing.T, name string) string {
	t.Helper()
	p, err := exec.LookPath(name)
	if err != nil {
		if inCI() {
			t.Fatalf("%s is not installed: %v", name, err)
		}
		t.Skipf("%s is not installed: %v", name, err)
	}
	return p
}

// mediaFixture runs ffmpeg into a temporary file and returns its bytes:
// generated at test time, never committed.
func mediaFixture(t *testing.T, args ...string) []byte {
	t.Helper()
	ffmpeg := requireTool(t, "ffmpeg")
	out := filepath.Join(t.TempDir(), "fixture")
	cmd := exec.Command(ffmpeg, slices.Concat([]string{"-v", "error", "-y"}, args, []string{out})...)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg %q: %v\n%s", args, err, b)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// testSource is FFmpeg's test pattern at size for seconds, five frames a
// second.
func testSource(size string, seconds int) []string {
	return []string{"-f", "lavfi", "-i", "testsrc=size=" + size + ":rate=5", "-t", strconv.Itoa(seconds)}
}

// videoProbe is what the tests read of ffprobe's report on a converted
// video.
type videoProbe struct {
	Streams []struct {
		CodecType string `json:"codec_type"`
		CodecName string `json:"codec_name"`
		Width     int    `json:"width"`
		Height    int    `json:"height"`
		PixFmt    string `json:"pix_fmt"`
		Duration  string `json:"duration"`
		SideData  []struct {
			Type     string  `json:"side_data_type"`
			Rotation float64 `json:"rotation"`
		} `json:"side_data_list"`
	} `json:"streams"`
}

func probeVideo(t *testing.T, path string) videoProbe {
	t.Helper()
	out, err := exec.Command(requireTool(t, "ffprobe"), "-v", "error", "-show_streams", "-of", "json", path).Output()
	if err != nil {
		t.Fatalf("ffprobe %s: %v", path, err)
	}
	var p videoProbe
	if err := json.Unmarshal(out, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

// rotatedMOV is a 64x48 MOV with a quarter turn in its container, as a
// phone stores a portrait video. FFmpeg 6.1 (CI and production) takes it
// from the stream's rotate tag, newer builds from -display_rotation; the
// fixture checks that one of the two was written.
func rotatedMOV(t *testing.T) []byte {
	t.Helper()
	ffmpeg := requireTool(t, "ffmpeg")
	dir := t.TempDir()
	src, out := filepath.Join(dir, "src.mov"), filepath.Join(dir, "portrait.mov")
	upright := mediaFixture(t, slices.Concat(testSource("64x48", 1), []string{"-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", "-f", "mov"})...)
	if err := os.WriteFile(src, upright, 0o600); err != nil {
		t.Fatal(err)
	}
	var tried []string
	for _, args := range [][]string{
		{"-display_rotation", "-90", "-i", src, "-c", "copy"},
		{"-i", src, "-c", "copy", "-metadata:s:v:0", "rotate=90"},
	} {
		cmd := exec.Command(ffmpeg, slices.Concat([]string{"-v", "error", "-y"}, args, []string{"-f", "mov", out})...)
		if b, err := cmd.CombinedOutput(); err != nil {
			tried = append(tried, fmt.Sprintf("%q: %v\n%s", args, err, b))
			continue
		}
		for _, s := range probeVideo(t, out).Streams {
			for _, d := range s.SideData {
				if d.Type == "Display Matrix" && (d.Rotation == 90 || d.Rotation == -90) {
					b, err := os.ReadFile(out)
					if err != nil {
						t.Fatal(err)
					}
					return b
				}
			}
		}
		tried = append(tried, fmt.Sprintf("%q: no quarter turn written", args))
	}
	t.Fatalf("ffmpeg wrote no quarter turn into the fixture: %s", strings.Join(tried, "; "))
	return nil
}

// convertedCase is one upload TestMedia_ConvertedMedia sends.
type convertedCase struct {
	name, file string
	data       func(t *testing.T) []byte
	mime, ext  string // what the converted row holds
	w, h       int    // the converted picture's size
	env        map[string]string
}

// avif reports an upload that needs an AV1 decoder.
func (k convertedCase) avif() bool { return strings.HasSuffix(k.file, ".avif") }

// convertedCases are the uploads both apps convert: a HEIC grid (also over
// a lowered size limit, so it is scaled down), AVIF, video from a phone
// (MOV, a rotated MOV, 10-bit HLG HDR) and from browsers (VP9 WebM, and a
// MediaRecorder-style WebM that states no length).
func convertedCases(t *testing.T) []convertedCase {
	mod, err := harness.ModuleDir()
	if err != nil {
		t.Fatal(err)
	}
	heic := func(t *testing.T) []byte {
		b, err := os.ReadFile(filepath.Join(mod, "internal", "media", "probe.heic"))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	return []convertedCase{
		{"heic", "photo.heic", heic, "image/jpeg", "jpg", 1024, 512, nil},
		{"heic scaled down", "photo.heic", heic, "image/jpeg", "jpg", 512, 256,
			map[string]string{"IMAGE_MAX_DIMENSION": "512"}},
		{"avif", "photo.avif", func(t *testing.T) []byte {
			b, err := os.ReadFile(filepath.Join(mod, "internal", "media", "probe.avif"))
			if err != nil {
				t.Fatal(err)
			}
			return b
		}, "image/jpeg", "jpg", 64, 64, nil},
		{"mov", "clip.mov", func(t *testing.T) []byte {
			return mediaFixture(t, slices.Concat(testSource("64x48", 1), []string{"-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", "-f", "mov"})...)
		}, "video/mp4", "mp4", 64, 48, nil},
		{"rotated mov", "portrait.mov", rotatedMOV, "video/mp4", "mp4", 48, 64, nil},
		{"hdr mov", "hdr.mov", func(t *testing.T) []byte {
			return mediaFixture(t, slices.Concat(testSource("64x48", 1), []string{"-vf", "format=yuv420p10le", "-c:v", "libx265",
				"-x265-params", "log-level=error:colorprim=bt2020:transfer=arib-std-b67:colormatrix=bt2020nc",
				"-color_primaries", "bt2020", "-color_trc", "arib-std-b67", "-colorspace", "bt2020nc", "-tag:v", "hvc1", "-f", "mov"})...)
		}, "video/mp4", "mp4", 64, 48, nil},
		{"webm", "clip.webm", func(t *testing.T) []byte {
			return mediaFixture(t, slices.Concat(testSource("64x48", 1), []string{"-pix_fmt", "yuv420p", "-c:v", "libvpx-vp9", "-deadline", "realtime", "-cpu-used", "8", "-f", "webm"})...)
		}, "video/mp4", "mp4", 64, 48, nil},
		{"webm with no length", "recording.webm", func(t *testing.T) []byte {
			return mediaFixture(t, slices.Concat(testSource("64x48", 2), []string{"-pix_fmt", "yuv420p", "-c:v", "libvpx", "-deadline", "realtime", "-cpu-used", "8", "-live", "1", "-f", "webm"})...)
		}, "video/mp4", "mp4", 64, 48, nil},
	}
}

// Uploads that need converting, sent through the form without JavaScript:
// PHP converts them in the request (sync queue), Go in its worker. Each
// row ends complete, named <filename>.<jpg|mp4> with the converted type;
// the original is gone; a JPEG has the picture's size, and a video's
// metadata holds its size and the converted stream's length as ffprobe
// reports it. Bytes are not compared (ImageMagick is not used by Go,
// planned difference 4; video bytes match only on one FFmpeg build).
func TestMedia_ConvertedMedia(t *testing.T) {
	harness.GoFrom(t, 6)
	t.Parallel()
	for _, k := range convertedCases(t) {
		t.Run(k.name, func(t *testing.T) {
			t.Parallel()
			data := k.data(t)
			// A PHP app that cannot decode a picture logs it (phpCannotDecode).
			picturePHP := k.ext == "jpg" && harnessTarget(t) == harness.TargetPHP
			app := harness.New(t, harness.Options{Env: k.env, ErrorsExpected: picturePHP})
			if app.Target == harness.TargetGo && k.ext == "jpg" {
				requireGoImageEngine(t, app, k.avif())
			}
			sent := uploadForConversion(t, app, k, data)
			if picturePHP && sent.Status == http.StatusInternalServerError {
				phpCannotDecode(t, app)
				t.Skip("PHP's Imagick could not convert the picture (no decoder in its libheif)")
			}
			wantRedirect(t, sent, "/")
			if picturePHP && app.AppLog() != "" {
				t.Errorf("the PHP app logged something:\n%.800s", app.AppLog())
			}
			app.WaitForMedia(60 * time.Second)

			rows := app.Rows("SELECT filename, path, mime_type, processing_status, metadata FROM media")
			if len(rows) != 1 {
				t.Fatalf("media rows %v", rows)
			}
			r := rows[0]
			if str(r["processing_status"]) != "complete" || str(r["mime_type"]) != k.mime {
				t.Fatalf("the row: %v", r)
			}
			month := time.Now().UTC().Format("2006/01")
			if want := "uploads/" + month + "/" + str(r["filename"]) + "." + k.ext; str(r["path"]) != want {
				t.Errorf("path %v, want %s", r["path"], want)
			}
			// Go's worker removes the original just after the row commits
			// (PHP's sync queue, before the response), so wait for it briefly.
			var held []string
			for end := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
				held = mediaFiles(t, app)
				if len(held) == 1 && held[0] == str(r["path"]) || time.Now().After(end) {
					break
				}
			}
			if len(held) != 1 || held[0] != str(r["path"]) {
				t.Errorf("the media folder holds %v, want the converted file alone", held)
			}
			path := filepath.Join(app.MediaDir(), filepath.FromSlash(str(r["path"])))
			if k.ext == "jpg" {
				f, err := os.Open(path)
				if err != nil {
					t.Fatal(err)
				}
				defer f.Close()
				cfg, err := jpeg.DecodeConfig(f)
				if err != nil || cfg.Width != k.w || cfg.Height != k.h {
					t.Errorf("the JPEG: %dx%d (%v), want %dx%d", cfg.Width, cfg.Height, err, k.w, k.h)
				}
				if r["metadata"] != nil {
					t.Errorf("metadata %v, want NULL", r["metadata"])
				}
				if app.Target == harness.TargetGo {
					sameAsPHP(t, app, k, data)
				}
				return
			}
			p := probeVideo(t, path)
			var video *struct {
				width, height int
				duration      string
			}
			for _, s := range p.Streams {
				if s.CodecType == "video" {
					if s.CodecName != "h264" || s.PixFmt != "yuv420p" {
						t.Errorf("video stream %s %s", s.CodecName, s.PixFmt)
					}
					video = &struct {
						width, height int
						duration      string
					}{s.Width, s.Height, s.Duration}
				}
			}
			if video == nil || video.width != k.w || video.height != k.h {
				t.Fatalf("the converted video: %+v, want %dx%d", video, k.w, k.h)
			}
			var meta struct {
				Width, Height int
				Duration      *float64
			}
			if err := json.Unmarshal([]byte(str(r["metadata"])), &meta); err != nil {
				t.Fatalf("metadata %v: %v", r["metadata"], err)
			}
			want, err := strconv.ParseFloat(video.duration, 64)
			if err != nil || meta.Width != k.w || meta.Height != k.h || meta.Duration == nil || *meta.Duration != want {
				t.Errorf("metadata %v, want %dx%d and duration %s", r["metadata"], k.w, k.h, video.duration)
			}
			if app.Target == harness.TargetGo {
				sameAsPHP(t, app, k, data)
			}
		})
	}
}

// uploadForConversion signs in and sends k's file through the form without
// JavaScript.
func uploadForConversion(t *testing.T, app *harness.Instance, k convertedCase, data []byte) *harness.Response {
	t.Helper()
	c, _ := signedIn(t, app)
	yesterday := time.Now().UTC().AddDate(0, 0, -1).Format(time.DateOnly)
	files := []harness.File{{Field: "media[]", Name: k.file, ContentType: "application/octet-stream", Data: data}}
	return c.SubmitMultipart("/memories/create", "/memories", url.Values{"title": {k.name}, "memory_date": {yesterday}}, files)
}

// convertedFile returns the path and row of the one converted media of app.
func convertedFile(t *testing.T, app *harness.Instance) (string, map[string]any) {
	t.Helper()
	rows := app.Rows("SELECT path, size, metadata FROM media")
	if len(rows) != 1 {
		t.Fatalf("%s media rows %v", app.Target, rows)
	}
	return filepath.Join(app.MediaDir(), filepath.FromSlash(str(rows[0]["path"]))), rows[0]
}

// phpCannotDecode judges a 500 from the PHP app for a picture: its row is
// failed and its log names the conversion, so no other 500 passes for a
// missing decoder. In CI that fails too: the Go app decodes with the same
// libheif there (requireGoImageEngine).
func phpCannotDecode(t *testing.T, php *harness.Instance) {
	t.Helper()
	log := php.AppLog()
	rows := php.Rows("SELECT processing_status FROM media")
	if len(rows) != 1 || str(rows[0]["processing_status"]) != "failed" || !strings.Contains(log, "Media optimization failed") {
		t.Fatalf("PHP answered 500, but not for a failed conversion: rows %v\n%.1500s", rows, log)
	}
	if inCI() {
		t.Fatalf("PHP's Imagick cannot decode this in CI:\n%.1500s", log)
	}
}

// harnessTarget is the -target of this run.
func harnessTarget(t *testing.T) string {
	t.Helper()
	target, err := harness.Target()
	if err != nil {
		t.Fatal(err)
	}
	return target
}

// sameAsPHP sends the upload the Go app has just converted to a PHP app and
// compares what both stored. A video is the same FFmpeg build run with the
// same arguments (D29), so its bytes, size and metadata are equal. A JPEG
// is written by another encoder (planned difference 4): its size is equal
// in pixels, its quantization tables (what the quality setting chooses) are
// the same, and no channel of any pixel differs by more than maxJPEGDelta.
// Scaled down, the two resizers disagree along hard colour edges, so there
// one channel value in a hundred may differ by more.
func sameAsPHP(t *testing.T, goApp *harness.Instance, k convertedCase, data []byte) {
	t.Helper()
	picture := k.ext == "jpg"
	php := harness.New(t, harness.Options{Target: harness.TargetPHP, Env: k.env, ErrorsExpected: picture})
	sent := uploadForConversion(t, php, k, data)
	if picture && sent.Status == http.StatusInternalServerError {
		phpCannotDecode(t, php)
		t.Log("PHP's Imagick could not convert the picture: nothing to compare")
		return
	}
	wantRedirect(t, sent, "/")
	if picture && php.AppLog() != "" {
		t.Errorf("the PHP app logged something:\n%.800s", php.AppLog())
	}
	phpPath, phpRow := convertedFile(t, php)
	goPath, goRow := convertedFile(t, goApp)
	if k.ext == "jpg" {
		if g, p := quantTables(t, goPath), quantTables(t, phpPath); len(g) == 0 || !maps.Equal(g, p) {
			t.Errorf("quantization tables: Go %x, PHP %x", g, p)
		}
		allowed := 0
		if k.env["IMAGE_MAX_DIMENSION"] != "" {
			allowed = 3 * k.w * k.h / 100
		}
		if worst, over := jpegDelta(t, phpPath, goPath); over > allowed {
			t.Errorf("%d channel values differ by more than %d levels (up to %d), want %d at most",
				over, maxJPEGDelta, worst, allowed)
		}
		return
	}
	if str(goRow["size"]) != str(phpRow["size"]) || str(goRow["metadata"]) != str(phpRow["metadata"]) {
		t.Errorf("size and metadata: Go %v %v, PHP %v %v", goRow["size"], goRow["metadata"], phpRow["size"], phpRow["metadata"])
	}
	if g, p := fileHash(t, goPath), fileHash(t, phpPath); g != p {
		t.Errorf("the videos differ: Go %x, PHP %x", g, p)
	}
}

func fileHash(t *testing.T, path string) [sha256.Size]byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return sha256.Sum256(b)
}

// quantTables reads a JPEG's quantization tables, by table number.
func quantTables(t *testing.T, path string) map[byte]string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	tables := map[byte]string{}
	// Segments follow the two-byte start marker, up to the scan (0xda).
	for i := 2; i+4 <= len(b) && b[i] == 0xff && b[i+1] != 0xda; {
		end := i + 2 + int(binary.BigEndian.Uint16(b[i+2:]))
		if end > len(b) {
			t.Fatalf("%s: a segment runs past the end", path)
		}
		if b[i+1] == 0xdb {
			for seg := b[i+4 : end]; len(seg) > 0; {
				n := 1 + 64*(1+int(seg[0]>>4))
				if n > len(seg) {
					t.Fatalf("%s: a short quantization table", path)
				}
				tables[seg[0]&0x0f] = string(seg[1:n])
				seg = seg[n:]
			}
		}
		i = end
	}
	return tables
}

// maxJPEGDelta is the most one 8-bit channel of a converted picture may
// differ between the two apps (the phase 6 spike's bound).
const maxJPEGDelta = 3

// jpegDelta compares two JPEGs of one size: the largest difference of any
// channel of any pixel, and how many channel values differ by more than
// maxJPEGDelta.
func jpegDelta(t *testing.T, a, b string) (worst, over int) {
	t.Helper()
	decode := func(path string) image.Image {
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		img, err := jpeg.Decode(f)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		return img
	}
	x, y := decode(a), decode(b)
	if x.Bounds() != y.Bounds() {
		t.Fatalf("JPEG sizes %v and %v", x.Bounds(), y.Bounds())
	}
	for py := x.Bounds().Min.Y; py < x.Bounds().Max.Y; py++ {
		for px := x.Bounds().Min.X; px < x.Bounds().Max.X; px++ {
			r1, g1, b1, _ := x.At(px, py).RGBA()
			r2, g2, b2, _ := y.At(px, py).RGBA()
			for _, d := range []int{int(r1>>8) - int(r2>>8), int(g1>>8) - int(g2>>8), int(b1>>8) - int(b2>>8)} {
				worst = max(worst, d, -d)
				if max(d, -d) > maxJPEGDelta {
					over++
				}
			}
		}
	}
	t.Logf("largest channel difference from PHP's JPEG: %d", worst)
	return worst, over
}

// requireGoImageEngine skips locally, and fails in CI, when the Go app
// found no image engine, or (avif) no AVIF decoder, as its start report
// says: CI installs libheif with its HEVC plugin, and Ubuntu's libheif1
// depends on an AV1 one (aomdec or dav1d).
func requireGoImageEngine(t *testing.T, app *harness.Instance, avif bool) {
	t.Helper()
	log := app.ServerLog()
	missing := strings.Contains(log, "image engine: none") || avif && !strings.Contains(log, "avif: ok")
	if !missing {
		return
	}
	if inCI() {
		t.Fatalf("the Go app cannot decode this in CI:\n%s", log)
	}
	t.Skip("the Go app found no image engine or AVIF decoder (libheif with its plugins, or FFmpeg 8.1+)")
}

// A WebM cut in half sniffs as WebM and fails in both converters ("File
// ended prematurely"). PHP's sync queue runs the job in the request and
// rethrows after failed(), so memories.store answers 500; Go answers the
// redirect and its worker fails the job on its last attempt (planned
// difference 3). Both end failed, with the original kept, and the card
// shows the failure.
func TestMedia_FailedConversion(t *testing.T) {
	harness.GoFrom(t, 6)
	t.Parallel()
	whole := mediaFixture(t, slices.Concat(testSource("64x48", 5), []string{"-pix_fmt", "yuv420p", "-c:v", "libvpx-vp9", "-deadline", "realtime", "-cpu-used", "8", "-f", "webm"})...)
	app := harness.New(t, harness.Options{ErrorsExpected: true})
	c, _ := signedIn(t, app)
	yesterday := time.Now().UTC().AddDate(0, 0, -1).Format(time.DateOnly)
	files := []harness.File{{Field: "media[]", Name: "cut.webm", ContentType: "video/webm", Data: whole[:len(whole)/2]}}
	r := c.SubmitMultipart("/memories/create", "/memories", url.Values{"title": {"Cut"}, "memory_date": {yesterday}}, files)
	if app.Target == harness.TargetPHP {
		wantStatus(t, r, http.StatusInternalServerError)
	} else {
		wantRedirect(t, r, "/")
	}
	app.WaitForMedia(60 * time.Second)
	rows := app.Rows("SELECT path, mime_type, processing_status FROM media")
	if len(rows) != 1 || str(rows[0]["processing_status"]) != "failed" || str(rows[0]["mime_type"]) != "video/webm" ||
		!strings.HasSuffix(str(rows[0]["path"]), ".webm") || !mediaFile(app, str(rows[0]["path"])) {
		t.Fatalf("media rows %v", rows)
	}
	page := c.Get("/")
	wantText(t, page, "Video processing failed")
}
