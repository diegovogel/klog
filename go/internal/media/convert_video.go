package media

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// videoDecoders are the PHP converter's VIDEO_DECODERS: the decoders FFmpeg
// may use for a video, by decoder name. Anything else (DV, MPEG-2,
// Cinepak) fails to convert.
const videoDecoders = "h264,hevc,vp8,vp9,libdav1d,av1,libaom-av1,mpeg4,prores,mjpeg," +
	"aac,aac_fixed,mp3,mp3float,opus,libopus,vorbis,libvorbis,alac,flac,ac3,eac3,mp2,mp2float," +
	"pcm_s16le,pcm_s16be,pcm_s24le,pcm_s24be,pcm_s32le,pcm_f32le,pcm_f32be,pcm_u8"

// audioCodecs are AUDIO_CODECS: the audio codec names whose decoder is in
// videoDecoders. A track in any other codec (an iPhone's spatial audio
// apac) is never mapped.
var audioCodecs = []string{
	"aac", "mp3", "opus", "vorbis", "alac", "flac", "ac3", "eac3", "mp2",
	"pcm_s16le", "pcm_s16be", "pcm_s24le", "pcm_s24be", "pcm_s32le", "pcm_f32le", "pcm_f32be", "pcm_u8",
}

// toneMapFilters tone-map PQ or HLG to SDR BT.709 (mobius keeps the SDR
// range and bends only the highlights).
var toneMapFilters = []string{
	"zscale=t=linear:npl=100", "format=gbrpf32le", "zscale=p=bt709", "tonemap=tonemap=mobius", "zscale=t=bt709:m=bt709:r=tv",
}

// VideoResult is what a converted video's media row stores, as the PHP
// converter computes it.
type VideoResult struct {
	// Width and Height are the output's picked video stream's.
	Width, Height int64
	// Duration is that stream's duration, else the input's picked video
	// stream's, else nil (a WebM states none).
	Duration *float64
	// UndecodableAudio lists the codecs of the input's audio streams when
	// none could be kept (the video converts without sound, and the caller
	// logs PHP's warning). It is set once the input was probed, even when
	// the conversion then fails, since PHP logs it before encoding.
	UndecodableAudio []string
	// ToneMapped reports that the HDR chain ran.
	ToneMapped bool
}

// Video re-encodes the MOV or WebM at in (data-root-relative, inside
// media/) to an H.264 MP4 at out (data-root-relative, inside tmp/), as
// MediaOptimizationService::optimizeVideo with the same FFmpeg arguments
// (D29), so both apps write the same bytes on one FFmpeg build. mime is
// the row's type, which pins the demuxer. out is 0600 on success and
// removed on any failure once the encode has started.
func (c *Converter) Video(ctx context.Context, in, out, mime string) (VideoResult, error) {
	var res VideoResult
	demuxer := VideoDemuxer(mime)
	if demuxer == "" {
		return res, fmt.Errorf("media: %s is not a video type the converter re-encodes", mime)
	}
	if err := c.ready(); err != nil {
		return res, err
	}
	if _, err := c.checkPaths(in, "media", out); err != nil {
		return res, err
	}
	inSize, err := c.checkVideoContainer(in, demuxer)
	if err != nil {
		return res, err
	}
	work := path.Dir(out)

	p, err := c.probe(ctx, work, in, demuxer, false)
	if err != nil {
		return res, err
	}
	videoIndex, video, ok := pickVideo(p.Streams)
	if !ok {
		return res, errNoVideoStream
	}
	width, height := video.Width.int(), video.Height.int()
	if area(width, height) > maxVideoPixels {
		return res, fmt.Errorf("Video is %dx%d, more than 8192x4320 pixels", width, height)
	}
	inputDuration := max(p.Format.Duration.float(), video.Duration.float())
	if inputDuration > maxVideoSeconds {
		return res, fmt.Errorf("Video is %s s long, more than %d s", strconv.FormatFloat(math.Round(inputDuration), 'f', -1, 64), maxVideoSeconds)
	}
	audioIndex, audio, hasAudio := pickAudio(p.Streams)
	if !hasAudio {
		for _, s := range p.Streams {
			if s.CodecType == "audio" {
				res.UndecodableAudio = append(res.UndecodableAudio, s.CodecName)
			}
		}
	}

	w, h := targetSize(squarePixelWidth(video), height, rotation(video), int64(c.Limits.VideoMaxDimension))
	res.ToneMapped = isHDR(video) && c.Zscale
	var audioArgs *videoAudio
	if hasAudio {
		audioArgs = &videoAudio{index: audioIndex, channels: audio.Channels.int()}
	}
	args := c.videoArgs(demuxer, c.abs(in), c.abs(out), videoIndex, audioArgs, w, h, res.ToneMapped)

	// From here on, a failure leaves no partial output behind.
	done := false
	defer func() {
		if !done {
			c.removeQuietly(out)
		}
	}()
	ran, err := c.run(ctx, runSpec{
		name: "ffmpeg", path: c.FFmpeg, args: args, dir: work,
		fsize: videoFSize(p.Format.Duration.float(), video.Duration.float(), inSize), outputs: []string{out},
	})
	if err != nil {
		return res, err
	}
	if stderr := string(ran.Stderr); strings.Contains(stderr, "File ended prematurely") {
		return res, fmt.Errorf("The video file ended prematurely: %s", strings.TrimSpace(stderr))
	}

	outProbe, err := c.probe(ctx, work, out, "mov", false)
	if err != nil {
		return res, err
	}
	if outProbe.Format.Duration.float() > maxVideoSeconds {
		return res, fmt.Errorf("Video is longer than %d s", maxVideoSeconds)
	}
	if err := c.checkVideoOutput(out, outProbe); err != nil {
		return res, err
	}
	_, outVideo, _ := pickVideo(outProbe.Streams)
	res.Width, res.Height = outVideo.Width.int(), outVideo.Height.int()
	switch {
	case outVideo.Duration.set:
		d := outVideo.Duration.float()
		res.Duration = &d
	case video.Duration.set:
		d := video.Duration.float()
		res.Duration = &d
	}
	if err := c.Root.Chmod(out, 0o600); err != nil {
		return res, fmt.Errorf("media: %w", err)
	}
	done = true
	return res, nil
}

// checkVideoContainer cross-checks the bytes with the pinned demuxer: an
// EBML header for matroska, an ISOBMFF file that is not a HEIF picture for
// mov, whose top-level boxes must fit the file. It returns the file's
// size.
func (c *Converter) checkVideoContainer(in, demuxer string) (int64, error) {
	f, size, err := c.openRegular(in)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	ct, err := sniffContainer(f, size)
	if err != nil {
		return 0, err
	}
	switch {
	case demuxer == "matroska" && ct.kind == "ebml":
		return size, nil
	case demuxer == "mov" && ct.kind == "isobmff" && !ct.heif():
		return size, checkBoxes(f, size)
	case demuxer == "mov" && ct.heif():
		return 0, fmt.Errorf("media: %s is a HEIF picture, not a video", in)
	}
	return 0, fmt.Errorf("media: %s is not a %s file", in, demuxer)
}

// checkVideoOutput is the converter's check of its own output (D75):
// H.264 in yuv420p, which every browser plays, with the index first.
func (c *Converter) checkVideoOutput(out string, p probeResult) error {
	_, v, ok := pickVideo(p.Streams)
	if !ok || v.CodecName != "h264" || v.PixFmt != "yuv420p" {
		return fmt.Errorf("the converted video is %q in %q, not h264 in yuv420p", v.CodecName, v.PixFmt)
	}
	f, size, err := c.openRegular(out)
	if err != nil {
		return err
	}
	defer f.Close()
	return checkFaststart(f, size)
}

// errNoVideoStream is the PHP converter's refusal of a file with no video
// stream but cover art.
var errNoVideoStream = errors.New("No video stream")

// videoAudio is the picked audio stream's position among the audio
// streams and its channel count.
type videoAudio struct {
	index    int
	channels int64
}

// videoArgs is MediaOptimizationService::videoCommand without the program:
// change both together.
func (c *Converter) videoArgs(demuxer, in, out string, videoIndex int, audio *videoAudio, w, h int64, toneMap bool) []string {
	filters := []string{fmt.Sprintf("scale=%d:%d:out_range=tv", w, h)}
	if toneMap {
		filters = append(filters, toneMapFilters...)
	}
	filters = append(filters, "setsar=1", "format=yuv420p")

	args := []string{
		"-nostdin", "-hide_banner", "-nostats", "-loglevel", "error", "-timelimit", "3600", "-threads", "2",
		"-codec_whitelist", videoDecoders, "-max_pixels", strconv.Itoa(maxVideoPixels),
		"-protocol_whitelist", "file", "-f", demuxer, "-i", "file:" + in,
		"-map", "0:v:" + strconv.Itoa(videoIndex),
	}
	if audio != nil {
		args = append(args, "-map", "0:a:"+strconv.Itoa(audio.index))
	}
	args = append(args,
		"-sn", "-dn", "-map_metadata", "-1", "-map_chapters", "-1",
		"-vf", strings.Join(filters, ","),
		"-c:v", "libx264", "-crf", strconv.Itoa(c.Limits.VideoCRF), "-preset", c.Limits.VideoPreset, "-threads", "2",
	)
	if toneMap {
		args = append(args, "-color_primaries", "bt709", "-color_trc", "bt709", "-colorspace", "bt709")
	}
	if audio != nil {
		args = append(args, "-c:a", "aac", "-b:a", "128k")
		if audio.channels > 2 {
			args = append(args, "-ac", "2")
		}
	}
	return append(args, "-t", strconv.Itoa(maxVideoSeconds+1), "-movflags", "+faststart", "-f", "mp4", "-y", "file:"+out)
}

// videoFSize bounds the encode's output file (architecture 9.5): the
// length at 100 Mbit/s plus 16 MiB, far above any H.264 at the encode
// settings. The length is the longer of the container's and the stream's,
// as the duration refusal reads it, so a container that understates it
// cannot cut the encode; a file that states neither (a browser's
// MediaRecorder WebM) gets 32 times its size, at least 1 GiB, or every
// recording over about 20 s would be cut.
func videoFSize(formatDuration, streamDuration float64, inSize int64) int64 {
	d := max(formatDuration, streamDuration)
	if d <= 0 {
		return max(32*inSize, 1<<30)
	}
	d = min(d, maxVideoSeconds+1)
	return int64(d*100e6/8) + 16*mib
}

// pickVideo is pickVideo: the first video stream that is not cover art, or
// a later one marked default when the first is not, with its position
// among the video streams.
func pickVideo(streams []probeStream) (int, probeStream, bool) {
	return pickStream(streams, "video", func(s probeStream) bool { return disposition(s.Disposition, "attached_pic") == 0 })
}

// pickAudio is pickAudio: the first audio stream in a codec FFmpeg may
// decode here, or a later one marked default when the first is not.
func pickAudio(streams []probeStream) (int, probeStream, bool) {
	return pickStream(streams, "audio", func(s probeStream) bool { return slices.Contains(audioCodecs, s.CodecName) })
}

func pickStream(streams []probeStream, typ string, usable func(probeStream) bool) (int, probeStream, bool) {
	picked, pickedIsDefault, ordinal := -1, false, 0
	var stream probeStream
	for _, s := range streams {
		if s.CodecType != typ {
			continue
		}
		isDefault := disposition(s.Disposition, "default") == 1
		if usable(s) && (picked < 0 || (isDefault && !pickedIsDefault)) {
			picked, stream, pickedIsDefault = ordinal, s, isDefault
		}
		ordinal++
	}
	return picked, stream, picked >= 0
}

// rotation is the stream's display matrix rotation in degrees, rounded
// half away from zero (0 when it has none).
func rotation(s probeStream) int64 {
	for _, sd := range s.SideData {
		if sd.Type.isString("Display Matrix") {
			return int64(math.Round(sd.Rotation.float()))
		}
	}
	return 0
}

// aspectRatio is the PHP converter's /^(\d+):(\d+)$/, whose $ also matches
// before a final newline.
var aspectRatio = regexp.MustCompile(`\A(\d+):(\d+)\n?\z`)

// squarePixelWidth is the stored width in square pixels: an anamorphic
// source (720x480 at 32:27 shows as 853x480) would otherwise be squeezed
// by the setsar=1 every conversion ends with.
func squarePixelWidth(s probeStream) int64 {
	width := s.Width.int()
	m := aspectRatio.FindStringSubmatch(s.SampleAspectRatio.string())
	if m == nil {
		return width
	}
	num, den := phpIntOfFloat(leadingFloat(m[1]), m[1]), phpIntOfFloat(leadingFloat(m[2]), m[2])
	if num == 0 || den == 0 || num == den {
		return width
	}
	return int64(math.Round(float64(width) * float64(num) / float64(den)))
}

// targetSize is targetSize: the displayed size (sides swapped for a
// quarter turn) fitted inside maxDimension on its long side, both sides
// even, which yuv420p H.264 needs. PHP's round and math.Round both round
// half away from zero.
func targetSize(width, height, rotation, maxDimension int64) (int64, int64) {
	if rotation%180 != 0 {
		width, height = height, width
	}
	if width > maxDimension || height > maxDimension {
		if width >= height {
			height = int64(math.Round(float64(height)*float64(maxDimension)/float64(width)/2)) * 2
			width = maxDimension
		} else {
			width = int64(math.Round(float64(width)*float64(maxDimension)/float64(height)/2)) * 2
			height = maxDimension
		}
	}
	return width &^ 1, height &^ 1
}

// isHDR is a PQ or HLG stream.
func isHDR(s probeStream) bool {
	return s.ColorTransfer.isString("smpte2084") || s.ColorTransfer.isString("arib-std-b67")
}
