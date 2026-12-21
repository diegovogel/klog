package memories_test

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"regexp"
	"strings"
	"testing"

	"github.com/diegovogel/klog/internal/media"
	"github.com/diegovogel/klog/internal/memories"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// Ports of tests/Feature/MediaStorageServiceTest.php's MediaStorageService
// group. PHP calls storeForMemory on a factory memory; Go stores files
// only as part of memories.Create, so each test creates the memory with
// its files and reads the media rows it wrote. The storeScreenshotForClipping
// group waits for clipping captures (phase 8).

// fakeImage is UploadedFile::fake()->image($name): a 10x10 image whose
// encoding follows the name's extension (GD's), and the type finfo sees.
func fakeImage(t *testing.T, name string) (data []byte, detected string) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 10, 10))
	for i := range img.Pix {
		img.Pix[i] = 0xff
	}
	img.Set(0, 0, color.Black)
	var b bytes.Buffer
	var err error
	if strings.HasSuffix(name, ".png") {
		err = png.Encode(&b, img)
	} else {
		err = jpeg.Encode(&b, img, nil)
	}
	if err != nil {
		t.Fatal(err)
	}
	detected, err = media.Sniff(bytes.NewReader(b.Bytes()), int64(b.Len()))
	if err != nil {
		t.Fatal(err)
	}
	return b.Bytes(), detected
}

// imageRef is a spooled fake image with the client type a browser sends
// for it.
func imageRef(t *testing.T, a *testkit.App, name string) memories.FileRef {
	t.Helper()
	data, detected := fakeImage(t, name)
	client := "image/jpeg"
	if strings.HasSuffix(name, ".png") {
		client = "image/png"
	}
	return memories.FileRef{Spooled: spool(t, a, name, data), ClientName: name, ClientType: client, Detected: detected,
		Size: int64(len(data))}
}

// fakeFile is UploadedFile::fake()->create($name, $kilobytes, $mime): a
// file of zeros with the given client and detected types. PHP's fake
// reports getMimeType() as the $mime it was given and its client type from
// the extension, so the resolve tests run those literal inputs and also the
// pair their comments describe (what a browser sends and finfo sees).
func fakeFile(t *testing.T, a *testkit.App, name, client, detected string) memories.FileRef {
	t.Helper()
	data := make([]byte, 500*1024)
	return memories.FileRef{Spooled: spool(t, a, name, data), ClientName: name, ClientType: client, Detected: detected,
		Size: int64(len(data))}
}

// storeForMemory stores files as a memory's media[] and returns the memory
// and its media rows, by order.
func storeForMemory(t *testing.T, a *testkit.App, files ...memories.FileRef) (int64, []store.Media) {
	t.Helper()
	user := a.CreateUser(t, "storer@example.test", store.RoleMember)
	id, err := create(a, context.Background(), memories.CreateInput{UserID: user.ID, MemoryDate: "2026-01-14", Files: files})
	if err != nil {
		t.Fatal(err)
	}
	return id, mediaRows(t, a)
}

var uuidName = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func TestMediaStorageService_MediaStorageService_StoresAFileToTheLocalDisk(t *testing.T) {
	a := testkit.New(t)
	_, rows := storeForMemory(t, a, imageRef(t, a, "photo.jpg"))
	if len(rows) != 1 {
		t.Fatalf("%d media rows", len(rows))
	}
	if !exists(t, a, "media/"+rows[0].Path) {
		t.Errorf("no file at %s", rows[0].Path)
	}
}

func TestMediaStorageService_MediaStorageService_GeneratesAUUIDBasedFilename(t *testing.T) {
	a := testkit.New(t)
	_, rows := storeForMemory(t, a, imageRef(t, a, "photo.jpg"))
	if !uuidName.MatchString(rows[0].Filename) {
		t.Errorf("filename %q", rows[0].Filename)
	}
}

func TestMediaStorageService_MediaStorageService_PreservesTheOriginalFilename(t *testing.T) {
	a := testkit.New(t)
	_, rows := storeForMemory(t, a, imageRef(t, a, "vacation-sunset.jpg"))
	if rows[0].OriginalFilename != "vacation-sunset.jpg" {
		t.Errorf("original_filename %q", rows[0].OriginalFilename)
	}
}

func TestMediaStorageService_MediaStorageService_StoresFilesInTheUploadsYearMonthPath(t *testing.T) {
	a := testkit.New(t)
	_, rows := storeForMemory(t, a, imageRef(t, a, "test.jpg"))
	now := a.Clock().Now()
	if prefix := now.Format("uploads/2006/01/"); !strings.HasPrefix(rows[0].Path, prefix) {
		t.Errorf("path %q, want it under %s", rows[0].Path, prefix)
	}
}

func TestMediaStorageService_MediaStorageService_AssignsOrderBasedOnArrayPosition(t *testing.T) {
	a := testkit.New(t)
	_, rows := storeForMemory(t, a, imageRef(t, a, "a.jpg"), imageRef(t, a, "b.jpg"), imageRef(t, a, "c.jpg"))
	if len(rows) != 3 {
		t.Fatalf("%d media rows", len(rows))
	}
	for i, r := range rows {
		if r.Order != int64(i) || r.OriginalFilename != string(rune('a'+i))+".jpg" {
			t.Errorf("row %d: order %d, original %q", i, r.Order, r.OriginalFilename)
		}
	}
}

func TestMediaStorageService_MediaStorageService_AttachesMediaToTheCorrectMemoryViaMorphRelationship(t *testing.T) {
	a := testkit.New(t)
	other := a.CreateMemory(t)
	id, rows := storeForMemory(t, a, imageRef(t, a, "photo.jpg"))
	if id == other.ID {
		t.Fatal("the new memory reused an id")
	}
	if n := count(t, a.Store.Read(), `SELECT count(*) FROM media WHERE mediable_type = ? AND mediable_id = ?`,
		string(store.MediableMemory), id); n != 1 {
		t.Errorf("%d media of the memory, want 1", n)
	}
	if rows[0].MediableType != store.MediableMemory || rows[0].MediableID != id {
		t.Errorf("mediable %s #%d, want %s #%d", rows[0].MediableType, rows[0].MediableID, store.MediableMemory, id)
	}
}

func TestMediaStorageService_MediaStorageService_DerivesImageTypeFromMIME(t *testing.T) {
	a := testkit.New(t)
	_, rows := storeForMemory(t, a, imageRef(t, a, "photo.png"))
	if rows[0].Type != store.MediaImage || rows[0].MimeType != "image/png" {
		t.Errorf("type %q, mime %q", rows[0].Type, rows[0].MimeType)
	}
}

func TestMediaStorageService_MediaStorageService_ResolvesAudioWebmWhenClientReportsAudioButFinfoDetectsVideoWebm(t *testing.T) {
	for _, types := range [][2]string{{"video/webm", "audio/webm"}, {"audio/webm", "video/webm"}} {
		a := testkit.New(t)
		_, rows := storeForMemory(t, a, fakeFile(t, a, "audio-recording.webm", types[0], types[1]))
		if rows[0].MimeType != "audio/webm" || rows[0].Type != store.MediaAudio {
			t.Errorf("client %q, detected %q: mime %q, type %q", types[0], types[1], rows[0].MimeType, rows[0].Type)
		}
	}
}

func TestMediaStorageService_MediaStorageService_ResolvesAudioMp4WhenClientReportsAudioButFinfoDetectsVideoMp4(t *testing.T) {
	for _, types := range [][2]string{{"application/mp4", "audio/mp4"}, {"audio/mp4", "video/mp4"}} {
		a := testkit.New(t)
		_, rows := storeForMemory(t, a, fakeFile(t, a, "audio-recording.mp4", types[0], types[1]))
		if rows[0].MimeType != "audio/mp4" || rows[0].Type != store.MediaAudio {
			t.Errorf("client %q, detected %q: mime %q, type %q", types[0], types[1], rows[0].MimeType, rows[0].Type)
		}
	}
}

func TestMediaStorageService_MediaStorageService_StoresM4aFilesDetectedAsAudioXM4aAsAudioMp4(t *testing.T) {
	for _, types := range [][2]string{{"audio/mp4", "audio/x-m4a"}, {"audio/x-m4a", "audio/x-m4a"}} {
		a := testkit.New(t)
		_, rows := storeForMemory(t, a, fakeFile(t, a, "Voice memo.m4a", types[0], types[1]))
		if rows[0].MimeType != "audio/mp4" || rows[0].Type != store.MediaAudio {
			t.Errorf("client %q, detected %q: mime %q, type %q", types[0], types[1], rows[0].MimeType, rows[0].Type)
		}
	}
}
