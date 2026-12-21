package media_test

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/media"
	"github.com/diegovogel/klog/internal/proc"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// Ports of tests/Feature/MediaOptimizationServiceTest.php. The type rows
// test the mime predicates; the conversion rows run the optimize_media
// job's Optimizer over the real converter and the real programs, as PHP
// calls the service on a Media row (they skip locally, and fail in CI,
// without ffmpeg and ffprobe).

func TestMediaOptimizationService_MediaOptimizationService_NeedsOptimization_ReturnsTrueForHEICImages(t *testing.T) {
	needsOptimization(t, "image/heic", true)
}

func TestMediaOptimizationService_MediaOptimizationService_NeedsOptimization_ReturnsTrueForHEIFImages(t *testing.T) {
	needsOptimization(t, "image/heif", true)
}

func TestMediaOptimizationService_MediaOptimizationService_NeedsOptimization_ReturnsTrueForAVIFImages(t *testing.T) {
	needsOptimization(t, "image/avif", true)
}

func TestMediaOptimizationService_MediaOptimizationService_NeedsOptimization_ReturnsTrueForMOVVideos(t *testing.T) {
	needsOptimization(t, "video/quicktime", true)
}

func TestMediaOptimizationService_MediaOptimizationService_NeedsOptimization_ReturnsTrueForWebMVideos(t *testing.T) {
	needsOptimization(t, "video/webm", true)
}

func TestMediaOptimizationService_MediaOptimizationService_NeedsOptimization_ReturnsFalseForJPEGImages(t *testing.T) {
	needsOptimization(t, "image/jpeg", false)
}

func TestMediaOptimizationService_MediaOptimizationService_NeedsOptimization_ReturnsFalseForPNGImages(t *testing.T) {
	needsOptimization(t, "image/png", false)
}

func TestMediaOptimizationService_MediaOptimizationService_NeedsOptimization_ReturnsFalseForMP4Videos(t *testing.T) {
	needsOptimization(t, "video/mp4", false)
}

func TestMediaOptimizationService_MediaOptimizationService_NeedsOptimization_ReturnsFalseForAudioFiles(t *testing.T) {
	needsOptimization(t, "audio/mpeg", false)
}

func TestMediaOptimizationService_MediaOptimizationService_NeedsOptimization_ReturnsFalseForGIFImages(t *testing.T) {
	needsOptimization(t, "image/gif", false)
}

func TestMediaOptimizationService_MediaOptimizationService_NeedsOptimization_ReturnsFalseForWebPImages(t *testing.T) {
	needsOptimization(t, "image/webp", false)
}

func needsOptimization(t *testing.T, mime string, want bool) {
	t.Helper()
	if got := media.NeedsOptimization(mime); got != want {
		t.Errorf("NeedsOptimization(%q) = %v, want %v", mime, got, want)
	}
}

func TestMediaOptimizationService_MediaOptimizationService_NeedsImageConversion_ReturnsTrueOnlyForHEICHEIFAndAVIF(t *testing.T) {
	for _, mime := range []string{"image/heic", "image/heif", "image/avif"} {
		if !media.NeedsImageConversion(mime) {
			t.Errorf("%s: false", mime)
		}
	}
	for _, mime := range []string{"image/jpeg", "image/png", "image/gif", "image/webp", "video/quicktime", "audio/mpeg"} {
		if media.NeedsImageConversion(mime) {
			t.Errorf("%s: true", mime)
		}
	}
}

func TestMediaOptimizationService_MediaOptimizationService_NeedsVideoOptimization_ReturnsTrueOnlyForMOVAndWebMVideo(t *testing.T) {
	for _, mime := range []string{"video/quicktime", "video/webm"} {
		if !media.NeedsVideoOptimization(mime) {
			t.Errorf("%s: false", mime)
		}
	}
	// audio/webm shares the extension, not the conversion.
	for _, mime := range []string{"audio/webm", "image/heic", "audio/mpeg"} {
		if media.NeedsVideoOptimization(mime) {
			t.Errorf("%s: true", mime)
		}
	}
}

func TestMediaOptimizationService_MediaOptimizationService_NeedsVideoOptimization_ReturnsFalseForMP4(t *testing.T) {
	if media.NeedsVideoOptimization("video/mp4") {
		t.Error("true")
	}
}

// realOpt is an app whose optimize_media job runs the real converter.
type realOpt struct {
	*realConverter
	a *testkit.App
	o *media.Optimizer
}

func newRealOpt(t *testing.T, limits media.ConvertLimits) *realOpt {
	t.Helper()
	a := testkit.New(t)
	r := newRealConverterIn(t, limits, a.Data, a.Config.DataDir)
	return &realOpt{realConverter: r, a: a, o: a.Optimizer(r.conv)}
}

// row is Media::factory()->...->create(['filename' => name, 'path' =>
// 'uploads/2026/03/name.ext']) for a file the test wrote there, pending
// as MediaStorageService leaves it.
func (r *realOpt) row(t *testing.T, name string, kind testkit.MediaOption, ext string) store.Media {
	t.Helper()
	m := r.a.CreateMemory(t)
	return r.a.CreateMedia(t, store.MediableMemory, m.ID, kind, testkit.MediaFilename(name),
		testkit.MediaPath("uploads/2026/03/"+name+"."+ext), testkit.MediaStatus(store.ProcessingPending))
}

// optimize runs the job for a row and returns the row after it.
func (r *realOpt) optimize(t *testing.T, m store.Media) (store.Media, error) {
	t.Helper()
	err := r.o.Run(context.Background(), m.ID, payload(m.ID))
	got, _ := mediaRow(t, r.a, m.ID)
	return got, err
}

// video makes a QuickTime fixture at uploads/2026/03/name.mov, runs the
// job, checks the row names the MP4, and returns the MP4's report.
func (r *realOpt) video(t *testing.T, name, ext string, kind testkit.MediaOption) (store.Media, probed) {
	t.Helper()
	got, err := r.optimize(t, r.row(t, name, kind, ext))
	if err != nil {
		t.Fatal(err)
	}
	want := "uploads/2026/03/" + name + ".mp4"
	if got.Path != want || got.MimeType != "video/mp4" || got.ProcessingStatus != store.ProcessingComplete || r.exists("media/uploads/2026/03/"+name+"."+ext) {
		t.Fatalf("row %+v", got)
	}
	p := r.probe(t, "media/"+want)
	v := p.streams("video")
	if len(v) != 1 || p.Streams[v[0]].CodecName != "h264" || p.Streams[v[0]].PixFmt != "yuv420p" {
		t.Fatalf("converted video: %+v", p.Streams)
	}
	return got, p
}

// videoSize is the width and height the row's metadata records.
func videoSize(t *testing.T, m store.Media) (w, h int64, duration *float64) {
	t.Helper()
	var md struct {
		Width, Height int64
		Duration      *float64
	}
	if err := json.Unmarshal([]byte(m.Metadata.V), &md); err != nil {
		t.Fatalf("metadata %q: %v", m.Metadata.V, err)
	}
	return md.Width, md.Height, md.Duration
}

func TestMediaOptimizationService_MediaOptimizationService_DecodersAFileCannotChoose_WithFFmpeg_RefusesAQuickTimeUploadThatIsAnFFmpegConcatListPointingAtAnotherVideo(t *testing.T) {
	r := newRealOpt(t, videoLimits)
	r.make(t, "media/uploads/2026/03/victim.mp4", slices.Concat(testSource("64x48", 1), []string{"-pix_fmt", "yuv420p"})...)
	r.write(t, "media/uploads/2026/03/attacker.mov", []byte("ffconcat version 1.0\nfile victim.mp4\n"))
	got, err := r.optimize(t, r.row(t, "attacker", testkit.MediaMOV(), "mov"))
	if err == nil || r.exists("media/uploads/2026/03/attacker.mp4") || got.Path != "uploads/2026/03/attacker.mov" {
		t.Errorf("err %v, row %+v", err, got)
	}
}

func TestMediaOptimizationService_MediaOptimizationService_DecodersAFileCannotChoose_WithFFmpeg_StillConvertsARealQuickTimeVideo(t *testing.T) {
	r := newRealOpt(t, videoLimits)
	r.make(t, "media/uploads/2026/03/clip.mov", slices.Concat(testSource("64x48", 1), []string{"-pix_fmt", "yuv420p", "-f", "mov"})...)
	got, _ := r.video(t, "clip", "mov", testkit.MediaMOV())
	if w, h, _ := videoSize(t, got); w != 64 || h != 48 {
		t.Errorf("metadata %s", got.Metadata.V)
	}
}

// PHP needs Imagick for this row; the Go refusal reads the bytes before
// any program runs (D75), so it needs none.
func TestMediaOptimizationService_MediaOptimizationService_DecodersAFileCannotChoose_RefusesAHEICUploadThatIsReallyAnSVG(t *testing.T) {
	a := testkit.New(t)
	run := testkit.NewRunner(t)
	conv := &media.Converter{
		Tools:  media.Tools{FFmpeg: ffmpegBin, FFprobe: ffprobeBin, HeifDec: heifDecBin, HeifInfo: heifInfoBin},
		Run:    run,
		Limits: testLimits, Root: a.Data, DataDir: a.Config.DataDir, Engine: media.EngineLibheif, AVIF: true,
	}
	m := a.CreateMedia(t, store.MediableMemory, a.CreateMemory(t).ID, testkit.MediaHEIC(), testkit.MediaFilename("drawing"),
		testkit.MediaPath("uploads/2026/03/drawing.heic"),
		testkit.MediaFile([]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="4" height="4"><rect width="4" height="4" fill="red"/></svg>`)))
	err := a.Optimizer(conv).Run(context.Background(), 1, payload(m.ID))
	if err == nil || !strings.Contains(err.Error(), "is not a HEIF or AVIF picture") {
		t.Errorf("err = %v", err)
	}
	if _, ok := mediaFile(a, "uploads/2026/03/drawing.jpg"); ok {
		t.Error("a JPEG was written")
	}
}

func TestMediaOptimizationService_MediaOptimizationService_ConvertingImages_ConvertsThePrimaryImageOfAHEICHoldingSeveral(t *testing.T) {
	for name, c := range map[string]struct {
		second bool
		red    bool
	}{"primary first": {false, true}, "primary second": {true, false}} {
		t.Run(name, func(t *testing.T) {
			r := newRealOpt(t, videoLimits)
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
			got, err := r.optimize(t, r.row(t, "multi", testkit.MediaHEIC(), "heic"))
			if err != nil {
				t.Fatal(err)
			}
			if got.Path != "uploads/2026/03/multi.jpg" {
				t.Errorf("path %s", got.Path)
			}
			cr, cg, cb := centre(t, r.abs("media/uploads/2026/03/multi.jpg"))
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

func TestMediaOptimizationService_MediaOptimizationService_ConvertingVideos_StripsLocationAndOtherMetadataFromTheConvertedVideo(t *testing.T) {
	r := newRealOpt(t, videoLimits)
	in := "media/uploads/2026/03/tagged.mov"
	r.make(t, in, "-f", "lavfi", "-i", "testsrc=size=64x48:rate=5", "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000",
		"-t", "1", "-pix_fmt", "yuv420p", "-c:v", "libx264", "-c:a", "aac",
		"-metadata", "location=+12.3456-065.4321/", "-metadata", "creation_time=2026-01-02T03:04:05Z", "-f", "mov")
	if tags := r.probe(t, in).Format.Tags; tags["location"] == "" || tags["creation_time"] == "" {
		t.Fatalf("fixture tags %v", tags)
	}
	got, p := r.video(t, "tagged", "mov", testkit.MediaMOV())
	for k := range p.Format.Tags {
		if !slices.Contains([]string{"major_brand", "minor_version", "compatible_brands", "encoder"}, k) {
			t.Errorf("tag %s kept", k)
		}
	}
	if _, _, d := videoSize(t, got); d == nil || math.Abs(*d-1) > 0.3 {
		t.Errorf("metadata %s", got.Metadata.V)
	}
	if fi, err := os.Stat(r.abs("media/" + got.Path)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("output %v %v", fi, err)
	}
}

func TestMediaOptimizationService_MediaOptimizationService_ConvertingVideos_FitsARotatedVideoIntoTheSizeLimitByItsDisplayedSize(t *testing.T) {
	r := newRealOpt(t, videoLimits)
	stored, in := "media/uploads/2026/03/stored.mov", "media/uploads/2026/03/portrait.mov"
	r.make(t, stored, slices.Concat(testSource("1440x810", 1), []string{"-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", "-f", "mov"})...)
	var rot *float64
	// FFmpeg 6.1 has no -display_rotation; 8.0 ignores the rotate tag.
	for _, args := range [][]string{
		{"-display_rotation", "-90", "-i", r.abs(stored), "-c", "copy", "-f", "mov"},
		{"-i", r.abs(stored), "-c", "copy", "-metadata:s:v:0", "rotate=90", "-f", "mov"},
	} {
		res, err := r.exec.Run(context.Background(), proc.Cmd{Path: r.ffmpeg, Args: slices.Concat([]string{"-v", "error", "-y"}, args, []string{r.abs(in)}), Dir: r.dir, Timeout: time.Minute})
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
	got, p := r.video(t, "portrait", "mov", testkit.MediaMOV())
	v := p.streams("video")[0]
	if w, h, _ := videoSize(t, got); w != 608 || h != 1080 || p.Streams[v].Width != 608 || p.Streams[v].Height != 1080 {
		t.Errorf("converted to %dx%d (%s), want 608x1080", p.Streams[v].Width, p.Streams[v].Height, got.Metadata.V)
	}
	if rot := p.rotation(v); rot != nil && *rot != 0 {
		t.Errorf("rotation %v kept", *rot)
	}
}

func TestMediaOptimizationService_MediaOptimizationService_ConvertingVideos_ConvertsAnAnamorphicVideoToSquarePixelsAtItsDisplayedSize(t *testing.T) {
	r := newRealOpt(t, videoLimits)
	r.make(t, "media/uploads/2026/03/anamorphic.mov", slices.Concat(testSource("720x480", 1), []string{"-vf", "setsar=32/27", "-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", "-f", "mov"})...)
	got, p := r.video(t, "anamorphic", "mov", testkit.MediaMOV())
	s := p.Streams[p.streams("video")[0]]
	if w, h, _ := videoSize(t, got); w != 852 || h != 480 || s.Width != 852 || s.Height != 480 || (s.SampleAspectRatio != "" && s.SampleAspectRatio != "1:1") {
		t.Errorf("%dx%d sar %q (%s), want 852x480 1:1", s.Width, s.Height, s.SampleAspectRatio, got.Metadata.V)
	}
}

// vp9 writes a WebM fixture.
var vp9 = []string{"-c:v", "libvpx-vp9", "-deadline", "realtime", "-cpu-used", "8", "-f", "webm"}

func TestMediaOptimizationService_MediaOptimizationService_ConvertingVideos_ConvertsAnOddSizedVideoToTheNearestEvenSize(t *testing.T) {
	r := newRealOpt(t, videoLimits)
	r.make(t, "media/uploads/2026/03/odd.webm", slices.Concat(testSource("65x49", 1), []string{"-pix_fmt", "yuv420p"}, vp9)...)
	got, p := r.video(t, "odd", "webm", testkit.MediaMime("video/webm", "odd.webm"))
	s := p.Streams[p.streams("video")[0]]
	if w, h, _ := videoSize(t, got); w != 64 || h != 48 || s.Width != 64 || s.Height != 48 {
		t.Errorf("%dx%d (%s), want 64x48", s.Width, s.Height, got.Metadata.V)
	}
}

func TestMediaOptimizationService_MediaOptimizationService_ConvertingVideos_Converts444VideoTo420(t *testing.T) {
	r := newRealOpt(t, videoLimits)
	r.make(t, "media/uploads/2026/03/full-chroma.webm", slices.Concat(testSource("64x48", 1), []string{"-pix_fmt", "yuv444p"}, vp9)...)
	// r.video checks yuv420p.
	if _, p := r.video(t, "full-chroma", "webm", testkit.MediaMime("video/webm", "full-chroma.webm")); p.Streams[p.streams("video")[0]].Profile == "High 4:4:4 Predictive" {
		t.Error("4:4:4 profile")
	}
}

func TestMediaOptimizationService_MediaOptimizationService_ConvertingVideos_ConvertsFullRangeVideoToLimitedRangeYuv420p(t *testing.T) {
	r := newRealOpt(t, videoLimits)
	r.make(t, "media/uploads/2026/03/full-range.mov", slices.Concat(testSource("64x48", 1), []string{"-pix_fmt", "yuvj422p", "-c:v", "mjpeg", "-f", "mov"})...)
	if _, p := r.video(t, "full-range", "mov", testkit.MediaMOV()); p.Streams[p.streams("video")[0]].ColorRange != "tv" {
		t.Errorf("color_range %q, want tv", p.Streams[p.streams("video")[0]].ColorRange)
	}
}

// hdrFixture is the PHP tests' 64x48 10-bit HLG QuickTime file.
func hdrFixture(t *testing.T, r *realConverter, rel string) {
	t.Helper()
	r.make(t, rel, slices.Concat(testSource("64x48", 1), []string{"-vf", "format=yuv420p10le", "-c:v", "libx265",
		"-x265-params", "log-level=error:colorprim=bt2020:transfer=arib-std-b67:colormatrix=bt2020nc",
		"-color_primaries", "bt2020", "-color_trc", "arib-std-b67", "-colorspace", "bt2020nc", "-tag:v", "hvc1", "-f", "mov"})...)
}

func TestMediaOptimizationService_MediaOptimizationService_ConvertingVideos_Converts10BitHDRVideoTo8BitAndToneMapsItWhereZscaleExists(t *testing.T) {
	limits := videoLimits
	limits.VideoMaxDimension = 32
	r := newRealOpt(t, limits)
	if inCI() && !r.rep.Zscale {
		t.Fatal("production's FFmpeg has zscale, so CI's must too")
	}
	hdrFixture(t, r.realConverter, "media/uploads/2026/03/hdr.mov")
	got, p := r.video(t, "hdr", "mov", testkit.MediaMOV())
	v := p.Streams[p.streams("video")[0]]
	if w, h, _ := videoSize(t, got); w != 32 || h != 24 {
		t.Errorf("metadata %s, want 32x24", got.Metadata.V)
	}
	if r.rep.Zscale && (v.ColorTransfer != "bt709" || v.ColorPrimaries != "bt709") {
		t.Errorf("transfer %q primaries %q, want bt709", v.ColorTransfer, v.ColorPrimaries)
	}
}

// PHP's fake ffmpeg reports zscale and fails after saving its arguments;
// here the real ffprobe reads the real fixture and the encode is scripted.
func TestMediaOptimizationService_MediaOptimizationService_ConvertingVideos_ScalesToTheOutputSizeBeforeToneMappingHDRVideo(t *testing.T) {
	limits := videoLimits
	limits.VideoMaxDimension = 32
	r := newRealOpt(t, limits)
	hdrFixture(t, r.realConverter, "media/uploads/2026/03/hdr.mov")
	var args []string
	r.conv.Zscale = true
	r.conv.Run = runnerFunc(func(ctx context.Context, c proc.Cmd) (proc.Result, error) {
		if c.Path == r.ffmpeg {
			args = c.Args
			return proc.Result{ExitCode: 1, Stderr: []byte("scripted failure")}, nil
		}
		return r.exec.Run(ctx, c)
	})
	got, err := r.optimize(t, r.row(t, "hdr", testkit.MediaMOV(), "mov"))
	if err == nil || got.Path != "uploads/2026/03/hdr.mov" {
		t.Fatalf("err %v, row %+v", err, got)
	}
	vf := slices.Index(args, "-vf")
	cp := slices.Index(args, "-color_primaries")
	if vf < 0 || cp < 0 || cp+6 > len(args) {
		t.Fatalf("args %q", args)
	}
	if want := "scale=32:24:out_range=tv,zscale=t=linear:npl=100,format=gbrpf32le,zscale=p=bt709,tonemap=tonemap=mobius,zscale=t=bt709:m=bt709:r=tv,setsar=1,format=yuv420p"; args[vf+1] != want {
		t.Errorf("-vf %s\nwant %s", args[vf+1], want)
	}
	if want := []string{"-color_primaries", "bt709", "-color_trc", "bt709", "-colorspace", "bt709"}; !slices.Equal(args[cp:cp+6], want) {
		t.Errorf("colour args %q", args[cp:cp+6])
	}
}

type runnerFunc func(context.Context, proc.Cmd) (proc.Result, error)

func (f runnerFunc) Run(ctx context.Context, c proc.Cmd) (proc.Result, error) { return f(ctx, c) }

func TestMediaOptimizationService_MediaOptimizationService_ConvertingVideos_SkipsAnAudioTrackFFmpegCannotDecodeAndKeepsTheNextOne(t *testing.T) {
	r := newRealOpt(t, videoLimits)
	in := "media/uploads/2026/03/spatial.mov"
	r.make(t, in, "-f", "lavfi", "-i", "testsrc=size=64x48:rate=5", "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000",
		"-f", "lavfi", "-i", "sine=frequency=880:sample_rate=48000", "-t", "1", "-map", "0:v", "-map", "1:a", "-map", "2:a",
		"-pix_fmt", "yuv420p", "-c:v", "libx264", "-c:a", "aac", "-ac:a:0", "2", "-ac:a:1", "1", "-f", "mov")
	markFirstAudioTrackAsApac(t, r.abs(in))
	got, p := r.video(t, "spatial", "mov", testkit.MediaMOV())
	a := p.streams("audio")
	if len(a) != 1 || p.Streams[a[0]].CodecName != "aac" || p.Streams[a[0]].Channels != 1 {
		t.Errorf("audio %+v", p.Streams)
	}
	if n := len(records(t, r.a, fmt.Sprintf("Video for Media #%d has no decodable audio track; converted without sound", got.ID))); n != 0 {
		t.Errorf("%d warnings", n)
	}
}

func TestMediaOptimizationService_MediaOptimizationService_ConvertingVideos_ConvertsWithoutSoundAndLogsAWarningWhenNoAudioTrackCanBeDecoded(t *testing.T) {
	r := newRealOpt(t, videoLimits)
	in := "media/uploads/2026/03/silent.mov"
	r.make(t, in, "-f", "lavfi", "-i", "testsrc=size=64x48:rate=5", "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000",
		"-t", "1", "-pix_fmt", "yuv420p", "-c:v", "libx264", "-c:a", "aac", "-ac", "2", "-f", "mov")
	markFirstAudioTrackAsApac(t, r.abs(in))
	got, p := r.video(t, "silent", "mov", testkit.MediaMOV())
	if n := len(p.streams("audio")); n != 0 {
		t.Errorf("%d audio streams", n)
	}
	recs := records(t, r.a, fmt.Sprintf("Video for Media #%d has no decodable audio track; converted without sound", got.ID))
	if len(recs) != 1 || recs[0]["level"] != "WARN" {
		t.Fatalf("warnings %v", recs)
	}
	if codecs, ok := recs[0]["codecs"].([]any); !ok || len(codecs) != 1 {
		t.Errorf("codecs %v", recs[0]["codecs"])
	}
}

func TestMediaOptimizationService_MediaOptimizationService_ConvertingVideos_DownmixesMoreThanTwoAudioChannelsToStereo(t *testing.T) {
	r := newRealOpt(t, videoLimits)
	r.make(t, "media/uploads/2026/03/surround.mov", "-f", "lavfi", "-i", "testsrc=size=64x48:rate=5", "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000",
		"-t", "1", "-pix_fmt", "yuv420p", "-c:v", "libx264", "-c:a", "aac", "-ac", "6", "-f", "mov")
	if _, p := r.video(t, "surround", "mov", testkit.MediaMOV()); len(p.streams("audio")) != 1 || p.Streams[p.streams("audio")[0]].Channels != 2 {
		t.Errorf("audio %+v", p.Streams)
	}
}

// refused runs the job for a fixture the converter must refuse, and
// checks the row and the original stay and no MP4 is left.
func (r *realOpt) refused(t *testing.T, name, ext string, kind testkit.MediaOption) error {
	t.Helper()
	m := r.row(t, name, kind, ext)
	got, err := r.optimize(t, m)
	if err == nil {
		t.Fatal("converted")
	}
	if got.Path != m.Path || r.exists("media/uploads/2026/03/"+name+".mp4") || !r.exists("media/"+m.Path) {
		t.Errorf("row %+v after %v", got, err)
	}
	return err
}

func TestMediaOptimizationService_MediaOptimizationService_ConvertingVideos_RefusesATruncatedWebM(t *testing.T) {
	r := newRealOpt(t, videoLimits)
	in := "media/uploads/2026/03/cut.webm"
	r.make(t, in, slices.Concat(testSource("64x48", 5), []string{"-pix_fmt", "yuv420p"}, vp9)...)
	b, err := os.ReadFile(r.abs(in))
	if err != nil {
		t.Fatal(err)
	}
	r.write(t, in, b[:len(b)/2])
	if err := r.refused(t, "cut", "webm", testkit.MediaMime("video/webm", "cut.webm")); !strings.Contains(err.Error(), "ended prematurely") {
		t.Errorf("err = %v", err)
	}
}

func TestMediaOptimizationService_MediaOptimizationService_ConvertingVideos_RefusesAVideoOfMoreThan8192x4320PixelsBeforeConvertingIt(t *testing.T) {
	r := newRealOpt(t, videoLimits)
	r.make(t, "media/uploads/2026/03/huge.mov", "-f", "lavfi", "-i", "color=size=8194x4320:rate=5", "-frames:v", "1", "-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", "-f", "mov")
	if err := r.refused(t, "huge", "mov", testkit.MediaMOV()); err.Error() != "Video is 8194x4320, more than 8192x4320 pixels" {
		t.Errorf("err = %v", err)
	}
}

func TestMediaOptimizationService_MediaOptimizationService_ConvertingVideos_DropsAFrameOver8192x4320PixelsThatTheStreamHeaderDidNotDeclare(t *testing.T) {
	r := newRealOpt(t, videoLimits)
	mjpeg := []string{"-pix_fmt", "yuvj420p", "-c:v", "mjpeg", "-f", "matroska"}
	r.make(t, "tmp/small.mkv", slices.Concat([]string{"-f", "lavfi", "-i", "color=size=64x48:rate=5", "-t", "1"}, mjpeg)...)
	r.make(t, "tmp/large.mkv", slices.Concat([]string{"-f", "lavfi", "-i", "color=size=8194x4320:rate=5", "-frames:v", "1"}, mjpeg)...)
	r.write(t, "tmp/parts.txt", []byte("file 'small.mkv'\nfile 'large.mkv'\n"))
	in := "media/uploads/2026/03/growing.webm"
	r.make(t, in, "-f", "concat", "-i", r.abs("tmp/parts.txt"), "-c", "copy", "-f", "matroska")
	if p := r.probe(t, in); p.Streams[p.streams("video")[0]].Width != 64 || r.frames(t, in, "nb_read_packets") != 6 {
		t.Fatalf("fixture: %+v", p.Streams)
	}
	r.video(t, "growing", "webm", testkit.MediaMime("video/webm", "growing.webm"))
	if n := r.frames(t, "media/uploads/2026/03/growing.mp4", "nb_read_frames"); n != 5 {
		t.Errorf("%d frames, want 5", n)
	}
}

func TestMediaOptimizationService_MediaOptimizationService_ConvertingVideos_RefusesAVideoThatStatesNoLengthAndRunsPastThreeHours(t *testing.T) {
	if testing.Short() {
		t.Skip("encodes three hours of video")
	}
	r := newRealOpt(t, videoLimits)
	in := "media/uploads/2026/03/endless.webm"
	r.make(t, in, "-f", "lavfi", "-i", "color=size=16x16:rate=1", "-t", "10802", "-c:v", "libvpx", "-deadline", "realtime", "-cpu-used", "8", "-b:v", "1k", "-live", "1", "-f", "webm")
	if d := r.probe(t, in).Format.Duration; d != nil {
		t.Fatalf("the fixture states a length: %s", *d)
	}
	if err := r.refused(t, "endless", "webm", testkit.MediaMime("video/webm", "endless.webm")); err.Error() != "Video is longer than 10800 s" {
		t.Errorf("err = %v", err)
	}
}

func TestMediaOptimizationService_MediaOptimizationService_ConvertingVideos_RefusesAVideoLongerThanThreeHoursBeforeConvertingIt(t *testing.T) {
	r := newRealOpt(t, videoLimits)
	r.make(t, "media/uploads/2026/03/long.mov", "-f", "lavfi", "-i", "color=size=16x16:rate=1/1000", "-t", "10801", "-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", "-f", "mov")
	if err := r.refused(t, "long", "mov", testkit.MediaMOV()); !strings.Contains(err.Error(), "more than 10800 s") {
		t.Errorf("err = %v", err)
	}
}
