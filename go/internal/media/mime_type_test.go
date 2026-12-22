package media

import (
	"slices"
	"strings"
	"testing"

	"github.com/diegovogel/klog/internal/store"
)

// Ports of tests/Unit/MimeTypeTest.php. Dataset cases are subtests named as
// the PHP datasets name them.

func wantMediaTypes(t *testing.T, want store.MediaType, cases [][2]string) {
	t.Helper()
	for _, c := range cases {
		t.Run(c[0], func(t *testing.T) {
			got, err := MediaTypeFromMime(c[1])
			if err != nil || got != want {
				t.Errorf("MediaTypeFromMime(%q) = %q, %v; want %q", c[1], got, err, want)
			}
		})
	}
}

func TestMimeType_MimeTypeEnum_MapsImageMIMETypesToImageMediaType(t *testing.T) {
	wantMediaTypes(t, store.MediaImage, [][2]string{
		{"jpeg", "image/jpeg"}, {"png", "image/png"}, {"gif", "image/gif"}, {"webp", "image/webp"},
		{"heic", "image/heic"}, {"heif", "image/heif"}, {"avif", "image/avif"},
	})
}

func TestMimeType_MimeTypeEnum_MapsVideoMIMETypesToVideoMediaType(t *testing.T) {
	wantMediaTypes(t, store.MediaVideo, [][2]string{
		{"quicktime", "video/quicktime"}, {"mp4", "video/mp4"}, {"webm", "video/webm"},
	})
}

func TestMimeType_MimeTypeEnum_MapsAudioMIMETypesToAudioMediaType(t *testing.T) {
	wantMediaTypes(t, store.MediaAudio, [][2]string{
		{"mpeg", "audio/mpeg"}, {"wav", "audio/wav"}, {"mp4", "audio/mp4"}, {"webm", "audio/webm"},
	})
}

func TestMimeType_MimeTypeEnum_ThrowsOnUnknownMIMEType(t *testing.T) {
	got, err := MediaTypeFromMime("application/pdf")
	if err == nil || err.Error() != "Unexpected mime type: application/pdf" || got != "" {
		t.Fatalf("MediaTypeFromMime(application/pdf) = %q, %v", got, err)
	}
}

// TestMediaTypeFromMime_NoNormalizing: tryFrom takes the exact value, so an
// alias, a codec parameter or capitals are unknown too.
func TestMediaTypeFromMime_NoNormalizing(t *testing.T) {
	for _, mime := range []string{"audio/x-m4a", "audio/mp4;codecs=mp4a.40.2", "IMAGE/JPEG", " image/jpeg", ""} {
		if got, err := MediaTypeFromMime(mime); err == nil || err.Error() != "Unexpected mime type: "+mime {
			t.Errorf("MediaTypeFromMime(%q) = %q, %v; want the unknown type error", mime, got, err)
		}
	}
}

// values is MimeType::values(): every case's value, in case order.
func values() []string {
	var out []string
	for _, m := range Types() {
		out = append(out, m.Value)
	}
	return out
}

func TestMimeType_MimeTypeEnum_IncludesAllEnumCasesInValues(t *testing.T) {
	v := values()
	for _, want := range []string{"video/webm", "audio/webm", "audio/mp4"} {
		if !slices.Contains(v, want) {
			t.Errorf("values() %q lacks %q", v, want)
		}
	}
	if len(v) != len(Types()) || len(v) != 14 {
		t.Errorf("%d values for %d cases, want 14", len(v), len(Types()))
	}
}

func TestMimeType_MimeTypeEnum_ExposesAMediaTypeForEveryCase(t *testing.T) {
	for _, m := range Types() {
		t.Run("(App\\Enums\\MimeType Enum ("+m.Name+", '"+m.Value+"'))", func(t *testing.T) {
			if _, err := store.ParseMediaType(string(m.MediaType)); err != nil {
				t.Errorf("%s: %v", m.Name, err)
			}
		})
	}
}

// byName is the case with this PHP name.
func byName(t *testing.T, name string) MimeType {
	t.Helper()
	for _, m := range Types() {
		if m.Name == name {
			return m
		}
	}
	t.Fatalf("no case %s", name)
	return MimeType{}
}

func TestMimeType_MimeTypeEnum_ReturnsHumanFriendlyLabelsForEachCase(t *testing.T) {
	for name, want := range map[string]string{
		"JPEG": "JPG", "MPEG": "MP3", "MP4_AUDIO": "M4A", "WEBM_VIDEO": "WEBM", "WEBM_AUDIO": "WEBM", "PNG": "PNG",
	} {
		if got := byName(t, name).Label; got != want {
			t.Errorf("%s label %q, want %q", name, got, want)
		}
	}
}

func TestMimeType_MimeTypeEnum_GroupsLabelsByMediaType(t *testing.T) {
	grouped := LabelsByMediaType()
	var keys []string
	labels := map[string][]string{}
	for _, g := range grouped {
		keys = append(keys, g.Type)
		labels[g.Type] = g.Labels
	}
	slices.Sort(keys)
	if want := []string{"audio", "image", "video"}; !slices.Equal(keys, want) {
		t.Fatalf("keys %q, want %q", keys, want)
	}
	for typ, want := range map[string][]string{
		"image": {"JPG", "PNG", "HEIC", "AVIF"}, "video": {"MP4", "MOV", "WEBM"}, "audio": {"MP3", "WAV", "M4A", "WEBM"},
	} {
		for _, l := range want {
			if !slices.Contains(labels[typ], l) {
				t.Errorf("%s labels %q lack %q", typ, labels[typ], l)
			}
		}
	}
}

func TestMimeType_MimeTypeEnum_NormalizesAliasesAndCodecParametersToCanonicalMIMETypes(t *testing.T) {
	for _, c := range [][3]string{
		{"macOS m4a", "audio/x-m4a", "audio/mp4"},
		{"bare m4a", "audio/m4a", "audio/mp4"},
		{"finfo wav", "audio/x-wav", "audio/wav"},
		{"wave", "audio/wave", "audio/wav"},
		{"mp3", "audio/mp3", "audio/mpeg"},
		{"jpg", "image/jpg", "image/jpeg"},
		{"codec suffix", "audio/mp4;codecs=mp4a.40.2", "audio/mp4"},
		{"uppercase", "Audio/X-M4A", "audio/mp4"},
		{"canonical passthrough", "video/quicktime", "video/quicktime"},
		{"unknown passthrough", "application/pdf", "application/pdf"},
	} {
		t.Run(c[0], func(t *testing.T) {
			if got := Normalize(c[1]); got != c[2] {
				t.Errorf("Normalize(%q) = %q, want %q", c[1], got, c[2])
			}
		})
	}
}

func TestMimeType_MimeTypeEnum_AcceptsAliasesWhenValidatingDetectedMIMETypes(t *testing.T) {
	av := AcceptedValues()
	for _, want := range []string{"audio/x-m4a", "audio/x-wav", "audio/mp4"} {
		if !slices.Contains(av, want) {
			t.Errorf("AcceptedValues() %q lacks %q", av, want)
		}
	}
	if slices.Contains(av, "application/pdf") {
		t.Errorf("AcceptedValues() %q has application/pdf", av)
	}
}

func TestMimeType_MimeTypeEnum_ResolvesACaseFromAFileExtension(t *testing.T) {
	for _, c := range []struct{ name, ext, want string }{
		{"m4a", "m4a", "MP4_AUDIO"},
		{"uppercase with dot", ".M4A", "MP4_AUDIO"},
		{"jpeg", "jpeg", "JPEG"},
		{"mp4", "mp4", "MP4"},
		{"unknown", "pdf", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, ok := FromExtension(c.ext)
			if ok != (c.want != "") || m.Name != c.want {
				t.Errorf("FromExtension(%q) = %q, %v; want %q", c.ext, m.Name, ok, c.want)
			}
		})
	}
}

// TestFromExtension_Edges: every leading dot goes, only leading ones; WebM
// is the video case (the audio case lists no extension); only ASCII
// letters are lowercased; the result is a copy.
func TestFromExtension_Edges(t *testing.T) {
	for ext, want := range map[string]string{
		"..mov": "MOV", "webm": "WEBM_VIDEO", "WEBM": "WEBM_VIDEO", "jpg": "JPEG", "HEIC": "HEIC", "mp3": "MPEG",
		"": "", ".": "", "m4a.": "", " m4a": "", "HEİC": "", "jpe": "", "mp4;": "",
	} {
		m, ok := FromExtension(ext)
		if ok != (want != "") || m.Name != want {
			t.Errorf("FromExtension(%q) = %q, %v; want %q", ext, m.Name, ok, want)
		}
	}
	m, _ := FromExtension("jpg")
	m.Extensions[0] = "exe"
	if again, _ := FromExtension("jpg"); again.Extensions[0] != "jpg" {
		t.Fatalf("the table changed: %+v", again)
	}
}

func TestMimeType_MimeTypeEnum_ListsExplicitExtensionsInTheAcceptAttributeSoIOSCanPickAudioFiles(t *testing.T) {
	accept := strings.Split(AcceptAttribute(), ",")
	for _, want := range []string{"image/*", "video/*", "audio/*", ".m4a", ".mp3", ".wav", ".heic", ".mov"} {
		if !slices.Contains(accept, want) {
			t.Errorf("accept %q lacks %q", accept, want)
		}
	}
	if unique := slices.Compact(slices.Sorted(slices.Values(accept))); len(unique) != len(accept) {
		t.Errorf("accept %q repeats an entry", accept)
	}
}

func TestMimeType_Resolve_TakesTheTypeFromTheContentsExceptAnAudioClaimForAnAudioOnlyContainer(t *testing.T) {
	for _, c := range []struct{ name, detected, claimed, want string }{
		{"contents match the claim", "image/jpeg", "image/jpeg", "JPEG"},
		{"contents win over the claim", "image/jpeg", "image/heic", "JPEG"},
		{"a playlist claimed as video is unsupported", "text/plain", "video/quicktime", ""},
		{"an SVG claimed as HEIC is unsupported", "image/svg+xml", "image/heic", ""},
		{"an alias is normalized", "audio/x-wav", "audio/wav", "WAV"},
		{"audio-only WebM keeps the audio claim", "video/webm", "audio/webm", "WEBM_AUDIO"},
		{"audio-only MP4 keeps the audio claim", "video/mp4", "audio/mp4;codecs=mp4a.40.2", "MP4_AUDIO"},
		{"an audio claim does not cross containers", "video/quicktime", "audio/mp4", "MOV"},
		{"a video claim gets no audio override", "video/webm", "video/webm", "WEBM_VIDEO"},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, ok := Resolve(c.detected, c.claimed)
			if ok != (c.want != "") || m.Name != c.want {
				t.Errorf("Resolve(%q, %q) = %q, %v; want %q", c.detected, c.claimed, m.Name, ok, c.want)
			}
		})
	}
}

func TestMimeType_Resolve_GivesEveryTypeTheExtensionItsStoredFilesGet(t *testing.T) {
	var got []string
	for _, m := range Types() {
		got = append(got, m.Extension())
	}
	want := []string{"jpg", "png", "gif", "webp", "heic", "heif", "avif", "mov", "mp4", "webm", "mp3", "wav", "m4a", "webm"}
	if !slices.Equal(got, want) {
		t.Errorf("extensions %q, want %q", got, want)
	}
}

// TestNeedsConversion_FormatLists: IMAGICK_FORMATS and FFMPEG_FORMATS by
// exact value, and NeedsOptimization is their union.
func TestNeedsConversion_FormatLists(t *testing.T) {
	image := []string{"image/heic", "image/heif", "image/avif"}
	demuxers := map[string]string{"video/quicktime": "mov", "video/webm": "matroska"}
	for _, m := range append(values(), "image/HEIC", "video/x-matroska", "audio/webm", " image/heic", "image/heic;x=1", "") {
		wantImage := slices.Contains(image, m)
		wantDemuxer := demuxers[m]
		if got := NeedsImageConversion(m); got != wantImage {
			t.Errorf("NeedsImageConversion(%q) = %v", m, got)
		}
		if got := VideoDemuxer(m); got != wantDemuxer {
			t.Errorf("VideoDemuxer(%q) = %q, want %q", m, got, wantDemuxer)
		}
		if got := NeedsVideoOptimization(m); got != (wantDemuxer != "") {
			t.Errorf("NeedsVideoOptimization(%q) = %v", m, got)
		}
		if got := NeedsOptimization(m); got != (wantImage || wantDemuxer != "") {
			t.Errorf("NeedsOptimization(%q) = %v", m, got)
		}
	}
}
