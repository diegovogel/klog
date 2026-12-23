package auth_test

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/png"
	"math/bits"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/diegovogel/klog/internal/auth"
	"github.com/diegovogel/klog/internal/testkit"
)

// The reader below shares nothing with the encoder: its tables are the
// standard's, written out (ISO/IEC 18004 tables 9, E.1, C.1 and D.1), and it
// checks each block's error correction by its syndromes. zbarimg, an outside
// reader, checks the same matrices where it is installed.

var qrDataTable = [40]int{
	19, 34, 55, 80, 108, 136, 156, 194, 232, 274, 324, 370, 428, 461, 523, 589, 647, 721, 795, 861,
	932, 1006, 1094, 1174, 1276, 1370, 1468, 1531, 1631, 1735, 1843, 1955, 2071, 2191, 2306, 2434,
	2566, 2702, 2812, 2956,
}

var qrECCTable = [40]int{
	7, 10, 15, 20, 26, 18, 20, 24, 30, 18, 20, 24, 26, 30, 22, 24, 28, 30, 28, 28,
	28, 28, 30, 30, 26, 28, 30, 30, 30, 30, 30, 30, 30, 30, 30, 30, 30, 30, 30, 30,
}

var qrBlockTable = [40]int{
	1, 1, 1, 1, 1, 2, 2, 2, 2, 4, 4, 4, 4, 4, 6, 6, 6, 6, 7, 8,
	8, 9, 9, 10, 12, 12, 12, 13, 14, 15, 16, 17, 18, 19, 19, 20, 21, 22, 24, 25,
}

var qrAlignTable = [41][]int{
	2: {6, 18}, 3: {6, 22}, 4: {6, 26}, 5: {6, 30}, 6: {6, 34},
	7: {6, 22, 38}, 8: {6, 24, 42}, 9: {6, 26, 46}, 10: {6, 28, 50}, 11: {6, 30, 54}, 12: {6, 32, 58},
	13: {6, 34, 62}, 14: {6, 26, 46, 66}, 15: {6, 26, 48, 70}, 16: {6, 26, 50, 74}, 17: {6, 30, 54, 78},
	18: {6, 30, 56, 82}, 19: {6, 30, 58, 86}, 20: {6, 34, 62, 90}, 21: {6, 28, 50, 72, 94},
	22: {6, 26, 50, 74, 98}, 23: {6, 30, 54, 78, 102}, 24: {6, 28, 54, 80, 106}, 25: {6, 32, 58, 84, 110},
	26: {6, 30, 58, 86, 114}, 27: {6, 34, 62, 90, 118}, 28: {6, 26, 50, 74, 98, 122},
	29: {6, 30, 54, 78, 102, 126}, 30: {6, 26, 52, 78, 104, 130}, 31: {6, 30, 56, 82, 108, 134},
	32: {6, 34, 60, 86, 112, 138}, 33: {6, 30, 58, 86, 114, 142}, 34: {6, 34, 62, 90, 118, 146},
	35: {6, 30, 54, 78, 102, 126, 150}, 36: {6, 24, 50, 76, 102, 128, 154},
	37: {6, 28, 54, 80, 106, 132, 158}, 38: {6, 32, 58, 84, 110, 136, 162},
	39: {6, 26, 54, 82, 110, 138, 166}, 40: {6, 30, 58, 86, 114, 142, 170},
}

// The format information of level L under masks 0 to 7.
var qrFormatTable = [8]int{0x77C4, 0x72F3, 0x7DAA, 0x789D, 0x662F, 0x6318, 0x6C41, 0x6976}

// The version information of versions 7 to 40.
var qrVersionTable = [34]int{
	0x07C94, 0x085BC, 0x09A99, 0x0A4D3, 0x0BBF6, 0x0C762, 0x0D847, 0x0E60D, 0x0F928, 0x10B78, 0x1145D,
	0x12A17, 0x13532, 0x149A6, 0x15683, 0x168C9, 0x177EC, 0x18EC4, 0x191E1, 0x1AFAB, 0x1B08E, 0x1CC1A,
	0x1D33F, 0x1ED75, 0x1F250, 0x209D5, 0x216F0, 0x228BA, 0x2379F, 0x24B0B, 0x2542E, 0x26A64, 0x27541,
	0x28C69,
}

// readQR reads a matrix back into its text and version, failing on anything
// a scanner would have to correct or could not read.
func readQR(t *testing.T, m [][]bool) (string, int) {
	t.Helper()
	size := len(m)
	v := (size - 17) / 4
	if v < 1 || v > 40 || size != 17+4*v {
		t.Fatalf("a symbol of %d modules", size)
	}
	for _, row := range m {
		if len(row) != size {
			t.Fatalf("a row of %d modules in a symbol of %d", len(row), size)
		}
	}
	bit := func(x, y int) int {
		if m[y][x] {
			return 1
		}
		return 0
	}

	// Which modules belong to the patterns.
	used := make([][]bool, size)
	for y := range used {
		used[y] = make([]bool, size)
	}
	fill := func(x0, y0, w, h int) {
		for y := y0; y < y0+h; y++ {
			for x := x0; x < x0+w; x++ {
				used[y][x] = true
			}
		}
	}
	fill(0, 0, 9, 9)      // finder, separator and format
	fill(size-8, 0, 8, 9) // and the other two
	fill(0, size-8, 9, 8)
	fill(6, 0, 1, size) // timing
	fill(0, 6, size, 1)
	at := qrAlignTable[v]
	for i, cx := range at {
		for j, cy := range at {
			last := len(at) - 1
			if (i == 0 && j == 0) || (i == 0 && j == last) || (i == last && j == 0) {
				continue
			}
			fill(cx-2, cy-2, 5, 5)
			for d := -2; d <= 2; d++ {
				for _, p := range [][2]int{{cx + d, cy - 2}, {cx + d, cy + 2}, {cx - 2, cy + d}, {cx + 2, cy + d}} {
					if !m[p[1]][p[0]] {
						t.Fatalf("alignment pattern at %d,%d has a light edge", cx, cy)
					}
				}
			}
		}
	}
	if v >= 7 {
		fill(size-11, 0, 3, 6)
		fill(0, size-11, 6, 3)
		var right, below int
		for i := range 18 {
			right |= bit(size-11+i%3, i/3) << i
			below |= bit(i/3, size-11+i%3) << i
		}
		if right != qrVersionTable[v-7] || below != qrVersionTable[v-7] {
			t.Fatalf("version %d information is %05x and %05x, want %05x", v, right, below, qrVersionTable[v-7])
		}
	}
	for i := 8; i < size-8; i++ {
		if m[6][i] != (i%2 == 0) || m[i][6] != (i%2 == 0) {
			t.Fatalf("timing pattern broken at %d", i)
		}
	}
	for _, c := range [3][2]int{{0, 0}, {size - 7, 0}, {0, size - 7}} {
		for y := range 7 {
			for x := range 7 {
				d := max(x-3, 3-x, y-3, 3-y)
				if m[c[1]+y][c[0]+x] != (d != 2) {
					t.Fatalf("finder pattern at %v broken", c)
				}
			}
		}
	}

	var one, two int
	for i := range 15 {
		var x, y int
		switch {
		case i < 6:
			x, y = 8, i
		case i == 6:
			x, y = 8, 7
		case i == 7:
			x, y = 8, 8
		case i == 8:
			x, y = 7, 8
		default:
			x, y = 14-i, 8
		}
		one |= bit(x, y) << i
		if i < 8 {
			x, y = size-1-i, 8
		} else {
			x, y = 8, size-15+i
		}
		two |= bit(x, y) << i
	}
	mask := slices.Index(qrFormatTable[:], one)
	if mask < 0 || one != two || !m[size-8][8] {
		t.Fatalf("format information %04x and %04x, dark module %v", one, two, m[size-8][8])
	}

	flip := [8]func(x, y int) bool{
		func(x, y int) bool { return (x+y)%2 == 0 },
		func(x, y int) bool { return y%2 == 0 },
		func(x, y int) bool { return x%3 == 0 },
		func(x, y int) bool { return (x+y)%3 == 0 },
		func(x, y int) bool { return (y/2+x/3)%2 == 0 },
		func(x, y int) bool { return (x*y)%2+(x*y)%3 == 0 },
		func(x, y int) bool { return ((x*y)%2+(x*y)%3)%2 == 0 },
		func(x, y int) bool { return ((x+y)%2+(x*y)%3)%2 == 0 },
	}[mask]
	var raw []byte
	n, up := 0, true
	for right := size - 1; right > 0; right -= 2 {
		if right == 6 {
			right--
		}
		for i := range size {
			y := i
			if up {
				y = size - 1 - i
			}
			for _, x := range []int{right, right - 1} {
				if used[y][x] {
					continue
				}
				b := bit(x, y)
				if flip(x, y) {
					b ^= 1
				}
				if n%8 == 0 {
					raw = append(raw, 0)
				}
				raw[n/8] |= byte(b << (7 - n%8))
				n++
			}
		}
		up = !up
	}

	blocks, ecc := qrBlockTable[v-1], qrECCTable[v-1]
	total := qrDataTable[v-1] + blocks*ecc
	if n/8 != total {
		t.Fatalf("version %d holds %d codewords, the standard's tables say %d", v, n/8, total)
	}
	short, long := qrDataTable[v-1]/blocks, qrDataTable[v-1]%blocks
	data := make([][]byte, blocks)
	check := make([][]byte, blocks)
	next := 0
	for i := range short + 1 {
		for b := range blocks {
			if i < short || b >= blocks-long {
				data[b] = append(data[b], raw[next])
				next++
			}
		}
	}
	for range ecc {
		for b := range blocks {
			check[b] = append(check[b], raw[next])
			next++
		}
	}
	// A valid Reed-Solomon word is zero at 2^0 to 2^(ecc-1) in GF(256).
	times := func(a, b int) int {
		p := 0
		for b > 0 {
			if b&1 == 1 {
				p ^= a
			}
			a <<= 1
			if a&0x100 != 0 {
				a ^= 0x11D
			}
			b >>= 1
		}
		return p
	}
	var all []byte
	for b := range blocks {
		root := 1
		for i := range ecc {
			sum := 0
			for _, c := range append(slices.Clone(data[b]), check[b]...) {
				sum = times(sum, root) ^ int(c)
			}
			if sum != 0 {
				t.Fatalf("version %d block %d: syndrome %d is %d", v, b, i, sum)
			}
			root = times(root, 2)
		}
		all = append(all, data[b]...)
	}

	pos := 0
	take := func(width int) int {
		out := 0
		for range width {
			out = out<<1 | int(all[pos/8]>>(7-pos%8)&1)
			pos++
		}
		return out
	}
	if mode := take(4); mode != 0b0100 {
		t.Fatalf("mode %04b, want the byte mode", mode)
	}
	width := 8
	if v > 9 {
		width = 16
	}
	length := take(width)
	if 4+width+8*length > 8*len(all) {
		t.Fatalf("a count of %d bytes in %d codewords", length, len(all))
	}
	text := make([]byte, length)
	for i := range text {
		text[i] = byte(take(8))
	}
	return string(text), v
}

// qrSamples are texts from the shortest to the longest a symbol holds, the
// otpauth URIs the setup page draws among them: the last is for a
// 255-character email and a 60-character app name.
func qrSamples() []struct {
	name, text string
	version    int // 0: not asserted
} {
	long := func(n int) string {
		var b strings.Builder
		for i := range n {
			b.WriteByte(byte('!' + bits.Reverse8(uint8(i*7))%90))
		}
		return b.String()
	}
	const secret = "JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP"
	email := strings.Repeat("a", 64) + "@" + strings.Repeat("b", 186) + ".com"
	return []struct {
		name, text string
		version    int
	}{
		{"empty", "", 1},
		{"non-ASCII", "klog: ü, €, 日本", 0},
		{"a typical otpauth URI", auth.TOTPURI("Klog", "ana@example.com", secret), 0},
		{"the longest of version 1", long(17), 1},
		{"the first of version 2", long(18), 2},
		{"the longest of version 7", long(154), 7},
		{"the longest of version 9", long(230), 9},
		{"the longest of version 10", long(271), 10},
		{"the first of version 11", long(272), 11},
		{"the longest of version 27", long(1465), 27},
		{"the longest of version 32", long(1952), 32},
		{"the longest URI the app can draw", auth.TOTPURI(strings.Repeat("Klog ", 12), email, secret), 0},
		{"the longest of all", long(2953), 40},
	}
}

func TestQRMatrix_ReadsBack(t *testing.T) {
	for _, s := range qrSamples() {
		m, err := auth.QRMatrix(s.text)
		if err != nil {
			t.Errorf("%s: %v", s.name, err)
			continue
		}
		got, v := readQR(t, m)
		if got != s.text {
			t.Errorf("%s: read %d bytes %.60q, want %d", s.name, len(got), got, len(s.text))
		}
		if s.version != 0 && v != s.version {
			t.Errorf("%s: version %d, want %d", s.name, v, s.version)
		}
	}
}

// Every version: the shortest text that needs it reads back.
func TestQRMatrix_EveryVersion(t *testing.T) {
	n := 0
	for v := 1; v <= 40; v++ {
		text := strings.Repeat("k", n)
		m, err := auth.QRMatrix(text)
		if err != nil {
			t.Fatal(err)
		}
		if got, read := readQR(t, m); got != text || read != v {
			t.Fatalf("version %d: %d bytes read as %d bytes of version %d", v, n, len(got), read)
		}
		// The capacity in bytes: the data codewords less the mode and the
		// count; one more needs the next version.
		n = qrDataTable[v-1] - 2
		if v >= 10 {
			n--
		}
		n++
	}
}

// A scanner takes whichever mask a symbol says it has, so each of the eight
// must read back, not only the ones the texts above happen to get.
func TestQRMatrix_EveryMaskReadsBack(t *testing.T) {
	const text = "klog every mask"
	for mask := range 8 {
		if got, _ := readQR(t, auth.QRWithMask(text, 1, mask)); got != text {
			t.Errorf("mask %d: read %q", mask, got)
		}
	}
}

func TestQRMatrix_TooLong(t *testing.T) {
	if _, err := auth.QRMatrix(strings.Repeat("a", 2954)); !errors.Is(err, auth.ErrQRTooLong) {
		t.Fatalf("2954 bytes: %v, want ErrQRTooLong", err)
	}
}

// zbarimg reads the symbols as a phone would: from a picture, 4 pixels a
// module inside a quiet zone of 4 modules.
func TestQRMatrix_DecodesWithZbar(t *testing.T) {
	zbar := testkit.RequireTool(t, "zbarimg")["zbarimg"]
	for i, s := range qrSamples() {
		if s.text == "" {
			continue
		}
		m, err := auth.QRMatrix(s.text)
		if err != nil {
			t.Fatal(err)
		}
		const scale, quiet = 4, 4
		side := (len(m) + 2*quiet) * scale
		img := image.NewGray(image.Rect(0, 0, side, side))
		for y := range side {
			for x := range side {
				mx, my := x/scale-quiet, y/scale-quiet
				c := color.Gray{Y: 255}
				if mx >= 0 && my >= 0 && mx < len(m) && my < len(m) && m[my][mx] {
					c.Y = 0
				}
				img.SetGray(x, y, c)
			}
		}
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), "qr.png")
		if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		// -Sbinary keeps zbar from reading UTF-8 text as another charset.
		out, err := exec.Command(zbar, "--raw", "-q", "-Sbinary", path).Output()
		if err != nil {
			t.Errorf("case %d (%s): zbarimg: %v", i, s.name, err)
			continue
		}
		if got := strings.TrimSuffix(string(out), "\n"); got != s.text && string(out) != s.text {
			t.Errorf("case %d (%s): zbarimg read %d bytes %.60q, want %d", i, s.name, len(got), got, len(s.text))
		}
	}
}
