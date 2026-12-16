package secret

import (
	"bytes"
	"regexp"
	"testing"
	"testing/iotest"
)

// TestUUID4_Version: the layout of Str::uuid() (the check mimetypes.php
// runs on every stored file name), every other bit from the reader.
func TestUUID4_Version(t *testing.T) {
	layout := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	seen := map[string]bool{}
	for seed := byte(0); seed < 50; seed++ {
		u, err := UUID4(seeded(seed))
		if err != nil {
			t.Fatal(err)
		}
		if !layout.MatchString(u) {
			t.Fatalf("UUID4 = %q", u)
		}
		if again, _ := UUID4(seeded(seed)); again != u {
			t.Fatalf("seed %d gave %q then %q", seed, u, again)
		}
		seen[u] = true
	}
	if len(seen) != 50 {
		t.Fatalf("%d distinct UUIDs from 50 seeds", len(seen))
	}
	for fill, want := range map[byte]string{
		0x00: "00000000-0000-4000-8000-000000000000",
		0xff: "ffffffff-ffff-4fff-bfff-ffffffffffff",
	} {
		if u, err := UUID4(bytes.NewReader(bytes.Repeat([]byte{fill}, 16))); err != nil || u != want {
			t.Errorf("UUID4 of %#x bytes = %q, %v; want %q", fill, u, err, want)
		}
	}
	if _, err := UUID4(bytes.NewReader(make([]byte, 15))); err == nil {
		t.Error("UUID4 from 15 bytes: want an error")
	}
	if _, err := UUID4(iotest.ErrReader(iotest.ErrTimeout)); err == nil {
		t.Error("UUID4 from a failing reader: want an error")
	}
}
