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
	"math"
	"os"
	"path/filepath"
	"regexp"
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
	paths := testkit.RequireTool(t, "ffmpeg", "ffprobe")
	tools := media.ResolveTools(paths["ffmpeg"], paths["ffprobe"], os.Getenv("PATH"))
	if tools.NeedPrlimit && tools.Prlimit == "" {
		testkit.RequireTool(t, "prlimit")
	}
	dir := t.TempDir()
	for _, d := range []string{"media/uploads/2026/03", workDir, "tmp/probe"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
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

// TestConvert_RealMOV: the D29 cases of MediaOptimizationServiceTest's
// "converting videos", against the converter and the real FFmpeg.
func TestConvert_RealMOV(t *testing.T) {
	t.Run("strips location and other metadata", func(t *testing.T) {
		r := newRealConverter(t, videoLimits)
		in := "media/uploads/2026/03/tagged.mov"
		r.make(t, in, "-f", "lavfi", "-i", "testsrc=size=64x48:rate=5", "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000",
			"-t", "1", "-pix_fmt", "yuv420p", "-c:v", "libx264", "-c:a", "aac",
			"-metadata", "location=+12.3456-065.4321/", "-metadata", "creation_time=2026-01-02T03:04:05Z", "-f", "mov")
		if tags := r.probe(t, in).Format.Tags; tags["location"] == "" || tags["creation_time"] == "" {
			t.Fatalf("fixture tags %v", tags)
		}
		res, p := r.convertVideo(t, in, "video/quicktime")
		for k := range p.Format.Tags {
			if !slices.Contains([]string{"major_brand", "minor_version", "compatible_brands", "encoder"}, k) {
				t.Errorf("tag %s kept", k)
			}
		}
		if res.Duration == nil || math.Abs(*res.Duration-1) > 0.3 {
			t.Errorf("duration %v", res.Duration)
		}
		if fi, err := os.Stat(r.abs(outMP4)); err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("output %v %v", fi, err)
		}
	})

	t.Run("fits a rotated video by its displayed size", func(t *testing.T) {
		r := newRealConverter(t, videoLimits)
		stored, in := "media/uploads/2026/03/stored.mov", "media/uploads/2026/03/portrait.mov"
		r.make(t, stored, slices.Concat(testSource("1440x810", 1), []string{"-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", "-f", "mov"})...)
		var rot *float64
		for _, args := range [][]string{
			{"-display_rotation", "-90", "-i", r.abs(stored), "-c", "copy", "-f", "mov"},
			{"-i", r.abs(stored), "-c", "copy", "-metadata:s:v:0", "rotate=90", "-f", "mov"},
		} {
			p := testkit.RequireTool(t, "ffmpeg")["ffmpeg"]
			res, err := r.exec.Run(context.Background(), proc.Cmd{Path: p, Args: slices.Concat([]string{"-v", "error", "-y"}, args, []string{r.abs(in)}), Dir: r.dir, Timeout: time.Minute})
			if err != nil || res.ExitCode != 0 {
				continue
			}
			if probe := r.probe(t, in); len(probe.streams("video")) == 1 {
				if rot = probe.rotation(probe.streams("video")[0]); rot != nil {
					break
				}
			}
		}
		if rot == nil || math.Abs(*rot) != 90 {
			t.Fatalf("ffmpeg wrote no quarter turn into the fixture: %v", rot)
		}
		res, p := r.convertVideo(t, in, "video/quicktime")
		v := p.streams("video")[0]
		if res.Width != 608 || res.Height != 1080 {
			t.Errorf("converted to %dx%d, want 608x1080", res.Width, res.Height)
		}
		if rot := p.rotation(v); rot != nil && *rot != 0 {
			t.Errorf("rotation %v kept", *rot)
		}
	})

	t.Run("an anamorphic video gets square pixels at its displayed size", func(t *testing.T) {
		r := newRealConverter(t, videoLimits)
		in := "media/uploads/2026/03/anamorphic.mov"
		r.make(t, in, slices.Concat(testSource("720x480", 1), []string{"-vf", "setsar=32/27", "-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", "-f", "mov"})...)
		res, p := r.convertVideo(t, in, "video/quicktime")
		sar := p.Streams[p.streams("video")[0]].SampleAspectRatio
		if res.Width != 852 || res.Height != 480 || (sar != "" && sar != "1:1") {
			t.Errorf("%dx%d sar %q, want 852x480 1:1", res.Width, res.Height, sar)
		}
	})

	t.Run("full range video becomes limited range yuv420p", func(t *testing.T) {
		r := newRealConverter(t, videoLimits)
		in := "media/uploads/2026/03/full-range.mov"
		r.make(t, in, slices.Concat(testSource("64x48", 1), []string{"-pix_fmt", "yuvj422p", "-c:v", "mjpeg", "-f", "mov"})...)
		_, p := r.convertVideo(t, in, "video/quicktime")
		if cr := p.Streams[p.streams("video")[0]].ColorRange; cr != "tv" {
			t.Errorf("color_range %q, want tv", cr)
		}
	})

	t.Run("10-bit HDR becomes 8-bit, scaled first and tone mapped where zscale exists", func(t *testing.T) {
		limits := videoLimits
		limits.VideoMaxDimension = 32
		r := newRealConverter(t, limits)
		if inCI() && !r.rep.Zscale {
			t.Fatal("production's FFmpeg has zscale, so CI's must too")
		}
		in := "media/uploads/2026/03/hdr.mov"
		r.make(t, in, slices.Concat(testSource("64x48", 1), []string{"-vf", "format=yuv420p10le", "-c:v", "libx265",
			"-x265-params", "log-level=error:colorprim=bt2020:transfer=arib-std-b67:colormatrix=bt2020nc",
			"-color_primaries", "bt2020", "-color_trc", "arib-std-b67", "-colorspace", "bt2020nc", "-tag:v", "hvc1", "-f", "mov"})...)
		res, p := r.convertVideo(t, in, "video/quicktime")
		v := p.Streams[p.streams("video")[0]]
		if res.Width != 32 || res.Height != 24 || res.ToneMapped != r.rep.Zscale {
			t.Errorf("%dx%d tone mapped %v, want 32x24 %v", res.Width, res.Height, res.ToneMapped, r.rep.Zscale)
		}
		if r.rep.Zscale && (v.ColorTransfer != "bt709" || v.ColorPrimaries != "bt709") {
			t.Errorf("transfer %q primaries %q, want bt709", v.ColorTransfer, v.ColorPrimaries)
		}
	})

	t.Run("skips an audio track FFmpeg cannot decode and keeps the next", func(t *testing.T) {
		r := newRealConverter(t, videoLimits)
		in := "media/uploads/2026/03/spatial.mov"
		r.make(t, in, "-f", "lavfi", "-i", "testsrc=size=64x48:rate=5", "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000",
			"-f", "lavfi", "-i", "sine=frequency=880:sample_rate=48000", "-t", "1", "-map", "0:v", "-map", "1:a", "-map", "2:a",
			"-pix_fmt", "yuv420p", "-c:v", "libx264", "-c:a", "aac", "-ac:a:0", "2", "-ac:a:1", "1", "-f", "mov")
		markFirstAudioTrackAsApac(t, r.abs(in))
		res, p := r.convertVideo(t, in, "video/quicktime")
		a := p.streams("audio")
		if len(a) != 1 || p.Streams[a[0]].CodecName != "aac" || p.Streams[a[0]].Channels != 1 || res.UndecodableAudio != nil {
			t.Errorf("audio %+v, undecodable %q", p.Streams, res.UndecodableAudio)
		}
	})

	t.Run("converts without sound when no audio track can be decoded", func(t *testing.T) {
		r := newRealConverter(t, videoLimits)
		in := "media/uploads/2026/03/silent.mov"
		r.make(t, in, "-f", "lavfi", "-i", "testsrc=size=64x48:rate=5", "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000",
			"-t", "1", "-pix_fmt", "yuv420p", "-c:v", "libx264", "-c:a", "aac", "-ac", "2", "-f", "mov")
		markFirstAudioTrackAsApac(t, r.abs(in))
		res, p := r.convertVideo(t, in, "video/quicktime")
		if len(p.streams("audio")) != 0 || len(res.UndecodableAudio) != 1 {
			t.Errorf("audio %d streams, undecodable %q", len(p.streams("audio")), res.UndecodableAudio)
		}
	})

	t.Run("downmixes more than two channels to stereo", func(t *testing.T) {
		r := newRealConverter(t, videoLimits)
		in := "media/uploads/2026/03/surround.mov"
		r.make(t, in, "-f", "lavfi", "-i", "testsrc=size=64x48:rate=5", "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000",
			"-t", "1", "-pix_fmt", "yuv420p", "-c:v", "libx264", "-c:a", "aac", "-ac", "6", "-f", "mov")
		_, p := r.convertVideo(t, in, "video/quicktime")
		if a := p.streams("audio"); len(a) != 1 || p.Streams[a[0]].Channels != 2 {
			t.Errorf("audio %+v", p.Streams)
		}
	})

	t.Run("refuses more than 8192x4320 pixels before converting", func(t *testing.T) {
		r := newRealConverter(t, videoLimits)
		in := "media/uploads/2026/03/huge.mov"
		r.make(t, in, "-f", "lavfi", "-i", "color=size=8194x4320:rate=5", "-frames:v", "1", "-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", "-f", "mov")
		_, err := r.conv.Video(context.Background(), in, outMP4, "video/quicktime")
		if err == nil || err.Error() != "Video is 8194x4320, more than 8192x4320 pixels" || r.exists(outMP4) {
			t.Errorf("err = %v", err)
		}
	})

	t.Run("refuses more than three hours before converting", func(t *testing.T) {
		r := newRealConverter(t, videoLimits)
		in := "media/uploads/2026/03/long.mov"
		r.make(t, in, "-f", "lavfi", "-i", "color=size=16x16:rate=1/1000", "-t", "10801", "-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", "-f", "mov")
		_, err := r.conv.Video(context.Background(), in, outMP4, "video/quicktime")
		if err == nil || !strings.Contains(err.Error(), "more than 10800 s") || r.exists(outMP4) {
			t.Errorf("err = %v", err)
		}
	})
}

// TestConvert_RealWebM: the WebM cases (Matroska demuxer).
func TestConvert_RealWebM(t *testing.T) {
	vp9 := []string{"-c:v", "libvpx-vp9", "-deadline", "realtime", "-cpu-used", "8", "-f", "webm"}
	t.Run("an odd size goes to the nearest even size", func(t *testing.T) {
		r := newRealConverter(t, videoLimits)
		in := "media/uploads/2026/03/odd.webm"
		r.make(t, in, slices.Concat(testSource("65x49", 1), []string{"-pix_fmt", "yuv420p"}, vp9)...)
		if res, _ := r.convertVideo(t, in, "video/webm"); res.Width != 64 || res.Height != 48 {
			t.Errorf("%dx%d, want 64x48", res.Width, res.Height)
		}
	})

	t.Run("4:4:4 becomes 4:2:0", func(t *testing.T) {
		r := newRealConverter(t, videoLimits)
		in := "media/uploads/2026/03/full-chroma.webm"
		r.make(t, in, slices.Concat(testSource("64x48", 1), []string{"-pix_fmt", "yuv444p"}, vp9)...)
		if _, p := r.convertVideo(t, in, "video/webm"); p.Streams[p.streams("video")[0]].Profile == "High 4:4:4 Predictive" {
			t.Error("4:4:4 profile")
		}
	})

	t.Run("a truncated WebM is refused", func(t *testing.T) {
		r := newRealConverter(t, videoLimits)
		in := "media/uploads/2026/03/cut.webm"
		r.make(t, in, slices.Concat(testSource("64x48", 5), []string{"-pix_fmt", "yuv420p"}, vp9)...)
		b, err := os.ReadFile(r.abs(in))
		if err != nil {
			t.Fatal(err)
		}
		r.write(t, in, b[:len(b)/2])
		_, err = r.conv.Video(context.Background(), in, outMP4, "video/webm")
		if err == nil || !strings.Contains(err.Error(), "ended prematurely") || r.exists(outMP4) || !r.exists(in) {
			t.Errorf("err = %v", err)
		}
	})

	t.Run("drops a frame over 8192x4320 the stream header did not declare", func(t *testing.T) {
		r := newRealConverter(t, videoLimits)
		mjpeg := []string{"-pix_fmt", "yuvj420p", "-c:v", "mjpeg", "-f", "matroska"}
		r.make(t, "media/uploads/2026/03/small.mkv", slices.Concat([]string{"-f", "lavfi", "-i", "color=size=64x48:rate=5", "-t", "1"}, mjpeg)...)
		r.make(t, "media/uploads/2026/03/large.mkv", slices.Concat([]string{"-f", "lavfi", "-i", "color=size=8194x4320:rate=5", "-frames:v", "1"}, mjpeg)...)
		r.write(t, "media/uploads/2026/03/parts.txt", []byte("file 'small.mkv'\nfile 'large.mkv'\n"))
		in := "media/uploads/2026/03/growing.webm"
		r.make(t, in, "-f", "concat", "-i", r.abs("media/uploads/2026/03/parts.txt"), "-c", "copy", "-f", "matroska")
		if p := r.probe(t, in); p.Streams[p.streams("video")[0]].Width != 64 || r.frames(t, in, "nb_read_packets") != 6 {
			t.Fatalf("fixture: %+v", p.Streams)
		}
		r.convertVideo(t, in, "video/webm")
		if n := r.frames(t, outMP4, "nb_read_frames"); n != 5 {
			t.Errorf("%d frames, want 5", n)
		}
	})

	t.Run("refuses a video that states no length and runs past three hours", func(t *testing.T) {
		if testing.Short() {
			t.Skip("encodes three hours of video")
		}
		r := newRealConverter(t, videoLimits)
		in := "media/uploads/2026/03/endless.webm"
		r.make(t, in, "-f", "lavfi", "-i", "color=size=16x16:rate=1", "-t", "10802", "-c:v", "libvpx", "-deadline", "realtime", "-cpu-used", "8", "-b:v", "1k", "-live", "1", "-f", "webm")
		if d := r.probe(t, in).Format.Duration; d != nil {
			t.Fatalf("the fixture states a length: %s", *d)
		}
		_, err := r.conv.Video(context.Background(), in, outMP4, "video/webm")
		if err == nil || err.Error() != "Video is longer than 10800 s" || r.exists(outMP4) {
			t.Errorf("err = %v", err)
		}
	})
}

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

// TestConvert_PrimaryOfSeveralHEIC: the PHP dataset "converts the primary
// image of a HEIC holding several", against the converter: heif-enc writes
// red then blue; with the primary item rewritten to the second, blue is
// converted.
func TestConvert_PrimaryOfSeveralHEIC(t *testing.T) {
	for name, c := range map[string]struct {
		second bool
		red    bool
	}{"primary first": {false, true}, "primary second": {true, false}} {
		t.Run(name, func(t *testing.T) {
			r := newRealConverter(t, videoLimits)
			r.requireEngine(t)
			r.write(t, "tmp/red.png", solidPNG(t, 64, 48, red))
			r.write(t, "tmp/blue.png", solidPNG(t, 64, 48, blue))
			in := "media/uploads/2026/03/multi.heic"
			r.tool(t, "heif-enc", "-q", "50", "-o", r.abs(in), r.abs("tmp/red.png"), r.abs("tmp/blue.png"))
			info := string(r.tool(t, "heif-info", r.abs(in)))
			ids := regexp.MustCompile(`(?m)^image: \d+x\d+ \(id=(\d+)\)(, primary)?`).FindAllStringSubmatch(info, -1)
			if len(ids) != 2 || ids[0][2] == "" {
				t.Fatalf("heif-enc wrote %q", info)
			}
			if c.second {
				second, _ := strconv.Atoi(ids[1][1])
				setPrimary(t, r.abs(in), second)
				if info := string(r.tool(t, "heif-info", r.abs(in))); !strings.Contains(info, fmt.Sprintf("(id=%d), primary", second)) {
					t.Fatalf("primary not moved: %s", info)
				}
			}
			if _, err := r.conv.Image(context.Background(), in, workDir+"/out.jpg"); err != nil {
				t.Fatal(err)
			}
			cr, cg, cb := centre(t, r.abs(workDir+"/out.jpg"))
			main, other := cr, cb
			if !c.red {
				main, other = cb, cr
			}
			if main < 200 || other > 55 || cg > 55 {
				t.Errorf("centre %d,%d,%d", cr, cg, cb)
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
