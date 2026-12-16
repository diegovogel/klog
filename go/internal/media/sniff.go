package media

import (
	"bytes"
	"errors"
	"fmt"
	"io"
)

// Sniff ports what PHP's finfo (FILEINFO_MIME_TYPE, the libmagic 5.46 that
// PHP 8.5 bundles) answers for a file, which Symfony's getMimeType returns
// and the mimetypes rule reads. It is a port of the rules that decide the
// supported formats and their near misses, not of libmagic:
//
//   - For a file finfo calls a supported type (AcceptedValues), Sniff gives
//     the same answer. This includes the order in which libmagic tries its
//     rules where two of them match the same bytes, and the rules that
//     match first and stop the search without naming a type (a RIFF, ID3 or
//     ftyp header it does not know), which leave a file refused even though
//     a later rule would have named a supported type.
//   - Sniff refuses what finfo refuses because a rule of another format
//     outranks the supported one for the same bytes (refusals.go): the tar
//     header checksum, the DOS and FAT boot sectors that catch about one
//     MP3 in a thousand, box sizes that read as other magic numbers, and
//     the two-byte tests that outrank an MPEG frame. libmagic has about
//     3,000 rules at least as strong as the weakest supported one; only
//     those that can match a supported format's free bytes in more than
//     about one file in 16 million are ported, so a rarer collision is a
//     file finfo refuses and Sniff accepts.
//   - For any other file Sniff gives a type no rule accepts: finfo's own
//     answer when it is one of labels, else text/plain or
//     application/octet-stream by libmagic's text test.
//
// It reads at most BytesMax bytes of the file, as libmagic does: an ID3 tag
// sends the test to the bytes after the tag, which can lie megabytes in
// (cover art), so Sniff takes the whole file rather than a head.
func Sniff(r io.ReaderAt, size int64) (string, error) {
	switch {
	case size <= 0:
		return "application/x-empty", nil
	case size == 1:
		// libmagic's "very short file (no magic)".
		return "application/octet-stream", nil
	}
	end := min(size, BytesMax)
	head, err := readAt(r, 0, end)
	if err != nil {
		return "", err
	}
	if isTar(head) {
		// libmagic's tar test runs before any rule; finfo answers
		// application/x-tar, which no rule accepts.
		return "application/octet-stream", nil
	}
	mime, err := binaryRules(r, 0, end, head, 0)
	if err != nil || mime != "" {
		return mime, err
	}
	return textRules(head), nil
}

const (
	// BytesMax is libmagic's default bytes_max: it reads no further.
	BytesMax = 7 << 20
	// indirMax is libmagic's default indir_max: the depth of ID3 tags
	// within ID3 tags at which finfo fails.
	indirMax = 50
	// ebmlSearchEnd is the last offset at which the EBML rule's
	// search/4096 from offset 4 finds the DocType element id.
	ebmlSearchEnd = 4 + 4096
	// headSize is the most any rule but the ID3 one reads from where it
	// starts: the DocType id found at ebmlSearchEnd, the size byte it
	// skips, then "matroska".
	headSize = ebmlSearchEnd + 2 + 1 + len("matroska")
)

// ErrIndirectLimit is finfo failing on ID3 tags nested indirMax deep
// ("indirect count (50) exceeded"): finfo returns false with a warning,
// which Laravel turns into an ErrorException.
var ErrIndirectLimit = errors.New("media: indirect count (50) exceeded")

// labels are the answers Sniff gives: the supported types finfo names and
// the near misses mimetypes.json pins.
var labels = []string{
	"image/jpeg", "image/png", "image/gif", "image/webp", "image/heic", "image/heif", "image/avif",
	"video/quicktime", "video/mp4", "video/webm", "video/x-matroska",
	"audio/mpeg", "audio/x-wav", "audio/x-m4a", "audio/mp4",
	"application/pdf", "audio/x-mpegurl", "image/svg+xml", "text/html", "text/x-php", "text/plain",
	"application/octet-stream", "application/x-empty",
}

// readAt reads the rule window starting at off: up to headSize bytes, never
// past end.
func readAt(r io.ReaderAt, off, end int64) ([]byte, error) {
	b := make([]byte, min(end-off, int64(headSize)))
	n, err := r.ReadAt(b, off)
	if err != nil && !(errors.Is(err, io.EOF) && n == len(b)) {
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("media: sniffing: the file is shorter than its size (%d bytes at %d)", n, off)
		}
		return nil, fmt.Errorf("media: sniffing: %w", err)
	}
	return b, nil
}

// brands are the ftyp major brands (offset 8) libmagic maps to a type Sniff
// knows, in the magic file's order. Each matches as a prefix of the brand,
// as libmagic's string test does: "iso" is any isoN, "M4A" is "M4A ".
// Brands it maps to other types (3GPP, JPEG 2000, image sequences, M4V)
// and brands it does not know both end the search without a known type.
var brands = []struct{ prefix, mime string }{
	{"XAVC", "video/mp4"}, {"ARRI", "video/mp4"}, {"avc1", "video/mp4"}, {"bbxm", "video/mp4"},
	{"qt", "video/quicktime"}, {"dash", "video/mp4"},
	{"F4V", "video/mp4"}, {"F4P", "video/mp4"}, {"F4A", "audio/mp4"}, {"F4B", "audio/mp4"},
	{"iso", "video/mp4"}, {"isml", "video/mp4"},
	{"M4A", "audio/x-m4a"}, {"M4B", "audio/mp4"}, {"M4P", "video/mp4"},
	{"mmp4", "video/mp4"}, {"mobi", "video/mp4"}, {"mp41", "video/mp4"}, {"mp42", "video/mp4"},
	{"mqt", "video/quicktime"}, {"MSNV", "audio/mp4"}, {"NDAS", "audio/mp4"},
	{"NDSC", "video/mp4"}, {"NDSH", "video/mp4"}, {"NDSM", "video/mp4"}, {"NDSP", "video/mp4"}, {"NDSS", "video/mp4"},
	{"NDXC", "video/mp4"}, {"NDXH", "video/mp4"}, {"NDXM", "video/mp4"}, {"NDXP", "video/mp4"},
	{"niko", "video/mp4"},
	{"mif1", "image/heif"}, {"heic", "image/heic"}, {"heix", "image/heic"},
	{"heim", "image/heif"}, {"heis", "image/heif"}, {"avic", "image/heif"},
	{"avif", "image/avif"}, {"avis", "image/avif"},
}

// binaryRules runs libmagic's binary rules on the window [base, end) of the
// file, whose first bytes are b, in the order libmagic tries them, and
// returns the type of the first rule that matches. A rule that matches
// without naming a type Sniff knows ends the search too, with "", as does
// no match at all.
func binaryRules(r io.ReaderAt, base, end int64, b []byte, depth int) (string, error) {
	if depth >= indirMax {
		return "", ErrIndirectLimit
	}
	w := &window{r: r, base: base, n: end - base, b: b}
	mime, err := binaryRulesAt(w, depth)
	if err == nil && w.err != nil {
		err = fmt.Errorf("media: sniffing: %w", w.err)
	}
	return mime, err
}

func binaryRulesAt(w *window, depth int) (string, error) {
	b, at := w.b, w.at

	// JPEG (belong&0xffffff00 0xffd8ff00), GIF, PNG and RF64 outrank the
	// rules of strongRefusal.
	if at(0, "\xff\xd8\xff") && len(b) >= 4 {
		return "image/jpeg", nil
	}
	if at(0, "GIF8") {
		return "image/gif", nil
	}
	if at(0, "\x89PNG\r\n\x1a\n\x00\x00\x00\x0dIHDR") || (at(0, "\x89PNG\r\n\x1a\n\x00\x00\x00\x04CgBI") && at(24, "\x00\x00\x00\x0dIHDR")) {
		return "image/png", nil
	}
	if at(0, "RF64\xff\xff\xff\xffWAVEds64") {
		return "audio/x-wav", nil
	}
	if strongRefusal(w) {
		return "", nil
	}
	// A layer III v1 MPEG frame with a usable bitrate outranks the box
	// types at offset 4.
	if len(b) >= 3 && b[0] == 0xff && b[1]&0xfe == 0xfa && b[2]&0xf0 != 0 && b[2]&0xf0 != 0xf0 {
		return "audio/mpeg", nil
	}
	// EBML: the first DocType element id from offset 4, one size byte
	// skipped, names the type. The rule has no description, so without a
	// known DocType the search goes on.
	if at(0, "\x1a\x45\xdf\xa3") {
		window := b[4:min(len(b), ebmlSearchEnd+2)]
		if i := bytes.Index(window, []byte{0x42, 0x82}); i >= 0 {
			switch doc := 4 + i + 3; {
			case at(doc, "webm"):
				return "video/webm", nil
			case at(doc, "matroska"):
				return "video/x-matroska", nil
			}
		}
	}
	if boxRefusal(w) {
		return "", nil
	}
	// ISO base media and QuickTime box types at offset 4.
	switch {
	case at(4, "ftyp"):
		for _, br := range brands {
			if at(8, br.prefix) {
				return br.mime, nil
			}
		}
		return "", nil
	case at(4, "moov"), at(4, "mdat"), at(4, "wide"):
		return "video/quicktime", nil
	case at(4, "idsc"), at(4, "pckg"):
		return "", nil
	}
	switch {
	case at(0, "RIFF"):
		switch {
		case at(8, "WAVE"):
			return "audio/x-wav", nil
		case at(8, "WEBP"):
			return "image/webp", nil
		}
		return "", nil
	case at(0, "ID3"):
		// The tag's syncsafe size at 6: the test goes on after the tag,
		// with the binary rules only, at one more level of indirection.
		if len(b) < 10 {
			return "", nil
		}
		size := int64(b[6]&0x7f)<<21 | int64(b[7]&0x7f)<<14 | int64(b[8]&0x7f)<<7 | int64(b[9]&0x7f)
		next := w.base + 10 + size
		end := w.base + w.n
		if next > end {
			return "", nil
		}
		nb, err := readAt(w.r, next, end)
		if err != nil {
			return "", err
		}
		return binaryRules(w.r, next, end, nb, depth+1)
	}
	if weakRefusal(w) {
		return "", nil
	}
	// The other MPEG audio frames: layer II v1, and layers I to III of
	// v2 and v2.5 as libmagic lists them, with no bitrate test.
	if len(b) >= 2 && b[0] == 0xff {
		switch b[1] & 0xfe {
		case 0xfc, 0xf2, 0xf4, 0xf6, 0xe2:
			return "audio/mpeg", nil
		}
	}
	if at(0, "%PDF-") || at(0, "\n%PDF-") {
		return "application/pdf", nil
	}
	return "", nil
}

// textRules is what libmagic answers when no binary rule named a type: its
// text rules for a file that looks like text, else application/octet-stream.
// Only the window Sniff read is examined.
func textRules(b []byte) string {
	if !looksText(b) {
		return "application/octet-stream"
	}
	switch {
	case searchFold(b, "%PDF-", 1024, false) >= 0:
		return "application/pdf"
	case len(b) >= 5 && bytes.EqualFold(b[:5], []byte("<?php")), bytes.HasPrefix(b, []byte("<?\n")), bytes.HasPrefix(b, []byte("<?\r")):
		return "text/x-php"
	case bytes.HasPrefix(b, []byte("#EXTM3U")):
		return "audio/x-mpegurl"
	case bytes.HasPrefix(b, []byte("<svg")),
		bytes.HasPrefix(b, []byte("<?xml version=")) && len(b) > 19 && bytes.Contains(b[19:min(len(b), 19+4096+4)], []byte("<svg")),
		searchFold(b, "<!doctype svg", 4096, true) >= 0:
		return "image/svg+xml"
	}
	for _, p := range []struct {
		pat     string
		compact bool
	}{
		{"<!doctype html", true}, {"<head>", false}, {"<head ", true}, {"<title>", false}, {"<title ", true},
		{"<html>", false}, {"<html ", true}, {"<script>", false}, {"<script ", true}, {"<style>", false},
		{"<style ", true}, {"<table>", false}, {"<table ", true}, {"<a href=", false},
	} {
		if searchFold(b, p.pat, 4096, p.compact) >= 0 {
			return "text/html"
		}
	}
	return "text/plain"
}

// looksText is libmagic's text test, simplified: after trailing NULs are
// dropped (keeping one byte), every byte is one its text tables allow in
// ASCII, ISO-8859 or extended-ASCII text (so a NUL or most C0 controls make
// the file binary), or the bytes are UTF-16 after a byte order mark with no
// such control in the ASCII range. libmagic's further heuristics, which
// call a few more binary files text, are not ported.
func looksText(b []byte) bool {
	textByte := func(c byte) bool { return c >= 0x20 || (c >= 7 && c <= 13) || c == 27 }
	if len(b) >= 2 && len(b)%2 == 0 && (b[0] == 0xff && b[1] == 0xfe || b[0] == 0xfe && b[1] == 0xff) {
		for i := 2; i+1 < len(b); i += 2 {
			u := uint16(b[i])<<8 | uint16(b[i+1])
			if b[0] == 0xff {
				u = uint16(b[i+1])<<8 | uint16(b[i])
			}
			if u < 0x80 && (!textByte(byte(u)) || u == 0x7f) {
				return false
			}
		}
		return true
	}
	for len(b) > 1 && b[len(b)-1] == 0 {
		b = b[:len(b)-1]
	}
	for _, c := range b {
		if !textByte(c) {
			return false
		}
	}
	return true
}

// searchFold is libmagic's search/N with the c flag (a lowercase letter in
// the pattern matches either case) and, when compact, the W flag (a space
// in the pattern matches one or more whitespace bytes). It returns where
// the first match starts, at an offset up to n, or -1.
func searchFold(b []byte, pat string, n int, compact bool) int {
	for start := 0; start <= n && start < len(b); start++ {
		i, ok := start, true
		for j := 0; j < len(pat) && ok; j++ {
			c := pat[j]
			switch {
			case compact && c == ' ':
				k := i
				for k < len(b) && isSpace(b[k]) {
					k++
				}
				ok, i = k > i, k
			case i >= len(b):
				ok = false
			case b[i] == c || ('a' <= c && c <= 'z' && b[i] == c-'a'+'A'):
				i++
			default:
				ok = false
			}
		}
		if ok {
			return start
		}
	}
	return -1
}

func isSpace(c byte) bool { return c == ' ' || (c >= '\t' && c <= '\r') }
