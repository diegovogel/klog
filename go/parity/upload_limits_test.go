package parity

import (
	"bytes"
	"fmt"
	"image"
	"image/png"
	"net/url"
	"testing"
	"time"

	"github.com/diegovogel/klog/parity/harness"
)

// tinyPNG is a valid 1x1 PNG. A PNG needs no optimization job, so storing
// it touches neither Imagick nor FFmpeg.
func tinyPNG(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewGray(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// D32: with max_file_uploads raised to 100, every media[] file part up to
// the 100th reaches StoreMemoryRequest, so 21 files get its 20-file rule
// instead of PHP silently dropping the 21st and storing the other 20. Past
// the 100th part PHP still drops the rest silently, and 100 is still too
// many. The create form shows the rule's message under the media upload
// (the component's @error), beside the form's generic alert.
func TestUploadLimits_MemoryFileCount(t *testing.T) {
	harness.GoFrom(t, 5)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	c, uid := signedIn(t, app)
	photo := tinyPNG(t)
	yesterday := time.Now().UTC().AddDate(0, 0, -1).Format(time.DateOnly)

	submit := func(title string, count int) *harness.Response {
		files := make([]harness.File, count)
		for n := range files {
			files[n] = harness.File{Field: "media[]", Name: fmt.Sprintf("photo-%03d.png", n+1), ContentType: "image/png", Data: photo}
		}
		form := url.Values{"title": {title}, "memory_date": {yesterday}}
		return c.SubmitMultipart("/memories/create", "/memories", form, files)
	}

	for _, count := range []int{21, 101} {
		t.Run(fmt.Sprintf("%d files are refused", count), func(t *testing.T) {
			wantRedirect(t, submit(fmt.Sprintf("Too many (%d)", count), count), "/memories/create")
			page := c.Get("/memories/create")
			wantText(t, page, "There were problems with some of the memory info.")
			wantText(t, page, "You may upload a maximum of 20 files.")
			if got := app.SQL("SELECT count(*) FROM memories"); got != "0" {
				t.Errorf("%s memories stored, want 0", got)
			}
			if got := app.SQL("SELECT count(*) FROM media"); got != "0" {
				t.Errorf("%s media stored, want 0", got)
			}
		})
	}

	t.Run("20 files are stored", func(t *testing.T) {
		wantRedirect(t, submit("Twenty photos", 20), "/")
		rows := app.Rows(fmt.Sprintf("SELECT id FROM memories WHERE title = 'Twenty photos' AND user_id = %d", uid))
		if len(rows) != 1 {
			t.Fatalf("%d memories titled Twenty photos, want 1", len(rows))
		}
		if got := app.SQL(fmt.Sprintf("SELECT count(*) FROM media WHERE mediable_id = %v AND type = 'image'", rows[0]["id"])); got != "20" {
			t.Errorf("%s media stored, want 20", got)
		}
	})
}
