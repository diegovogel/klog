package media

import (
	"fmt"
	"slices"
	"strings"

	"github.com/diegovogel/klog/internal/sanitize"
	"github.com/diegovogel/klog/internal/store"
)

// MimeType is one case of App\Enums\MimeType.
type MimeType struct {
	Name       string          // the PHP case name: "JPEG", "WEBM_AUDIO"
	Value      string          // "image/jpeg"
	Label      string          // label(): "JPG", "MP3", "M4A", "WEBM", else the case name
	MediaType  store.MediaType // mediaType()
	Extensions []string        // extensions(): what the file picker offers; none for audio/webm
}

// Extension is extension(): the extension a stored file of this type gets
// when GuessExtension knows none. WebM audio has none of its own in
// Extensions, so it is "webm".
func (m MimeType) Extension() string {
	if m.Value == "audio/webm" {
		return "webm"
	}
	return m.Extensions[0]
}

// types are the cases in declaration order.
var types = []MimeType{
	{"JPEG", "image/jpeg", "JPG", store.MediaImage, []string{"jpg", "jpeg"}},
	{"PNG", "image/png", "PNG", store.MediaImage, []string{"png"}},
	{"GIF", "image/gif", "GIF", store.MediaImage, []string{"gif"}},
	{"WEBP", "image/webp", "WEBP", store.MediaImage, []string{"webp"}},
	{"HEIC", "image/heic", "HEIC", store.MediaImage, []string{"heic"}},
	{"HEIF", "image/heif", "HEIF", store.MediaImage, []string{"heif"}},
	{"AVIF", "image/avif", "AVIF", store.MediaImage, []string{"avif"}},
	{"MOV", "video/quicktime", "MOV", store.MediaVideo, []string{"mov"}},
	{"MP4", "video/mp4", "MP4", store.MediaVideo, []string{"mp4"}},
	{"WEBM_VIDEO", "video/webm", "WEBM", store.MediaVideo, []string{"webm"}},
	{"MPEG", "audio/mpeg", "MP3", store.MediaAudio, []string{"mp3"}},
	{"WAV", "audio/wav", "WAV", store.MediaAudio, []string{"wav"}},
	{"MP4_AUDIO", "audio/mp4", "M4A", store.MediaAudio, []string{"m4a"}},
	{"WEBM_AUDIO", "audio/webm", "WEBM", store.MediaAudio, nil},
}

// aliases is MimeType::ALIASES, in its order: non-canonical names browsers
// or finfo report for supported formats.
var aliases = []struct{ from, to string }{
	{"audio/x-m4a", "audio/mp4"},
	{"audio/m4a", "audio/mp4"},
	{"audio/x-wav", "audio/wav"},
	{"audio/wave", "audio/wav"},
	{"audio/vnd.wave", "audio/wav"},
	{"audio/mp3", "audio/mpeg"},
	{"image/jpg", "image/jpeg"},
}

// Types returns every case in declaration order (MimeType::cases).
func Types() []MimeType {
	out := slices.Clone(types)
	for i := range out {
		out[i].Extensions = slices.Clone(out[i].Extensions)
	}
	return out
}

// Lookup is MimeType::tryFrom: the case whose value is exactly value.
func Lookup(value string) (MimeType, bool) {
	for _, m := range types {
		if m.Value == value {
			m.Extensions = slices.Clone(m.Extensions)
			return m, true
		}
	}
	return MimeType{}, false
}

// AcceptedValues is MimeType::acceptedValues: the values, then the alias
// names, which the mimetypes rule of media.* accepts.
func AcceptedValues() []string {
	out := make([]string, 0, len(types)+len(aliases))
	for _, m := range types {
		out = append(out, m.Value)
	}
	for _, a := range aliases {
		out = append(out, a.from)
	}
	return out
}

// AcceptAttribute is MimeType::acceptAttribute: the file input's accept
// value, the three wildcards then every extension once, in case order.
func AcceptAttribute() string {
	parts := []string{"image/*", "video/*", "audio/*"}
	var seen []string
	for _, m := range types {
		for _, ext := range m.Extensions {
			if !slices.Contains(seen, ext) {
				seen = append(seen, ext)
				parts = append(parts, "."+ext)
			}
		}
	}
	return strings.Join(parts, ",")
}

// TypeLabels is one entry of MimeType::labelsByMediaType.
type TypeLabels struct {
	Type   string
	Labels []string
}

// LabelsByMediaType is MimeType::labelsByMediaType: image, video and audio
// (MediaType::values order), each with its cases' labels in case order.
func LabelsByMediaType() []TypeLabels {
	out := []TypeLabels{{Type: string(store.MediaImage)}, {Type: string(store.MediaVideo)}, {Type: string(store.MediaAudio)}}
	for _, m := range types {
		for i := range out {
			if out[i].Type == string(m.MediaType) {
				out[i].Labels = append(out[i].Labels, m.Label)
			}
		}
	}
	return out
}

// Normalize is MimeType::normalize: the part before the first ";", trimmed
// of PHP trim's characters, lowercased in ASCII, then an alias replaced by
// its canonical value.
func Normalize(mime string) string {
	base, _, _ := strings.Cut(mime, ";")
	base = sanitize.LowerASCII(strings.Trim(base, " \t\n\r\x00\x0B"))
	for _, a := range aliases {
		if a.from == base {
			return a.to
		}
	}
	return base
}

// Resolve is MimeType::resolve: the type to store for a file, from what
// Sniff detected and what the client claimed. The contents decide, except
// that a detected video/webm or video/mp4 takes a claimed audio/webm or
// audio/mp4 (finfo sees the container, not the tracks). ok is false when
// the contents are no supported format.
func Resolve(detected, claimed string) (MimeType, bool) {
	detected, claimed = Normalize(detected), Normalize(claimed)
	if (detected == "video/webm" && claimed == "audio/webm") || (detected == "video/mp4" && claimed == "audio/mp4") {
		return Lookup(claimed)
	}
	return Lookup(detected)
}

// FromExtension is MimeType::fromExtension: the first case whose
// extensions() list the extension, after leading dots are trimmed and ASCII
// letters lowercased (PHP 8.2's strtolower). WebM audio lists none, so
// "webm" is WebM video.
func FromExtension(ext string) (MimeType, bool) {
	ext = sanitize.LowerASCII(strings.TrimLeft(ext, "."))
	for _, m := range types {
		if slices.Contains(m.Extensions, ext) {
			m.Extensions = slices.Clone(m.Extensions)
			return m, true
		}
	}
	return MimeType{}, false
}

// MediaTypeFromMime is MimeType::mediaTypeFromMime: the media type of the
// case whose value is exactly mime (no normalizing), else the exception's
// message as the error.
func MediaTypeFromMime(mime string) (store.MediaType, error) {
	m, ok := Lookup(mime)
	if !ok {
		return "", fmt.Errorf("Unexpected mime type: %s", mime)
	}
	return m.MediaType, nil
}

// NeedsOptimization is MediaOptimizationService::needsOptimization of a
// media row with this mime_type: an image to convert or a video to
// re-encode.
func NeedsOptimization(mime string) bool {
	return NeedsImageConversion(mime) || NeedsVideoOptimization(mime)
}

// NeedsImageConversion is needsImageConversion: the IMAGICK_FORMATS keys,
// by exact value.
func NeedsImageConversion(mime string) bool {
	switch mime {
	case "image/heic", "image/heif", "image/avif":
		return true
	}
	return false
}

// NeedsVideoOptimization is needsVideoOptimization: the FFMPEG_FORMATS keys,
// by exact value.
func NeedsVideoOptimization(mime string) bool {
	return VideoDemuxer(mime) != ""
}

// VideoDemuxer is FFMPEG_FORMATS: the FFmpeg demuxer a video of this type
// is read with (pinned, so the file cannot choose one), "" for a type that
// is not re-encoded.
func VideoDemuxer(mime string) string {
	switch mime {
	case "video/quicktime":
		return "mov"
	case "video/webm":
		return "matroska"
	}
	return ""
}

// extensions is the part of Symfony's MimeTypes map (symfony/mime) Klog can
// reach: every type Sniff returns and every MimeType value and alias, each
// with the first extension Symfony lists. A type not here has none.
var extensions = map[string]string{
	"application/octet-stream": "bin",
	"application/pdf":          "pdf",
	"audio/m4a":                "m4a",
	"audio/mp3":                "mp3",
	"audio/mp4":                "m4a",
	"audio/mpeg":               "mp3",
	"audio/vnd.wave":           "wav",
	"audio/wav":                "wav",
	"audio/wave":               "wav",
	"audio/webm":               "weba",
	"audio/x-m4a":              "m4a",
	"audio/x-mpegurl":          "m3u",
	"audio/x-wav":              "wav",
	"image/avif":               "avif",
	"image/gif":                "gif",
	"image/heic":               "heic",
	"image/heif":               "heif",
	"image/jpeg":               "jpg",
	"image/png":                "png",
	"image/svg+xml":            "svg",
	"image/webp":               "webp",
	"text/html":                "html",
	"text/plain":               "txt",
	"video/mp4":                "mp4",
	"video/quicktime":          "mov",
	"video/webm":               "webm",
	"video/x-matroska":         "mkv",
}

// GuessExtension is UploadedFile::guessExtension of a file whose detected
// type is mime: Symfony's MimeTypes::getExtensions(mime)[0], looked up as
// given and then lowercased (no trimming, no parameters), "" when it lists
// none.
func GuessExtension(mime string) string {
	if ext, ok := extensions[mime]; ok {
		return ext
	}
	return extensions[sanitize.LowerASCII(mime)]
}
