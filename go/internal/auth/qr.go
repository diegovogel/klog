package auth

import (
	"errors"
	"fmt"
)

// A QR code (ISO/IEC 18004), as much of one as the authenticator's setup
// page needs: byte mode, error correction level L, versions 1 to 40, and the
// mask with the lowest penalty. PHP draws it with chillerlan/php-qrcode; the
// Go standard library has no encoder.

// ErrQRTooLong is a text no version holds (more than 2953 bytes).
var ErrQRTooLong = errors.New("auth: too long for a QR code")

// Level L, per version 1 to 40: the error correction codewords of each block
// and the number of blocks (ISO/IEC 18004 table 9).
var (
	qrECCPerBlock = [40]int{
		7, 10, 15, 20, 26, 18, 20, 24, 30, 18,
		20, 24, 26, 30, 22, 24, 28, 30, 28, 28,
		28, 28, 30, 30, 26, 28, 30, 30, 30, 30,
		30, 30, 30, 30, 30, 30, 30, 30, 30, 30,
	}
	qrBlocks = [40]int{
		1, 1, 1, 1, 1, 2, 2, 2, 2, 4,
		4, 4, 4, 4, 6, 6, 6, 6, 7, 8,
		8, 9, 9, 10, 12, 12, 12, 13, 14, 15,
		16, 17, 18, 19, 19, 20, 21, 22, 24, 25,
	}
)

// QRMatrix encodes text. The result is modules[y][x], true for a dark one,
// without the quiet zone around the symbol.
func QRMatrix(text string) ([][]bool, error) {
	for v := 1; v <= 40; v++ {
		if len(text) > qrCapacity(v) {
			continue
		}
		codewords := qrInterleave(qrData([]byte(text), v), v)
		base := qrPatterns(v)
		base.place(codewords)
		var best [][]bool
		lowest := 0
		for mask := range 8 {
			m := base.masked(v, mask)
			if p := qrPenalty(m); best == nil || p < lowest {
				best, lowest = m, p
			}
		}
		return best, nil
	}
	return nil, fmt.Errorf("%w: %d bytes", ErrQRTooLong, len(text))
}

// qrCodewords is how many codewords a version's modules hold: all of them
// but the function patterns, format and version information.
func qrCodewords(v int) int {
	n := (16*v+128)*v + 64
	if v >= 2 {
		align := v/7 + 2
		n -= (25*align-10)*align - 55
	}
	if v >= 7 {
		n -= 36
	}
	return n / 8
}

func qrDataCodewords(v int) int { return qrCodewords(v) - qrECCPerBlock[v-1]*qrBlocks[v-1] }

// qrLengthBits is the width of the byte count.
func qrLengthBits(v int) int {
	if v < 10 {
		return 8
	}
	return 16
}

// qrCapacity is how many bytes a version holds: its data bits less the
// 4-bit mode and the count.
func qrCapacity(v int) int { return (qrDataCodewords(v)*8 - 4 - qrLengthBits(v)) / 8 }

// qrData is the data codewords: mode 0100 (bytes), the count, the text, a
// terminator, zeros to a whole byte, then the two pad bytes in turn.
func qrData(text []byte, v int) []byte {
	var bits qrBits
	bits.add(0b0100, 4)
	bits.add(len(text), qrLengthBits(v))
	for _, b := range text {
		bits.add(int(b), 8)
	}
	total := qrDataCodewords(v) * 8
	bits.add(0, min(4, total-bits.n))
	bits.add(0, (8-bits.n%8)%8)
	for pad := 0xEC; bits.n < total; pad ^= 0xEC ^ 0x11 {
		bits.add(pad, 8)
	}
	return bits.buf
}

type qrBits struct {
	buf []byte
	n   int
}

// add appends the low width bits of v, the highest first.
func (b *qrBits) add(v, width int) {
	for i := width - 1; i >= 0; i-- {
		if b.n%8 == 0 {
			b.buf = append(b.buf, 0)
		}
		b.buf[b.n/8] |= byte(v>>i&1) << (7 - b.n%8)
		b.n++
	}
}

// qrInterleave splits data into the version's blocks, the longer ones (one
// codeword more) last, adds each block's error correction, and takes the
// data and then the correction codewords a column at a time.
func qrInterleave(data []byte, v int) []byte {
	blocks, ecc := qrBlocks[v-1], qrECCPerBlock[v-1]
	short := qrCodewords(v)/blocks - ecc
	firstLong := blocks - qrCodewords(v)%blocks
	gen := qrGenerator(ecc)
	var dataBlocks, eccBlocks [][]byte
	for i := range blocks {
		n := short
		if i >= firstLong {
			n++
		}
		dataBlocks = append(dataBlocks, data[:n])
		eccBlocks = append(eccBlocks, qrRemainder(data[:n], gen))
		data = data[n:]
	}
	out := make([]byte, 0, qrCodewords(v))
	for i := range short + 1 {
		for _, b := range dataBlocks {
			if i < len(b) {
				out = append(out, b[i])
			}
		}
	}
	for i := range ecc {
		for _, b := range eccBlocks {
			out = append(out, b[i])
		}
	}
	return out
}

// Reed-Solomon over GF(256) with the polynomial x^8+x^4+x^3+x^2+1.

func qrMultiply(a, b byte) byte {
	var z uint
	for i := 7; i >= 0; i-- {
		z = z<<1 ^ (z>>7)*0x11D
		z ^= uint(b>>i&1) * uint(a)
	}
	return byte(z)
}

// qrGenerator is the product of (x - 2^i) for i below degree, without its
// leading 1.
func qrGenerator(degree int) []byte {
	g := make([]byte, degree)
	g[degree-1] = 1
	root := byte(1)
	for range degree {
		for j := range g {
			g[j] = qrMultiply(g[j], root)
			if j+1 < degree {
				g[j] ^= g[j+1]
			}
		}
		root = qrMultiply(root, 2)
	}
	return g
}

func qrRemainder(data, gen []byte) []byte {
	r := make([]byte, len(gen))
	for _, b := range data {
		f := b ^ r[0]
		copy(r, r[1:])
		r[len(r)-1] = 0
		for i := range r {
			r[i] ^= qrMultiply(gen[i], f)
		}
	}
	return r
}

// qrSymbol is a symbol being drawn: dark says a module's colour, fixed that
// it belongs to a pattern, which data and masks leave alone.
type qrSymbol struct {
	size        int
	dark, fixed [][]bool
}

func (s qrSymbol) set(x, y int, dark bool) { s.dark[y][x], s.fixed[y][x] = dark, true }

func qrGrid(size int) [][]bool {
	g := make([][]bool, size)
	for i := range g {
		g[i] = make([]bool, size)
	}
	return g
}

// qrPatterns draws a version's function patterns and version information,
// and reserves the format information.
func qrPatterns(v int) qrSymbol {
	size := 17 + 4*v
	s := qrSymbol{size: size, dark: qrGrid(size), fixed: qrGrid(size)}
	for i := range size { // timing
		s.set(6, i, i%2 == 0)
		s.set(i, 6, i%2 == 0)
	}
	// The finders, each with its light separator.
	for _, c := range [3][2]int{{3, 3}, {size - 4, 3}, {3, size - 4}} {
		for dy := -4; dy <= 4; dy++ {
			for dx := -4; dx <= 4; dx++ {
				x, y := c[0]+dx, c[1]+dy
				if x >= 0 && x < size && y >= 0 && y < size {
					d := max(dx, -dx, dy, -dy)
					s.set(x, y, d != 2 && d != 4)
				}
			}
		}
	}
	at := qrAlignment(v)
	for i, cx := range at {
		for j, cy := range at {
			last := len(at) - 1
			if i == 0 && j == 0 || i == 0 && j == last || i == last && j == 0 {
				continue // a finder is there
			}
			for dy := -2; dy <= 2; dy++ {
				for dx := -2; dx <= 2; dx++ {
					s.set(cx+dx, cy+dy, max(dx, -dx, dy, -dy) != 1)
				}
			}
		}
	}
	s.format(0)
	if v >= 7 {
		// BCH(18,6), in both places.
		rem := v
		for range 12 {
			rem = rem<<1 ^ (rem>>11)*0x1F25
		}
		bits := v<<12 | rem
		for i := range 18 {
			a, b := size-11+i%3, i/3
			s.set(a, b, bits>>i&1 == 1)
			s.set(b, a, bits>>i&1 == 1)
		}
	}
	return s
}

// qrAlignment is the centres of a version's alignment patterns, on both
// axes.
func qrAlignment(v int) []int {
	if v == 1 {
		return nil
	}
	n := v/7 + 2
	step := 26
	if v != 32 {
		step = (v*4 + n*2 + 1) / (n*2 - 2) * 2
	}
	at := make([]int, n)
	at[0] = 6
	for i, pos := n-1, 17+4*v-7; i >= 1; i, pos = i-1, pos-step {
		at[i] = pos
	}
	return at
}

// format writes both copies of the 15-bit format information for level L and
// mask, BCH(15,5), and the module that is always dark.
func (s qrSymbol) format(mask int) {
	const levelL = 0b01
	data := levelL<<3 | mask
	rem := data
	for range 10 {
		rem = rem<<1 ^ (rem>>9)*0x537
	}
	bits := (data<<10 | rem) ^ 0x5412
	bit := func(i int) bool { return bits>>i&1 == 1 }
	for i := range 6 {
		s.set(8, i, bit(i))
	}
	s.set(8, 7, bit(6))
	s.set(8, 8, bit(7))
	s.set(7, 8, bit(8))
	for i := 9; i < 15; i++ {
		s.set(14-i, 8, bit(i))
	}
	for i := range 8 {
		s.set(s.size-1-i, 8, bit(i))
	}
	for i := 8; i < 15; i++ {
		s.set(8, s.size-15+i, bit(i))
	}
	s.set(8, s.size-8, true)
}

// place writes the codewords' bits into the free modules, two columns at a
// time from the right, up and down in turn, skipping the timing column.
func (s qrSymbol) place(codewords []byte) {
	i := 0
	for right := s.size - 1; right >= 1; right -= 2 {
		if right == 6 {
			right = 5
		}
		for vert := range s.size {
			for j := range 2 {
				x, y := right-j, vert
				if (right+1)&2 == 0 {
					y = s.size - 1 - vert
				}
				if !s.fixed[y][x] && i < len(codewords)*8 {
					s.dark[y][x] = codewords[i/8]>>(7-i%8)&1 == 1
					i++
				}
			}
		}
	}
}

// masked is the finished symbol under one of the eight masks.
func (s qrSymbol) masked(v, mask int) [][]bool {
	out := qrSymbol{size: s.size, dark: qrGrid(s.size), fixed: qrGrid(s.size)}
	for y := range s.size {
		for x := range s.size {
			out.dark[y][x] = s.dark[y][x] != (!s.fixed[y][x] && qrMask(mask, x, y))
		}
	}
	out.format(mask)
	return out.dark
}

func qrMask(mask, x, y int) bool {
	switch mask {
	case 0:
		return (x+y)%2 == 0
	case 1:
		return y%2 == 0
	case 2:
		return x%3 == 0
	case 3:
		return (x+y)%3 == 0
	case 4:
		return (x/3+y/2)%2 == 0
	case 5:
		return x*y%2+x*y%3 == 0
	case 6:
		return (x*y%2+x*y%3)%2 == 0
	}
	return ((x+y)%2+x*y%3)%2 == 0
}

// qrPenalty scores a symbol by the four rules of ISO/IEC 18004: long runs,
// 2x2 blocks, patterns that look like a finder, and an uneven balance.
func qrPenalty(m [][]bool) int {
	size := len(m)
	finder := [7]bool{true, false, true, true, true, false, true}
	score := 0
	line := make([]bool, size)
	light := func(from int) bool {
		for k := max(from, 0); k < min(from+4, size); k++ {
			if line[k] {
				return false
			}
		}
		return true
	}
	scoreLine := func() {
		run := 1
		for i := 1; i <= size; i++ {
			if i < size && line[i] == line[i-1] {
				run++
				continue
			}
			if run >= 5 {
				score += run - 2
			}
			run = 1
		}
		for i := 0; i+7 <= size; i++ {
			if [7]bool(line[i:i+7]) != finder {
				continue
			}
			if light(i - 4) {
				score += 40
			}
			if light(i + 7) {
				score += 40
			}
		}
	}
	dark := 0
	for i := range size {
		copy(line, m[i])
		scoreLine() // row i
		for y := range size {
			line[y] = m[y][i]
			if m[y][i] {
				dark++
			}
		}
		scoreLine() // column i
	}
	for y := range size - 1 {
		for x := range size - 1 {
			if c := m[y][x]; c == m[y][x+1] && c == m[y+1][x] && c == m[y+1][x+1] {
				score += 3
			}
		}
	}
	total := size * size
	off := max(dark*20-total*10, total*10-dark*20)
	return score + 10*((off+total-1)/total-1)
}
