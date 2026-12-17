package media

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"image/jpeg"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/diegovogel/klog/internal/proc"
)

// Engine is what decodes HEIC, HEIF and AVIF pictures.
type Engine int

const (
	// EngineNone: no working decoder; image conversions fail at once.
	EngineNone Engine = iota
	// EngineLibheif: libheif's heif-info and heif-dec (or heif-convert),
	// then FFmpeg resizes. Production's (libheif 1.17, FFmpeg 6.1).
	EngineLibheif
	// EngineFFmpeg: FFmpeg alone, from 8.1, which assembles tile grids.
	EngineFFmpeg
)

func (e Engine) String() string {
	switch e {
	case EngineLibheif:
		return "libheif"
	case EngineFFmpeg:
		return "ffmpeg"
	}
	return "none"
}

// The bundled probes: a 1024x512 HEIC grid of two 512 px tiles, left red,
// right blue; and a 64x64 AVIF, left half red, right half blue. A decoder
// that drops a tile (FFmpeg 7.1 and 8.0 exit 0 with one), or libheif
// without its HEVC or AV1 plugin, fails the check. They were made with
// macOS sips (which writes a tiled HEIC) and FFmpeg's SVT-AV1:
//
//	ffmpeg -f lavfi -i color=red:s=512x512 -f lavfi -i color=blue:s=512x512 \
//	  -filter_complex hstack,format=rgb24 -frames:v 1 probe.png
//	sips -s format heic -s formatOptions 50 probe.png --out probe.heic
//	ffmpeg -f lavfi -i color=c=red:s=32x64 -f lavfi -i color=c=blue:s=32x64 \
//	  -filter_complex "[0][1]hstack,format=yuv420p" -frames:v 1 \
//	  -c:v libsvtav1 -crf 40 -f avif probe.avif
var (
	//go:embed probe.heic
	probeHEIC []byte
	//go:embed probe.avif
	probeAVIF []byte
)

// ConverterConfig is what NewConverter needs.
type ConverterConfig struct {
	Tools  Tools
	Run    proc.Runner
	Limits ConvertLimits
	// Root is the data folder and DataDir its absolute path.
	Root    *os.Root
	DataDir string
	// WorkDir is an existing folder under tmp/ (data-root-relative) where
	// the probes are decoded; NewConverter leaves it as it found it.
	WorkDir string
}

// EngineReport is what NewConverter found, for the start-up log.
type EngineReport struct {
	Engine        Engine
	AVIF          bool
	Zscale        bool
	HeifDecLegacy bool
	// Missing names the programs not found (Tools.Missing).
	Missing []string
	// Problems say why a decoder was not taken, or AVIF is unavailable.
	Problems []string
}

// String is the report as one log line.
func (r EngineReport) String() string {
	avif := "unavailable"
	if r.AVIF {
		avif = "ok"
	}
	s := fmt.Sprintf("image engine: %s; avif: %s; zscale: %t", r.Engine, avif, r.Zscale)
	if len(r.Missing) > 0 {
		s += "; missing: " + strings.Join(r.Missing, ", ")
	}
	if len(r.Problems) > 0 {
		s += "; " + strings.Join(r.Problems, "; ")
	}
	return s
}

// NewConverter builds the converter and picks the image engine at start:
// it asks ffmpeg whether it has zscale and heif-dec which options it
// takes, then decodes the bundled HEIC probe through libheif, else
// FFmpeg, taking the first whose JPEG holds the whole grid in the right
// colours, and the bundled AVIF probe through that engine. A missing or
// failing program is not an error but a line in the report (conversions
// that need it fail with ErrToolMissing); the error is for a bad
// configuration or a work folder it cannot use.
func NewConverter(ctx context.Context, cfg ConverterConfig) (*Converter, EngineReport, error) {
	if cfg.Run == nil || cfg.Root == nil {
		return nil, EngineReport{}, errors.New("media: the converter needs a runner and the data folder")
	}
	if !filepath.IsAbs(cfg.DataDir) {
		return nil, EngineReport{}, fmt.Errorf("media: data folder %q is not absolute", cfg.DataDir)
	}
	if !localPath(cfg.WorkDir) || !strings.HasPrefix(cfg.WorkDir, "tmp/") || path.Clean(cfg.WorkDir) != cfg.WorkDir {
		return nil, EngineReport{}, fmt.Errorf("media: work folder %q is not inside tmp/", cfg.WorkDir)
	}
	c := &Converter{Tools: cfg.Tools, Run: cfg.Run, Limits: cfg.Limits, Root: cfg.Root, DataDir: cfg.DataDir}
	if err := c.realFolders(cfg.WorkDir); err != nil {
		return nil, EngineReport{}, err
	}
	rep := EngineReport{Missing: cfg.Tools.Missing()}
	problem := func(format string, a ...any) { rep.Problems = append(rep.Problems, oneLine(fmt.Sprintf(format, a...))) }

	if c.FFmpeg != "" {
		c.Zscale = c.hasZscale(ctx, cfg.WorkDir)
	}
	if c.HeifDec != "" {
		c.HeifDecLegacy = c.heifDecLegacy(ctx, cfg.WorkDir)
	}

	heic, avif := cfg.WorkDir+"/probe.heic", cfg.WorkDir+"/probe.avif"
	for _, p := range []struct {
		name string
		b    []byte
	}{{heic, probeHEIC}, {avif, probeAVIF}} {
		if err := c.writeWorkFile(p.name, p.b); err != nil {
			return nil, EngineReport{}, err
		}
		defer c.removeQuietly(p.name)
	}
	for _, e := range []Engine{EngineLibheif, EngineFFmpeg} {
		if missing := c.engineMissing(e); missing != "" {
			problem("%s: %s", e, missing)
			continue
		}
		if err := c.checkProbe(ctx, e, heic, 1024, 512); err != nil {
			problem("%s: %v", e, err)
			continue
		}
		c.Engine = e
		break
	}
	if c.Engine != EngineNone {
		if err := c.checkProbe(ctx, c.Engine, avif, 64, 64); err != nil {
			problem("avif: %v", err)
		} else {
			c.AVIF = true
		}
	}
	rep.Engine, rep.AVIF, rep.Zscale, rep.HeifDecLegacy = c.Engine, c.AVIF, c.Zscale, c.HeifDecLegacy
	return c, rep, nil
}

// oneLine is the first line of a problem, at most 300 bytes, for the
// start-up log.
func oneLine(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	if len(s) > 300 {
		s = s[:300] + "..."
	}
	return s
}

// engineMissing names the programs an engine needs that are not there.
func (c *Converter) engineMissing(e Engine) string {
	var m []string
	need := map[string]string{"ffmpeg": c.FFmpeg}
	if e == EngineLibheif {
		need["heif-dec"], need["heif-info"] = c.HeifDec, c.HeifInfo
	} else {
		need["ffprobe"] = c.FFprobe
	}
	for _, n := range []string{"heif-dec", "heif-info", "ffmpeg", "ffprobe"} {
		if p, ok := need[n]; ok && p == "" {
			m = append(m, n)
		}
	}
	if len(m) == 0 {
		return ""
	}
	return "missing " + strings.Join(m, ", ")
}

// writeWorkFile writes a probe into the work folder, 0600.
func (c *Converter) writeWorkFile(name string, b []byte) error {
	f, err := c.Root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("media: %w", err)
	}
	_, err = f.Write(b)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		c.removeQuietly(name)
		return fmt.Errorf("media: %w", err)
	}
	return nil
}

// checkProbe converts a probe with engine and checks the JPEG: the
// probe's whole w x h fitted to the size limit, its left half red and its
// right half blue.
func (c *Converter) checkProbe(ctx context.Context, e Engine, probe string, w, h int) error {
	out := probe + ".jpg"
	defer c.removeQuietly(out)
	if _, err := c.checkPaths(probe, path.Dir(probe), out); err != nil {
		return err
	}
	if _, err := c.image(ctx, e, true, probe, out); err != nil {
		return err
	}
	f, err := c.Root.Open(out)
	if err != nil {
		return err
	}
	defer f.Close()
	img, err := jpeg.Decode(f)
	if err != nil {
		return err
	}
	b := img.Bounds()
	if b.Dx()*h != b.Dy()*w && (b.Dx()-1)*h != b.Dy()*w && (b.Dx()+1)*h != b.Dy()*w {
		return fmt.Errorf("decoded the %dx%d probe as %dx%d", w, h, b.Dx(), b.Dy())
	}
	left, right := img.At(b.Min.X+b.Dx()/4, b.Min.Y+b.Dy()/2), img.At(b.Min.X+3*b.Dx()/4, b.Min.Y+b.Dy()/2)
	if !near(left, 255, 0, 0) || !near(right, 0, 0, 255) {
		return errors.New("decoded the probe with the wrong colours")
	}
	return nil
}

// near reports a colour within 60 levels of r, g, b.
func near(c interface{ RGBA() (r, g, b, a uint32) }, r, g, b int) bool {
	cr, cg, cb, _ := c.RGBA()
	d := func(v uint32, want int) bool { x := int(v>>8) - want; return x > -60 && x < 60 }
	return d(cr, r) && d(cg, g) && d(cb, b)
}

// zscaleFilter is the PHP converter's test of `ffmpeg -filters`.
var zscaleFilter = regexp.MustCompile(`(?m)^\s*\S+\s+zscale\s`)

// hasZscale asks ffmpeg whether it has the zscale filter, which the HDR
// tone mapping needs (production's 6.1 has it; Homebrew's builds may not).
func (c *Converter) hasZscale(ctx context.Context, work string) bool {
	res, err := c.Run.Run(ctx, proc.Cmd{Path: c.FFmpeg, Args: []string{"-hide_banner", "-filters"}, Dir: c.abs(work),
		Timeout: probeTimeout, MaxStdout: mib, MaxStderr: maxStderr})
	return err == nil && res.ExitCode == 0 && res.Signal == 0 && zscaleFilter.Match(res.Stdout)
}

// heifDecLegacy asks heif-dec for its usage: libheif before 1.17 lacks
// --quiet and --png-compression-level.
func (c *Converter) heifDecLegacy(ctx context.Context, work string) bool {
	res, err := c.Run.Run(ctx, proc.Cmd{Path: c.HeifDec, Args: []string{"--help"}, Dir: c.abs(work),
		Timeout: probeTimeout, MaxStdout: mib, MaxStderr: mib})
	if err != nil || res.Signal != 0 {
		return false
	}
	usage := string(res.Stdout) + string(res.Stderr)
	return strings.Contains(strings.ToLower(usage), "usage") && !strings.Contains(usage, "--png-compression-level")
}
