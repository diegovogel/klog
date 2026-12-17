package media_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/media"
	"github.com/diegovogel/klog/internal/proc"
	"github.com/diegovogel/klog/internal/testkit"
)

// samples is a folder of real phone files (HEIC, AVIF, MOV, WebM) to
// convert with the real tools: `go test ./internal/media -run
// TestConvert_Samples -media.samples=DIR`. Skipped by default; the files
// are private and never committed.
var samples = flag.String("media.samples", "", "folder of real media files for TestConvert_Samples")

// realConverter is a converter over the programs on PATH, built as the app
// builds it, in a fresh data folder with media/uploads/2026/03/ and
// tmp/job/. It skips locally, and fails in CI, when ffmpeg or ffprobe
// cannot run.
type realConverter struct {
	*convFixture
	rep    media.EngineReport
	ffmpeg string
	exec   *proc.Exec
}

func newRealConverter(t *testing.T, limits media.ConvertLimits) *realConverter {
	t.Helper()
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return newRealConverterIn(t, limits, root, dir)
}

// newRealConverterIn is newRealConverter in an existing data folder (an
// app's).
func newRealConverterIn(t *testing.T, limits media.ConvertLimits, root *os.Root, dir string) *realConverter {
	t.Helper()
	paths := testkit.RequireTool(t, "ffmpeg", "ffprobe")
	tools := media.ResolveTools(paths["ffmpeg"], paths["ffprobe"], os.Getenv("PATH"))
	if tools.NeedPrlimit && tools.Prlimit == "" {
		testkit.RequireTool(t, "prlimit")
	}
	for _, d := range []string{"media/uploads/2026/03", workDir, "tmp/probe"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	exec := &proc.Exec{Prlimit: tools.Prlimit, Heavy: func(context.Context) (func(), error) { return func() {}, nil }}
	conv, rep, err := media.NewConverter(context.Background(), media.ConverterConfig{
		Tools: tools, Run: exec, Limits: limits, Root: root, DataDir: dir, WorkDir: "tmp/probe",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s (%s)", rep, tools.FFmpeg)
	return &realConverter{convFixture: &convFixture{root: root, dir: dir, conv: conv}, rep: rep, ffmpeg: tools.FFmpeg, exec: exec}
}

// inCI reports whether CI is set as testkit.RequireTool reads it.
func inCI() bool { ci := os.Getenv("CI"); return ci != "" && ci != "0" }

// requireEngine skips locally, and fails in CI, when no image engine
// works: CI installs libheif with its HEVC plugin.
func (r *realConverter) requireEngine(t *testing.T) {
	t.Helper()
	if r.rep.Engine != media.EngineNone {
		return
	}
	if inCI() {
		t.Fatalf("no image engine in CI: %s", r.rep)
	}
	t.Skipf("no image engine: %s", r.rep)
}

// tool runs a program from PATH (skipping or failing as RequireTool does
// when it cannot run) and fails the test if it does not exit 0.
func (r *realConverter) tool(t *testing.T, name string, args ...string) []byte {
	t.Helper()
	p := testkit.RequireTool(t, name)[name]
	res, err := r.exec.Run(context.Background(), proc.Cmd{Path: p, Args: args, Dir: r.dir, Timeout: 5 * time.Minute, MaxStdout: 16 << 20, MaxStderr: 1 << 20})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("%s %q: %v, exit %d: %s", name, args, err, res.ExitCode, res.Stderr)
	}
	return res.Stdout
}

// make writes a fixture with ffmpeg: generated at test time, never
// committed.
func (r *realConverter) make(t *testing.T, rel string, args ...string) {
	t.Helper()
	r.tool(t, "ffmpeg", slices.Concat([]string{"-v", "error", "-y"}, args, []string{r.abs(rel)})...)
}

func testSource(size string, seconds int) []string {
	return []string{"-f", "lavfi", "-i", "testsrc=size=" + size + ":rate=5", "-t", strconv.Itoa(seconds)}
}

// probed is the part of ffprobe's report the tests read.
type probed struct {
	Streams []struct {
		CodecType         string `json:"codec_type"`
		CodecName         string `json:"codec_name"`
		Profile           string `json:"profile"`
		Width             int    `json:"width"`
		Height            int    `json:"height"`
		PixFmt            string `json:"pix_fmt"`
		ColorRange        string `json:"color_range"`
		ColorTransfer     string `json:"color_transfer"`
		ColorPrimaries    string `json:"color_primaries"`
		SampleAspectRatio string `json:"sample_aspect_ratio"`
		Channels          int    `json:"channels"`
		SideData          []struct {
			Type     string   `json:"side_data_type"`
			Rotation *float64 `json:"rotation"`
		} `json:"side_data_list"`
	} `json:"streams"`
	Format struct {
		Duration *string           `json:"duration"`
		Tags     map[string]string `json:"tags"`
	} `json:"format"`
}

func (r *realConverter) probe(t *testing.T, rel string) probed {
	t.Helper()
	out := r.tool(t, "ffprobe", "-v", "error", "-show_streams", "-show_format", "-of", "json", r.abs(rel))
	var p probed
	if err := json.Unmarshal(out, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

// streams are the streams of one type.
func (p probed) streams(typ string) []int {
	var idx []int
	for i, s := range p.Streams {
		if s.CodecType == typ {
			idx = append(idx, i)
		}
	}
	return idx
}

// rotation is a video stream's display rotation, if any.
func (p probed) rotation(i int) *float64 {
	for _, sd := range p.Streams[i].SideData {
		if sd.Type == "Display Matrix" && sd.Rotation != nil {
			return sd.Rotation
		}
	}
	return nil
}

func (r *realConverter) frames(t *testing.T, rel, entry string) int {
	t.Helper()
	count := "-count_frames"
	if entry == "nb_read_packets" {
		count = "-count_packets"
	}
	out := r.tool(t, "ffprobe", "-v", "error", "-select_streams", "v:0", count, "-show_entries", "stream="+entry, "-of", "default=noprint_wrappers=1:nokey=1", r.abs(rel))
	n, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// markFirstAudioTrackAsApac renames a QuickTime file's first AAC track to
// apac, the spatial audio iPhones write and FFmpeg cannot decode, and
// hides its decoder configuration (the PHP test's helper).
func markFirstAudioTrackAsApac(t *testing.T, path string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	entry := bytes.Index(b, []byte("mp4a"))
	esds := bytes.Index(b[entry:], []byte("esds"))
	if entry < 0 || esds < 0 {
		t.Fatal("no AAC sample entry")
	}
	copy(b[entry:], "apac")
	copy(b[entry+esds:], "xxxx")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

const outMP4 = workDir + "/out.mp4"

// convertVideo converts a fixture and returns its result and the
// converted file's report.
func (r *realConverter) convertVideo(t *testing.T, in, mime string) (media.VideoResult, probed) {
	t.Helper()
	res, err := r.conv.Video(context.Background(), in, outMP4, mime)
	if err != nil {
		t.Fatal(err)
	}
	p := r.probe(t, outMP4)
	v := p.streams("video")
	if len(v) != 1 || p.Streams[v[0]].CodecName != "h264" || p.Streams[v[0]].PixFmt != "yuv420p" {
		t.Fatalf("converted video: %+v", p.Streams)
	}
	if int64(p.Streams[v[0]].Width) != res.Width || int64(p.Streams[v[0]].Height) != res.Height {
		t.Errorf("result %dx%d, file %dx%d", res.Width, res.Height, p.Streams[v[0]].Width, p.Streams[v[0]].Height)
	}
	return res, p
}

var videoLimits = media.ConvertLimits{ImageMaxDimension: 2048, ImageQuality: 85, VideoMaxDimension: 1080, VideoCRF: 23, VideoPreset: "ultrafast"}

// recorder runs commands through a real runner and keeps them.
type recorder struct {
	proc.Runner
	cmds []proc.Cmd
}

func (r *recorder) Run(ctx context.Context, c proc.Cmd) (proc.Result, error) {
	r.cmds = append(r.cmds, c)
	return r.Runner.Run(ctx, c)
}

// TestConvert_RealWebMNoDuration: a MediaRecorder-style WebM (written with
// -live 1) states no length in its container or its stream, so the encode
// gets the 1 GiB output bound, not the 16 MiB a zero length would give,
// and converts.
func TestConvert_RealWebMNoDuration(t *testing.T) {
	r := newRealConverter(t, videoLimits)
	rec := &recorder{Runner: r.conv.Run}
	r.conv.Run = rec
	in := "media/uploads/2026/03/recording.webm"
	r.make(t, in, slices.Concat(testSource("64x48", 2), []string{"-pix_fmt", "yuv420p", "-c:v", "libvpx", "-deadline", "realtime", "-cpu-used", "8", "-live", "1", "-f", "webm"})...)
	if d := r.probe(t, in).Format.Duration; d != nil {
		t.Fatalf("the fixture states a length: %s", *d)
	}
	res, _ := r.convertVideo(t, in, "video/webm")
	var encodes int
	for _, c := range rec.cmds {
		if c.Path == r.ffmpeg {
			encodes++
			if c.FSize != 1<<30 {
				t.Errorf("the encode's output bound is %d, want 1 GiB", c.FSize)
			}
		}
	}
	if encodes != 1 {
		t.Errorf("%d encodes", encodes)
	}
	if res.Duration == nil || *res.Duration < 1.5 {
		t.Errorf("duration %v", res.Duration)
	}
}

// solidPNG is a w x h PNG of one colour.
func solidPNG(t *testing.T, w, h int, c color.Color) []byte {
	return pngBytes(t, w, h, c, c)
}

// centre is the colour at the middle of a JPEG.
func centre(t *testing.T, path string) (r, g, b int) {
	img := decodeJPEG(t, path)
	bounds := img.Bounds()
	cr, cg, cb, _ := img.At(bounds.Min.X+bounds.Dx()/2, bounds.Min.Y+bounds.Dy()/2).RGBA()
	return int(cr >> 8), int(cg >> 8), int(cb >> 8)
}

// probeFile is a bundled probe picture.
func probeFile(t *testing.T, name string) []byte {
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestConvert_RealHEIC: the bundled 1024x512 grid converts whole, upright
// and in its colours, and fits the size limit.
func TestConvert_RealHEIC(t *testing.T) {
	for _, max := range []int{2048, 256} {
		t.Run(fmt.Sprintf("limit %d", max), func(t *testing.T) {
			limits := videoLimits
			limits.ImageMaxDimension = max
			r := newRealConverter(t, limits)
			r.requireEngine(t)
			in := "media/uploads/2026/03/grid.heic"
			r.write(t, in, probeFile(t, "probe.heic"))
			res, err := r.conv.Image(context.Background(), in, workDir+"/out.jpg")
			if err != nil {
				t.Fatal(err)
			}
			wantW := min(1024, max)
			if res.Width != wantW || res.Height != wantW/2 {
				t.Errorf("%dx%d, want %dx%d", res.Width, res.Height, wantW, wantW/2)
			}
			img := decodeJPEG(t, r.abs(workDir+"/out.jpg"))
			lr, _, lb, _ := img.At(res.Width/4, res.Height/2).RGBA()
			rr, _, rb, _ := img.At(3*res.Width/4, res.Height/2).RGBA()
			if lr>>8 < 200 || lb>>8 > 55 || rb>>8 < 200 || rr>>8 > 55 {
				t.Errorf("left %d,%d right %d,%d", lr>>8, lb>>8, rr>>8, rb>>8)
			}
			if got := workFiles(t, r.convFixture); !slices.Equal(got, []string{"out.jpg"}) {
				t.Errorf("work folder holds %q", got)
			}
		})
	}
}

// setPrimary rewrites a HEIF file's pitm box to name item id.
func setPrimary(t *testing.T, path string, id int) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	i := bytes.Index(b, []byte("pitm"))
	if i < 0 {
		t.Fatal("no pitm box")
	}
	body := i + 4
	if b[body] == 0 {
		binary.BigEndian.PutUint16(b[body+4:], uint16(id))
	} else {
		binary.BigEndian.PutUint32(b[body+4:], uint32(id))
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestConvert_RealAVIF: the bundled AVIF converts when the engine decodes
// AVIF, else fails at once as a missing tool.
func TestConvert_RealAVIF(t *testing.T) {
	r := newRealConverter(t, videoLimits)
	r.requireEngine(t)
	in := "media/uploads/2026/03/probe.avif"
	r.write(t, in, probeFile(t, "probe.avif"))
	res, err := r.conv.Image(context.Background(), in, workDir+"/out.jpg")
	if !r.rep.AVIF {
		if !errors.Is(err, media.ErrToolMissing) {
			t.Errorf("err = %v", err)
		}
		return
	}
	if err != nil || res.Width != 64 || res.Height != 64 {
		t.Fatalf("%+v %v", res, err)
	}
}

// TestConvert_RealEngine: CI's tools give production's engine.
func TestConvert_RealEngine(t *testing.T) {
	r := newRealConverter(t, videoLimits)
	if inCI() && (r.rep.Engine != media.EngineLibheif || !r.rep.AVIF || !r.rep.Zscale) {
		t.Errorf("CI's report: %s", r.rep)
	}
}

// TestConvert_Samples converts every file in -media.samples and writes the
// results beside the test's temporary folder for a look.
func TestConvert_Samples(t *testing.T) {
	if *samples == "" {
		t.Skip("no -media.samples folder")
	}
	r := newRealConverter(t, videoLimits)
	entries, err := os.ReadDir(*samples)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		t.Run(e.Name(), func(t *testing.T) {
			b, err := os.ReadFile(filepath.Join(*samples, e.Name()))
			if err != nil {
				t.Fatal(err)
			}
			in := "media/uploads/2026/03/" + e.Name()
			r.write(t, in, b)
			mime, err := media.Sniff(bytes.NewReader(b), int64(len(b)))
			if err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			switch {
			case media.NeedsImageConversion(mime):
				res, err := r.conv.Image(context.Background(), in, workDir+"/out.jpg")
				t.Logf("%s %s: %+v %v in %v", e.Name(), mime, res, err, time.Since(start))
				if err == nil {
					checkJPEG(t, r.abs(workDir+"/out.jpg"))
				}
			case media.NeedsVideoOptimization(mime):
				res, err := r.conv.Video(context.Background(), in, outMP4, mime)
				t.Logf("%s %s: %+v %v in %v", e.Name(), mime, res, err, time.Since(start))
			default:
				t.Skipf("%s is %s", e.Name(), mime)
			}
		})
	}
}

func checkJPEG(t *testing.T, path string) {
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := jpeg.Decode(bytes.NewReader(b)); err != nil {
		t.Error(err)
	}
}
