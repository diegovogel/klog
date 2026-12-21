package media_test

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/diegovogel/klog/internal/media"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// FuzzChunkAssembly sends a session's chunks in any order, with
// duplicates, against a declared size that may be off by one (a fake sniff
// takes any bytes). The assembled file is exactly the parts joined in index
// order, or the chunk is refused; a partial or misnamed file is never left
// under media/.
func FuzzChunkAssembly(f *testing.F) {
	f.Add([]byte("hello world, this is a chunked file"), []byte{0, 1, 2}, uint8(3), int8(0))
	f.Add([]byte("abc"), []byte{2, 2, 1, 0, 0}, uint8(3), int8(0))
	f.Add([]byte("abcdef"), []byte{1, 0}, uint8(2), int8(1))
	f.Add([]byte("abcdef"), []byte{1, 0, 1}, uint8(2), int8(-1))
	f.Add([]byte("x"), []byte{0}, uint8(1), int8(0))
	f.Add([]byte(""), []byte{0, 1}, uint8(2), int8(0))
	f.Fuzz(func(t *testing.T, data []byte, order []byte, chunks uint8, delta int8) {
		n := int64(chunks%5) + 1
		if len(order) > 20 {
			order = order[:20]
		}
		if len(data) > 4096 {
			data = data[:4096]
		}
		// Split data into n parts of near-equal size.
		parts := make([][]byte, n)
		for i := range n {
			parts[i] = data[int64(len(data))*i/n : int64(len(data))*(i+1)/n]
		}
		total := int64(len(data)) + int64(delta%2)
		if total < 1 {
			return // init refuses a total under 1
		}
		a := testkit.New(t)
		a.App.Uploads.SetSniff(fakeSniff)
		u := a.CreateUser(t, "fuzz@example.test", store.RoleMember)
		s := a.CreateUploadSession(t, testkit.UploadOpts{UserID: u.ID, OriginalFilename: "f.jpg", MimeType: "image/jpeg", TotalSize: total, TotalChunks: n})

		completed := false
		for _, o := range order {
			i := int64(o) % n
			res, err := chunk(t, a, s, i, parts[i])
			switch {
			case err == nil:
				completed = completed || res.Complete
			case completed && errors.Is(err, media.ErrUploadComplete),
				errors.Is(err, media.ErrChunksExceedSize),
				errors.Is(err, media.ErrUploadComplete), // a size mismatch keeps the set complete
				errors.Is(err, media.ErrSizeMismatch):
			default:
				t.Fatalf("chunk %d: %v", i, err)
			}
		}

		var mediaFiles []string
		for _, name := range files(t, a) {
			if strings.HasPrefix(name, "media/") {
				mediaFiles = append(mediaFiles, name)
			}
		}
		got, ok := a.UploadSession(t, s.ID)
		if !ok {
			t.Fatal("the session row is gone")
		}
		if !completed {
			if len(mediaFiles) != 0 {
				t.Fatalf("files %q without a completed set", mediaFiles)
			}
			return
		}
		if total != int64(len(data)) {
			t.Fatalf("a set of %d bytes completed against a declared %d", len(data), total)
		}
		want := "media/" + got.Path.V
		if len(mediaFiles) != 1 || mediaFiles[0] != want || !strings.HasSuffix(want, ".jpg") {
			t.Fatalf("files %q, want %s", mediaFiles, want)
		}
		b, err := a.App.Data.ReadFile(want)
		if err != nil || !bytes.Equal(b, data) {
			t.Fatal(fmt.Sprintf("assembled %q, want %q (%v)", b, data, err))
		}
		if exists(t, a, "chunks/"+s.ID) {
			t.Error("the chunk folder is left")
		}
	})
}
