package media_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/config"
	"github.com/diegovogel/klog/internal/media"
	"github.com/diegovogel/klog/internal/proc"
	"github.com/diegovogel/klog/internal/testkit"
)

// The scripted converter's programs: none of them exists, the runner
// answers for them.
const (
	ffmpegBin   = "/opt/tools/ffmpeg"
	ffprobeBin  = "/opt/tools/ffprobe"
	heifDecBin  = "/opt/tools/heif-dec"
	heifInfoBin = "/opt/tools/heif-info"
)

// phpVideoDecoders is a literal copy of MediaOptimizationService's
// VIDEO_DECODERS, so a change on either side fails here.
const phpVideoDecoders = "h264,hevc,vp8,vp9,libdav1d,av1,libaom-av1,mpeg4,prores,mjpeg," +
	"aac,aac_fixed,mp3,mp3float,opus,libopus,vorbis,libvorbis,alac,flac,ac3,eac3,mp2,mp2float," +
	"pcm_s16le,pcm_s16be,pcm_s24le,pcm_s24be,pcm_s32le,pcm_f32le,pcm_f32be,pcm_u8"

var testLimits = media.ConvertLimits{ImageMaxDimension: 2048, ImageQuality: 85, VideoMaxDimension: 1080, VideoCRF: 23, VideoPreset: "ultrafast"}

// convFixture is a data folder with media/uploads/2026/03/ and the work
// folder tmp/job/, and a converter over a scripted runner.
type convFixture struct {
	root *os.Root
	dir  string
	run  *testkit.Runner
	conv *media.Converter
}

const workDir = "tmp/job"

func newConvFixture(t *testing.T, engine media.Engine, steps ...testkit.Step) *convFixture {
	t.Helper()
	dir := t.TempDir()
	for _, d := range []string{"media/uploads/2026/03", workDir} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	run := testkit.NewRunner(t, steps...)
	return &convFixture{root: root, dir: dir, run: run, conv: &media.Converter{
		Tools:  media.Tools{FFmpeg: ffmpegBin, FFprobe: ffprobeBin, HeifDec: heifDecBin, HeifInfo: heifInfoBin},
		Run:    run,
		Limits: testLimits, Root: root, DataDir: dir, Engine: engine, AVIF: true, Zscale: true,
	}}
}

func (f *convFixture) abs(rel string) string { return filepath.Join(f.dir, filepath.FromSlash(rel)) }

func (f *convFixture) write(t *testing.T, rel string, b []byte) {
	t.Helper()
	if err := os.WriteFile(f.abs(rel), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f *convFixture) exists(rel string) bool {
	_, err := os.Lstat(f.abs(rel))
	return err == nil
}

// outputPath is where a scripted program writes: its last argument,
// without ffmpeg's file: prefix.
func outputPath(c proc.Cmd) string { return strings.TrimPrefix(c.Args[len(c.Args)-1], "file:") }

// writes is a step body that writes b to the program's output.
func writes(b []byte) func(context.Context, proc.Cmd) (proc.Result, error) {
	return func(_ context.Context, c proc.Cmd) (proc.Result, error) {
		return proc.Result{}, os.WriteFile(outputPath(c), b, 0o644)
	}
}

// pngBytes is a w x h PNG whose left half is left and right half right.
func pngBytes(t *testing.T, w, h int, left, right color.Color) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			c := left
			if x >= w/2 {
				c = right
			}
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

var (
	red  = color.NRGBA{255, 0, 0, 255}
	blue = color.NRGBA{0, 0, 255, 255}
	grey = color.NRGBA{128, 128, 128, 255}
)

// movFile is a small complete QuickTime file.
func movFile() []byte {
	return slices.Concat(media.BoxBytes("ftyp", []byte("qt  "), []byte{0, 0, 2, 0}, []byte("qt  ")),
		media.BoxBytes("moov", make([]byte, 40)), media.BoxBytes("mdat", make([]byte, 200)))
}

// webmFile starts like a WebM.
func webmFile() []byte {
	return append([]byte("\x1a\x45\xdf\xa3\x9f\x42\x86\x81\x01"), make([]byte, 100)...)
}

// mp4File is a converted MP4: moov before mdat unless mdatFirst.
func mp4File(mdatFirst bool) []byte {
	ftyp := media.BoxBytes("ftyp", []byte("isom"), []byte{0, 0, 2, 0}, []byte("isom"))
	moov, mdat := media.BoxBytes("moov", make([]byte, 40)), media.BoxBytes("mdat", make([]byte, 100))
	if mdatFirst {
		return slices.Concat(ftyp, mdat, moov)
	}
	return slices.Concat(ftyp, moov, mdat)
}

func probeArgs(f *convFixture, demuxer, rel string) []string {
	return []string{"-v", "error", "-protocol_whitelist", "file", "-f", demuxer, "-show_streams", "-show_format", "-of", "json", "file:" + f.abs(rel)}
}

func probeStep(f *convFixture, demuxer, rel, json string) testkit.Step {
	return testkit.Step{Path: ffprobeBin, Args: probeArgs(f, demuxer, rel), Result: proc.Result{Stdout: []byte(json)}}
}

// outProbe is ffprobe's answer for a good converted video.
const outProbe = `{"streams":[{"codec_type":"video","codec_name":"h264","pix_fmt":"yuv420p","width":608,"height":1080,"duration":"3.000000"},` +
	`{"codec_type":"audio","codec_name":"aac","channels":2}],"format":{"duration":"3.010000"}}`

// TestVideoArgs_MatchPHP: Converter.Video runs exactly the arguments
// MediaOptimizationService::videoCommand builds (literal copies of the PHP
// list here), with the stream picks, the size and the HDR chain, and
// stores the PHP metadata.
func TestVideoArgs_MatchPHP(t *testing.T) {
	const in, out = "media/uploads/2026/03/clip.mov", workDir + "/out.mp4"
	cases := []struct {
		name    string
		mime    string
		input   []byte
		probe   string
		limits  func(*media.ConvertLimits)
		zscale  bool
		args    func(in, out string) []string
		toneMap bool
	}{{
		name:  "rotated HDR with an undecodable first audio track and 6 channels",
		mime:  "video/quicktime",
		input: movFile(),
		probe: `{"streams":[{"codec_type":"video","codec_name":"hevc","width":1920,"height":1080,"color_transfer":"arib-std-b67",` +
			`"side_data_list":[{"side_data_type":"Display Matrix","rotation":-90}]},` +
			`{"codec_type":"audio","codec_name":"apac","channels":8},{"codec_type":"audio","codec_name":"aac","channels":6}],"format":{"duration":"3.0"}}`,
		zscale: true, toneMap: true,
		args: func(in, out string) []string {
			return []string{"-nostdin", "-hide_banner", "-nostats", "-loglevel", "error", "-timelimit", "3600", "-threads", "2",
				"-codec_whitelist", phpVideoDecoders, "-max_pixels", "35389440",
				"-protocol_whitelist", "file", "-f", "mov", "-i", "file:" + in,
				"-map", "0:v:0", "-map", "0:a:1",
				"-sn", "-dn", "-map_metadata", "-1", "-map_chapters", "-1",
				"-vf", "scale=608:1080:out_range=tv,zscale=t=linear:npl=100,format=gbrpf32le,zscale=p=bt709,tonemap=tonemap=mobius,zscale=t=bt709:m=bt709:r=tv,setsar=1,format=yuv420p",
				"-c:v", "libx264", "-crf", "23", "-preset", "ultrafast", "-threads", "2",
				"-color_primaries", "bt709", "-color_trc", "bt709", "-colorspace", "bt709",
				"-c:a", "aac", "-b:a", "128k", "-ac", "2",
				"-t", "10801", "-movflags", "+faststart", "-f", "mp4", "-y", "file:" + out}
		},
	}, {
		name:  "an odd sized WebM with no audio",
		mime:  "video/webm",
		input: webmFile(),
		probe: `{"streams":[{"codec_type":"video","codec_name":"vp9","width":65,"height":49}],"format":{}}`,
		limits: func(l *media.ConvertLimits) {
			l.VideoCRF, l.VideoPreset = 30, "veryfast"
		},
		args: func(in, out string) []string {
			return []string{"-nostdin", "-hide_banner", "-nostats", "-loglevel", "error", "-timelimit", "3600", "-threads", "2",
				"-codec_whitelist", phpVideoDecoders, "-max_pixels", "35389440",
				"-protocol_whitelist", "file", "-f", "matroska", "-i", "file:" + in,
				"-map", "0:v:0",
				"-sn", "-dn", "-map_metadata", "-1", "-map_chapters", "-1",
				"-vf", "scale=64:48:out_range=tv,setsar=1,format=yuv420p",
				"-c:v", "libx264", "-crf", "30", "-preset", "veryfast", "-threads", "2",
				"-t", "10801", "-movflags", "+faststart", "-f", "mp4", "-y", "file:" + out}
		},
	}, {
		name:  "HDR without zscale is not tone-mapped; stereo is not downmixed",
		mime:  "video/quicktime",
		input: movFile(),
		probe: `{"streams":[{"codec_type":"video","codec_name":"hevc","width":64,"height":48,"color_transfer":"smpte2084"},` +
			`{"codec_type":"audio","codec_name":"opus","channels":2}],"format":{"duration":"1"}}`,
		args: func(in, out string) []string {
			return []string{"-nostdin", "-hide_banner", "-nostats", "-loglevel", "error", "-timelimit", "3600", "-threads", "2",
				"-codec_whitelist", phpVideoDecoders, "-max_pixels", "35389440",
				"-protocol_whitelist", "file", "-f", "mov", "-i", "file:" + in,
				"-map", "0:v:0", "-map", "0:a:0",
				"-sn", "-dn", "-map_metadata", "-1", "-map_chapters", "-1",
				"-vf", "scale=64:48:out_range=tv,setsar=1,format=yuv420p",
				"-c:v", "libx264", "-crf", "23", "-preset", "ultrafast", "-threads", "2",
				"-c:a", "aac", "-b:a", "128k",
				"-t", "10801", "-movflags", "+faststart", "-f", "mp4", "-y", "file:" + out}
		},
	}, {
		// The PHP test "scales to the output size before tone mapping HDR video".
		name:  "the scale comes before the tone mapping",
		mime:  "video/quicktime",
		input: movFile(),
		probe: `{"streams":[{"codec_type":"video","codec_name":"hevc","width":64,"height":48,"color_transfer":"arib-std-b67"}],"format":{"duration":"1"}}`,
		limits: func(l *media.ConvertLimits) {
			l.VideoMaxDimension = 32
		},
		zscale: true, toneMap: true,
		args: func(in, out string) []string {
			return []string{"-nostdin", "-hide_banner", "-nostats", "-loglevel", "error", "-timelimit", "3600", "-threads", "2",
				"-codec_whitelist", phpVideoDecoders, "-max_pixels", "35389440",
				"-protocol_whitelist", "file", "-f", "mov", "-i", "file:" + in,
				"-map", "0:v:0",
				"-sn", "-dn", "-map_metadata", "-1", "-map_chapters", "-1",
				"-vf", "scale=32:24:out_range=tv,zscale=t=linear:npl=100,format=gbrpf32le,zscale=p=bt709,tonemap=tonemap=mobius,zscale=t=bt709:m=bt709:r=tv,setsar=1,format=yuv420p",
				"-c:v", "libx264", "-crf", "23", "-preset", "ultrafast", "-threads", "2",
				"-color_primaries", "bt709", "-color_trc", "bt709", "-colorspace", "bt709",
				"-t", "10801", "-movflags", "+faststart", "-f", "mp4", "-y", "file:" + out}
		},
	}}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newConvFixture(t, media.EngineLibheif)
			f.conv.Zscale = c.zscale
			if c.limits != nil {
				c.limits(&f.conv.Limits)
			}
			demuxer := media.VideoDemuxer(c.mime)
			f.write(t, in, c.input)
			f.run.Expect(
				probeStep(f, demuxer, in, c.probe),
				testkit.Step{Path: ffmpegBin, Args: c.args(f.abs(in), f.abs(out)), Do: writes(mp4File(false))},
				probeStep(f, "mov", out, outProbe),
			)
			res, err := f.conv.Video(context.Background(), in, c.mime, out)
			if err == nil {
				t.Fatal("Video took its arguments in the wrong order")
			}
			res, err = f.conv.Video(context.Background(), in, out, c.mime)
			if err != nil {
				t.Fatal(err)
			}
			if res.Width != 608 || res.Height != 1080 || res.Duration == nil || *res.Duration != 3 || res.ToneMapped != c.toneMap {
				t.Errorf("result %+v", res)
			}
			calls := f.run.Calls()
			for i, call := range calls {
				if !call.Heavy || call.Dir != f.abs(workDir) || call.MaxStderr != 64<<10 {
					t.Errorf("call %d: %+v", i, call)
				}
			}
			if calls[0].Timeout != 60*time.Second || calls[1].Timeout != 600*time.Second || calls[0].MaxStdout != 1<<20 {
				t.Errorf("timeouts %v %v, probe stdout cap %d", calls[0].Timeout, calls[1].Timeout, calls[0].MaxStdout)
			}
			if fi, err := os.Stat(f.abs(out)); err != nil || fi.Mode().Perm() != 0o600 {
				t.Errorf("output: %v %v", fi, err)
			}
		})
	}
}

func TestVideo_FSizeBoundsTheEncode(t *testing.T) {
	const in, out = "media/uploads/2026/03/clip.webm", workDir + "/out.mp4"
	for name, c := range map[string]struct {
		probe string
		want  int64
	}{
		"the container's length":           {`{"streams":[{"codec_type":"video","width":64,"height":48,"duration":"2"}],"format":{"duration":"10.0"}}`, 10*12_500_000 + 16<<20},
		"the stream's, when longer":        {`{"streams":[{"codec_type":"video","width":64,"height":48,"duration":"99"}],"format":{"duration":"10.0"}}`, 99*12_500_000 + 16<<20},
		"the stream's length":              {`{"streams":[{"codec_type":"video","width":64,"height":48,"duration":"2.0"}],"format":{}}`, 2*12_500_000 + 16<<20},
		"no length (a MediaRecorder WebM)": {`{"streams":[{"codec_type":"video","width":64,"height":48}],"format":{}}`, 1 << 30},
	} {
		t.Run(name, func(t *testing.T) {
			f := newConvFixture(t, media.EngineLibheif)
			f.write(t, in, webmFile())
			f.run.Expect(probeStep(f, "matroska", in, c.probe), testkit.Step{Path: ffmpegBin, Do: writes(mp4File(false))}, probeStep(f, "mov", out, outProbe))
			if _, err := f.conv.Video(context.Background(), in, out, "video/webm"); err != nil {
				t.Fatal(err)
			}
			if got := f.run.Calls()[1].FSize; got != c.want {
				t.Errorf("FSize = %d, want %d", got, c.want)
			}
		})
	}
}

// TestVideo_Metadata: the duration is the output stream's, else the
// input's, else nil; a file whose audio cannot be decoded reports its
// codecs, even when the encode then fails.
func TestVideo_Metadata(t *testing.T) {
	const in, out = "media/uploads/2026/03/clip.mov", workDir + "/out.mp4"
	t.Run("the input stream's duration when the output has none", func(t *testing.T) {
		f := newConvFixture(t, media.EngineLibheif)
		f.write(t, in, movFile())
		f.run.Expect(
			probeStep(f, "mov", in, `{"streams":[{"codec_type":"video","width":64,"height":48,"duration":"4.5"}],"format":{}}`),
			testkit.Step{Path: ffmpegBin, Do: writes(mp4File(false))},
			probeStep(f, "mov", out, `{"streams":[{"codec_type":"video","codec_name":"h264","pix_fmt":"yuv420p","width":64,"height":48}],"format":{}}`),
		)
		res, err := f.conv.Video(context.Background(), in, out, "video/quicktime")
		if err != nil || res.Duration == nil || *res.Duration != 4.5 || res.Width != 64 || res.UndecodableAudio != nil {
			t.Fatalf("%+v %v", res, err)
		}
	})
	t.Run("none at all", func(t *testing.T) {
		f := newConvFixture(t, media.EngineLibheif)
		f.write(t, in, movFile())
		f.run.Expect(
			probeStep(f, "mov", in, `{"streams":[{"codec_type":"video","width":64,"height":48}]}`),
			testkit.Step{Path: ffmpegBin, Do: writes(mp4File(false))},
			probeStep(f, "mov", out, `{"streams":[{"codec_type":"video","codec_name":"h264","pix_fmt":"yuv420p","width":64,"height":48}],"format":{}}`),
		)
		res, err := f.conv.Video(context.Background(), in, out, "video/quicktime")
		if err != nil || res.Duration != nil {
			t.Fatalf("%+v %v", res, err)
		}
	})
	t.Run("undecodable audio is reported even when the encode fails", func(t *testing.T) {
		f := newConvFixture(t, media.EngineLibheif)
		f.write(t, in, movFile())
		f.run.Expect(
			probeStep(f, "mov", in, `{"streams":[{"codec_type":"video","width":64,"height":48},{"codec_type":"audio","codec_name":"apac"},{"codec_type":"audio","codec_name":"pcm_mulaw"}]}`),
			testkit.Step{Path: ffmpegBin, Result: proc.Result{ExitCode: 1, Stderr: []byte("Conversion failed!\n")}},
		)
		res, err := f.conv.Video(context.Background(), in, out, "video/quicktime")
		if err == nil || err.Error() != "ffmpeg failed with exit code 1: Conversion failed!" {
			t.Errorf("err = %v", err)
		}
		if !slices.Equal(res.UndecodableAudio, []string{"apac", "pcm_mulaw"}) {
			t.Errorf("UndecodableAudio = %q", res.UndecodableAudio)
		}
		if slices.Contains(f.run.Calls()[1].Args, "0:a:0") {
			t.Error("an undecodable track was mapped")
		}
	})
}

// TestVideo_RefusesBeforeEncode: every refusal the PHP converter makes
// before its encode, and the Go-only ones (D75), run no ffmpeg; those
// before the probe run nothing.
func TestVideo_RefusesBeforeEncode(t *testing.T) {
	const in, out = "media/uploads/2026/03/clip.mov", workDir + "/out.mp4"
	type tc struct {
		mime  string
		in    string
		out   string
		input []byte
		setup func(*testing.T, *convFixture)
		probe *testkit.Step
		want  string
		tool  bool
	}
	cut := movFile()
	cases := map[string]tc{
		"an MP4 is not re-encoded":        {mime: "video/mp4", want: "is not a video type"},
		"ffmpeg missing":                  {setup: func(_ *testing.T, f *convFixture) { f.conv.FFmpeg = "" }, want: "ffmpeg is not installed", tool: true},
		"ffprobe missing":                 {setup: func(_ *testing.T, f *convFixture) { f.conv.FFprobe = "" }, want: "ffprobe is not installed", tool: true},
		"prlimit missing on Linux":        {setup: func(_ *testing.T, f *convFixture) { f.conv.NeedPrlimit = true }, want: "prlimit is not installed", tool: true},
		"an input outside media/":         {in: "tmp/job/clip.mov", want: "is not a file inside media/"},
		"an input with ..":                {in: "media/uploads/../uploads/2026/03/clip.mov", want: "is not a file inside media/"},
		"an output outside tmp/":          {out: "media/uploads/2026/03/clip.mp4", want: "is not inside tmp/"},
		"a missing input":                 {in: "media/uploads/2026/03/gone.mov", want: "no such file"},
		"a folder as input":               {in: "media/uploads/2026/03", want: "is not a regular file"},
		"a WebM row holding a MOV":        {mime: "video/webm", want: "is not a matroska file"},
		"a MOV row holding a WebM":        {input: webmFile(), want: "is not a mov file"},
		"a MOV row holding a HEIC":        {input: media.HEIFFile("heic", [2]uint32{64, 48}), want: "is a HEIF picture, not a video"},
		"a MOV row holding a concat list": {input: []byte("ffconcat version 1.0\nfile victim.mp4\n"), want: "is not a mov file"},
		"a MOV cut short":                 {input: cut[:len(cut)-10], want: "the file is cut short"},
		"no video stream": {probe: &testkit.Step{Result: proc.Result{Stdout: []byte(
			`{"streams":[{"codec_type":"video","disposition":{"attached_pic":1}},{"codec_type":"audio","codec_name":"aac"}]}`)}}, want: "No video stream"},
		"over 8192x4320": {probe: &testkit.Step{Result: proc.Result{Stdout: []byte(
			`{"streams":[{"codec_type":"video","width":8194,"height":4320}]}`)}}, want: "Video is 8194x4320, more than 8192x4320 pixels"},
		"longer than 3 hours by the container": {probe: &testkit.Step{Result: proc.Result{Stdout: []byte(
			`{"streams":[{"codec_type":"video","width":64,"height":48}],"format":{"duration":"10800.600000"}}`)}}, want: "Video is 10801 s long, more than 10800 s"},
		"longer than 3 hours by the stream": {probe: &testkit.Step{Result: proc.Result{Stdout: []byte(
			`{"streams":[{"codec_type":"video","width":64,"height":48,"duration":"10802"}],"format":{"duration":"5"}}`)}}, want: "Video is 10802 s long, more than 10800 s"},
		"ffprobe fails": {probe: &testkit.Step{Result: proc.Result{ExitCode: 1, Stderr: []byte("Invalid data found when processing input")}},
			want: "ffprobe failed with exit code 1: Invalid data found when processing input"},
		"ffprobe prints no JSON":  {probe: &testkit.Step{Result: proc.Result{Stdout: []byte("nope")}}, want: "ffprobe printed no JSON"},
		"ffprobe prints too much": {probe: &testkit.Step{Result: proc.Result{Stdout: []byte("{}"), Truncated: true}}, want: "ffprobe printed more than"},
		"ffprobe times out": {probe: &testkit.Step{Err: fmt.Errorf("proc: ffprobe timed out after 1m0s: %w", context.DeadlineExceeded)},
			want: "ffprobe: proc: ffprobe timed out"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := newConvFixture(t, media.EngineLibheif)
			if c.mime == "" {
				c.mime = "video/quicktime"
			}
			if c.in == "" {
				c.in = in
			}
			if c.out == "" {
				c.out = out
			}
			if c.input == nil {
				c.input = movFile()
			}
			f.write(t, in, c.input)
			if c.setup != nil {
				c.setup(t, f)
			}
			if c.probe != nil {
				c.probe.Path = ffprobeBin
				f.run.Expect(*c.probe)
			}
			_, err := f.conv.Video(context.Background(), c.in, c.out, c.mime)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
			if errors.Is(err, media.ErrToolMissing) != c.tool {
				t.Errorf("ErrToolMissing: %v", errors.Is(err, media.ErrToolMissing))
			}
			if c.tool && err.Error() != c.want && !strings.HasPrefix(err.Error(), c.want) {
				t.Errorf("last_error %q", err)
			}
			if c.probe == nil && len(f.run.Calls()) != 0 {
				t.Errorf("ran %d programs", len(f.run.Calls()))
			}
			if f.exists(out) {
				t.Error("an output was written")
			}
		})
	}
}

func TestVideo_SymlinkAndDotDotRefused(t *testing.T) {
	const out = workDir + "/out.mp4"
	f := newConvFixture(t, media.EngineLibheif)
	outside := filepath.Join(t.TempDir(), "victim.mov")
	if err := os.WriteFile(outside, movFile(), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, f.abs("media/uploads/2026/03/link.mov")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(outside), f.abs("media/uploads/elsewhere")); err != nil {
		t.Fatal(err)
	}
	// Relative links inside the data folder, which os.Root follows.
	f.write(t, workDir+"/inside.mov", movFile())
	if err := os.Symlink("../../../../tmp/job/inside.mov", f.abs("media/uploads/2026/03/rel.mov")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../tmp", f.abs("media/uploads/reltmp")); err != nil {
		t.Fatal(err)
	}
	for in, want := range map[string]string{
		"media/uploads/2026/03/link.mov":          "",
		"media/uploads/elsewhere/victim.mov":      "",
		"media/../media/uploads/2026/03/link.mov": "",
		"/etc/passwd":                         "",
		"media/uploads/2026/03/rel.mov":       "media/uploads/2026/03/rel.mov is not a regular file",
		"media/uploads/reltmp/job/inside.mov": "media/uploads/reltmp is not a folder",
	} {
		_, err := f.conv.Video(context.Background(), in, out, "video/quicktime")
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", in, err, want)
		}
	}
	if len(f.run.Calls()) != 0 {
		t.Errorf("ran %d programs", len(f.run.Calls()))
	}
}

// TestVideo_FileEndedPrematurelyRefuses: a cut WebM converts with exit 0
// into a shorter video; FFmpeg says so only on stderr.
func TestVideo_FileEndedPrematurelyRefuses(t *testing.T) {
	const in, out = "media/uploads/2026/03/cut.webm", workDir + "/out.mp4"
	f := newConvFixture(t, media.EngineLibheif)
	f.write(t, in, webmFile())
	f.run.Expect(
		probeStep(f, "matroska", in, `{"streams":[{"codec_type":"video","width":64,"height":48}]}`),
		testkit.Step{Path: ffmpegBin, Do: func(ctx context.Context, c proc.Cmd) (proc.Result, error) {
			if _, err := writes(mp4File(false))(ctx, c); err != nil {
				return proc.Result{}, err
			}
			return proc.Result{Stderr: []byte("[matroska,webm @ 0x1] File ended prematurely\n")}, nil
		}},
	)
	_, err := f.conv.Video(context.Background(), in, out, "video/webm")
	if err == nil || err.Error() != "The video file ended prematurely: [matroska,webm @ 0x1] File ended prematurely" {
		t.Fatalf("err = %v", err)
	}
	if f.exists(out) {
		t.Error("the output was kept")
	}
}

// TestVideo_OutputChecks: the converter's checks of its own output (D75)
// and PHP's length check after the encode remove the output.
func TestVideo_OutputChecks(t *testing.T) {
	const in, out = "media/uploads/2026/03/clip.mov", workDir + "/out.mp4"
	good := `{"codec_type":"video","codec_name":"h264","pix_fmt":"yuv420p","width":64,"height":48}`
	for name, c := range map[string]struct {
		probe string
		file  []byte
		want  string
	}{
		"not h264":            {`{"streams":[{"codec_type":"video","codec_name":"hevc","pix_fmt":"yuv420p"}]}`, mp4File(false), `the converted video is "hevc" in "yuv420p", not h264 in yuv420p`},
		"not yuv420p":         {`{"streams":[{"codec_type":"video","codec_name":"h264","pix_fmt":"yuvj420p"}]}`, mp4File(false), `the converted video is "h264" in "yuvj420p"`},
		"no video":            {`{"streams":[]}`, mp4File(false), `the converted video is "" in ""`},
		"mdat before moov":    {`{"streams":[` + good + `]}`, mp4File(true), "the converted video's index does not come first"},
		"longer than 3 hours": {`{"streams":[` + good + `],"format":{"duration":"10800.5"}}`, mp4File(false), "Video is longer than 10800 s"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newConvFixture(t, media.EngineLibheif)
			f.write(t, in, movFile())
			f.run.Expect(
				probeStep(f, "mov", in, `{"streams":[{"codec_type":"video","width":64,"height":48}]}`),
				testkit.Step{Path: ffmpegBin, Do: writes(c.file)},
				probeStep(f, "mov", out, c.probe),
			)
			_, err := f.conv.Video(context.Background(), in, out, "video/quicktime")
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
			if f.exists(out) {
				t.Error("the output was kept")
			}
		})
	}
}

// TestVideo_ProgramFailures: a killed, timed out or signalled ffmpeg is an
// error that names it and the limit it hit.
func TestVideo_ProgramFailures(t *testing.T) {
	const in, out = "media/uploads/2026/03/clip.mov", workDir + "/out.mp4"
	for name, c := range map[string]struct {
		step testkit.Step
		want string
	}{
		"SIGXFSZ names the limit": {testkit.Step{Result: proc.Result{ExitCode: -1, Signal: syscall.SIGXFSZ}},
			fmt.Sprintf("ffmpeg wrote more than its output size limit of %d bytes", 1*12_500_000+16<<20)},
		"another signal": {testkit.Step{Result: proc.Result{ExitCode: -1, Signal: syscall.SIGSEGV, Stderr: []byte("boom")}},
			fmt.Sprintf("ffmpeg was ended by signal %d (segmentation fault): boom", int(syscall.SIGSEGV))},
		"SIGKILL": {testkit.Step{Result: proc.Result{ExitCode: -1, Signal: syscall.SIGKILL}},
			"ffmpeg was ended by signal 9 (killed): (no error output)"},
		"no stderr":        {testkit.Step{Result: proc.Result{ExitCode: 69}}, "ffmpeg failed with exit code 69: (no error output)"},
		"a timeout":        {testkit.Step{Err: fmt.Errorf("proc: x timed out after 10m0s: %w", context.DeadlineExceeded)}, "ffmpeg: proc: x timed out after 10m0s"},
		"the output after": {testkit.Step{Do: writes(mp4File(false))}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			f := newConvFixture(t, media.EngineLibheif)
			f.write(t, in, movFile())
			c.step.Path = ffmpegBin
			if c.want != "" && c.step.Do == nil {
				// The failed program leaves a partial output behind.
				result, stepErr := c.step.Result, c.step.Err
				c.step.Do = func(ctx context.Context, cmd proc.Cmd) (proc.Result, error) {
					_, _ = writes([]byte("partial"))(ctx, cmd)
					return result, stepErr
				}
			}
			f.run.Expect(probeStep(f, "mov", in, `{"streams":[{"codec_type":"video","width":64,"height":48}],"format":{"duration":"1"}}`), c.step)
			if c.want == "" {
				f.run.Expect(probeStep(f, "mov", out, outProbe))
			}
			_, err := f.conv.Video(context.Background(), in, out, "video/quicktime")
			if c.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.HasPrefix(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
			if f.exists(out) {
				t.Error("the partial output was left")
			}
		})
	}
	t.Run("the output probe fails", func(t *testing.T) {
		f := newConvFixture(t, media.EngineLibheif)
		f.write(t, in, movFile())
		f.run.Expect(probeStep(f, "mov", in, `{"streams":[{"codec_type":"video","width":64,"height":48}],"format":{"duration":"1"}}`),
			testkit.Step{Path: ffmpegBin, Do: writes(mp4File(false))},
			testkit.Step{Path: ffprobeBin, Result: proc.Result{ExitCode: 1, Stderr: []byte("moov atom not found")}})
		if _, err := f.conv.Video(context.Background(), in, out, "video/quicktime"); err == nil || f.exists(out) {
			t.Errorf("err = %v, output left: %v", err, f.exists(out))
		}
	})
}

// heicIn writes a HEIC with one 64x48 picture and returns its path.
func heicIn(t *testing.T, f *convFixture, brand string) string {
	in := "media/uploads/2026/03/photo.heic"
	f.write(t, in, media.HEIFFile(brand, [2]uint32{64, 48}))
	return in
}

// fsize64x48 is the output bound of every image program for a 64x48
// picture: 16-bit RGBA plus 1 MiB.
const fsize64x48 = 64*48*8 + 1<<20

func scaleFilter(m int) string {
	return fmt.Sprintf("scale=w='min(%d,iw)':h='min(%d,ih)':force_original_aspect_ratio=decrease:flags=area,format=rgba", m, m)
}

func pngInput(f *convFixture, decoders, demuxer, in string) []string {
	return []string{"-nostdin", "-hide_banner", "-nostats", "-loglevel", "error", "-timelimit", "3600", "-threads", "2",
		"-codec_whitelist", decoders, "-max_pixels", "100000000", "-protocol_whitelist", "file", "-f", demuxer, "-i", "file:" + f.abs(in)}
}

func pngOutput(f *convFixture, out string) []string {
	return []string{"-frames:v", "1", "-map_metadata", "-1", "-c:v", "png", "-f", "image2", "-update", "1", "-y", "file:" + f.abs(out)}
}

// libheifSteps are a working libheif conversion of a one-picture file.
func libheifSteps(t *testing.T, f *convFixture, in string, decoded []byte) []testkit.Step {
	return []testkit.Step{
		{Path: heifInfoBin, Args: []string{f.abs(in)}, Result: proc.Result{Stdout: []byte("MIME type: image/heic\n\nimage: 64x48 (id=1), primary\n  colorspace: YCbCr, 4:2:0\n")}},
		{Path: heifDecBin, Args: []string{"--quiet", "--png-compression-level", "0", f.abs(in), f.abs(workDir + "/d.png")}, Do: writes(decoded)},
		{Path: ffmpegBin, Args: slices.Concat(pngInput(f, "png", "png_pipe", workDir+"/d.png"), []string{"-vf", scaleFilter(2048)}, pngOutput(f, workDir+"/s.png")),
			Do: writes(pngBytes(t, 64, 48, red, blue))},
	}
}

func decodeJPEG(t *testing.T, path string) image.Image {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	img, err := jpeg.Decode(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	return img
}

// workFiles lists what is left in the work folder.
func workFiles(t *testing.T, f *convFixture) []string {
	t.Helper()
	entries, err := os.ReadDir(f.abs(workDir))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestImage_Libheif(t *testing.T) {
	const out = workDir + "/out.jpg"
	f := newConvFixture(t, media.EngineLibheif)
	in := heicIn(t, f, "heic")
	f.run.Expect(libheifSteps(t, f, in, pngBytes(t, 64, 48, red, red))...)
	res, err := f.conv.Image(context.Background(), in, out)
	if err != nil {
		t.Fatal(err)
	}
	if res.Width != 64 || res.Height != 48 || res.Size <= 0 {
		t.Errorf("result %+v", res)
	}
	img := decodeJPEG(t, f.abs(out))
	if b := img.Bounds(); b.Dx() != 64 || b.Dy() != 48 {
		t.Errorf("JPEG is %v", b)
	}
	if fi, err := os.Stat(f.abs(out)); err != nil || fi.Mode().Perm() != 0o600 || fi.Size() != res.Size {
		t.Errorf("output: %v %v", fi, err)
	}
	if got := workFiles(t, f); !slices.Equal(got, []string{"out.jpg"}) {
		t.Errorf("work folder holds %q", got)
	}
	for i, c := range f.run.Calls() {
		if !c.Heavy || c.FSize == 0 || c.Timeout != 600*time.Second || c.Dir != f.abs(workDir) {
			t.Errorf("call %d: %+v", i, c)
		}
	}
	if c := f.run.Calls()[1]; c.FSize != fsize64x48 {
		t.Errorf("heif-dec FSize %d, want %d", c.FSize, fsize64x48)
	}
}

func TestImage_LibheifLegacyHeifDec(t *testing.T) {
	const out = workDir + "/out.jpg"
	f := newConvFixture(t, media.EngineLibheif)
	f.conv.HeifDecLegacy = true
	in := heicIn(t, f, "heic")
	steps := libheifSteps(t, f, in, pngBytes(t, 64, 48, red, red))
	steps[1].Args = []string{f.abs(in), f.abs(workDir + "/d.png")}
	f.run.Expect(steps...)
	if _, err := f.conv.Image(context.Background(), in, out); err != nil {
		t.Fatal(err)
	}
}

// TestImage_PrimaryOfSeveral: heif-dec writes every top-level picture of a
// file holding several, numbered in heif-info's order; the primary's is
// converted (D29).
func TestImage_PrimaryOfSeveral(t *testing.T) {
	const out = workDir + "/out.jpg"
	f := newConvFixture(t, media.EngineLibheif)
	in := heicIn(t, f, "heic")
	f.run.Expect(
		testkit.Step{Path: heifInfoBin, Result: proc.Result{Stdout: []byte("image: 64x48 (id=1)\nimage: 64x48 (id=2), primary\n")}},
		testkit.Step{Path: heifDecBin, Do: func(_ context.Context, c proc.Cmd) (proc.Result, error) {
			for i, col := range []color.Color{red, blue} {
				if err := os.WriteFile(f.abs(fmt.Sprintf("%s/d-%d.png", workDir, i+1)), pngBytes(t, 64, 48, col, col), 0o644); err != nil {
					return proc.Result{}, err
				}
			}
			return proc.Result{}, nil
		}},
		testkit.Step{Path: ffmpegBin, Args: slices.Concat(pngInput(f, "png", "png_pipe", workDir+"/d-2.png"), []string{"-vf", scaleFilter(2048)}, pngOutput(f, workDir+"/s.png")),
			Do: writes(pngBytes(t, 64, 48, blue, blue))},
	)
	if _, err := f.conv.Image(context.Background(), in, out); err != nil {
		t.Fatal(err)
	}
	if got := workFiles(t, f); !slices.Equal(got, []string{"out.jpg"}) {
		t.Errorf("work folder holds %q", got)
	}
}

func TestImage_HeifWarningRefuses(t *testing.T) {
	f := newConvFixture(t, media.EngineLibheif)
	in := heicIn(t, f, "heic")
	steps := libheifSteps(t, f, in, pngBytes(t, 64, 48, red, red))
	steps[1].Do = func(ctx context.Context, c proc.Cmd) (proc.Result, error) {
		if _, err := writes(pngBytes(t, 64, 48, grey, grey))(ctx, c); err != nil {
			return proc.Result{}, err
		}
		return proc.Result{Stderr: []byte("Warning: Unspecified: tile 3 could not be decoded\n")}, nil
	}
	f.run.Expect(steps[:2]...)
	_, err := f.conv.Image(context.Background(), in, workDir+"/out.jpg")
	if err == nil || !strings.Contains(err.Error(), "Warning: Unspecified: tile 3 could not be decoded") {
		t.Fatalf("err = %v", err)
	}
	if got := workFiles(t, f); len(got) != 0 {
		t.Errorf("work folder holds %q", got)
	}
}

// TestImage_FSizeSignalNamesLimit: a program ended by SIGXFSZ, or one that
// wrote past the bound where prlimit does not enforce it (macOS), fails
// the conversion with an error naming the limit.
func TestImage_FSizeSignalNamesLimit(t *testing.T) {
	want := fmt.Sprintf("heif-dec wrote more than its output size limit of %d bytes", fsize64x48)
	t.Run("SIGXFSZ", func(t *testing.T) {
		f := newConvFixture(t, media.EngineLibheif)
		in := heicIn(t, f, "heic")
		steps := libheifSteps(t, f, in, nil)
		steps[1].Do, steps[1].Result = nil, proc.Result{ExitCode: -1, Signal: syscall.SIGXFSZ}
		f.run.Expect(steps[:2]...)
		if _, err := f.conv.Image(context.Background(), in, workDir+"/out.jpg"); err == nil || err.Error() != want {
			t.Fatalf("err = %v, want %q", err, want)
		}
	})
	t.Run("checked after the run", func(t *testing.T) {
		f := newConvFixture(t, media.EngineLibheif)
		in := heicIn(t, f, "heic")
		steps := libheifSteps(t, f, in, make([]byte, fsize64x48+1))
		f.run.Expect(steps[:2]...)
		if _, err := f.conv.Image(context.Background(), in, workDir+"/out.jpg"); err == nil || err.Error() != want {
			t.Fatalf("err = %v, want %q", err, want)
		}
		if got := workFiles(t, f); len(got) != 0 {
			t.Errorf("work folder holds %q", got)
		}
	})
}

// TestImage_HugePNGRefusedBeforeDecode: a scaled PNG whose header claims
// 70000x1 is refused from its header, so a misbehaving program cannot make
// Go allocate a huge picture.
func TestImage_HugePNGRefusedBeforeDecode(t *testing.T) {
	f := newConvFixture(t, media.EngineLibheif)
	in := heicIn(t, f, "heic")
	full := pngBytes(t, 1, 1, red, red)
	header := slices.Clone(full[:33]) // signature and IHDR, then nothing
	header[16], header[17], header[18], header[19] = 0, 1, 0x11, 0x70
	binary.BigEndian.PutUint32(header[29:], crc32.ChecksumIEEE(header[12:29]))
	steps := libheifSteps(t, f, in, pngBytes(t, 64, 48, red, red))
	steps[2].Do = writes(header)
	f.run.Expect(steps...)
	_, err := f.conv.Image(context.Background(), in, workDir+"/out.jpg")
	if err == nil || !strings.Contains(err.Error(), "the scaled picture is 70000x1, outside 1 to 2048") {
		t.Fatalf("err = %v", err)
	}
	if f.exists(workDir + "/out.jpg") {
		t.Error("a JPEG was written")
	}
	for name, b := range map[string][]byte{"not a PNG": []byte("GIF89a"), "a cut PNG": full[:len(full)-20]} {
		f := newConvFixture(t, media.EngineLibheif)
		in := heicIn(t, f, "heic")
		steps := libheifSteps(t, f, in, pngBytes(t, 64, 48, red, red))
		steps[2].Do = writes(b)
		f.run.Expect(steps...)
		if _, err := f.conv.Image(context.Background(), in, workDir+"/out.jpg"); err == nil || !strings.Contains(err.Error(), "the scaled picture") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

// TestImage_PNGAlphaKeepsStoredColourEndToEnd: a transparent white pixel
// in the scaled PNG is white in the JPEG.
func TestImage_PNGAlphaKeepsStoredColourEndToEnd(t *testing.T) {
	f := newConvFixture(t, media.EngineLibheif)
	in := heicIn(t, f, "heic")
	steps := libheifSteps(t, f, in, pngBytes(t, 64, 48, red, red))
	steps[2].Do = writes(pngBytes(t, 64, 48, color.NRGBA{255, 255, 255, 0}, color.NRGBA{255, 255, 255, 0}))
	f.run.Expect(steps...)
	if _, err := f.conv.Image(context.Background(), in, workDir+"/out.jpg"); err != nil {
		t.Fatal(err)
	}
	r, g, b, _ := decodeJPEG(t, f.abs(workDir+"/out.jpg")).At(32, 24).RGBA()
	if r>>8 < 250 || g>>8 < 250 || b>>8 < 250 {
		t.Errorf("transparent white became %d,%d,%d", r>>8, g>>8, b>>8)
	}
}

// TestImage_RefusesBeforeAnyProgram: what is not a HEIF picture of at most
// 100 MP whose boxes fit the file, and any path a program must not be
// given, is refused before any program runs.
func TestImage_RefusesBeforeAnyProgram(t *testing.T) {
	cut := media.HEIFFile("heic", [2]uint32{64, 48})
	jpegBytes := func() []byte {
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 4, 4)), nil); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}()
	// probe.heic with its grid's output size (in idat, at 0x1fe) raised to
	// 12288x12288 while its ispe still says 1024x512: libheif 1.17 decodes
	// all 151 MP, and its heif-info prints 1024x512.
	bigGrid, err := os.ReadFile("probe.heic")
	if err != nil {
		t.Fatal(err)
	}
	binary.BigEndian.PutUint32(bigGrid[0x1fe:], 0x30003000)
	ppm := []byte("P6\n60000 60000\n255\n")
	cases := map[string]struct {
		input []byte
		in    string
		out   string
		setup func(*convFixture)
		want  string
		tool  bool
	}{
		"a grid larger than its ispe": {input: bigGrid, want: "the picture is 12288x12288, more than 100 megapixels"},
		"a PPM named .heic":           {input: ppm, want: "is not a HEIF or AVIF picture"},
		"an HLS playlist named .heic": {input: []byte("#EXTM3U\n#EXTINF:1,\nfile:///etc/passwd\n"), want: "is not a HEIF or AVIF picture"},
		"an SVG named .heic":          {input: []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="4" height="4"><rect width="4" height="4" fill="red"/></svg>`), want: "is not a HEIF or AVIF picture"},
		"an MVG named .heic":          {input: []byte("push graphic-context\nviewbox 0 0 4 4\nimage over 0,0 4,4 '/etc/passwd'\npop graphic-context\n"), want: "is not a HEIF or AVIF picture"},
		"a JPEG named .heic":          {input: jpegBytes, want: "is not a HEIF or AVIF picture"},
		"a MOV named .heic":           {input: movFile(), want: "is not a HEIF or AVIF picture"},
		"a 60000x60000 picture":       {input: media.HEIFFile("heic", [2]uint32{60000, 60000}), want: "the picture is 60000x60000, more than 100 megapixels"},
		"a 10001x10000 tile":          {input: media.HEIFFile("heic", [2]uint32{64, 48}, [2]uint32{10001, 10000}), want: "more than 100 megapixels"},
		"an overrunning box":          {input: cut[:len(cut)-2], want: "the file is cut short"},
		"no picture size":             {input: media.HEIFFile("heic"), want: "no picture size"},
		"no engine":                   {setup: func(f *convFixture) { f.conv.Engine = media.EngineNone }, want: "no HEIC decoder (heif-dec with the libde265 plugin, or FFmpeg 8.1+)", tool: true},
		"no AVIF decoder":             {input: media.HEIFFile("avif", [2]uint32{64, 48}), setup: func(f *convFixture) { f.conv.AVIF = false }, want: "no AVIF decoder (libheif-plugin-dav1d)", tool: true},
		"ffmpeg missing":              {setup: func(f *convFixture) { f.conv.FFmpeg = "" }, want: "ffmpeg is not installed", tool: true},
		"a dot-dot path":              {in: "media/uploads/2026/../2026/03/photo.heic", want: "is not a file inside media/"},
		"an absolute path":            {in: "/etc/passwd", want: "is not a file inside media/"},
		"an output in media/":         {out: "media/uploads/2026/03/photo.jpg", want: "is not inside tmp/"},
		"an output folder":            {out: workDir, want: "is not a regular file"},
		"a missing work folder":       {out: "tmp/gone/out.jpg", want: "no such file"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := newConvFixture(t, media.EngineLibheif)
			in := "media/uploads/2026/03/photo.heic"
			if c.input == nil {
				c.input = media.HEIFFile("heic", [2]uint32{64, 48})
			}
			f.write(t, in, c.input)
			if c.in != "" {
				in = c.in
			}
			out := workDir + "/out.jpg"
			if c.out != "" {
				out = c.out
			}
			if c.out == workDir {
				if err := os.Mkdir(f.abs(workDir+"/sub"), 0o700); err != nil {
					t.Fatal(err)
				}
				out = workDir + "/sub"
			}
			if c.setup != nil {
				c.setup(f)
			}
			_, err := f.conv.Image(context.Background(), in, out)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
			if errors.Is(err, media.ErrToolMissing) != c.tool {
				t.Errorf("ErrToolMissing: %v", errors.Is(err, media.ErrToolMissing))
			}
			if c.tool && err.Error() != c.want {
				t.Errorf("last_error %q, want %q", err, c.want)
			}
			if n := len(f.run.Calls()); n != 0 {
				t.Errorf("ran %d programs", n)
			}
		})
	}
}

func TestImage_SymlinkInputRefused(t *testing.T) {
	f := newConvFixture(t, media.EngineLibheif)
	outside := filepath.Join(t.TempDir(), "secret.heic")
	if err := os.WriteFile(outside, media.HEIFFile("heic", [2]uint32{64, 48}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, f.abs("media/uploads/2026/03/link.heic")); err != nil {
		t.Fatal(err)
	}
	// A symlink inside the data folder is refused too: programs get
	// absolute paths and would follow it.
	f.write(t, "tmp/job/inside.heic", media.HEIFFile("heic", [2]uint32{64, 48}))
	if err := os.Symlink(f.abs("tmp/job/inside.heic"), f.abs("media/uploads/2026/03/inside.heic")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(f.abs("tmp"), f.abs("media/uploads/tmp")); err != nil {
		t.Fatal(err)
	}
	// Relative links that stay inside the data folder: os.Root follows
	// them, so only the converter's own checks refuse them.
	if err := os.Symlink("../../../../tmp/job/inside.heic", f.abs("media/uploads/2026/03/rel.heic")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../tmp", f.abs("media/uploads/reltmp")); err != nil {
		t.Fatal(err)
	}
	for in, want := range map[string]string{
		"media/uploads/2026/03/link.heic":      "",
		"media/uploads/2026/03/inside.heic":    "",
		"media/uploads/tmp/job/inside.heic":    "",
		"media/uploads/2026/03/rel.heic":       "media/uploads/2026/03/rel.heic is not a regular file",
		"media/uploads/reltmp/job/inside.heic": "media/uploads/reltmp is not a folder",
	} {
		_, err := f.conv.Image(context.Background(), in, workDir+"/out.jpg")
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", in, err, want)
		}
	}
	if n := len(f.run.Calls()); n != 0 {
		t.Errorf("ran %d programs", n)
	}
}

// TestImage_SymlinkOutputRefused: the output and its folder are real too,
// or a program would write through a link into media/.
func TestImage_SymlinkOutputRefused(t *testing.T) {
	f := newConvFixture(t, media.EngineLibheif)
	in := heicIn(t, f, "heic")
	f.write(t, "media/uploads/2026/03/victim.jpg", []byte("kept"))
	if err := os.Symlink("../../media/uploads/2026/03/victim.jpg", f.abs(workDir+"/out.jpg")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("job", f.abs("tmp/link")); err != nil {
		t.Fatal(err)
	}
	for out, want := range map[string]string{
		workDir + "/out.jpg": "exists and is not a regular file",
		"tmp/link/new.jpg":   "tmp/link is not a folder",
	} {
		_, err := f.conv.Image(context.Background(), in, out)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", out, err, want)
		}
	}
	if n := len(f.run.Calls()); n != 0 {
		t.Errorf("ran %d programs", n)
	}
	if b, _ := os.ReadFile(f.abs("media/uploads/2026/03/victim.jpg")); string(b) != "kept" {
		t.Errorf("the link's target changed: %q", b)
	}
}

func TestImage_DotDotPathRefused(t *testing.T) {
	f := newConvFixture(t, media.EngineLibheif)
	f.write(t, "tmp/job/photo.heic", media.HEIFFile("heic", [2]uint32{64, 48}))
	for _, in := range []string{"media/../tmp/job/photo.heic", "media/uploads/../../tmp/job/photo.heic", "../photo.heic", "media/./uploads/x.heic", "media\\uploads\\x.heic", "media/uploads/x.heic\x00"} {
		if _, err := f.conv.Image(context.Background(), in, workDir+"/out.jpg"); err == nil || !strings.Contains(err.Error(), "is not a file inside media/") {
			t.Errorf("%q: %v", in, err)
		}
	}
	if n := len(f.run.Calls()); n != 0 {
		t.Errorf("ran %d programs", n)
	}
}

func TestImage_LibheifFailures(t *testing.T) {
	cases := map[string]struct {
		info  proc.Result
		dec   *proc.Result
		decDo func(context.Context, proc.Cmd) (proc.Result, error)
		want  string
	}{
		"heif-info fails":         {info: proc.Result{ExitCode: 1, Stderr: []byte("Could not decode image")}, want: "heif-info failed with exit code 1: Could not decode image"},
		"no primary":              {info: proc.Result{Stdout: []byte("image: 64x48 (id=1)\n")}, want: "heif-info found no primary picture"},
		"a huge primary":          {info: proc.Result{Stdout: []byte("image: 20000x10000 (id=1), primary\n")}, want: "the primary picture is 20000x10000, more than 100 megapixels"},
		"heif-info prints a book": {info: proc.Result{Truncated: true}, want: "heif-info printed more than"},
		"heif-dec fails":          {info: proc.Result{Stdout: []byte("image: 64x48 (id=1), primary\n")}, dec: &proc.Result{ExitCode: 1, Stderr: []byte("Unsupported codec")}, want: "heif-dec failed with exit code 1: Unsupported codec"},
		"heif-dec writes nothing": {info: proc.Result{Stdout: []byte("image: 64x48 (id=1), primary\n")}, dec: &proc.Result{}, want: "heif-dec wrote no picture"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := newConvFixture(t, media.EngineLibheif)
			in := heicIn(t, f, "heic")
			f.run.Expect(testkit.Step{Path: heifInfoBin, Result: c.info})
			if c.dec != nil {
				f.run.Expect(testkit.Step{Path: heifDecBin, Result: *c.dec})
			}
			_, err := f.conv.Image(context.Background(), in, workDir+"/out.jpg")
			if err == nil || err.Error() != c.want && !strings.HasPrefix(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
		})
	}
}

// TestImage_AVIFSequenceFallsBack: libheif before 1.19 cannot read an
// animated AVIF (brand avis); FFmpeg converts its first frame.
func TestImage_AVIFSequenceFallsBack(t *testing.T) {
	for name, fail := range map[string][]testkit.Step{
		"heif-info fails":    {{Path: heifInfoBin, Result: proc.Result{ExitCode: 1}}},
		"no primary picture": {{Path: heifInfoBin, Result: proc.Result{Stdout: []byte("no images\n")}}},
		"heif-dec fails": {
			{Path: heifInfoBin, Result: proc.Result{Stdout: []byte("image: 64x48 (id=1), primary\n")}},
			{Path: heifDecBin, Result: proc.Result{ExitCode: 1}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newConvFixture(t, media.EngineLibheif)
			in := "media/uploads/2026/03/anim.avif"
			f.write(t, in, media.HEIFFile("avis", [2]uint32{64, 48}))
			f.run.Expect(fail...)
			f.run.Expect(testkit.Step{Path: ffmpegBin,
				Args: slices.Concat(pngInput(f, "hevc,libdav1d,av1,libaom-av1,png", "mov", in), []string{"-map", "0:v:0", "-xerror", "-vf", scaleFilter(2048)}, pngOutput(f, workDir+"/s.png")),
				Do:   writes(pngBytes(t, 64, 48, red, blue))})
			if _, err := f.conv.Image(context.Background(), in, workDir+"/out.jpg"); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// groupsProbe is ffprobe's answer for a 1024x512 grid of two tiles plus a
// thumbnail.
const groupsProbe = `{"streams":[{"codec_type":"video","width":512,"height":512},{"codec_type":"video","width":512,"height":512},` +
	`{"codec_type":"video","width":160,"height":80}],` +
	`"stream_groups":[{"type":"Tile Grid","disposition":{"default":1},"components":[{"width":1024,"height":512}]}]}`

func TestImage_FFmpegEngine(t *testing.T) {
	const out = workDir + "/out.jpg"
	f := newConvFixture(t, media.EngineFFmpeg)
	in := heicIn(t, f, "heic")
	f.run.Expect(
		testkit.Step{Path: ffprobeBin, Args: []string{"-v", "error", "-protocol_whitelist", "file", "-f", "mov", "-show_streams", "-show_format", "-show_stream_groups", "-of", "json", "file:" + f.abs(in)},
			Result: proc.Result{Stdout: []byte(groupsProbe)}},
		testkit.Step{Path: ffmpegBin,
			Args: slices.Concat(pngInput(f, "hevc,libdav1d,av1,libaom-av1,png", "mov", in),
				[]string{"-xerror", "-abort_on", "empty_output_stream", "-filter_complex", "[0:g:0]" + scaleFilter(2048) + "[out]", "-map", "[out]"},
				pngOutput(f, workDir+"/s.png")),
			Do: writes(pngBytes(t, 1024, 512, red, blue))},
	)
	res, err := f.conv.Image(context.Background(), in, out)
	if err != nil || res.Width != 1024 || res.Height != 512 {
		t.Fatalf("%+v %v", res, err)
	}
	img := decodeJPEG(t, f.abs(out))
	if r, _, b, _ := img.At(256, 256).RGBA(); r>>8 < 200 || b>>8 > 55 {
		t.Errorf("left is %d,_,%d", r>>8, b>>8)
	}
}

func TestImage_FFmpegEnginePicture(t *testing.T) {
	for name, c := range map[string]struct {
		probe, label, want string
	}{
		"the default stream":         {`{"streams":[{"codec_type":"audio"},{"codec_type":"video","width":64,"height":48},{"codec_type":"video","width":64,"height":48,"disposition":{"default":1}}]}`, "[0:v:1]", ""},
		"the first stream":           {`{"streams":[{"codec_type":"video","width":64,"height":48},{"codec_type":"video","width":32,"height":24}]}`, "[0:v:0]", ""},
		"a grid that is not default": {`{"streams":[{"codec_type":"video","width":64,"height":48}],"stream_groups":[{"type":"Tile Grid","components":[{"width":1,"height":1}]}]}`, "[0:v:0]", ""},
		"no picture":                 {`{"streams":[{"codec_type":"audio"}]}`, "", "ffprobe found no picture"},
		"a huge grid":                {`{"stream_groups":[{"type":"Tile Grid","disposition":{"default":1},"components":[{"width":20000,"height":10000}]}]}`, "", "the primary picture is 20000x10000"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newConvFixture(t, media.EngineFFmpeg)
			in := heicIn(t, f, "heic")
			f.run.Expect(testkit.Step{Path: ffprobeBin, Result: proc.Result{Stdout: []byte(c.probe)}})
			if c.label != "" {
				f.run.Expect(testkit.Step{Path: ffmpegBin, Do: func(ctx context.Context, cmd proc.Cmd) (proc.Result, error) {
					if !slices.Contains(cmd.Args, c.label+scaleFilter(2048)+"[out]") {
						t.Errorf("args %q lack label %s", cmd.Args, c.label)
					}
					return writes(pngBytes(t, 64, 48, red, red))(ctx, cmd)
				}})
			}
			_, err := f.conv.Image(context.Background(), in, workDir+"/out.jpg")
			if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
		})
	}
}

// engineFixture is a data folder for NewConverter with every tool "found".
func engineFixture(t *testing.T, tools media.Tools, steps ...testkit.Step) (*convFixture, media.ConverterConfig) {
	f := newConvFixture(t, media.EngineNone, steps...)
	return f, media.ConverterConfig{Tools: tools, Run: f.run, Limits: testLimits, Root: f.root, DataDir: f.dir, WorkDir: workDir}
}

var allTools = media.Tools{FFmpeg: ffmpegBin, FFprobe: ffprobeBin, HeifDec: heifDecBin, HeifInfo: heifInfoBin}

const usage1_17 = "heif-convert  libheif version: 1.17.6\nUsage: heif-convert [options]  <input-image> [output-image]\n" +
	"      --quiet                    do not output status messages to console\n" +
	"      --png-compression-level #  Set to integer between 0 (fastest) and 9 (best).\n"

// startSteps are the capability checks NewConverter runs first.
func startSteps(zscale bool, usage string) []testkit.Step {
	filters := " ... scale             V->V       Scale the input video size.\n"
	if zscale {
		filters += " .SC zscale            V->V       Apply resizing, colorspace and bit depth conversion.\n"
	}
	return []testkit.Step{
		{Path: ffmpegBin, Args: []string{"-hide_banner", "-filters"}, Result: proc.Result{Stdout: []byte(filters)}},
		{Path: heifDecBin, Args: []string{"--help"}, Result: proc.Result{ExitCode: 1, Stderr: []byte(usage)}},
	}
}

// probeSteps decode a probe through an engine, writing the scaled PNG
// scaled.
func probeSteps(t *testing.T, engine media.Engine, scaled []byte, info string) []testkit.Step {
	if engine == media.EngineFFmpeg {
		return []testkit.Step{
			{Path: ffprobeBin, Result: proc.Result{Stdout: []byte(info)}},
			{Path: ffmpegBin, Do: writes(scaled)},
		}
	}
	return []testkit.Step{
		{Path: heifInfoBin, Result: proc.Result{Stdout: []byte(info)}},
		{Path: heifDecBin, Do: writes(scaled)},
		{Path: ffmpegBin, Do: writes(scaled)},
	}
}

// TestEngine_ProbePicksWorkingDecoder: the engine is the first that turns
// the bundled HEIC probe into its whole grid in the right colours; one tile
// (FFmpeg 7.1, 8.0) or the wrong colours reject an engine.
func TestEngine_ProbePicksWorkingDecoder(t *testing.T) {
	const grid = "image: 1024x512 (id=3), primary\n"
	const avifStream = `{"streams":[{"codec_type":"video","width":64,"height":64,"disposition":{"default":1}}]}`
	t.Run("libheif first", func(t *testing.T) {
		steps := slices.Concat(startSteps(true, usage1_17),
			probeSteps(t, media.EngineLibheif, pngBytes(t, 1024, 512, red, blue), grid),
			probeSteps(t, media.EngineLibheif, pngBytes(t, 64, 64, red, blue), "image: 64x64 (id=1), primary\n"))
		f, cfg := engineFixture(t, allTools, steps...)
		conv, rep, err := media.NewConverter(context.Background(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		if conv.Engine != media.EngineLibheif || !conv.AVIF || !conv.Zscale || conv.HeifDecLegacy || rep.Engine != media.EngineLibheif || !rep.AVIF || len(rep.Problems) != 0 {
			t.Errorf("converter %+v, report %+v", conv, rep)
		}
		if got := workFiles(t, f); len(got) != 0 {
			t.Errorf("work folder holds %q", got)
		}
		calls := f.run.Calls()
		if calls[2].Args[0] != f.abs(workDir+"/probe.heic") || calls[5].Args[0] != f.abs(workDir+"/probe.avif") {
			t.Errorf("probes decoded: %q, %q", calls[2].Args, calls[5].Args)
		}
	})
	t.Run("one tile rejects libheif; FFmpeg decodes the grid", func(t *testing.T) {
		steps := slices.Concat(startSteps(false, "Usage: heif-dec <input> <output>\n"),
			probeSteps(t, media.EngineLibheif, pngBytes(t, 512, 512, red, red), grid),
			probeSteps(t, media.EngineFFmpeg, pngBytes(t, 1024, 512, red, blue), groupsProbe),
			probeSteps(t, media.EngineFFmpeg, pngBytes(t, 64, 64, red, blue), avifStream))
		_, cfg := engineFixture(t, allTools, steps...)
		conv, rep, err := media.NewConverter(context.Background(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		if conv.Engine != media.EngineFFmpeg || !conv.AVIF || conv.Zscale || !conv.HeifDecLegacy {
			t.Errorf("converter %+v", conv)
		}
		if !slices.Equal(rep.Problems, []string{"libheif: decoded the 1024x512 probe as 512x512"}) {
			t.Errorf("problems %q", rep.Problems)
		}
	})
	t.Run("the wrong colours reject an engine", func(t *testing.T) {
		steps := slices.Concat(startSteps(true, usage1_17),
			probeSteps(t, media.EngineLibheif, pngBytes(t, 1024, 512, grey, grey), grid),
			probeSteps(t, media.EngineFFmpeg, pngBytes(t, 1024, 512, blue, red), groupsProbe))
		_, cfg := engineFixture(t, allTools, steps...)
		conv, rep, err := media.NewConverter(context.Background(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		if conv.Engine != media.EngineNone || conv.AVIF || rep.Engine != media.EngineNone {
			t.Errorf("converter %+v", conv)
		}
		if len(rep.Problems) != 2 || !strings.Contains(rep.Problems[0], "wrong colours") {
			t.Errorf("problems %q", rep.Problems)
		}
		_, err = conv.Image(context.Background(), "media/x.heic", workDir+"/x.jpg")
		if !errors.Is(err, media.ErrToolMissing) {
			t.Errorf("an image with no engine: %v", err)
		}
	})
	t.Run("missing tools", func(t *testing.T) {
		_, cfg := engineFixture(t, media.Tools{FFmpeg: ffmpegBin, NeedPrlimit: true}, startSteps(true, "")[0])
		conv, rep, err := media.NewConverter(context.Background(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		if conv.Engine != media.EngineNone {
			t.Errorf("engine %v", conv.Engine)
		}
		if !slices.Equal(rep.Missing, []string{"ffprobe", "heif-dec", "heif-info", "prlimit"}) ||
			!slices.Equal(rep.Problems, []string{"libheif: missing heif-dec, heif-info", "ffmpeg: missing ffprobe"}) {
			t.Errorf("report %+v", rep)
		}
		if _, err := conv.Video(context.Background(), "media/x.mov", workDir+"/x.mp4", "video/quicktime"); !errors.Is(err, media.ErrToolMissing) || err.Error() != "ffprobe is not installed" {
			t.Errorf("a video without ffprobe: %v", err)
		}
	})
	t.Run("nothing at all", func(t *testing.T) {
		_, cfg := engineFixture(t, media.Tools{})
		conv, rep, err := media.NewConverter(context.Background(), cfg)
		if err != nil || conv.Engine != media.EngineNone || len(rep.Missing) != 4 {
			t.Fatalf("%+v %+v %v", conv, rep, err)
		}
	})
}

// TestEngine_AVIFUnavailableIsPermanent: an engine that decodes HEIC but
// not the AVIF probe (libheif without its AV1 plugin, as production may
// be) fails AVIF conversions at once, with no program run.
func TestEngine_AVIFUnavailableIsPermanent(t *testing.T) {
	steps := slices.Concat(startSteps(true, usage1_17),
		probeSteps(t, media.EngineLibheif, pngBytes(t, 1024, 512, red, blue), "image: 1024x512 (id=3), primary\n"),
		[]testkit.Step{
			{Path: heifInfoBin, Result: proc.Result{Stdout: []byte("image: 64x64 (id=1), primary\n")}},
			{Path: heifDecBin, Result: proc.Result{ExitCode: 1, Stderr: []byte("Could not decode image: Unsupported feature: Unsupported codec")}},
		})
	f, cfg := engineFixture(t, allTools, steps...)
	conv, rep, err := media.NewConverter(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if conv.Engine != media.EngineLibheif || conv.AVIF || rep.AVIF {
		t.Fatalf("converter %+v", conv)
	}
	if !slices.Equal(rep.Problems, []string{"avif: heif-dec failed with exit code 1: Could not decode image: Unsupported feature: Unsupported codec"}) {
		t.Errorf("problems %q", rep.Problems)
	}
	before := len(f.run.Calls())
	in := "media/uploads/2026/03/photo.avif"
	f.write(t, in, media.HEIFFile("avif", [2]uint32{64, 48}))
	_, err = conv.Image(context.Background(), in, workDir+"/out.jpg")
	if !errors.Is(err, media.ErrToolMissing) || err.Error() != "no AVIF decoder (libheif-plugin-dav1d)" {
		t.Errorf("err = %v", err)
	}
	if len(f.run.Calls()) != before {
		t.Error("a program ran for the AVIF")
	}
}

func TestNewConverter_RefusesBadConfig(t *testing.T) {
	f, good := engineFixture(t, media.Tools{})
	for name, mutate := range map[string]func(*media.ConverterConfig){
		"no runner":               func(c *media.ConverterConfig) { c.Run = nil },
		"no root":                 func(c *media.ConverterConfig) { c.Root = nil },
		"a relative data folder":  func(c *media.ConverterConfig) { c.DataDir = "data" },
		"a work folder in media/": func(c *media.ConverterConfig) { c.WorkDir = "media/uploads" },
		"a work folder with ..":   func(c *media.ConverterConfig) { c.WorkDir = "tmp/../tmp/job" },
		"a missing work folder":   func(c *media.ConverterConfig) { c.WorkDir = "tmp/gone" },
	} {
		cfg := good
		mutate(&cfg)
		if _, _, err := media.NewConverter(context.Background(), cfg); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := os.WriteFile(f.abs(workDir+"/probe.heic"), nil, 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(f.abs(workDir), 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(f.abs(workDir), 0o700)
	if os.Geteuid() != 0 {
		if _, _, err := media.NewConverter(context.Background(), good); err == nil {
			t.Error("a work folder it cannot write to was accepted")
		}
	}
}

func TestResolveTools(t *testing.T) {
	dir := t.TempDir()
	bin := func(name string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range []string{"ffmpeg", "heif-convert", "heif-info", "prlimit"} {
		bin(n)
	}
	tools := media.ResolveTools("ffmpeg", filepath.Join(dir, "ffprobe"), dir)
	if tools.FFmpeg != filepath.Join(dir, "ffmpeg") || tools.FFprobe != "" || tools.HeifDec != filepath.Join(dir, "heif-convert") || tools.HeifInfo != filepath.Join(dir, "heif-info") {
		t.Errorf("tools %+v", tools)
	}
	linux := tools.NeedPrlimit
	if (tools.Prlimit != "") != linux {
		t.Errorf("prlimit %q on linux %v", tools.Prlimit, linux)
	}
	bin("heif-dec")
	bin("ffprobe")
	tools = media.ResolveTools("ffmpeg", filepath.Join(dir, "ffprobe"), dir)
	if tools.HeifDec != filepath.Join(dir, "heif-dec") || tools.FFprobe == "" || len(tools.Missing()) != 0 {
		t.Errorf("tools %+v, missing %q", tools, tools.Missing())
	}
	if got := (media.Tools{NeedPrlimit: true}).Missing(); !slices.Equal(got, []string{"ffmpeg", "ffprobe", "heif-dec", "heif-info", "prlimit"}) {
		t.Errorf("missing %q", got)
	}
}

func TestLimitsFromConfig(t *testing.T) {
	got := media.LimitsFromConfig(config.Media{ImageMaxDimension: 1000, ImageQuality: 70, VideoMaxDimension: 720, VideoCRF: 28, VideoPreset: "fast", FFmpegPath: "ffmpeg"})
	want := media.ConvertLimits{ImageMaxDimension: 1000, ImageQuality: 70, VideoMaxDimension: 720, VideoCRF: 28, VideoPreset: "fast"}
	if got != want {
		t.Errorf("%+v", got)
	}
}
