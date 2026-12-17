package media

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/diegovogel/klog/internal/config"
	"github.com/diegovogel/klog/internal/proc"
)

// Converter turns HEIC, HEIF and AVIF uploads into JPEG and MOV and WebM
// uploads into H.264 MP4 (architecture 9.5): MediaOptimizationService's
// convertImage and optimizeVideo without the database. It reads the
// original under media/ where it is and writes into a work folder under
// tmp/; the caller renames the output into media/ and updates the row.
//
// Every program runs through Run with an absolute path, an environment
// built from scratch, a timeout, the heavy-program gate and an output file
// size bound (prlimit on Linux, a size check after the run elsewhere).
// Before any program sees a file, the converter checks its path (inside
// media/, no symlink anywhere on the way, a regular file) and its
// container, so a playlist, an SVG or a hand-edited row never reaches
// ffmpeg or libheif.
//
// Build one with NewConverter, which picks the image engine; a Converter
// is safe for concurrent use once built.
type Converter struct {
	Tools
	Run    proc.Runner
	Limits ConvertLimits
	// Root is the data folder, DataDir its absolute path (programs are
	// given absolute paths).
	Root    *os.Root
	DataDir string
	// Engine decodes HEIC, HEIF and AVIF; EngineNone fails image
	// conversions at once (ErrToolMissing).
	Engine Engine
	// AVIF reports that the engine decoded the bundled AVIF probe.
	AVIF bool
	// Zscale reports that ffmpeg lists the zscale filter, which the HDR
	// tone mapping needs.
	Zscale bool
	// HeifDecLegacy is a heif-dec (libheif before 1.17) without --quiet
	// and --png-compression-level.
	HeifDecLegacy bool
}

// Tools are the programs the converter runs, as absolute paths; an empty
// one is not installed.
type Tools struct {
	FFmpeg, FFprobe string
	// HeifDec is libheif's heif-dec, or heif-convert (its name before
	// libheif 1.18; production's 1.17 has only that one).
	HeifDec, HeifInfo string
	// Prlimit is util-linux's prlimit, which bounds each program's output
	// file size. NeedPrlimit (Linux) makes every conversion fail when it
	// is missing, as a missing ffmpeg does.
	Prlimit     string
	NeedPrlimit bool
}

// ResolveTools finds the programs once, at startup: ffmpeg and ffprobe as
// configured (KLOG_FFMPEG_PATH, KLOG_FFPROBE_PATH: absolute, or a bare name
// searched in searchPath), the libheif tools and, on Linux, prlimit by name
// in searchPath. A program not found is left empty.
func ResolveTools(ffmpeg, ffprobe, searchPath string) Tools {
	find := func(name string) string {
		p, err := proc.Resolve(name, searchPath)
		if err != nil {
			return ""
		}
		return p
	}
	t := Tools{FFmpeg: find(ffmpeg), FFprobe: find(ffprobe), HeifInfo: find("heif-info"), NeedPrlimit: runtime.GOOS == "linux"}
	if t.HeifDec = find("heif-dec"); t.HeifDec == "" {
		t.HeifDec = find("heif-convert")
	}
	if t.NeedPrlimit {
		t.Prlimit = find("prlimit")
	}
	return t
}

// Missing names the programs that were not found.
func (t Tools) Missing() []string {
	var m []string
	for _, p := range []struct{ name, path string }{
		{"ffmpeg", t.FFmpeg}, {"ffprobe", t.FFprobe}, {"heif-dec", t.HeifDec}, {"heif-info", t.HeifInfo},
	} {
		if p.path == "" {
			m = append(m, p.name)
		}
	}
	if t.NeedPrlimit && t.Prlimit == "" {
		m = append(m, "prlimit")
	}
	return m
}

// ConvertLimits are the output settings (KLOG_IMAGE_*, KLOG_VIDEO_*) and
// the time a program may run.
type ConvertLimits struct {
	ImageMaxDimension, ImageQuality int
	VideoMaxDimension, VideoCRF     int
	VideoPreset                     string
	// RunTimeout bounds each converting program run; DefaultRunTimeout
	// when 0. ffprobe always has probeTimeout.
	RunTimeout time.Duration
}

// LimitsFromConfig is the conversion part of the configuration.
func LimitsFromConfig(m config.Media) ConvertLimits {
	return ConvertLimits{
		ImageMaxDimension: m.ImageMaxDimension, ImageQuality: m.ImageQuality,
		VideoMaxDimension: m.VideoMaxDimension, VideoCRF: m.VideoCRF, VideoPreset: m.VideoPreset,
	}
}

const (
	// DefaultRunTimeout is PHP's Process timeout for ffmpeg (600 s).
	DefaultRunTimeout = 600 * time.Second
	// probeTimeout is the PHP probe's (60 s), also used for the startup
	// checks of what each program can do.
	probeTimeout = 60 * time.Second
	// maxStderr is the tail of a program's stderr kept for its error.
	maxStderr = 64 << 10
	// maxImagePixels refuses a picture (any ispe of the file) above 100 MP
	// before any program decodes it (D75).
	maxImagePixels = 100_000_000
	// maxVideoPixels (8192x4320) and maxVideoSeconds are the PHP
	// converter's MAX_VIDEO_PIXELS and MAX_VIDEO_SECONDS.
	maxVideoPixels  = 35389440
	maxVideoSeconds = 10800
	mib             = 1 << 20
)

// ErrToolMissing is a conversion this server cannot run: ffmpeg, prlimit
// or an image decoder is missing. The job fails at once, without a second
// attempt (D75); the error's text is the job's last_error.
var ErrToolMissing = errors.New("media: a conversion tool is missing")

type toolMissingError struct{ msg string }

func (e *toolMissingError) Error() string { return e.msg }
func (e *toolMissingError) Unwrap() error { return ErrToolMissing }

func toolMissing(msg string) error { return &toolMissingError{msg: msg} }

var (
	errNoFFmpeg  = toolMissing("ffmpeg is not installed")
	errNoFFprobe = toolMissing("ffprobe is not installed")
	errNoEngine  = toolMissing("no HEIC decoder (heif-dec with the libde265 plugin, or FFmpeg 8.1+)")
	errNoAVIF    = toolMissing("no AVIF decoder (libheif-plugin-dav1d)")
	errNoLimit   = toolMissing("prlimit is not installed (util-linux), so a converter's output size cannot be bounded")
)

// ready fails with ErrToolMissing when ffmpeg, ffprobe or (on Linux)
// prlimit is missing.
func (c *Converter) ready() error {
	if c.FFmpeg == "" {
		return errNoFFmpeg
	}
	if c.FFprobe == "" {
		return errNoFFprobe
	}
	if c.NeedPrlimit && c.Prlimit == "" {
		return errNoLimit
	}
	return nil
}

// runSpec is one program run in the work folder dir (data-root-relative).
type runSpec struct {
	name, path string
	args       []string
	dir        string
	timeout    time.Duration
	maxStdout  int64
	// fsize bounds every file the program writes; outputs are the files
	// (data-root-relative) checked against it after the run, where
	// prlimit does not enforce it.
	fsize   int64
	outputs []string
}

// run runs a converter program and turns a failed run into an error that
// names the program: a non-zero exit, a signal (SIGXFSZ: the output size
// bound), a timeout, or an output file past the bound.
func (c *Converter) run(ctx context.Context, s runSpec) (proc.Result, error) {
	if s.timeout == 0 {
		s.timeout = c.Limits.RunTimeout
		if s.timeout == 0 {
			s.timeout = DefaultRunTimeout
		}
	}
	res, err := c.Run.Run(ctx, proc.Cmd{
		Path: s.path, Args: s.args, Dir: c.abs(s.dir), Timeout: s.timeout,
		MaxStdout: s.maxStdout, MaxStderr: maxStderr, Heavy: true, FSize: s.fsize,
	})
	if err != nil {
		return res, fmt.Errorf("%s: %w", s.name, err)
	}
	if res.Signal == syscall.SIGXFSZ {
		return res, fmt.Errorf("%s wrote more than its output size limit of %d bytes", s.name, s.fsize)
	}
	if res.Signal != 0 {
		// The number too: SIGKILL's name is just "killed".
		return res, fmt.Errorf("%s was ended by signal %d (%v): %s", s.name, int(res.Signal), res.Signal, stderrTail(res))
	}
	if res.ExitCode != 0 {
		return res, fmt.Errorf("%s failed with exit code %d: %s", s.name, res.ExitCode, stderrTail(res))
	}
	for _, out := range s.outputs {
		fi, err := c.Root.Lstat(out)
		if err == nil && s.fsize > 0 && fi.Size() > s.fsize {
			return res, fmt.Errorf("%s wrote more than its output size limit of %d bytes", s.name, s.fsize)
		}
	}
	return res, nil
}

func stderrTail(res proc.Result) string {
	if s := strings.TrimSpace(string(res.Stderr)); s != "" {
		return s
	}
	return "(no error output)"
}

// abs is the absolute path of a data-root-relative name, for program
// arguments.
func (c *Converter) abs(rel string) string { return filepath.Join(c.DataDir, filepath.FromSlash(rel)) }

// checkPaths refuses an input that is not a regular file inside prefix/ of
// the data folder reached through real folders only, and an output that
// is not a plain name in an existing real folder inside tmp/. Programs get
// absolute paths and follow any symlink, so a row whose path holds ".." or
// passes a symlink (an imported or hand-edited row) must stop here.
func (c *Converter) checkPaths(in, inPrefix, out string) (fs.FileInfo, error) {
	if !localPath(in) || !strings.HasPrefix(in, inPrefix+"/") || path.Clean(in) != in {
		return nil, fmt.Errorf("media: %q is not a file inside %s/", in, inPrefix)
	}
	if !localPath(out) || !strings.HasPrefix(out, "tmp/") || path.Clean(out) != out {
		return nil, fmt.Errorf("media: output %q is not inside tmp/", out)
	}
	if err := c.realFolders(path.Dir(in)); err != nil {
		return nil, err
	}
	fi, err := c.Root.Lstat(in)
	if err != nil {
		return nil, fmt.Errorf("media: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("media: %s is not a regular file", in)
	}
	if err := c.realFolders(path.Dir(out)); err != nil {
		return nil, err
	}
	if fi, err := c.Root.Lstat(out); err == nil && !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("media: output %s exists and is not a regular file", out)
	}
	return fi, nil
}

// realFolders checks that every folder on the way to dir is a folder, not
// a symlink.
func (c *Converter) realFolders(dir string) error {
	parts := strings.Split(dir, "/")
	for i := range parts {
		p := strings.Join(parts[:i+1], "/")
		fi, err := c.Root.Lstat(p)
		if err != nil {
			return fmt.Errorf("media: %w", err)
		}
		if !fi.IsDir() {
			return fmt.Errorf("media: %s is not a folder", p)
		}
	}
	return nil
}

// openInput opens a checked input through the data root.
func (c *Converter) openInput(in string) (*os.File, int64, error) {
	f, err := c.Root.Open(in)
	if err != nil {
		return nil, 0, fmt.Errorf("media: %w", err)
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, 0, fmt.Errorf("media: %w", err)
	}
	if !fi.Mode().IsRegular() {
		f.Close()
		return nil, 0, fmt.Errorf("media: %s is not a regular file", in)
	}
	return f, fi.Size(), nil
}

// removeQuietly removes a work file; a missing one is fine.
func (c *Converter) removeQuietly(rel string) {
	_ = c.Root.Remove(rel)
}

// openOutput opens a program's output through the data root.
func (c *Converter) openOutput(out string) (*os.File, int64, error) {
	return c.openInput(out)
}
