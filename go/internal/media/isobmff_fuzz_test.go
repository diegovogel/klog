package media

import (
	"bytes"
	"encoding/binary"
	"slices"
	"testing"
)

// fileBounds fails the fuzz run on any read outside [0, size).
type fileBounds struct {
	t    *testing.T
	r    *bytes.Reader
	size int64
}

func (b fileBounds) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 || off+int64(len(p)) > b.size {
		b.t.Fatalf("read of %d bytes at %d past the file's %d", len(p), off, b.size)
	}
	return b.r.ReadAt(p, off)
}

// FuzzISOBMFF: the container checks never panic and never read past the
// file, whatever its bytes, and a file they accept has boxes that tile it
// up to a trailer.
func FuzzISOBMFF(f *testing.F) {
	f.Add(heifFile("heic", [2]uint32{64, 48}))
	f.Add(heifFile("avif", [2]uint32{1024, 512}, [2]uint32{512, 512}))
	f.Add(slices.Concat(boxBytes("ftyp", []byte("qt  "), []byte{0, 0, 0, 0}), boxBytes("moov"), boxBytes("mdat", []byte("x"))))
	f.Add(slices.Concat(binary.BigEndian.AppendUint32(nil, 1), []byte("mdat"), binary.BigEndian.AppendUint64(nil, 1<<63)))
	f.Add(probeHEIC) // a grid whose size is in idat
	f.Add(itemHEIF(gridData(100000, 3, true), boxBytes("iinf", []byte{0, 0, 0, 0, 0, 1}, infeBox(2, 1, "grid")),
		ilocBox(1, ilocItem{1, 0, [][2]uint32{{heifMdatData, 12}}})))
	f.Add([]byte("\x1a\x45\xdf\xa3"))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, b []byte) {
		size := int64(len(b))
		r := fileBounds{t: t, r: bytes.NewReader(b), size: size}
		ct, err := sniffContainer(r, size)
		if err != nil {
			t.Fatalf("sniffContainer on a whole file: %v", err)
		}
		_ = ct.heif()
		_ = ct.avif()
		boxesErr := checkBoxes(r, size)
		_, _, _ = largestPicture(r, size)
		_ = checkFaststart(r, size)
		if boxesErr == nil && size > 0 {
			// Every known box checkBoxes walked fits the file.
			for off := int64(0); off+8 <= size; {
				h, err := readBoxHeader(r, off, size)
				if err != nil || !slices.Contains(topLevelBoxes, h.typ) || h.size == 0 {
					break
				}
				if h.size > size-off {
					t.Fatalf("accepted box %q at %d of %d bytes in a file of %d", h.typ, off, h.size, size)
				}
				off += h.size
			}
		}
	})
}
