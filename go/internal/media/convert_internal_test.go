package media

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"math"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// stream decodes one ffprobe stream from JSON.
func stream(t *testing.T, js string) probeStream {
	t.Helper()
	var s probeStream
	if err := json.Unmarshal([]byte(js), &s); err != nil {
		t.Fatal(err)
	}
	return s
}

// TestTargetSize pins targetSize and squarePixelWidth to the PHP
// converter's: the displayed size fitted to the limit, even sides,
// rounding half away from zero, the spike's sizes, and an anamorphic width
// squared first.
func TestTargetSize(t *testing.T) {
	cases := []struct {
		name           string
		w, h, rot, max int64
		wantW, wantH   int64
	}{
		{name: "within the limit", w: 64, h: 48, max: 1080, wantW: 64, wantH: 48},
		{name: "odd sizes go down to even", w: 65, h: 49, max: 1080, wantW: 64, wantH: 48},
		{name: "odd sizes 641x361", w: 641, h: 361, max: 1080, wantW: 640, wantH: 360},
		{name: "landscape 1920x1080", w: 1920, h: 1080, max: 1080, wantW: 1080, wantH: 608},
		{name: "portrait stored landscape, rotated -90", w: 1920, h: 1080, rot: -90, max: 1080, wantW: 608, wantH: 1080},
		{name: "rotated 90", w: 1920, h: 1080, rot: 90, max: 1080, wantW: 608, wantH: 1080},
		{name: "rotated 270", w: 1920, h: 1080, rot: 270, max: 1080, wantW: 608, wantH: 1080},
		{name: "rotated 180 keeps its sides", w: 1920, h: 1080, rot: 180, max: 1080, wantW: 1080, wantH: 608},
		{name: "native portrait", w: 1080, h: 1920, max: 1080, wantW: 608, wantH: 1080},
		{name: "4K", w: 3840, h: 2160, max: 1080, wantW: 1080, wantH: 608},
		{name: "the PHP test's rotated fixture", w: 1440, h: 810, rot: -90, max: 1080, wantW: 608, wantH: 1080},
		{name: "square", w: 2000, h: 2000, max: 1080, wantW: 1080, wantH: 1080},
		{name: "the HDR test's limit of 32", w: 64, h: 48, max: 32, wantW: 32, wantH: 24},
		// 330*500/1000/2 = 82.5, which rounds to 83.
		{name: "rounds half away from zero", w: 1000, h: 330, max: 500, wantW: 500, wantH: 166},
		{name: "a zero size stays zero", w: 0, h: 0, max: 1080, wantW: 0, wantH: 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w, h := targetSize(c.w, c.h, c.rot, c.max)
			if w != c.wantW || h != c.wantH {
				t.Errorf("targetSize(%d, %d, %d, %d) = %dx%d, want %dx%d", c.w, c.h, c.rot, c.max, w, h, c.wantW, c.wantH)
			}
		})
	}

	sar := []struct {
		sar   string
		width int64
		want  int64
	}{
		{`"32:27"`, 720, 853},
		{`"1:1"`, 720, 720},
		{`"0:1"`, 720, 720},
		{`"4:0"`, 720, 720},
		{`"8:9"`, 720, 640},
		{`"32:27\n"`, 720, 853},
		{`"32:27 "`, 720, 720},
		{`"N/A"`, 720, 720},
		{`null`, 720, 720},
		{`12`, 720, 720},
	}
	for _, c := range sar {
		s := stream(t, `{"width":720,"sample_aspect_ratio":`+c.sar+`}`)
		if got := squarePixelWidth(s); got != c.want {
			t.Errorf("squarePixelWidth(sar %s) = %d, want %d", c.sar, got, c.want)
		}
	}
	// The PHP test: 720x480 at 32:27 converts to 852x480.
	s := stream(t, `{"width":720,"height":480,"sample_aspect_ratio":"32:27"}`)
	if w, h := targetSize(squarePixelWidth(s), 480, 0, 1080); w != 852 || h != 480 {
		t.Errorf("720x480 at 32:27 = %dx%d, want 852x480", w, h)
	}
}

func TestPickVideo(t *testing.T) {
	streams := func(js string) []probeStream {
		var p probeResult
		if err := json.Unmarshal([]byte(`{"streams":`+js+`}`), &p); err != nil {
			t.Fatal(err)
		}
		return p.Streams
	}
	cases := []struct {
		name    string
		streams string
		want    int
		ok      bool
		width   int64
	}{
		{"none", `[{"codec_type":"audio","codec_name":"aac"}]`, -1, false, 0},
		{"the first", `[{"codec_type":"audio"},{"codec_type":"video","width":1},{"codec_type":"video","width":2}]`, 0, true, 1},
		{"cover art skipped", `[{"codec_type":"video","width":1,"disposition":{"attached_pic":1}},{"codec_type":"video","width":2}]`, 1, true, 2},
		{"only cover art", `[{"codec_type":"video","disposition":{"attached_pic":1}}]`, -1, false, 0},
		{"a later default wins", `[{"codec_type":"video","width":1},{"codec_type":"video","width":2,"disposition":{"default":1}}]`, 1, true, 2},
		{"a later default does not beat a default", `[{"codec_type":"video","width":1,"disposition":{"default":1}},{"codec_type":"video","width":2,"disposition":{"default":1}}]`, 0, true, 1},
		{"a default cover art is still skipped", `[{"codec_type":"video","width":1},{"codec_type":"video","width":2,"disposition":{"default":1,"attached_pic":1}}]`, 0, true, 1},
		{"the ordinal counts cover art", `[{"codec_type":"video","disposition":{"attached_pic":1}},{"codec_type":"audio"},{"codec_type":"video","width":3}]`, 1, true, 3},
		{"string flags cast as PHP", `[{"codec_type":"video","width":1,"disposition":{"attached_pic":"1"}},{"codec_type":"video","width":2,"disposition":{"attached_pic":true}},{"codec_type":"video","width":3}]`, 2, true, 3},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			i, s, ok := pickVideo(streams(c.streams))
			if i != c.want || ok != c.ok || s.Width.int() != c.width {
				t.Errorf("pickVideo = %d, %v, width %d; want %d, %v, width %d", i, ok, s.Width.int(), c.want, c.ok, c.width)
			}
		})
	}
}

func TestPickAudio(t *testing.T) {
	var p probeResult
	js := `{"streams":[{"codec_type":"video"},{"codec_type":"audio","codec_name":"apac","channels":4},` +
		`{"codec_type":"audio","codec_name":"aac","channels":1},{"codec_type":"audio","codec_name":"opus","disposition":{"default":1}}]}`
	if err := json.Unmarshal([]byte(js), &p); err != nil {
		t.Fatal(err)
	}
	if i, s, ok := pickAudio(p.Streams[:3]); !ok || i != 1 || s.CodecName != "aac" {
		t.Errorf("apac then aac: picked %d %q %v, want 1 aac (apac skipped)", i, s.CodecName, ok)
	}
	if i, s, ok := pickAudio(p.Streams); !ok || i != 2 || s.CodecName != "opus" {
		t.Errorf("a later default: picked %d %q %v, want 2 opus", i, s.CodecName, ok)
	}
	if _, _, ok := pickAudio(p.Streams[:2]); ok {
		t.Error("apac alone was picked")
	}
	for _, codec := range audioCodecs {
		if !strings.Contains(","+videoDecoders+",", ","+codec+",") {
			t.Errorf("audio codec %s has no decoder in the whitelist", codec)
		}
	}
	for _, codec := range []string{"apple_apac", "apac", "adpcm_ima_qt", "pcm_mulaw"} {
		if slices.Contains(audioCodecs, codec) {
			t.Errorf("%s is kept", codec)
		}
	}
}

func TestRotationAndHDR(t *testing.T) {
	cases := []struct {
		js   string
		want int64
	}{
		{`{}`, 0},
		{`{"side_data_list":[{"side_data_type":"Display Matrix","rotation":-90}]}`, -90},
		{`{"side_data_list":[{"side_data_type":"Display Matrix","rotation":89.5}]}`, 90},
		{`{"side_data_list":[{"side_data_type":"Display Matrix","rotation":-89.5}]}`, -90},
		{`{"side_data_list":[{"side_data_type":"Content light level metadata"},{"side_data_type":"Display Matrix","rotation":"180"}]}`, 180},
		{`{"side_data_list":[{"side_data_type":"Other","rotation":90}]}`, 0},
	}
	for _, c := range cases {
		if got := rotation(stream(t, c.js)); got != c.want {
			t.Errorf("rotation(%s) = %d, want %d", c.js, got, c.want)
		}
	}
	for js, want := range map[string]bool{
		`{"color_transfer":"smpte2084"}`:    true,
		`{"color_transfer":"arib-std-b67"}`: true,
		`{"color_transfer":"bt709"}`:        false,
		`{}`:                                false,
		`{"color_transfer":2084}`:           false,
	} {
		if got := isHDR(stream(t, js)); got != want {
			t.Errorf("isHDR(%s) = %v", js, got)
		}
	}
}

// TestPHPValue pins the casts the probe reading copies from PHP.
func TestPHPValue(t *testing.T) {
	val := func(js string) phpValue {
		var s struct {
			V phpValue `json:"v"`
		}
		if err := json.Unmarshal([]byte(`{"v":`+js+`}`), &s); err != nil {
			t.Fatal(err)
		}
		return s.V
	}
	cases := []struct {
		js    string
		set   bool
		float float64
		int   int64
		str   string
	}{
		{`null`, false, 0, 0, ""},
		{`"12.500000"`, true, 12.5, 12, "12.500000"},
		{`" 7abc"`, true, 7, 7, " 7abc"},
		{`"N/A"`, true, 0, 0, "N/A"},
		{`"1e3"`, true, 1000, 1000, "1e3"},
		{`".5"`, true, 0.5, 0, ".5"},
		{`1920`, true, 1920, 1920, "1920"},
		{`-90.7`, true, -90.7, -90, "-90.7"},
		{`true`, true, 1, 1, "1"},
		{`false`, true, 0, 0, ""},
		// Not PHP's casts (1, 1, "Array"; "1.0E+300"): ffprobe never prints
		// these, and Go reads them as nothing (see phpValue).
		{`[1]`, true, 0, 0, ""},
		{`{"a":1}`, true, 0, 0, ""},
		{`1e300`, true, 1e300, 0, "1e300"},
	}
	for _, c := range cases {
		v := val(c.js)
		if v.set != c.set || v.float() != c.float || v.int() != c.int || v.string() != c.str {
			t.Errorf("%s: set %v float %v int %d string %q; want %v %v %d %q", c.js, v.set, v.float(), v.int(), v.string(), c.set, c.float, c.int, c.str)
		}
	}
	if (phpValue{}).string() != "" || (phpValue{}).int() != 0 {
		t.Error("an unset value is not empty")
	}
	if !val(`"x"`).isString("x") || val(`1`).isString("1") {
		t.Error("isString is not strict")
	}
	d := map[string]any{"a": 1.0, "b": "1", "c": true, "d": false, "e": []any{}}
	for key, want := range map[string]int64{"a": 1, "b": 1, "c": 1, "d": 0, "e": 0, "f": 0} {
		if got := disposition(d, key); got != want {
			t.Errorf("disposition %s = %d, want %d", key, got, want)
		}
	}
}

// boxBytes is one ISOBMFF box.
func boxBytes(typ string, payload ...[]byte) []byte {
	body := bytes.Join(payload, nil)
	b := binary.BigEndian.AppendUint32(nil, uint32(8+len(body)))
	return append(append(b, typ...), body...)
}

// fullBox is a box with version 0 and no flags.
func fullBox(typ string, payload ...[]byte) []byte {
	return boxBytes(typ, append([][]byte{{0, 0, 0, 0}}, payload...)...)
}

func ispe(w, h uint32) []byte {
	return fullBox("ispe", binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(nil, w), h))
}

// heifFile is a minimal HEIC whose meta box declares the given picture
// sizes.
func heifFile(brand string, sizes ...[2]uint32) []byte {
	var props [][]byte
	for _, s := range sizes {
		props = append(props, ispe(s[0], s[1]))
	}
	ftyp := boxBytes("ftyp", []byte(brand), []byte{0, 0, 0, 0}, []byte("mif1"), []byte(brand))
	meta := fullBox("meta", fullBox("hdlr", make([]byte, 20)), boxBytes("iprp", boxBytes("ipco", props...)))
	return slices.Concat(ftyp, meta, boxBytes("mdat", []byte("pixels")))
}

func TestCheckBoxes_VendorTrailerAllowed(t *testing.T) {
	heic := heifFile("heic", [2]uint32{64, 48})
	mov := slices.Concat(boxBytes("ftyp", []byte("qt  "), []byte{0, 0, 2, 0}, []byte("qt  ")), boxBytes("moov", make([]byte, 30)), boxBytes("mdat", make([]byte, 100)))
	samsung := slices.Concat([]byte("\x00\x00\x00\x00some record data"), []byte("SEFH"), make([]byte, 40), []byte("\x00\x00\x00\x40SEFT"))
	large := slices.Concat(binary.BigEndian.AppendUint32(nil, 1), []byte("mdat"), binary.BigEndian.AppendUint64(nil, 16+4), []byte("data"))

	ok := map[string][]byte{
		"HEIC":                        heic,
		"MOV":                         mov,
		"HEIC with a Samsung trailer": slices.Concat(heic, samsung),
		"MOV with a Samsung trailer":  slices.Concat(mov, samsung),
		"a last box to the end":       slices.Concat(mov[:len(mov)-108], []byte{0, 0, 0, 0}, []byte("mdat"), make([]byte, 100)),
		"a 64-bit box size":           slices.Concat(boxBytes("ftyp", []byte("qt  "), []byte{0, 0, 0, 0}), large),
	}
	for name, b := range ok {
		if err := checkBoxes(bytes.NewReader(b), int64(len(b))); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	bad := map[string][]byte{
		"a cut mdat":                    mov[:len(mov)-1],
		"a cut moov":                    mov[:40],
		"a cut box header":              slices.Concat(mov, []byte{0, 0, 0}),
		"a cut 64-bit header":           slices.Concat(mov, binary.BigEndian.AppendUint32(nil, 1), []byte("mdat"), []byte{0, 0}),
		"a 64-bit size past end":        slices.Concat(boxBytes("ftyp", []byte("qt  "), []byte{0, 0, 0, 0}), large[:len(large)-1]),
		"a box smaller than its header": slices.Concat(mov, binary.BigEndian.AppendUint32(nil, 4), []byte("free")),
		"a trailer at the start":        samsung,
	}
	for name, b := range bad {
		if err := checkBoxes(bytes.NewReader(b), int64(len(b))); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestLargestPicture_ISPE(t *testing.T) {
	b := heifFile("heic", [2]uint32{512, 512}, [2]uint32{1024, 512}, [2]uint32{160, 80})
	if w, h, err := largestPicture(bytes.NewReader(b), int64(len(b))); err != nil || w != 1024 || h != 512 {
		t.Errorf("largestPicture = %dx%d, %v; want 1024x512", w, h, err)
	}
	huge := heifFile("heic", [2]uint32{60000, 60000})
	if w, h, _ := largestPicture(bytes.NewReader(huge), int64(len(huge))); w*h <= maxImagePixels {
		t.Errorf("60000x60000 read as %dx%d", w, h)
	}
	for name, b := range map[string][]byte{
		"no meta":    boxBytes("ftyp", []byte("heic"), []byte{0, 0, 0, 0}),
		"no ispe":    heifFile("heic"),
		"zero":       heifFile("heic", [2]uint32{0, 10}),
		"bad prop":   slices.Concat(boxBytes("ftyp", []byte("heic")), fullBox("meta", boxBytes("iprp", boxBytes("ipco", []byte{0, 0, 0, 99, 'i', 's', 'p', 'e'})))),
		"no iprp":    slices.Concat(boxBytes("ftyp", []byte("heic")), fullBox("meta")),
		"no ipco":    slices.Concat(boxBytes("ftyp", []byte("heic")), fullBox("meta", boxBytes("iprp"))),
		"short meta": slices.Concat(boxBytes("ftyp", []byte("heic")), boxBytes("meta", []byte{0})),
	} {
		if _, _, err := largestPicture(bytes.NewReader(b), int64(len(b))); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

// infeBox is an item info entry of version 2 (16-bit ID) or 3 (32-bit).
func infeBox(version byte, id uint32, typ string) []byte {
	body := []byte{version, 0, 0, 0}
	if version == 3 {
		body = binary.BigEndian.AppendUint32(body, id)
	} else {
		body = binary.BigEndian.AppendUint16(body, uint16(id))
	}
	return boxBytes("infe", body, []byte{0, 0}, []byte(typ), []byte{0})
}

// ilocItem is one item of an iloc box: its construction method and its
// extents' offsets and lengths.
type ilocItem struct {
	id      uint32
	method  uint16
	extents [][2]uint32
}

// ilocBox is an iloc of the given version with 4-byte offsets and lengths
// and no base offset.
func ilocBox(version byte, items ...ilocItem) []byte {
	body := []byte{version, 0, 0, 0, 0x44, 0x00}
	put := func(v uint32, wide bool) {
		if wide {
			body = binary.BigEndian.AppendUint32(body, v)
		} else {
			body = binary.BigEndian.AppendUint16(body, uint16(v))
		}
	}
	put(uint32(len(items)), version == 2)
	for _, it := range items {
		put(it.id, version == 2)
		if version > 0 {
			body = binary.BigEndian.AppendUint16(body, it.method)
		}
		body = append(body, 0, 0) // data_reference_index
		body = binary.BigEndian.AppendUint16(body, uint16(len(it.extents)))
		for _, e := range it.extents {
			body = binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(body, e[0]), e[1])
		}
	}
	return boxBytes("iloc", body)
}

// itemHEIF is a HEIC holding mdat (its payload at offset heifMdatData)
// before a meta box with a 64x48 ispe and the given item boxes.
func itemHEIF(mdat []byte, items ...[]byte) []byte {
	ftyp := boxBytes("ftyp", []byte("heic"), []byte{0, 0, 0, 0}, []byte("mif1"), []byte("heic"))
	children := append([][]byte{fullBox("hdlr", make([]byte, 20))}, items...)
	children = append(children, boxBytes("iprp", boxBytes("ipco", ispe(64, 48))))
	return slices.Concat(ftyp, boxBytes("mdat", mdat), fullBox("meta", children...))
}

// heifMdatData is where itemHEIF's mdat payload starts.
const heifMdatData = 24 + 8

// gridData is a 1x2 grid's data with 16-bit (or, wide, 32-bit) sizes.
func gridData(w, h uint32, wide bool) []byte {
	if wide {
		return binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32([]byte{0, 1, 0, 1}, w), h)
	}
	return binary.BigEndian.AppendUint16(binary.BigEndian.AppendUint16([]byte{0, 0, 0, 1}, uint16(w)), uint16(h))
}

// TestLargestPicture_DerivedItems: a grid or overlay decodes at the output
// size in its item data, whatever its ispe says, so that size counts too
// (libheif 1.17 decodes a 12288x12288 grid whose ispe says 1024x512).
func TestLargestPicture_DerivedItems(t *testing.T) {
	probe, err := os.ReadFile("probe.heic")
	if err != nil {
		t.Fatal(err)
	}
	// probe.heic's grid is item 3, its data in idat: 1024x512 at 0x1fe.
	patched := bytes.Clone(probe)
	binary.BigEndian.PutUint16(patched[0x1fe:], 0x3000)
	binary.BigEndian.PutUint16(patched[0x200:], 0x3000)
	grid := gridData(12288, 12288, false)
	overlay := binary.BigEndian.AppendUint16(binary.BigEndian.AppendUint16(slices.Concat([]byte{0, 0}, make([]byte, 8)), 20000), 10000)
	wideOverlay := binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(slices.Concat([]byte{0, 1}, make([]byte, 8)), 70000), 2)
	ok := map[string]struct {
		file []byte
		w, h int64
	}{
		"probe.heic":                 {probe, 1024, 512},
		"probe.heic's grid enlarged": {patched, 12288, 12288},
		"a grid in idat": {itemHEIF(nil, boxBytes("iinf", []byte{0, 0, 0, 0, 0, 1}, infeBox(2, 1, "grid")),
			ilocBox(1, ilocItem{1, 1, [][2]uint32{{0, 8}}}), boxBytes("idat", grid)), 12288, 12288},
		"a grid in the file, 32-bit sizes": {itemHEIF(gridData(100000, 3, true), boxBytes("iinf", []byte{0, 0, 0, 0, 0, 1}, infeBox(2, 1, "grid")),
			ilocBox(0, ilocItem{1, 0, [][2]uint32{{heifMdatData, 12}}})), 100000, 3},
		"a grid over two extents": {itemHEIF(grid, boxBytes("iinf", []byte{0, 0, 0, 0, 0, 1}, infeBox(2, 1, "grid")),
			ilocBox(1, ilocItem{1, 0, [][2]uint32{{heifMdatData, 3}, {heifMdatData + 3, 5}}})), 12288, 12288},
		"a grid to the end of idat": {itemHEIF(nil, boxBytes("iinf", []byte{0, 0, 0, 0, 0, 1}, infeBox(2, 1, "grid")),
			ilocBox(1, ilocItem{1, 1, [][2]uint32{{0, 0}}}), boxBytes("idat", grid)), 12288, 12288},
		"an overlay, iloc 2, infe 3": {itemHEIF(nil, boxBytes("iinf", []byte{1, 0, 0, 0, 0, 0, 0, 2}, infeBox(3, 7, "hvc1"), infeBox(3, 70000, "iovl")),
			ilocBox(2, ilocItem{7, 0, [][2]uint32{{heifMdatData, 0}}}, ilocItem{70000, 1, [][2]uint32{{0, 14}}}), boxBytes("idat", overlay)), 20000, 10000},
		"a 32-bit overlay": {itemHEIF(nil, boxBytes("iinf", []byte{0, 0, 0, 0, 0, 1}, infeBox(2, 1, "iovl")),
			ilocBox(1, ilocItem{1, 1, [][2]uint32{{0, 18}}}), boxBytes("idat", wideOverlay)), 70000, 2},
		"a grid smaller than an ispe": {itemHEIF(nil, boxBytes("iinf", []byte{0, 0, 0, 0, 0, 1}, infeBox(2, 1, "grid")),
			ilocBox(1, ilocItem{1, 1, [][2]uint32{{0, 8}}}), boxBytes("idat", gridData(32, 16, false))), 64, 48},
		"no derived item":      {itemHEIF(nil, boxBytes("iinf", []byte{0, 0, 0, 0, 0, 1}, infeBox(2, 1, "hvc1"))), 64, 48},
		"an infe of version 0": {itemHEIF(nil, boxBytes("iinf", []byte{0, 0, 0, 0, 0, 1}, boxBytes("infe", []byte{0, 0, 0, 0, 0, 1, 0, 0, 'x', 0, 0}))), 64, 48},
	}
	for name, c := range ok {
		w, h, err := largestPicture(bytes.NewReader(c.file), int64(len(c.file)))
		if err != nil || w != c.w || h != c.h {
			t.Errorf("%s: %dx%d, %v; want %dx%d", name, w, h, err, c.w, c.h)
		}
	}
	iinfGrid := boxBytes("iinf", []byte{0, 0, 0, 0, 0, 1}, infeBox(2, 1, "grid"))
	bad := map[string][]byte{
		"no iloc":                 itemHEIF(nil, iinfGrid),
		"the grid not in iloc":    itemHEIF(nil, iinfGrid, ilocBox(1, ilocItem{2, 1, [][2]uint32{{0, 8}}}), boxBytes("idat", grid)),
		"construction method 2":   itemHEIF(nil, iinfGrid, ilocBox(1, ilocItem{1, 2, [][2]uint32{{0, 8}}})),
		"idat missing":            itemHEIF(nil, iinfGrid, ilocBox(1, ilocItem{1, 1, [][2]uint32{{0, 8}}})),
		"an extent past idat":     itemHEIF(nil, iinfGrid, ilocBox(1, ilocItem{1, 1, [][2]uint32{{0, 9}}}), boxBytes("idat", grid)),
		"an extent past the file": itemHEIF(nil, iinfGrid, ilocBox(0, ilocItem{1, 0, [][2]uint32{{1 << 30, 8}}})),
		"data too short":          itemHEIF(nil, iinfGrid, ilocBox(1, ilocItem{1, 1, [][2]uint32{{0, 6}}}), boxBytes("idat", grid)),
		"no extents":              itemHEIF(nil, iinfGrid, ilocBox(1, ilocItem{1, 1, nil}), boxBytes("idat", grid)),
		"grid version 1":          itemHEIF(nil, iinfGrid, ilocBox(1, ilocItem{1, 1, [][2]uint32{{0, 8}}}), boxBytes("idat", slices.Concat([]byte{1}, grid[1:]))),
		"iloc version 3":          itemHEIF(nil, iinfGrid, slices.Concat(ilocBox(1, ilocItem{1, 1, [][2]uint32{{0, 8}}})[:8], []byte{3}, ilocBox(1, ilocItem{1, 1, [][2]uint32{{0, 8}}})[9:]), boxBytes("idat", grid)),
		"a cut iloc":              itemHEIF(nil, iinfGrid, boxBytes("iloc", []byte{1, 0, 0, 0, 0x44, 0, 0, 1, 0, 1}), boxBytes("idat", grid)),
		"a cut infe list":         itemHEIF(nil, boxBytes("iinf", []byte{0, 0, 0, 0, 0, 1}, []byte{0, 0, 0, 99, 'i', 'n', 'f', 'e'})),
		"a short iinf":            itemHEIF(nil, boxBytes("iinf", []byte{0, 0})),
		"an iloc over 1 MiB":      itemHEIF(nil, iinfGrid, boxBytes("iloc", make([]byte, maxItemBox+1))),
		"too many extents": itemHEIF(nil, iinfGrid, boxBytes("iloc", []byte{1, 0, 0, 0, 0x44, 0, 0, 1, 0, 1, 0, 1, 0, 0},
			binary.BigEndian.AppendUint16(nil, maxExtents+1))),
	}
	for name, b := range bad {
		if w, h, err := largestPicture(bytes.NewReader(b), int64(len(b))); err == nil {
			t.Errorf("%s: %dx%d, no error", name, w, h)
		}
	}
}

// emptyExtents is an iloc of version 2 whose offsets and lengths are zero
// bytes wide, so an extent costs no input: n entries of 1024 extents each,
// ids from 1, then one entry of one extent for the item gridID, in idat.
func emptyExtents(n int, gridID uint32) []byte {
	body := binary.BigEndian.AppendUint32([]byte{2, 0, 0, 0, 0, 0}, uint32(n+1))
	for id := range n {
		body = binary.BigEndian.AppendUint32(body, uint32(id+1))
		body = append(body, 0, 0, 0, 0) // construction method, data_reference_index
		body = binary.BigEndian.AppendUint16(body, 1024)
	}
	body = binary.BigEndian.AppendUint32(body, gridID)
	body = append(body, 0, 1, 0, 0) // idat
	return boxBytes("iloc", binary.BigEndian.AppendUint16(body, 1))
}

// iinfBox is an item list of version 1 (a 32-bit count) of items of one
// type, with ids from 1.
func iinfBox(items int, typ string) []byte {
	entries := [][]byte{{1, 0, 0, 0}, binary.BigEndian.AppendUint32(nil, uint32(items))}
	for id := range items {
		entries = append(entries, infeBox(3, uint32(id+1), typ))
	}
	return boxBytes("iinf", entries...)
}

// A file cannot make the server keep far more item locations than its own
// size: only the grid and overlay items' extents are kept, and no more than
// maxExtents of them.
func TestLargestPicture_BoundsItemLocations(t *testing.T) {
	grid := gridData(64, 48, false)
	// One grid at item 1, and 4000 other items of 1024 extents of no bytes.
	others := itemHEIF(nil, boxBytes("iinf", []byte{0, 0, 0, 0, 0, 1}, infeBox(2, 5000, "grid")),
		boxBytes("idat", grid), emptyExtents(4000, 5000))
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	w, h, err := largestPicture(bytes.NewReader(others), int64(len(others)))
	runtime.ReadMemStats(&after)
	if err != nil || w != 64 || h != 48 {
		t.Errorf("other items' extents: %dx%d, %v; want 64x48", w, h, err)
	}
	if n := after.TotalAlloc - before.TotalAlloc; n > 4<<20 {
		t.Errorf("reading a %d byte file allocated %d bytes", len(others), n)
	}

	var eight []ilocItem
	for id := range 8 {
		eight = append(eight, ilocItem{uint32(id + 1), 1, slices.Repeat([][2]uint32{{0, 1}}, 200)})
	}
	for name, b := range map[string][]byte{
		"the grid's own extents of no bytes": itemHEIF(nil, iinfBox(1, "grid"), boxBytes("idat", grid), emptyExtents(1, 2)),
		"more grids than extents are kept": itemHEIF(nil, iinfBox(maxExtents+1, "grid"), boxBytes("idat", grid),
			ilocBox(2, gridItems(maxExtents+1)...)),
		"too many extents between the grids": itemHEIF(nil, iinfBox(8, "grid"), boxBytes("idat", grid), ilocBox(1, eight...)),
	} {
		if w, h, err := largestPicture(bytes.NewReader(b), int64(len(b))); !errors.Is(err, errDerivedSize) {
			t.Errorf("%s: %dx%d, %v; want errDerivedSize", name, w, h, err)
		}
	}
	// The bound itself is fine.
	b := itemHEIF(nil, iinfBox(maxExtents, "grid"), boxBytes("idat", grid), ilocBox(2, gridItems(maxExtents)...))
	if _, _, err := largestPicture(bytes.NewReader(b), int64(len(b))); err != nil {
		t.Errorf("%d grids: %v", maxExtents, err)
	}
}

// gridItems are n iloc entries, ids from 1, of one extent in idat each.
func gridItems(n int) []ilocItem {
	items := make([]ilocItem, n)
	for i := range items {
		items[i] = ilocItem{uint32(i + 1), 1, [][2]uint32{{0, 8}}}
	}
	return items
}

// The pixel limit holds only if Go reads what libheif reads: every case
// here is a file whose large picture one of them would see and the other
// would not (libheif 1.17 takes the last meta box, the first of two items
// with one ID, and no offset from a field of a size the standard lacks, and
// reads nothing from an extent of length 0).
func TestLargestPicture_ReadsWhatLibheifReads(t *testing.T) {
	grid, big := gridData(64, 48, false), gridData(20000, 20000, false)
	iinfGrid := boxBytes("iinf", []byte{0, 0, 0, 0, 0, 1}, infeBox(2, 1, "grid"))
	idat := boxBytes("idat", slices.Concat(grid, big))
	small, large := ilocItem{1, 1, [][2]uint32{{0, 8}}}, ilocItem{1, 1, [][2]uint32{{8, 8}}}
	one := heifFile("heic", [2]uint32{64, 48})
	meta := fullBox("meta", fullBox("hdlr", make([]byte, 20)), boxBytes("iprp", boxBytes("ipco", ispe(20000, 20000))))
	// The same iloc with 2-byte offsets: libheif reads no offset bytes at
	// all for such a field.
	twoByteOffsets := boxBytes("iloc", []byte{1, 0, 0, 0, 0x24, 0, 0, 1, 0, 1, 0, 1, 0, 0, 0, 1, 0, 0, 0, 0, 0, 8})
	for name, b := range map[string][]byte{
		"a second meta box":                  slices.Concat(one, meta),
		"a second meta box after a trailer":  slices.Concat(one, boxBytes("junk", []byte("x")), meta),
		"one item listed twice":              itemHEIF(nil, boxBytes("iinf", []byte{0, 0, 0, 0, 0, 2}, infeBox(2, 1, "grid"), infeBox(2, 1, "hvc1")), ilocBox(1, small), idat),
		"one item located twice":             itemHEIF(nil, iinfGrid, ilocBox(1, large, small), idat),
		"an offset field of 2 bytes":         itemHEIF(nil, iinfGrid, twoByteOffsets, idat),
		"a zero-length extent before others": itemHEIF(nil, iinfGrid, ilocBox(1, ilocItem{1, 1, [][2]uint32{{0, 0}, {8, 8}}}), idat),
	} {
		if w, h, err := largestPicture(bytes.NewReader(b), int64(len(b))); err == nil {
			t.Errorf("%s: %dx%d, no error", name, w, h)
		}
	}
	// A vendor trailer that is no box is still allowed.
	trailer := slices.Concat(one, []byte("\x00\x00\x00\x00some record data"), []byte("SEFH"))
	if _, _, err := largestPicture(bytes.NewReader(trailer), int64(len(trailer))); err != nil {
		t.Errorf("a trailer: %v", err)
	}
}

// A size whose area does not fit an int64 is still over the limit.
func TestLargestPicture_AreaDoesNotOverflow(t *testing.T) {
	for name, b := range map[string][]byte{
		"an ispe": heifFile("heic", [2]uint32{64, 48}, [2]uint32{math.MaxUint32, math.MaxUint32}),
		"a grid": itemHEIF(nil, boxBytes("iinf", []byte{0, 0, 0, 0, 0, 1}, infeBox(2, 1, "grid")),
			ilocBox(1, ilocItem{1, 1, [][2]uint32{{0, 12}}}), boxBytes("idat", gridData(math.MaxUint32, math.MaxUint32, true))),
	} {
		w, h, err := largestPicture(bytes.NewReader(b), int64(len(b)))
		if err != nil || w != math.MaxUint32 || h != math.MaxUint32 {
			t.Errorf("%s: %dx%d, %v; want the large size", name, w, h, err)
		}
	}
}

func TestCheckBoxes_RefusesTooManyBoxes(t *testing.T) {
	free := boxBytes("free")
	b := slices.Concat(boxBytes("ftyp", []byte("qt  "), []byte{0, 0, 0, 0}), bytes.Repeat(free, maxTopLevelBoxes-1))
	if err := checkBoxes(bytes.NewReader(b), int64(len(b))); err != nil {
		t.Fatalf("%d boxes: %v", maxTopLevelBoxes, err)
	}
	b = append(b, free...)
	if err := checkBoxes(bytes.NewReader(b), int64(len(b))); err == nil || !strings.Contains(err.Error(), "more than 65536 boxes") {
		t.Fatalf("%d boxes: %v", maxTopLevelBoxes+1, err)
	}
}

func TestSniffContainer(t *testing.T) {
	cases := []struct {
		name string
		b    []byte
		kind string
		heif bool
		avif bool
	}{
		{"HEIC", heifFile("heic"), "isobmff", true, false},
		{"AVIF", heifFile("avif"), "isobmff", true, true},
		{"AVIF with a heic brand", slices.Concat(boxBytes("ftyp", []byte("avif"), []byte{0, 0, 0, 0}, []byte("heic"))), "isobmff", true, false},
		{"MOV", boxBytes("ftyp", []byte("qt  "), []byte{0, 0, 0, 0}, []byte("qt  ")), "isobmff", false, false},
		{"old QuickTime", boxBytes("moov", make([]byte, 8)), "isobmff", false, false},
		{"WebM", []byte("\x1a\x45\xdf\xa3\x01\x00\x00\x00"), "ebml", false, false},
		{"SVG", []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`), "", false, false},
		{"short", []byte("ab"), "", false, false},
		{"a short ftyp", []byte("\x00\x00\x00\x0cftypheic"), "", false, false},
		{"an ftyp size past the head", slices.Concat(binary.BigEndian.AppendUint32(nil, 9999), []byte("ftypmif1\x00\x00\x00\x00heic")), "isobmff", true, false},
	}
	for _, c := range cases {
		ct, err := sniffContainer(bytes.NewReader(c.b), int64(len(c.b)))
		if err != nil || ct.kind != c.kind || ct.heif() != c.heif || ct.avif() != c.avif {
			t.Errorf("%s: %+v (heif %v avif %v), %v", c.name, ct, ct.heif(), ct.avif(), err)
		}
	}
	if _, err := sniffContainer(bytes.NewReader([]byte("ab")), 10); err == nil {
		t.Error("a file shorter than its size was read")
	}
}

func TestCheckFaststart(t *testing.T) {
	ftyp := boxBytes("ftyp", []byte("isom"), []byte{0, 0, 2, 0})
	for name, c := range map[string]struct {
		b  []byte
		ok bool
	}{
		"moov first":         {slices.Concat(ftyp, boxBytes("free"), boxBytes("moov"), boxBytes("mdat", []byte("x"))), true},
		"mdat first":         {slices.Concat(ftyp, boxBytes("mdat", []byte("x")), boxBytes("moov")), false},
		"no moov":            {slices.Concat(ftyp, boxBytes("free")), false},
		"a bad size":         {slices.Concat(ftyp, []byte{0, 0, 0, 2}, []byte("free"), boxBytes("moov")), false},
		"a cut header":       {slices.Concat(ftyp, []byte{0, 0}), false},
		"a box past the end": {slices.Concat(ftyp, []byte{0, 0, 1, 0}, []byte("free")), false},
	} {
		err := checkFaststart(bytes.NewReader(c.b), int64(len(c.b)))
		if (err == nil) != c.ok || (err != nil && !errors.Is(err, errNotFaststart)) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestVideoFSize(t *testing.T) {
	cases := []struct {
		format, stream float64
		in             int64
		want           int64
	}{
		{10, 0, 1000, 10*12_500_000 + 16*mib},
		{0, 2, 1000, 2*12_500_000 + 16*mib},
		{5, 600, 1000, 600*12_500_000 + 16*mib}, // a container that understates the length
		{600, 5, 1000, 600*12_500_000 + 16*mib},
		{0, 0, 1000, 1 << 30},
		{0, 0, 100 << 20, 3200 << 20},
		{1e9, 0, 1000, int64(10801*12_500_000) + 16*mib},
	}
	for _, c := range cases {
		if got := videoFSize(c.format, c.stream, c.in); got != c.want {
			t.Errorf("videoFSize(%v, %v, %d) = %d, want %d", c.format, c.stream, c.in, got, c.want)
		}
	}
}

// TestImage_PNGAlphaKeepsStoredColour: a transparent white pixel becomes
// white, not black, as ImageMagick's JPEG writer drops alpha.
func TestImage_PNGAlphaKeepsStoredColour(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 2, 1))
	src.SetNRGBA(0, 0, color.NRGBA{255, 255, 255, 0})
	src.SetNRGBA(1, 0, color.NRGBA{10, 20, 30, 128})
	got := opaque(src)
	if got.RGBAAt(0, 0) != (color.RGBA{255, 255, 255, 255}) || got.RGBAAt(1, 0) != (color.RGBA{10, 20, 30, 255}) {
		t.Errorf("NRGBA: %v %v", got.RGBAAt(0, 0), got.RGBAAt(1, 0))
	}

	sub := src.SubImage(image.Rect(1, 0, 2, 1)).(*image.NRGBA)
	if got := opaque(sub); got.Bounds().Dx() != 1 || got.RGBAAt(0, 0) != (color.RGBA{10, 20, 30, 255}) {
		t.Errorf("a sub-image: %v", got.RGBAAt(0, 0))
	}

	deep := image.NewNRGBA64(image.Rect(0, 0, 1, 1))
	deep.SetNRGBA64(0, 0, color.NRGBA64{0xffff, 0x8080, 0, 0})
	if got := opaque(deep).RGBAAt(0, 0); got != (color.RGBA{255, 128, 0, 255}) {
		t.Errorf("NRGBA64: %v", got)
	}

	gray := image.NewGray(image.Rect(0, 0, 1, 1))
	gray.SetGray(0, 0, color.Gray{77})
	if got := opaque(gray).RGBAAt(0, 0); got != (color.RGBA{77, 77, 77, 255}) {
		t.Errorf("Gray: %v", got)
	}
}

// libjpegBase are libjpeg's standard luminance and chrominance tables
// (jcparam.c), in natural order, which jpeg_set_quality scales:
// ImageMagick's JPEG writer at quality q.
var libjpegBase = [2][64]int{{
	16, 11, 10, 16, 24, 40, 51, 61, 12, 12, 14, 19, 26, 58, 60, 55,
	14, 13, 16, 24, 40, 57, 69, 56, 14, 17, 22, 29, 51, 87, 80, 62,
	18, 22, 37, 56, 68, 109, 103, 77, 24, 35, 55, 64, 81, 104, 113, 92,
	49, 64, 78, 87, 103, 121, 120, 101, 72, 92, 95, 98, 112, 100, 103, 99,
}, {
	17, 18, 24, 47, 99, 99, 99, 99, 18, 21, 26, 66, 99, 99, 99, 99,
	24, 26, 56, 99, 99, 99, 99, 99, 47, 66, 99, 99, 99, 99, 99, 99,
	99, 99, 99, 99, 99, 99, 99, 99, 99, 99, 99, 99, 99, 99, 99, 99,
	99, 99, 99, 99, 99, 99, 99, 99, 99, 99, 99, 99, 99, 99, 99, 99,
}}

// zigzag maps a table's position in a DQT segment to its natural order.
var zigzag = [64]int{
	0, 1, 8, 16, 9, 2, 3, 10, 17, 24, 32, 25, 18, 11, 4, 5,
	12, 19, 26, 33, 40, 48, 41, 34, 27, 20, 13, 6, 7, 14, 21, 28,
	35, 42, 49, 56, 57, 50, 43, 36, 29, 22, 15, 23, 30, 37, 44, 51,
	58, 59, 52, 45, 38, 31, 39, 46, 53, 60, 61, 54, 47, 55, 62, 63,
}

// TestConvert_JPEGMatchesImagickQuantTables: Go's encoder writes, for
// every quality, the quantization tables libjpeg's jpeg_set_quality gives
// (ImageMagick's), baseline, 4:2:0, and no APPn segment (no EXIF, no ICC).
func TestConvert_JPEGMatchesImagickQuantTables(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 32, 16))
	for _, q := range []int{1, 50, 85, 100} {
		var buf bytes.Buffer
		if _, err := encodeJPEG(&buf, img, q); err != nil {
			t.Fatal(err)
		}
		b := buf.Bytes()
		scale := 5000 / q
		if q >= 50 {
			scale = 200 - 2*q
		}
		tables, sof := 0, false
		for i := 2; i+4 <= len(b) && b[i] == 0xff; {
			marker, n := b[i+1], int(binary.BigEndian.Uint16(b[i+2:]))
			seg := b[i+4 : i+2+n]
			switch {
			case marker == 0xdb:
				for len(seg) >= 65 {
					id := int(seg[0] & 0x0f)
					for pos := 0; pos < 64; pos++ {
						want := min(max((libjpegBase[id][zigzag[pos]]*scale+50)/100, 1), 255)
						if int(seg[1+pos]) != want {
							t.Fatalf("q%d table %d position %d: %d, want %d", q, id, pos, seg[1+pos], want)
						}
					}
					tables++
					seg = seg[65:]
				}
			case marker == 0xc0:
				sof = true
				if seg[5] != 3 || seg[7] != 0x22 || seg[10] != 0x11 || seg[13] != 0x11 {
					t.Errorf("q%d: SOF0 %x is not 4:2:0 YCbCr", q, seg)
				}
			case marker >= 0xe0 && marker <= 0xef:
				t.Errorf("q%d: an APP%d segment", q, marker-0xe0)
			case marker == 0xc2:
				t.Errorf("q%d: progressive", q)
			}
			if marker == 0xda {
				break
			}
			i += 2 + n
		}
		if tables != 2 || !sof {
			t.Errorf("q%d: %d tables, SOF0 %v", q, tables, sof)
		}
		if _, err := jpeg.Decode(bytes.NewReader(b)); err != nil {
			t.Errorf("q%d: %v", q, err)
		}
	}
}

func TestEngineReport_String(t *testing.T) {
	r := EngineReport{Engine: EngineLibheif, AVIF: true, Zscale: true, Missing: []string{"prlimit"}, Problems: []string{"ffmpeg: x"}}
	want := "image engine: libheif; avif: ok; zscale: true; missing: prlimit; ffmpeg: x"
	if r.String() != want {
		t.Errorf("String() = %q, want %q", r.String(), want)
	}
	if got := (EngineReport{}).String(); got != "image engine: none; avif: unavailable; zscale: false" {
		t.Errorf("empty: %q", got)
	}
	if EngineFFmpeg.String() != "ffmpeg" {
		t.Error(EngineFFmpeg.String())
	}
	if got := oneLine("a\nb"); got != "a" {
		t.Errorf("oneLine = %q", got)
	}
	if got := oneLine(strings.Repeat("x", 400)); len(got) != 303 {
		t.Errorf("oneLine kept %d bytes", len(got))
	}
}
