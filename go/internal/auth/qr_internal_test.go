package auth

import (
	"fmt"
	"slices"
	"testing"
)

// The reader in qr_test.go forgives what a scanner forgives. Which mask a
// symbol gets is not among what it checks, so the scoring is checked here,
// against scores counted from the four rules of ISO/IEC 18004 by a separate
// program.
func TestQRPenalty_TheFourRules(t *testing.T) {
	for i, c := range []struct {
		score int
		rows  []string
	}{
		{268, []string{ // all light
			".......",
			".......",
			".......",
			".......",
			".......",
			".......",
			".......",
		}},
		{168, []string{ // all dark
			"#####",
			"#####",
			"#####",
			"#####",
			"#####",
		}},
		{80, []string{ // a finder shape, light on both sides
			".#.#.#.#.#.#.#.",
			"#.#.#.#.#.#.#.#",
			".#.#.#.#.#.#.#.",
			"#.#.#.#.#.#.#.#",
			".#.#.#.#.#.#.#.",
			"#.#.#.#.#.#.#.#",
			".#.#.#.#.#.#.#.",
			"....#.###.#....",
			".#.#.#.#.#.#.#.",
			"#.#.#.#.#.#.#.#",
			".#.#.#.#.#.#.#.",
			"#.#.#.#.#.#.#.#",
			".#.#.#.#.#.#.#.",
			"#.#.#.#.#.#.#.#",
			".#.#.#.#.#.#.#.",
		}},
		{0, []string{ // three light modules on each side
			".#.#.#.#.#.#.#.",
			"#.#.#.#.#.#.#.#",
			".#.#.#.#.#.#.#.",
			"#.#.#.#.#.#.#.#",
			".#.#.#.#.#.#.#.",
			"#.#.#.#.#.#.#.#",
			".#.#.#.#.#.#.#.",
			"#...#.###.#...#",
			".#.#.#.#.#.#.#.",
			"#.#.#.#.#.#.#.#",
			".#.#.#.#.#.#.#.",
			"#.#.#.#.#.#.#.#",
			".#.#.#.#.#.#.#.",
			"#.#.#.#.#.#.#.#",
			".#.#.#.#.#.#.#.",
		}},
		{120, []string{ // a finder shape at the left edge
			".#.#.#.#.#.",
			"#.#.#.#.#.#",
			".#.#.#.#.#.",
			"#.###.#....",
			".#.#.#.#.#.",
			"#.#.#.#.#.#",
			".#.#.#.#.#.",
			"#.#.#.#.#.#",
			".#.#.#.#.#.",
			"#.#.#.#.#.#",
			".#.#.#.#.#.",
		}},
		{120, []string{ // at the right edge, dark on its left
			".#.#.#.#.#.",
			"#.#.#.#.#.#",
			".#.#.#.#.#.",
			".#..#.###.#",
			".#.#.#.#.#.",
			"#.#.#.#.#.#",
			".#.#.#.#.#.",
			"#.#.#.#.#.#",
			".#.#.#.#.#.",
			"#.#.#.#.#.#",
			".#.#.#.#.#.",
		}},
		{3, []string{ // runs of five and four
			".#.#.#.#.#.",
			"#.#.#.#.#.#",
			"#####.#.#.#",
			"#.#.#.#.#.#",
			".#.#.#.#.#.",
			"#.#.#.#.#.#",
			".#.#.#.#.#.",
			"#.#.#.#.#.#",
			"....#.#.#.#",
			"#.#.#.#.#.#",
			".#.#.#.#.#.",
		}},
		{403, []string{ // mostly dark
			"###.#.##.#.##",
			"######.######",
			"#.##..#.###.#",
			"..###########",
			".#####.##.###",
			"####.##..####",
			"###.#.###.#.#",
			"######.##.###",
			"#.###.##.##.#",
			"####.##...###",
			"#####..######",
			".############",
			"#.#######.###",
		}},
		{144, []string{ // four light modules are read from right after the shape
			".#####.#.#.",
			"...###....#",
			"#.#.#....##",
			"#.###.#...#",
			"##..#......",
			".##.#.#..##",
			".#.#.#####.",
			".######.#..",
			".#.#...##.#",
			".####.#.#.#",
			".#.#.###.##",
		}},
		{115, []string{ // the balance counts dark modules twenty times
			"......#..",
			"#...##.##",
			".##...#..",
			"....###..",
			"..#..###.",
			"#.....##.",
			"..#..###.",
			".....#...",
			"........#",
		}},
		{25, []string{ // a balance just past a step is rounded up
			".#.....",
			".###.#.",
			".##....",
			"##.###.",
			"..#.###",
			".###..#",
			"#.....#",
		}},
	} {
		m := qrGrid(len(c.rows))
		for y, row := range c.rows {
			for x := range row {
				m[y][x] = row[x] == '#'
			}
		}
		if got := qrPenalty(m); got != c.score {
			t.Errorf("case %d: score %d, want %d", i, got, c.score)
		}
	}
}

// QRMatrix takes the mask with the lowest score, the first of equals, and
// each of the eight is that for some text.
func TestQRMatrix_TakesTheBestMask(t *testing.T) {
	chosen := map[int]bool{}
	for i := 0; len(chosen) < 8; i++ {
		if i == 500 {
			t.Fatalf("only the masks %v were ever best", chosen)
		}
		text := fmt.Sprintf("klog %d", i)
		got, err := QRMatrix(text)
		if err != nil {
			t.Fatal(err)
		}
		v := (len(got) - 17) / 4
		base := qrPatterns(v)
		base.place(qrInterleave(qrData([]byte(text), v), v))
		var scores []int
		for mask := range 8 {
			scores = append(scores, qrPenalty(base.masked(v, mask)))
		}
		best := slices.Index(scores, slices.Min(scores))
		chosen[best] = true
		if !slices.EqualFunc(got, base.masked(v, best), slices.Equal) {
			t.Fatalf("%q: not mask %d, scores %v", text, best, scores)
		}
	}
}

// What follows the text is the standard's too: up to four zero bits, zeros
// to a whole byte, then 236 and 17 in turn to the version's size.
func TestQRData_Padding(t *testing.T) {
	// Version 1 holds 19 data codewords: mode 4, count 1, "a" 0x61.
	want := []byte{0x40, 0x16, 0x10}
	for i := range 16 {
		want = append(want, []byte{236, 17}[i%2])
	}
	if got := qrData([]byte("a"), 1); !slices.Equal(got, want) {
		t.Errorf("padding of one byte: % x", got)
	}
	// 17 bytes leave four bits, the terminator and nothing else; 16 leave a
	// terminator and one pad.
	if got := qrData(make([]byte, 17), 1); len(got) != 19 || got[18] != 0 {
		t.Errorf("a full version 1: % x", got)
	}
	if got := qrData(make([]byte, 16), 1); len(got) != 19 || got[18] != 236 {
		t.Errorf("one short of full: % x", got)
	}
}

// QRWithMask is QRMatrix's symbol of a version under a chosen mask.
func QRWithMask(text string, v, mask int) [][]bool {
	base := qrPatterns(v)
	base.place(qrInterleave(qrData([]byte(text), v), v))
	return base.masked(v, mask)
}
