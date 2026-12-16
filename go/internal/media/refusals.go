package media

import (
	"encoding/binary"
	"io"
)

// The rules in this file are libmagic 5.46 rules (magic/Magdir, PHP 8.5's
// bundled copy) that name no supported type but outrank, for the same
// bytes, a rule that does. libmagic tries its rules by strength and stops
// at the first one whose test and a described continuation match, so such
// a rule makes finfo refuse a file a weaker rule would call media: a DOS
// boot-sector signature at offset 510 of an MP4, a FAT boot-sector
// pattern in an MPEG frame header, a box size that reads as an MPEG start
// code. Sniff answers "" for them, as for any rule that ends the search
// without a known type.
//
// Each rule is ported with the continuations that decide whether it
// prints something. Only rules that can match the bytes of a supported
// format are here: those found by comparing Sniff with finfo over about
// two million generated files, and the others of the same strength that
// test bytes a supported format leaves free (the two-byte tests at the
// strength of the MPEG frame rules, the four-byte tests at offset 0 that
// outrank the box types at offset 4). Left out, each matching about one
// file in 16 million or less: tests of three or more free bytes, rules
// whose continuations test 24 more bits, box sizes that must equal one
// exact 32-bit value (an ftyp, moov or wide box first is small, and a
// small size is covered), and Maple's search for "Maple" in 52 KB.

// window is the bytes the rules see from base (b, up to headSize of them)
// and the bytes there are from base to the end of what libmagic reads (n).
// An indirect offset can point past b, so it is read from r.
type window struct {
	r    io.ReaderAt
	base int64
	n    int64
	b    []byte
	err  error
}

func (w *window) at(off int, s string) bool {
	return off >= 0 && len(w.b) >= off+len(s) && string(w.b[off:off+len(s)]) == s
}

func (w *window) u8(off int) (byte, bool) {
	if off < 0 || off >= len(w.b) {
		return 0, false
	}
	return w.b[off], true
}

func (w *window) le16(off int) (uint16, bool) {
	if off < 0 || len(w.b) < off+2 {
		return 0, false
	}
	return binary.LittleEndian.Uint16(w.b[off:]), true
}

func (w *window) be16(off int) (uint16, bool) {
	if off < 0 || len(w.b) < off+2 {
		return 0, false
	}
	return binary.BigEndian.Uint16(w.b[off:]), true
}

func (w *window) le32(off int) (uint32, bool) {
	if off < 0 || len(w.b) < off+4 {
		return 0, false
	}
	return binary.LittleEndian.Uint32(w.b[off:]), true
}

func (w *window) be32(off int) (uint32, bool) {
	if off < 0 || len(w.b) < off+4 {
		return 0, false
	}
	return binary.BigEndian.Uint32(w.b[off:]), true
}

// be32Far reads a big-endian uint32 at any offset below n, for the
// indirect offsets of the resource-fork and icon rules.
func (w *window) be32Far(off int64) (uint32, bool) {
	if off < 0 || off+4 > w.n {
		return 0, false
	}
	if off+4 <= int64(len(w.b)) {
		return binary.BigEndian.Uint32(w.b[off:]), true
	}
	var buf [4]byte
	if _, err := w.r.ReadAt(buf[:], w.base+off); err != nil {
		if w.err == nil {
			w.err = err
		}
		return 0, false
	}
	return binary.BigEndian.Uint32(buf[:]), true
}

// isTar is libmagic's tar test (is_tar.c), which runs before every magic
// rule, on the top level only: the header checksum at 148 of the first 512
// bytes matches, whatever the rest of the header holds. finfo answers
// application/x-tar.
func isTar(b []byte) bool {
	if len(b) < 512 {
		return false
	}
	// A Gentoo binary package (a name ending "/gpkg-1") is left to the rules.
	name := b[:100]
	for i, c := range name {
		if c == 0 {
			if i >= 8 && string(name[i-7:i]) == "/gpkg-1" {
				return false
			}
			break
		}
	}
	recsum := fromOct(b[148:157])
	sum := 0
	for _, c := range b[:512] {
		sum += int(c)
	}
	for _, c := range b[148:156] {
		sum -= int(int8(c)) // a char array, signed on x86-64 Linux and on macOS
	}
	sum += ' ' * 8
	return sum == recsum
}

// fromOct is is_tar.c's from_oct over the 8-byte checksum field (field
// holds the field and the byte after it, which the space skip can reach).
func fromOct(field []byte) int {
	isSpace := func(c byte) bool { return c == ' ' || (c >= '\t' && c <= '\r') }
	digs, w := 8, 0
	for isSpace(field[w]) {
		w++
		old := digs
		digs--
		if old == 0 {
			return -1
		}
	}
	value := 0
	for digs > 0 && field[w] >= '0' && field[w] <= '7' {
		value = value<<3 | int(field[w]-'0')
		w++
		digs--
	}
	if digs > 0 && field[w] != 0 && !isSpace(field[w]) {
		return -1
	}
	return value
}

// strongRefusal holds the rules that outrank every rule Sniff accepts but
// JPEG, GIF, PNG and RF64: the FAT boot sector (strength 131), TIFF (140)
// and the DOS/MBR boot-sector signature (115).
func strongRefusal(w *window) bool {
	return fatBootSector(w) || w.at(0, "MM\x00\x2a") || w.at(0, "II\x2a\x00") || w.at(510, "\x55\xaa")
}

// fatBootSector is Magdir/filesystems' "0 ulelong&0x804000E9 0x000000E9"
// (strength +60) with the sector-size and media-descriptor tests and the
// first continuations that print something. An MPEG frame header passes
// the first test, so about one MP3 in a thousand is refused here.
func fatBootSector(w *window) bool {
	b0, ok0 := w.u8(0)
	b2, ok2 := w.u8(2)
	b3, ok3 := w.u8(3)
	if !ok0 || !ok2 || !ok3 || b0&0xe9 != 0xe9 || b2&0x40 != 0 || b3&0x80 != 0 {
		return false
	}
	size, ok := w.le16(11)
	if !ok || size&0x1f != 0 || size > 32768 || size < 32 {
		return false
	}
	media, ok := w.u8(21)
	if !ok || media&0xf0 != 0xf0 {
		return false
	}
	if len(w.b) >= 26 { // "24 uleshort x" prints
		return true
	}
	positive := func(v uint16, ok bool) bool { return ok && v > 0 }
	b13, _ := w.u8(13)
	b16, _ := w.u8(16)
	return b0 == 0xeb || b0 == 0xe9 || b3 != 0 || size != 512 || b13 > 1 || b16 > 2 || b16 == 1 ||
		positive(w.le16(17)) || positive(w.le16(19)) || media != 0xf0 || positive(w.le16(22))
}

// boxRefusal holds the rules at offset 0 that outrank the ISO and QuickTime
// box types at offset 4 (strength 70): a box size that reads as an MPEG
// start code, a resource fork, icon or xBase index header, a Common Data
// Format or Lotus 1-2-3 magic, or Applesoft BASIC, and headers such as
// Photoshop's or PCX's. Sniff tries them just before the box types; none of
// them matches a JPEG, GIF, PNG, RIFF, ID3, EBML or MPEG header.
func boxRefusal(w *window) bool {
	v, ok := w.be32(0)
	if !ok {
		return false
	}
	switch {
	case v&0xffffff00 == 0x100:
		// MPEG sequence (Magdir/animation, strength 71): pack, system,
		// H.264, MPEG-4 visual object and sequence start codes.
		switch c := byte(v); {
		case c == 0xba, c == 0xbb, c == 0xb0, c == 0xb5, c == 0xb3, c&0x1f == 0x07:
			return true
		}
	case v == 0xffff:
		// Common Data Format 2.5 (strength 70, before the box types).
		return true
	case v == 0x1a00:
		// Lotus 1-2-3 (Magdir/msdos).
		if c, ok := w.u8(20); ok && c > 0 && c < 32 {
			return true
		}
	case v&0x00ff00ff == 0x00080000:
		// Applesoft BASIC (Magdir/apple): "2 leshort >0".
		if l, ok := w.le16(2); ok && int16(l) > 0 {
			return true
		}
	case w.at(0, "8BPS"):
		if l, ok := w.be32(18); ok && l > 0 {
			return true
		}
	case v&0xfff8fe00 == 0x0a000000:
		// PCX: bit depth, version and a nonzero native-endian (little,
		// on every platform the app runs on) long at 8.
		b1, _ := w.u8(1)
		if l, ok := w.le32(8); ok && byte(v) > 0 && b1 < 6 && b1 != 1 && l != 0 {
			return true
		}
	}
	if xBaseIndex(w) {
		return true
	}
	if v == 0x100 && appleResourceFork(w) {
		return true
	}
	if v == 0x100 || v == 0x200 {
		return windowsIcon(w)
	}
	return false
}

// xBaseIndex is Magdir/database's "0 ulelong 0x1C00", "0x0800" and
// "0x0400" (strength 71), whose named rule always prints; the last one only
// when the 7 bytes at 1028 are there and are not "version", and the quad at
// 492 is 0. Magdir/maple's "0 string \000\004\000\000" (71) takes the
// same bytes when 1028 holds "version"; its other test, "Maple" anywhere
// in the next 52 KB, is not ported.
func xBaseIndex(w *window) bool {
	v, ok := w.le32(0)
	switch {
	case !ok:
		return false
	case v == 0x1c00 || v == 0x0800:
		return true
	case v == 0x0400:
		if w.at(1028, "version") {
			return true
		}
		lo, ok1 := w.le32(492)
		hi, ok2 := w.le32(496)
		return len(w.b) >= 1028+len("version") && ok1 && ok2 && lo == 0 && hi == 0
	}
	return false
}

// appleResourceFork is Magdir/apple's "0 string \000\000\001\000" with its
// map-offset and map-length tests; the named rule it uses always prints
// (its last line is "default x").
func appleResourceFork(w *window) bool {
	mapOffset, ok := w.be32(4)
	if !ok || mapOffset <= 0xff {
		return false
	}
	if l, ok := w.be32(12); !ok || l >= 0x8001 {
		return false
	}
	reserved, ok := w.le32(16)
	if !ok {
		return false
	}
	if reserved == 0 {
		return true
	}
	v, ok := w.be32Far(int64(mapOffset))
	return ok && (v == 0x100 || v == 0)
}

// windowsIcon is Magdir/msdos' "0 belong 0x00000100" and "0x00000200"
// with the named rule cur-ico-dir: byte 9 is 0 or 0xff and the directory
// offset at 18 (a signed little-endian long) lands inside the file.
func windowsIcon(w *window) bool {
	b9, ok := w.u8(9)
	if !ok || (b9 != 0 && b9 != 0xff) {
		return false
	}
	l, ok := w.le32(18)
	if !ok || l&6 != 6 {
		return false
	}
	off := int64(int32(l))
	return off >= 0 && off+4 <= w.n
}

// weakRefusal holds the rules that outrank the MPEG audio frame rules but
// layer III v1 with a usable bitrate (strength 50, 71 for that one): every
// two-byte test with a description at the same strength wins the tie, as
// do the stronger tests of bytes 2 and 3 a frame header leaves free.
func weakRefusal(w *window) bool {
	if w.at(2, "\x8f\xca") { // NetBSD kernel core, "0 belong&0x0000ffff 0x00008fca" (70)
		return true
	}
	if w.at(2, "\x00\x11") || w.at(2, "\x00\x12") { // TeX font metric
		return true
	}
	if w.at(2, "\x60\xea") || w.at(2, "\x00\x38") || w.at(14, "YC") || w.at(18, "\x6b\xea") { // ARJ, BS image, YAC, old-fs dump
		return true
	}
	if dosCOM(w) {
		return true
	}
	if v, ok := w.be16(6); ok && (v == 0x0107 || v == 0x4afb) { // unicos, QDOS
		return true
	}
	if v, ok := w.be16(4); ok && v == 0x2002 { // GeoSwath RDF
		if l, ok := w.le16(6); ok && int16(l) > 0 {
			return true
		}
	}
	if v, ok := w.be32(4); ok && v&0x0feeddb0 == 0x0feeddb0 { // AIX core
		if b7, _ := w.u8(7); b7&3 != 3 {
			return true
		}
	}
	if w.at(2, "\xde\xc0") && v8Bytecode(w) {
		return true
	}
	if v, ok := w.be16(0774); ok && v == 0xdabe { // Sun disk label: "0770 long >0", native (little) endian
		if l, ok := w.le32(0770); ok && int32(l) > 0 {
			return true
		}
	}
	if v, ok := w.le16(0x200); ok && v == 0x70ea { // GRUB
		hi, ok1 := w.be16(0x206)
		a, ok2 := w.u8(0x212)
		c, ok3 := w.u8(0x213)
		if ok1 && ok2 && ok3 && hi > 0x0300 && a > 0x29 && c > 0x29 {
			return true
		}
	}
	if v, ok := w.be16(0x400); ok && (v == 0xd2d7 || v == 0x482b || v == 0x4858) { // MFS, HFS+, HFSX
		return true
	}
	return w.at(0x438, "\x53\xef") // ext2/3/4
}

// v8Bytecode is Magdir/javascript's "2 uleshort =0xC0DE" (strength 51):
// the reservation-table and stub-key tests of its three layouts, each of
// which prints once it holds.
func v8Bytecode(w *window) bool {
	if l, ok := w.le32(0); !ok || l^0xc0de0000 == 0 {
		return false
	}
	at40, ok40 := w.le32(40)
	at32, ok32 := w.le32(32)
	_, ok24 := w.le32(24)
	_, ok28 := w.le32(28)
	return ok40 && at40&0xffffff00 == 0x80000000 && ok24 ||
		ok32 && at32&0xffffff00 == 0x80000000 && ok28 ||
		ok32 && at32 == 0
}

// dosCOM is Magdir/msdos' "COM executable" rules: int 21h at offset 2, 4,
// 5, 13, 23, 30 or 70, or at 7, 10 or 18 with their continuations.
func dosCOM(w *window) bool {
	const int21 = "\xcd\x21"
	for _, off := range []int{2, 4, 5, 13, 23, 30, 70} {
		if w.at(off, int21) {
			return true
		}
	}
	if b0, _ := w.u8(0); w.at(7, int21) && b0 != 0xb8 {
		return true
	}
	if w.at(10, int21) && !w.at(5, int21) {
		return true
	}
	// "17 byte >32", then "17 byte <126" without a description, else
	// "default x" with one: byte 17, signed, is 126 or 127.
	b17, _ := w.u8(17)
	return w.at(18, int21) && (b17 == 126 || b17 == 127)
}
