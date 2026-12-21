package media

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/store"
)

// TestSniff_Golden: every sample of mimetypes.json. For the upload samples
// Sniff gives finfo's answer, which is also Symfony's detected type, and
// what storeFile writes follows from it: the guessed extension, the
// resolved mime and media type, the processing status, and the path Place
// gives. For the finfo-only samples, the rules of other formats that
// outrank a supported one included, Sniff gives finfo's answer whenever it
// is one of labels, and otherwise a type no rule accepts.
func TestSniff_Golden(t *testing.T) {
	g := loadMimeGolden(t)
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.MkdirAll("tmp", 0o700); err != nil {
		t.Fatal(err)
	}
	uploadedAt := time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC) // mimetypes.php's Carbon::setTestNow
	const id = "0f8fad5b-d9cb-469f-a165-70867728950e"

	for i, s := range g.Samples {
		got := sniffString(t, string(s.Bytes))
		if got != s.Finfo || s.Detected != s.Finfo {
			t.Errorf("%s: Sniff = %q, finfo %q, detected %q", s.Name, got, s.Finfo, s.Detected)
			continue
		}
		if e := GuessExtension(got); e != deref(s.GuessedExtension) {
			t.Errorf("%s: GuessExtension(%q) = %q, want %q", s.Name, got, e, deref(s.GuessedExtension))
		}
		claimed := ""
		if s.ClientType != nil {
			claimed = *s.ClientType
		}
		m, ok := Resolve(got, claimed)
		if ok != (s.Stored != nil) || ok == (s.StoreError != nil) {
			t.Errorf("%s: Resolve(%q, %q) ok = %v; stored %v, store error %v", s.Name, got, claimed, ok, s.Stored != nil, deref(s.StoreError))
			continue
		}
		if s.PassesRule && !ok {
			t.Errorf("%s: the mimetypes rule passes but Resolve finds no type", s.Name)
		}
		if !ok {
			continue
		}
		status := store.ProcessingComplete
		if NeedsOptimization(m.Value) {
			status = store.ProcessingPending
		}
		if m.Value != s.Stored.MimeType || string(m.MediaType) != s.Stored.Type || string(status) != s.Stored.ProcessingStatus {
			t.Errorf("%s: stored %s %s %s, want %+v", s.Name, m.Value, m.MediaType, status, *s.Stored)
		}
		spooled := fmt.Sprintf("tmp/%d.part", i)
		if err := root.WriteFile(spooled, []byte(s.Bytes), 0o600); err != nil {
			t.Fatal(err)
		}
		path, err := Place(root, spooled, uploadedAt, id, GuessExtension(got))
		if err != nil {
			t.Fatalf("%s: Place: %v", s.Name, err)
		}
		if want := strings.Replace(s.Stored.Path, "<uuid>", id, 1); path != want {
			t.Errorf("%s: Place gave %q, storeFile wrote %q", s.Name, path, want)
		}
		if err := root.Remove("media/" + path); err != nil {
			t.Fatal(err)
		}
	}

	accepted := AcceptedValues()
	for _, s := range g.Sniff {
		got := sniffString(t, string(s.Bytes))
		switch {
		case slices.Contains(labels, s.Finfo):
			if got != s.Finfo {
				t.Errorf("%s: Sniff = %q, finfo %q", s.Name, got, s.Finfo)
			}
		case slices.Contains(accepted, s.Finfo):
			t.Errorf("%s: finfo gives %q, a supported type labels lacks", s.Name, s.Finfo)
		case slices.Contains(accepted, got) || !slices.Contains(labels, got):
			t.Errorf("%s: Sniff = %q where finfo gives %q, which no rule accepts", s.Name, got, s.Finfo)
		}
	}
}

// TestSniff_RealisticFiles: over realistic files of every kind (a real
// header, then bytes standing in for compressed data), Sniff accepts
// exactly the files finfo accepts, with finfo's type. These are where a
// rule of another format outranks a supported one by chance: about one
// MP3 in a thousand is a FAT boot sector to libmagic.
func TestSniff_RealisticFiles(t *testing.T) {
	g := loadMimeGolden(t)
	if len(g.Realistic) == 0 {
		t.Fatal("no realistic rows")
	}
	accepted := AcceptedValues()
	for _, k := range g.Realistic {
		want := make([]string, k.Count)
		for i := range want {
			want[i] = k.Finfo
		}
		for _, o := range k.Others {
			want[o.Index] = o.Finfo
		}
		digest := sha256.New()
		refused := 0
		for i := range k.Count {
			b := realisticFile(k.Kind, i)
			_ = binary.Write(digest, binary.BigEndian, uint32(len(b)))
			digest.Write(b)
			got, err := Sniff(bytes.NewReader(b), int64(len(b)))
			if err != nil {
				t.Fatalf("%s %d: %v", k.Kind, i, err)
			}
			phpAccepts := slices.Contains(accepted, want[i])
			if !phpAccepts {
				refused++
			}
			if phpAccepts != slices.Contains(accepted, got) || phpAccepts && got != want[i] {
				t.Errorf("%s %d: Sniff = %q, finfo %q (%x...)", k.Kind, i, got, want[i], b[:min(len(b), 24)])
			}
		}
		if sum := hex.EncodeToString(digest.Sum(nil)); sum != k.SHA256 {
			t.Fatalf("%s: realisticFile builds other files than mimetypes.php (sha256 %s, golden %s)", k.Kind, sum, k.SHA256)
		}
		t.Logf("%s: %d of %d refused by finfo", k.Kind, refused, k.Count)
	}
}

// realisticFile is mimetypes.php's $realisticFile: file i of a kind, from
// a SHA-256 counter stream.
func realisticFile(kind string, i int) []byte {
	var buf []byte
	block := 0
	take := func(n int) []byte {
		for len(buf) < n {
			sum := sha256.Sum256(fmt.Appendf(nil, "klog-mimetypes|%s|%d|%d", kind, i, block))
			buf = append(buf, sum[:]...)
			block++
		}
		out := buf[:n:n]
		buf = buf[n:]
		return out
	}
	pick := func(from ...string) string { return from[int(take(1)[0])%len(from)] }
	pickByte := func(from ...byte) byte { return from[int(take(1)[0])%len(from)] }
	frame := func(second, rates []byte) []byte {
		s := pickByte(second...)
		r := pickByte(rates...)
		r |= take(1)[0] % 3 << 2
		return []byte{0xff, s, r, pickByte(0x64, 0x44, 0x04, 0xc4, 0x00, 0x40)}
	}
	var head []byte
	switch kind {
	case "mp3v1":
		head = frame([]byte{0xfb}, []byte{0x90, 0x50, 0xa0, 0xb0, 0xe0, 0x40, 0x80})
	case "mp3v2":
		head = frame([]byte{0xf3}, []byte{0x90, 0x50, 0x60, 0x40, 0x80})
	case "mpeg":
		head = frame([]byte{0xfd, 0xfc, 0xf5, 0xf7, 0xe3, 0xe2, 0xf2}, []byte{0x90, 0x50, 0x60, 0x40, 0x80})
	case "id3mp3":
		head = slices.Concat([]byte("ID3\x04\x00\x00\x00\x00\x00\x20"), take(32), []byte("\xff\xfb\x90\x64"))
	case "jpeg":
		head = []byte("\xff\xd8\xff" + pick("\xe0", "\xe1", "\xdb", "\xee"))
	case "png":
		head = []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\x0dIHDR")
	case "gif":
		head = []byte("GIF89a")
	case "mp4":
		size := pickByte(0x18, 0x1c, 0x20, 0x14, 0x24, 0x2c)
		head = slices.Concat([]byte{0, 0, 0, size}, []byte("ftyp"+pick("isom", "mp42", "qt  ", "M4A ", "heic", "avif", "mif1")), make([]byte, 4))
	case "mov":
		size := take(2)
		head = slices.Concat([]byte{0, 0}, size, []byte(pick("moov", "mdat", "wide")))
	case "wav":
		head = slices.Concat([]byte("RIFF"), take(4), []byte("WAVEfmt "))
	case "webp":
		head = slices.Concat([]byte("RIFF"), take(4), []byte("WEBPVP8 "))
	case "webm":
		head = []byte("\x1a\x45\xdf\xa3\x9f\x42\x86\x81\x01\x42\xf7\x81\x01\x42\xf2\x81\x04\x42\xf3\x81\x08\x42\x82\x84webm")
	default:
		panic("realisticFile: unknown kind " + kind)
	}
	tail := 1 + int(binary.BigEndian.Uint16(take(2)))%3000
	return slices.Concat(head, take(tail))
}

// TestSniff_ID3ReachAndNesting: an ID3 tag sends the test to the bytes after
// it, as far as the 7 MiB libmagic reads; ID3 tags nested 50 deep are
// finfo's error.
func TestSniff_ID3ReachAndNesting(t *testing.T) {
	g := loadMimeGolden(t)
	if len(g.ID3Reach) == 0 || len(g.ID3Nesting) == 0 {
		t.Fatal("no id3_reach or id3_nesting rows")
	}
	frame := append([]byte{0xff, 0xfb, 0x90, 0x64}, make([]byte, 413)...)
	for _, r := range g.ID3Reach {
		b := append(id3Header(r.TagSize), make([]byte, r.TagSize)...)
		b = append(b, frame...)
		if got := sniffString(t, string(b)); got != r.Finfo {
			t.Errorf("frame after a %d-byte tag: Sniff = %q, finfo %q", r.TagSize, got, r.Finfo)
		}
	}
	for _, r := range g.ID3Nesting {
		b := append(bytes.Repeat(id3Header(0), r.N), frame...)
		got, err := Sniff(bytes.NewReader(b), int64(len(b)))
		var want string
		if json.Unmarshal(r.Finfo, &want) == nil {
			if err != nil || got != want {
				t.Errorf("%d nested tags: Sniff = %q, %v; finfo %q", r.N, got, err, want)
			}
			continue
		}
		var thrown struct{ Class, Message string }
		if err := json.Unmarshal(r.Finfo, &thrown); err != nil || !strings.Contains(thrown.Message, "indirect count (50) exceeded") {
			t.Fatalf("%d nested tags: unexpected golden %s", r.N, r.Finfo)
		}
		if !errors.Is(err, ErrIndirectLimit) || !bytes.Equal(r.Finfo, r.GetMimeType) {
			t.Errorf("%d nested tags: Sniff = %q, %v; finfo and getMimeType throw %s, %s", r.N, got, err, r.Finfo, r.GetMimeType)
		}
	}
}

// TestSniff_ReadsOnlyWhatLibmagicReads: nothing at or past BytesMax is read
// however large the file or the ID3 tag claims to be, and a file shorter
// than its size is an error, not a guess.
func TestSniff_ReadsOnlyWhatLibmagicReads(t *testing.T) {
	for _, tag := range []int{0, 1 << 20, BytesMax - 10, BytesMax - 9, 1<<28 - 1} {
		r := &boundedReader{head: id3Header(tag)}
		got, err := Sniff(r, 1<<40)
		if err != nil || got != "application/octet-stream" {
			t.Errorf("tag of %d bytes over zeros: Sniff = %q, %v", tag, got, err)
		}
		if r.past {
			t.Errorf("tag of %d bytes: Sniff read at or past BytesMax", tag)
		}
	}
	b := []byte("GIF89a")
	if _, err := Sniff(bytes.NewReader(b), 100); err == nil {
		t.Error("a file shorter than its size: want an error")
	}
	if got, err := Sniff(bytes.NewReader(nil), 0); err != nil || got != "application/x-empty" {
		t.Errorf("empty: %q, %v", got, err)
	}
}

// TestSniff_LabelsAreGoldenTypes: every answer Sniff can give is one finfo
// gave in mimetypes.json (application/x-empty included), so GuessExtension
// knows each of them.
func TestSniff_LabelsAreGoldenTypes(t *testing.T) {
	g := loadMimeGolden(t)
	seen := map[string]bool{}
	for _, s := range g.Samples {
		seen[s.Finfo] = true
	}
	for _, s := range g.Sniff {
		seen[s.Finfo] = true
	}
	known := map[string]bool{}
	for _, row := range g.Extensions {
		known[*row[0]] = true
	}
	for _, l := range labels {
		if !seen[l] {
			t.Errorf("label %q is no finfo answer in mimetypes.json", l)
		}
		if !known[l] {
			t.Errorf("label %q has no row in the golden extensions", l)
		}
	}
}

func sniffString(t testing.TB, s string) string {
	t.Helper()
	got, err := Sniff(strings.NewReader(s), int64(len(s)))
	if err != nil {
		t.Fatalf("Sniff(%q): %v", short(s), err)
	}
	return got
}

func id3Header(size int) []byte {
	return []byte{'I', 'D', '3', 4, 0, 0, byte(size >> 21 & 0x7f), byte(size >> 14 & 0x7f), byte(size >> 7 & 0x7f), byte(size & 0x7f)}
}

func short(s string) string {
	if len(s) > 40 {
		return s[:40] + "..."
	}
	return s
}

// boundedReader is a huge file of zeros after head that records any read
// reaching BytesMax.
type boundedReader struct {
	head []byte
	past bool
}

func (r *boundedReader) ReadAt(p []byte, off int64) (int, error) {
	if off+int64(len(p)) > BytesMax {
		r.past = true
		return 0, io.ErrUnexpectedEOF
	}
	clear(p)
	if off < int64(len(r.head)) {
		copy(p, r.head[off:])
	}
	return len(p), nil
}
