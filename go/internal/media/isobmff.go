package media

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
)

// The ISO base media (ISOBMFF) and EBML checks the converter makes on a
// file before any program sees it (architecture 9.5, D75). They read
// through an io.ReaderAt bounded by the file's size and never past it.

// heifBrands are the ftyp brands of HEIF and AVIF pictures and picture
// sequences.
var heifBrands = []string{"heic", "heix", "heim", "heis", "hevc", "hevx", "mif1", "mif2", "msf1", "avif", "avis", "avio"}

// avifBrands are the brands that make a HEIF file AVIF; heicBrands those
// that make it HEVC.
var (
	avifBrands = []string{"avif", "avis", "avio"}
	heicBrands = []string{"heic", "heix", "heim", "heis", "hevc", "hevx"}
)

// container is what the first bytes of a file say it is.
type container struct {
	// kind is "isobmff" (an ftyp box, or a QuickTime file from before
	// ftyp), "ebml" (Matroska and WebM), or "" for anything else.
	kind string
	// brands are the ftyp's major brand, then its compatible brands.
	brands []string
}

func (c container) has(brands ...string) bool {
	for _, b := range c.brands {
		if slices.Contains(brands, b) {
			return true
		}
	}
	return false
}

// heif is an ISOBMFF file with a HEIF or AVIF brand.
func (c container) heif() bool { return c.kind == "isobmff" && c.has(heifBrands...) }

// avif is a HEIF file whose brands name AV1 and not HEVC pictures.
func (c container) avif() bool { return c.heif() && c.has(avifBrands...) && !c.has(heicBrands...) }

// sniffContainer reads the start of a file.
func sniffContainer(r io.ReaderAt, size int64) (container, error) {
	head := make([]byte, min(size, 256))
	if _, err := readFull(r, head, 0); err != nil {
		return container{}, err
	}
	if len(head) >= 4 && string(head[:4]) == "\x1a\x45\xdf\xa3" {
		return container{kind: "ebml"}, nil
	}
	if len(head) < 8 {
		return container{}, nil
	}
	switch string(head[4:8]) {
	case "ftyp":
		if len(head) < 16 {
			return container{}, nil
		}
		end := int(binary.BigEndian.Uint32(head[:4]))
		if end < 16 || end > len(head) {
			end = len(head)
		}
		c := container{kind: "isobmff", brands: []string{string(head[8:12])}}
		for i := 16; i+4 <= end; i += 4 {
			c.brands = append(c.brands, string(head[i:i+4]))
		}
		return c, nil
	case "moov", "mdat", "wide", "free", "skip", "pnot":
		// QuickTime files from old cameras start without ftyp.
		return container{kind: "isobmff"}, nil
	}
	return container{}, nil
}

// topLevelBoxes are the box types checkBoxes knows at the top of an
// ISOBMFF file. Bytes after the last known box that do not start one of
// these are a vendor trailer (Samsung's SEFH...SEFT, for one), which every
// reader ignores.
var topLevelBoxes = []string{
	"ftyp", "styp", "moov", "moof", "mfra", "mdat", "meta", "free", "skip", "wide", "uuid", "pnot",
	"sidx", "ssix", "prft", "emsg", "pdin", "udta", "idat",
}

// errTruncated is a file cut short: a box that claims more bytes than the
// file has. libheif and FFmpeg would turn some such files into a picture
// or video with parts missing.
var errTruncated = errors.New("the file is cut short")

// maxTopLevelBoxes bounds checkBoxes' walk, one read per box: a camera's
// file has a handful, and 100 MB of 8-byte boxes would otherwise take
// seconds.
const maxTopLevelBoxes = 1 << 16

// checkBoxes walks the top-level boxes of an ISOBMFF file and refuses one
// whose box runs past the end of the file, or whose box header is cut, and
// a file of more than maxTopLevelBoxes boxes.
func checkBoxes(r io.ReaderAt, size int64) error {
	for off, n := int64(0), 0; off < size; n++ {
		if n == maxTopLevelBoxes {
			return fmt.Errorf("the file has more than %d boxes", maxTopLevelBoxes)
		}
		if size-off < 8 {
			return fmt.Errorf("%w: %d bytes at %d are too few for a box", errTruncated, size-off, off)
		}
		b, err := readBoxHeader(r, off, size)
		if err != nil {
			return err
		}
		if !slices.Contains(topLevelBoxes, b.typ) {
			if off == 0 {
				return fmt.Errorf("the file does not start with a box")
			}
			return nil
		}
		if b.size == 0 {
			return nil // the last box runs to the end of the file
		}
		if b.size < b.header || b.size > size-off {
			return fmt.Errorf("%w: box %q at %d needs %d bytes, the file ends at %d", errTruncated, b.typ, off, b.size, size)
		}
		off += b.size
	}
	return nil
}

// boxHeader is a box's type and its declared size (0: to the end of its
// parent), with the length of its header.
type boxHeader struct {
	typ          string
	size, header int64
}

func readBoxHeader(r io.ReaderAt, off, limit int64) (boxHeader, error) {
	var h [16]byte
	if limit-off < 8 {
		return boxHeader{}, fmt.Errorf("%w: box header at %d", errTruncated, off)
	}
	if _, err := readFull(r, h[:8], off); err != nil {
		return boxHeader{}, err
	}
	b := boxHeader{typ: string(h[4:8]), size: int64(binary.BigEndian.Uint32(h[:4])), header: 8}
	if b.size == 1 {
		if limit-off < 16 {
			return boxHeader{}, fmt.Errorf("%w: box header at %d", errTruncated, off)
		}
		if _, err := readFull(r, h[8:16], off+8); err != nil {
			return boxHeader{}, err
		}
		large := binary.BigEndian.Uint64(h[8:16])
		if large > 1<<62 {
			large = 1 << 62
		}
		b.size, b.header = int64(large), 16
	}
	return b, nil
}

// box is a box's type and where its payload starts and the box ends.
type box struct {
	typ        string
	start, end int64
}

// readBox reads the box at off, which must end within limit.
func readBox(r io.ReaderAt, off, limit int64) (box, bool) {
	h, err := readBoxHeader(r, off, limit)
	if err != nil {
		return box{}, false
	}
	size := h.size
	if size == 0 {
		size = limit - off
	}
	if size < h.header || size > limit-off {
		return box{}, false
	}
	return box{typ: h.typ, start: off + h.header, end: off + size}, true
}

// findBox returns the first box of type typ among the boxes in [off, limit).
func findBox(r io.ReaderAt, off, limit int64, typ string) (box, bool) {
	for off+8 <= limit {
		b, ok := readBox(r, off, limit)
		if !ok {
			return box{}, false
		}
		if b.typ == typ {
			return b, true
		}
		off = b.end
	}
	return box{}, false
}

// errNoPictureSize is a HEIF file whose meta box declares no picture size.
var errNoPictureSize = errors.New("no picture size (ispe) in the file")

// area is w*h, or the largest int64 when that does not fit: a size read
// from a file can be any uint32 pair.
func area(w, h int64) int64 {
	if w > 0 && h > math.MaxInt64/w {
		return math.MaxInt64
	}
	return w * h
}

// errSecondMeta is a file with more than one top-level meta box: this code
// reads the first, libheif 1.17 the last.
var errSecondMeta = errors.New("the file has a second meta box")

// noSecondMeta walks the top-level boxes from off, the end of the first
// meta box, as far as they parse, unknown types included, as libheif does.
func noSecondMeta(r io.ReaderAt, off, size int64) error {
	for n := 0; off < size; n++ {
		if n == maxTopLevelBoxes {
			return fmt.Errorf("the file has more than %d boxes", maxTopLevelBoxes)
		}
		b, err := readBoxHeader(r, off, size)
		if errors.Is(err, errTruncated) {
			return nil
		}
		if err != nil {
			return err
		}
		if b.typ == "meta" {
			return errSecondMeta
		}
		if b.size < b.header || b.size > size-off {
			return nil // the last box (size 0), or bytes that are no box
		}
		off += b.size
	}
	return nil
}

// largestPicture returns the largest picture size a HEIF file declares:
// every ispe property (the primary picture, grid tiles, thumbnails and
// auxiliary pictures alike) and the output size of every grid and overlay
// item, which libheif decodes at that size whatever its ispe says. It
// reads only the meta box and those items' few bytes of data, so the pixel
// limit is checked before any program sees the file (libheif 1.17's
// heif-info decodes the whole primary picture to print its summary, and
// prints the grid's ispe, not the size it decodes).
//
// These are declared sizes: a picture coded larger than its ispe is not
// seen here (architecture 9.5). A file that libheif would read otherwise
// than this code does (a second meta box, an item listed twice) is refused.
func largestPicture(r io.ReaderAt, size int64) (w, h int64, err error) {
	meta, ok := findBox(r, 0, size, "meta")
	if !ok || meta.end-meta.start < 4 {
		return 0, 0, errNoPictureSize
	}
	if err := noSecondMeta(r, meta.end, size); err != nil {
		return 0, 0, err
	}
	meta.start += 4 // meta is a full box
	iprp, ok := findBox(r, meta.start, meta.end, "iprp")
	if !ok {
		return 0, 0, errNoPictureSize
	}
	ipco, ok := findBox(r, iprp.start, iprp.end, "ipco")
	if !ok {
		return 0, 0, errNoPictureSize
	}
	larger := func(bw, bh int64) {
		if area(bw, bh) > area(w, h) {
			w, h = bw, bh
		}
	}
	var buf [12]byte
	for off := ipco.start; off+8 <= ipco.end; {
		b, ok := readBox(r, off, ipco.end)
		if !ok {
			return 0, 0, fmt.Errorf("%w: a property box at %d runs past its parent", errTruncated, off)
		}
		if b.typ == "ispe" && b.end-b.start >= 12 {
			if _, err := readFull(r, buf[:], b.start); err != nil {
				return 0, 0, err
			}
			larger(int64(binary.BigEndian.Uint32(buf[4:8])), int64(binary.BigEndian.Uint32(buf[8:12])))
		}
		off = b.end
	}
	derived, err := derivedSizes(r, size, meta)
	if err != nil {
		return 0, 0, err
	}
	for _, d := range derived {
		larger(d[0], d[1])
	}
	if w == 0 || h == 0 {
		return 0, 0, errNoPictureSize
	}
	return w, h, nil
}

// errDerivedSize is a grid or overlay item whose output size cannot be
// read: libheif could not decode it either.
var errDerivedSize = errors.New("the size of a grid or overlay picture cannot be read")

// derivedSizes reads the output size of every grid and iovl item from its
// item data (ISO/IEC 23008-12, 6.6.2.3 and 6.6.2.2): the item types from
// iinf, where the data is from iloc, in the file or in idat.
func derivedSizes(r io.ReaderAt, size int64, meta box) ([][2]int64, error) {
	iinf, ok := findBox(r, meta.start, meta.end, "iinf")
	if !ok {
		return nil, nil
	}
	types, err := itemTypes(r, iinf)
	if err != nil {
		return nil, err
	}
	var ids []uint32
	for id, typ := range types {
		if typ == "grid" || typ == "iovl" {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	slices.Sort(ids)
	iloc, ok := findBox(r, meta.start, meta.end, "iloc")
	if !ok {
		return nil, fmt.Errorf("%w: the file has no item locations", errDerivedSize)
	}
	locs, err := itemLocations(r, iloc, ids)
	if err != nil {
		return nil, err
	}
	idat, hasIdat := findBox(r, meta.start, meta.end, "idat")
	var sizes [][2]int64
	for _, id := range ids {
		loc, ok := locs[id]
		if !ok {
			return nil, fmt.Errorf("%w: item %d has no location", errDerivedSize, id)
		}
		var lo, hi int64 // where the extents' offsets count from, and where they must end
		switch loc.method {
		case 0:
			lo, hi = 0, size
		case 1:
			if !hasIdat {
				return nil, fmt.Errorf("%w: item %d is in an idat box the file lacks", errDerivedSize, id)
			}
			lo, hi = idat.start, idat.end
		default:
			return nil, fmt.Errorf("%w: item %d uses construction method %d", errDerivedSize, id, loc.method)
		}
		// libheif reads nothing from an extent of length 0, so among several
		// it would read the header from other bytes than this code.
		if len(loc.extents) > 1 && slices.ContainsFunc(loc.extents, func(e extent) bool { return e.length == 0 }) {
			return nil, fmt.Errorf("%w: item %d has an extent of no length among %d", errDerivedSize, id, len(loc.extents))
		}
		// The header is at most 18 bytes: an overlay's version, flags,
		// four 16-bit fill values and two 32-bit sizes.
		data := make([]byte, 0, 18)
		for _, e := range loc.extents {
			if len(data) == cap(data) {
				break
			}
			start, ok := addOffsets(lo, loc.base, e.offset)
			if !ok || start > hi {
				return nil, fmt.Errorf("%w: item %d starts past its data", errTruncated, id)
			}
			n := e.length
			if n == 0 {
				n = uint64(hi - start) // to the end of the file or idat
			}
			if n > uint64(hi-start) {
				return nil, fmt.Errorf("%w: item %d runs past its data", errTruncated, id)
			}
			take := min(int64(n), int64(cap(data)-len(data)))
			part := make([]byte, take)
			if _, err := readFull(r, part, start); err != nil {
				return nil, err
			}
			data = append(data, part...)
		}
		w, h, ok := derivedSize(types[id], data)
		if !ok {
			return nil, fmt.Errorf("%w: item %d's data is too short", errDerivedSize, id)
		}
		sizes = append(sizes, [2]int64{w, h})
	}
	return sizes, nil
}

// derivedSize reads the output size from the start of a grid's or an
// overlay's data.
func derivedSize(typ string, d []byte) (w, h int64, ok bool) {
	if len(d) < 2 || d[0] != 0 { // version 0 is the only one
		return 0, 0, false
	}
	at := 4 // grid: version, flags, rows and columns minus one
	if typ == "iovl" {
		at = 10 // overlay: version, flags, four 16-bit fill values
	}
	if d[1]&1 == 0 {
		if len(d) < at+4 {
			return 0, 0, false
		}
		return int64(binary.BigEndian.Uint16(d[at:])), int64(binary.BigEndian.Uint16(d[at+2:])), true
	}
	if len(d) < at+8 {
		return 0, 0, false
	}
	return int64(binary.BigEndian.Uint32(d[at:])), int64(binary.BigEndian.Uint32(d[at+4:])), true
}

// addOffsets adds iloc's unsigned offsets to a start, false on overflow.
func addOffsets(start int64, offs ...uint64) (int64, bool) {
	for _, o := range offs {
		if o > uint64(math.MaxInt64-start) {
			return 0, false
		}
		start += int64(o)
	}
	return start, true
}

// maxItemBox bounds the iinf and iloc boxes read into memory: a camera's
// are a few kilobytes.
const maxItemBox = 1 << 20

// boxPayload reads a box's payload into memory, refusing one over max.
func boxPayload(r io.ReaderAt, b box, max int64) (*bytes.Reader, error) {
	if b.end-b.start > max {
		return nil, fmt.Errorf("%w: the %s box is %d bytes", errDerivedSize, b.typ, b.end-b.start)
	}
	p := make([]byte, b.end-b.start)
	if _, err := readFull(r, p, b.start); err != nil {
		return nil, err
	}
	return bytes.NewReader(p), nil
}

// itemTypes reads the item types of an iinf box's infe entries (versions
// 2 and 3; earlier ones describe files, not pictures).
func itemTypes(r io.ReaderAt, iinf box) (map[uint32]string, error) {
	p, err := boxPayload(r, iinf, maxItemBox)
	if err != nil {
		return nil, err
	}
	end := p.Size()
	if end < 4 {
		return nil, fmt.Errorf("%w: the item list", errTruncated)
	}
	version, _ := p.ReadByte()
	off := int64(4 + 2) // version and flags, a 16-bit count
	if version != 0 {
		off += 2 // a 32-bit count
	}
	types := map[uint32]string{}
	var e [14]byte
	for off+8 <= end {
		b, ok := readBox(p, off, end)
		if !ok {
			return nil, fmt.Errorf("%w: an item entry runs past its parent", errTruncated)
		}
		off = b.end
		if b.typ != "infe" || b.end-b.start < 12 {
			continue
		}
		n, _ := p.ReadAt(e[:min(14, b.end-b.start)], b.start)
		var id uint32
		var typ string
		switch {
		case e[0] == 2:
			id, typ = uint32(binary.BigEndian.Uint16(e[4:6])), string(e[8:12])
		case e[0] == 3 && n == 14:
			id, typ = binary.BigEndian.Uint32(e[4:8]), string(e[10:14])
		default:
			continue
		}
		// libheif takes the first of two entries with one ID.
		if _, twice := types[id]; twice {
			return nil, fmt.Errorf("%w: item %d is listed twice", errDerivedSize, id)
		}
		types[id] = typ
	}
	return types, nil
}

// itemLocation is an iloc entry: where an item's data is.
type itemLocation struct {
	method  int // 0: file offsets, 1: idat offsets, 2: item offsets
	base    uint64
	extents []extent
}

type extent struct{ offset, length uint64 }

// maxExtents bounds the extents kept, of all the grid and overlay items
// together; a picture's grid data is one extent. An extent can cost no byte
// of the file, so the box's size bounds nothing.
const maxExtents = 1024

// itemLocations reads where the items in want (sorted) are from an iloc box
// (versions 0 to 2). The other entries are passed over, not kept.
func itemLocations(r io.ReaderAt, iloc box, want []uint32) (map[uint32]itemLocation, error) {
	p, err := boxPayload(r, iloc, maxItemBox)
	if err != nil {
		return nil, err
	}
	cut := fmt.Errorf("%w: the item locations", errTruncated)
	// read reads an n-byte big-endian number.
	read := func(n int) (uint64, bool) {
		if n > 8 || p.Len() < n {
			return 0, false
		}
		var b [8]byte
		_, _ = p.Read(b[8-n:])
		return binary.BigEndian.Uint64(b[:]), true
	}
	version, ok := read(1)
	if !ok || version > 2 {
		return nil, fmt.Errorf("%w: iloc version %d", errDerivedSize, version)
	}
	if _, ok := read(3); !ok { // flags
		return nil, cut
	}
	sizes, ok := read(2)
	if !ok {
		return nil, cut
	}
	offsetSize, lengthSize := int(sizes>>12&15), int(sizes>>8&15)
	baseSize, indexSize := int(sizes>>4&15), int(sizes&15)
	if version == 0 {
		indexSize = 0
	}
	// The standard's field sizes; libheif reads no byte of any other, so it
	// would find every later entry elsewhere than this code.
	for _, n := range []int{offsetSize, lengthSize, baseSize, indexSize} {
		if n != 0 && n != 4 && n != 8 {
			return nil, fmt.Errorf("%w: an item location field of %d bytes", errDerivedSize, n)
		}
	}
	countSize, idSize := 2, 2
	if version == 2 {
		countSize, idSize = 4, 4
	}
	count, ok := read(countSize)
	if !ok {
		return nil, cut
	}
	locs := map[uint32]itemLocation{}
	kept := 0
	for range count {
		id, ok := read(idSize)
		if !ok {
			return nil, cut
		}
		var loc itemLocation
		if version > 0 {
			m, ok := read(2)
			if !ok {
				return nil, cut
			}
			loc.method = int(m & 15)
		}
		if _, ok := read(2); !ok { // data_reference_index
			return nil, cut
		}
		if loc.base, ok = read(baseSize); !ok {
			return nil, cut
		}
		n, ok := read(2)
		if !ok {
			return nil, cut
		}
		if _, wanted := slices.BinarySearch(want, uint32(id)); !wanted {
			skip := int64(n) * int64(indexSize+offsetSize+lengthSize)
			if skip > int64(p.Len()) {
				return nil, cut
			}
			if _, err := p.Seek(skip, io.SeekCurrent); err != nil {
				return nil, err
			}
			continue
		}
		// libheif takes the first of two entries with one ID.
		if _, twice := locs[uint32(id)]; twice {
			return nil, fmt.Errorf("%w: item %d is located twice", errDerivedSize, id)
		}
		if kept += int(n); kept > maxExtents {
			return nil, fmt.Errorf("%w: more than %d extents", errDerivedSize, maxExtents)
		}
		for range n {
			if _, ok := read(indexSize); !ok {
				return nil, cut
			}
			var e extent
			if e.offset, ok = read(offsetSize); !ok {
				return nil, cut
			}
			if e.length, ok = read(lengthSize); !ok {
				return nil, cut
			}
			loc.extents = append(loc.extents, e)
		}
		locs[uint32(id)] = loc
	}
	return locs, nil
}

// errNotFaststart is a converted MP4 whose index (moov) does not come
// before its media data, so a browser must download it whole to play it.
var errNotFaststart = errors.New("the converted video's index does not come first")

// checkFaststart walks the top-level boxes of a converted MP4 and requires
// moov before mdat.
func checkFaststart(r io.ReaderAt, size int64) error {
	for off := int64(0); off < size; {
		b, err := readBoxHeader(r, off, size)
		if err != nil {
			return fmt.Errorf("%w: %v", errNotFaststart, err)
		}
		switch b.typ {
		case "moov":
			return nil
		case "mdat":
			return errNotFaststart
		}
		if b.size < b.header || b.size > size-off {
			return fmt.Errorf("%w: box %q at %d is %d bytes", errNotFaststart, b.typ, off, b.size)
		}
		off += b.size
	}
	return fmt.Errorf("%w: it has no moov box", errNotFaststart)
}

// readFull reads len(b) bytes at off. A short read is an error: callers
// only ask for bytes inside the file's size.
func readFull(r io.ReaderAt, b []byte, off int64) (int, error) {
	n, err := r.ReadAt(b, off)
	if n == len(b) {
		return n, nil
	}
	if err == nil || errors.Is(err, io.EOF) {
		err = io.ErrUnexpectedEOF
	}
	return n, fmt.Errorf("media: reading at %d: %w", off, err)
}
