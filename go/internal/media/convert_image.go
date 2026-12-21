package media

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
)

// imageDecoders are the decoders FFmpeg may use for a HEIF or AVIF
// picture.
const imageDecoders = "hevc,libdav1d,av1,libaom-av1,png"

// ImageResult describes a converted picture.
type ImageResult struct {
	Width, Height int
	Size          int64
}

// Image converts the HEIC, HEIF or AVIF picture at in (data-root-relative,
// inside media/) to a JPEG at out (data-root-relative, inside tmp/), as
// MediaOptimizationService::convertImage: the primary picture, upright,
// fitted inside ImageMaxDimension without enlarging it, at ImageQuality,
// with no metadata (EXIF, XMP, ICC). The engine decodes to PNG and FFmpeg
// resizes it; Go writes the JPEG (image/jpeg, the same quantization tables
// as ImageMagick at the same quality). out is 0600; the work files beside
// it are removed.
func (c *Converter) Image(ctx context.Context, in, out string) (ImageResult, error) {
	if err := c.ready(); err != nil {
		return ImageResult{}, err
	}
	if c.Engine == EngineNone {
		return ImageResult{}, errNoEngine
	}
	if _, err := c.checkPaths(in, "media", out); err != nil {
		return ImageResult{}, err
	}
	return c.image(ctx, c.Engine, c.AVIF, in, out)
}

// image converts a checked input with engine; avif reports whether the
// engine decodes AVIF.
func (c *Converter) image(ctx context.Context, engine Engine, avif bool, in, out string) (ImageResult, error) {
	ct, w, h, err := c.checkHEIF(in)
	if err != nil {
		return ImageResult{}, err
	}
	if ct.avif() && !avif {
		return ImageResult{}, errNoAVIF
	}
	// Every program writing a picture gets room for it at 16-bit RGBA.
	fsize := w*h*8 + mib
	work := path.Dir(out)
	scaled := work + "/s.png"
	defer c.removeQuietly(scaled)
	switch engine {
	case EngineLibheif:
		err = c.imageLibheif(ctx, ct, in, work, scaled, fsize)
	case EngineFFmpeg:
		err = c.imageFFmpeg(ctx, in, work, scaled, fsize)
	default:
		err = errNoEngine
	}
	if err != nil {
		return ImageResult{}, err
	}
	return c.writeJPEG(scaled, out)
}

// checkHEIF refuses anything but a HEIF or AVIF file whose top-level
// boxes fit it and whose pictures are at most 100 MP, and returns its
// brands and largest picture size.
func (c *Converter) checkHEIF(in string) (container, int64, int64, error) {
	f, size, err := c.openRegular(in)
	if err != nil {
		return container{}, 0, 0, err
	}
	defer f.Close()
	ct, err := sniffContainer(f, size)
	if err != nil {
		return container{}, 0, 0, err
	}
	if !ct.heif() {
		return container{}, 0, 0, fmt.Errorf("media: %s is not a HEIF or AVIF picture", in)
	}
	if err := checkBoxes(f, size); err != nil {
		return container{}, 0, 0, err
	}
	w, h, err := largestPicture(f, size)
	if err != nil {
		return container{}, 0, 0, err
	}
	if area(w, h) > maxImagePixels {
		return container{}, 0, 0, fmt.Errorf("the picture is %dx%d, more than 100 megapixels", w, h)
	}
	return ct, w, h, nil
}

// inputArgs are the FFmpeg options before and with its one input: the
// decoders, protocol and demuxer pinned.
func inputArgs(demuxer, decoders, in string) []string {
	return []string{
		"-nostdin", "-hide_banner", "-nostats", "-loglevel", "error", "-timelimit", "3600", "-threads", "2",
		"-codec_whitelist", decoders, "-max_pixels", strconv.Itoa(maxImagePixels),
		"-protocol_whitelist", "file", "-f", demuxer, "-i", "file:" + in,
	}
}

// scaleFilter fits the picture inside ImageMaxDimension without enlarging
// it (ImageMagick's scaleImage with bestfit) and gives Go 8-bit RGBA.
func (c *Converter) scaleFilter() string {
	m := c.Limits.ImageMaxDimension
	return fmt.Sprintf("scale=w='min(%d,iw)':h='min(%d,ih)':force_original_aspect_ratio=decrease:flags=area,format=rgba", m, m)
}

// pngOutputArgs write one PNG with no metadata.
func pngOutputArgs(out string) []string {
	return []string{"-frames:v", "1", "-map_metadata", "-1", "-c:v", "png", "-f", "image2", "-update", "1", "-y", "file:" + out}
}

// heifInfoImage is one top-level picture in heif-info's summary.
var heifInfoImage = regexp.MustCompile(`(?m)^image: (\d+)x(\d+) \(id=(\d+)\)(, primary)?`)

// errHeifWarning is a heif-dec that printed a warning: libheif 1.19+ paints
// over a damaged tile and exits 0, saying so only in a warning.
var errHeifWarning = errors.New("heif-dec reported a damaged picture")

// imageLibheif lets libheif decode the primary picture (grid, rotation,
// mirroring) to PNG, then FFmpeg resizes it. Works with any FFmpeg from
// 4.4 on.
func (c *Converter) imageLibheif(ctx context.Context, ct container, in, work, scaled string, fsize int64) error {
	sequence := func(err error) error {
		if ct.has("avis") { // libheif before 1.19 cannot read picture sequences; FFmpeg can
			return c.imageSequence(ctx, in, work, scaled, fsize)
		}
		return err
	}
	info, err := c.run(ctx, runSpec{name: "heif-info", path: c.HeifInfo, args: []string{c.abs(in)}, dir: work, maxStdout: mib, fsize: mib})
	if err != nil {
		return sequence(err)
	}
	if info.Truncated {
		return fmt.Errorf("heif-info printed more than %d bytes", mib)
	}
	images := heifInfoImage.FindAllStringSubmatch(string(info.Stdout), -1)
	primary := -1
	for i, m := range images {
		if m[4] != "" {
			primary = i
		}
	}
	if primary < 0 {
		return sequence(errors.New("heif-info found no primary picture"))
	}
	pw, _ := strconv.ParseInt(images[primary][1], 10, 64)
	ph, _ := strconv.ParseInt(images[primary][2], 10, 64)
	if pw <= 0 || ph <= 0 || area(pw, ph) > maxImagePixels {
		return fmt.Errorf("the primary picture is %dx%d, more than 100 megapixels", pw, ph)
	}

	decoded := work + "/d.png"
	numbered := fmt.Sprintf("%s/d-%d.png", work, primary+1)
	outputs := []string{decoded}
	for i := range images {
		outputs = append(outputs, fmt.Sprintf("%s/d-%d.png", work, i+1))
	}
	defer func() {
		for _, o := range outputs {
			c.removeQuietly(o)
		}
	}()
	args := []string{"--quiet", "--png-compression-level", "0", c.abs(in), c.abs(decoded)}
	if c.HeifDecLegacy {
		args = []string{c.abs(in), c.abs(decoded)}
	}
	res, err := c.run(ctx, runSpec{name: "heif-dec", path: c.HeifDec, args: args, dir: work, fsize: fsize, outputs: outputs})
	if err != nil {
		return sequence(err)
	}
	if stderr := strings.TrimSpace(string(res.Stderr)); strings.Contains(stderr, "Warning:") {
		return fmt.Errorf("%w: %s", errHeifWarning, stderr)
	}
	// heif-dec writes every top-level picture of a file holding several,
	// numbered in heif-info's order.
	picture := decoded
	if len(images) > 1 && c.exists(numbered) {
		picture = numbered
	}
	if !c.exists(picture) {
		return errors.New("heif-dec wrote no picture")
	}
	args = append(inputArgs("png_pipe", "png", c.abs(picture)), "-vf", c.scaleFilter())
	return c.ffmpegPNG(ctx, work, args, scaled, fsize)
}

// imageFFmpeg needs FFmpeg 8.1+, which assembles HEIF tile grids. A grid is
// a stream group, which only -filter_complex can take, so ffprobe first
// finds the primary picture and its label.
func (c *Converter) imageFFmpeg(ctx context.Context, in, work, scaled string, fsize int64) error {
	p, err := c.probe(ctx, work, in, "mov", true)
	if err != nil {
		return err
	}
	label, w, h := primaryPicture(p)
	if label == "" {
		return errors.New("ffprobe found no picture")
	}
	if w <= 0 || h <= 0 || area(w, h) > maxImagePixels {
		return fmt.Errorf("the primary picture is %dx%d, more than 100 megapixels", w, h)
	}
	args := append(inputArgs("mov", imageDecoders, c.abs(in)),
		"-xerror", "-abort_on", "empty_output_stream", "-filter_complex", label+c.scaleFilter()+"[out]", "-map", "[out]")
	return c.ffmpegPNG(ctx, work, args, scaled, fsize)
}

// imageSequence converts the first frame of an animated AVIF, as FFmpeg
// decodes it.
func (c *Converter) imageSequence(ctx context.Context, in, work, scaled string, fsize int64) error {
	args := append(inputArgs("mov", imageDecoders, c.abs(in)), "-map", "0:v:0", "-xerror", "-vf", c.scaleFilter())
	return c.ffmpegPNG(ctx, work, args, scaled, fsize)
}

// ffmpegPNG runs ffmpeg over args, the input and its filters, writing the
// resized picture to scaled.
func (c *Converter) ffmpegPNG(ctx context.Context, work string, args []string, scaled string, fsize int64) error {
	args = append(args, pngOutputArgs(c.abs(scaled))...)
	_, err := c.run(ctx, runSpec{name: "ffmpeg", path: c.FFmpeg, args: args, dir: work, fsize: fsize, outputs: []string{scaled}})
	return err
}

// primaryPicture is the filtergraph label of the primary picture: the
// default tile grid, else the default video stream, else the first one.
// Thumbnails, depth and gain maps are other streams or groups, without the
// default flag.
func primaryPicture(p probeResult) (label string, w, h int64) {
	for i, g := range p.StreamGroups {
		if disposition(g.Disposition, "default") == 1 && g.Type == "Tile Grid" && len(g.Components) > 0 {
			return fmt.Sprintf("[0:g:%d]", i), g.Components[0].Width, g.Components[0].Height
		}
	}
	first, n := -1, 0
	for _, s := range p.Streams {
		if s.CodecType != "video" {
			continue
		}
		if disposition(s.Disposition, "default") == 1 {
			return fmt.Sprintf("[0:v:%d]", n), s.Width.int(), s.Height.int()
		}
		if first < 0 {
			first, w, h = n, s.Width.int(), s.Height.int()
		}
		n++
	}
	if first < 0 {
		return "", 0, 0
	}
	return fmt.Sprintf("[0:v:%d]", first), w, h
}

// exists reports a regular file at rel.
func (c *Converter) exists(rel string) bool {
	fi, err := c.Root.Lstat(rel)
	return err == nil && fi.Mode().IsRegular()
}

// writeJPEG reads the scaled PNG (its header first, so a misbehaving
// program cannot make Go allocate a huge picture), drops alpha keeping the
// stored colour, and writes the JPEG at out, 0600.
func (c *Converter) writeJPEG(scaled, out string) (ImageResult, error) {
	f, err := c.Root.Open(scaled)
	if err != nil {
		return ImageResult{}, fmt.Errorf("media: the scaled picture: %w", err)
	}
	defer f.Close()
	cfg, err := png.DecodeConfig(f)
	if err != nil {
		return ImageResult{}, fmt.Errorf("media: the scaled picture: %w", err)
	}
	m := c.Limits.ImageMaxDimension
	if cfg.Width < 1 || cfg.Height < 1 || cfg.Width > m || cfg.Height > m {
		return ImageResult{}, fmt.Errorf("media: the scaled picture is %dx%d, outside 1 to %d", cfg.Width, cfg.Height, m)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return ImageResult{}, fmt.Errorf("media: the scaled picture: %w", err)
	}
	img, err := png.Decode(bufio.NewReader(f))
	if err != nil {
		return ImageResult{}, fmt.Errorf("media: the scaled picture: %w", err)
	}

	o, err := c.Root.OpenFile(out, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return ImageResult{}, fmt.Errorf("media: %w", err)
	}
	size, err := encodeJPEG(o, opaque(img), c.Limits.ImageQuality)
	if cerr := o.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = c.Root.Chmod(out, 0o600)
	}
	if err != nil {
		c.removeQuietly(out)
		return ImageResult{}, fmt.Errorf("media: writing the JPEG: %w", err)
	}
	b := img.Bounds()
	return ImageResult{Width: b.Dx(), Height: b.Dy(), Size: size}, nil
}

// encodeJPEG writes img as a baseline 4:2:0 JPEG with no metadata and
// returns its size.
func encodeJPEG(w io.Writer, img image.Image, quality int) (int64, error) {
	cw := &countingWriter{w: w}
	bw := bufio.NewWriter(cw)
	if err := jpeg.Encode(bw, img, &jpeg.Options{Quality: quality}); err != nil {
		return 0, err
	}
	if err := bw.Flush(); err != nil {
		return 0, err
	}
	return cw.n, nil
}

type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

// opaque is img with alpha dropped and the stored colour kept: ImageMagick's
// JPEG writer turns alpha off without blending, so a transparent pixel
// keeps the colour it holds. Copying the straight RGB bytes does that;
// At().RGBA() would premultiply and turn every transparent pixel black.
func opaque(img image.Image) *image.RGBA {
	b := img.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	switch src := img.(type) {
	case *image.NRGBA:
		for y := 0; y < b.Dy(); y++ {
			o := src.PixOffset(b.Min.X, b.Min.Y+y)
			d := dst.Pix[y*dst.Stride : y*dst.Stride+4*b.Dx()]
			copy(d, src.Pix[o:o+4*b.Dx()])
			for i := 3; i < len(d); i += 4 {
				d[i] = 0xff
			}
		}
	case *image.NRGBA64:
		for y := 0; y < b.Dy(); y++ {
			for x := 0; x < b.Dx(); x++ {
				n := src.NRGBA64At(b.Min.X+x, b.Min.Y+y)
				dst.SetRGBA(x, y, color.RGBA{uint8(n.R >> 8), uint8(n.G >> 8), uint8(n.B >> 8), 0xff})
			}
		}
	default:
		for y := 0; y < b.Dy(); y++ {
			for x := 0; x < b.Dx(); x++ {
				n := color.NRGBAModel.Convert(img.At(b.Min.X+x, b.Min.Y+y)).(color.NRGBA)
				n.A = 0xff
				dst.SetRGBA(x, y, color.RGBA(n))
			}
		}
	}
	return dst
}
