package web_test

import (
	"strings"
	"testing"

	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// Ports of tests/Feature/MemoryCardProcessingTest.php: the feed shows a
// placeholder for media the optimize_media job has not finished, and the
// failure line for one it gave up on.

// feedWithMedia signs in a member, gives a memory one media row and
// returns the feed.
func feedWithMedia(t *testing.T, opts ...testkit.MediaOption) (*testkit.Response, store.Media) {
	t.Helper()
	a := testkit.New(t)
	cl := signedInMember(t, a, "member@example.test")
	m := a.CreateMemory(t)
	media := a.CreateMedia(t, store.MediableMemory, m.ID, opts...)
	return cl.Get("/").Status(200), media
}

func TestMemoryCardProcessing_MemoryCardWithProcessingMedia_ShowsProcessingIndicatorForPendingImages(t *testing.T) {
	res, _ := feedWithMedia(t, testkit.MediaHEIC(), testkit.MediaStatus(store.ProcessingPending))
	res.Contains("Processing image")
}

func TestMemoryCardProcessing_MemoryCardWithProcessingMedia_ShowsProcessingIndicatorForProcessingVideos(t *testing.T) {
	res, _ := feedWithMedia(t, testkit.MediaMOV(), testkit.MediaProcessing())
	res.Contains("Processing video")
}

func TestMemoryCardProcessing_MemoryCardWithProcessingMedia_ShowsFailureIndicatorForFailedImages(t *testing.T) {
	res, _ := feedWithMedia(t, testkit.MediaHEIC(), testkit.MediaFailed())
	res.Contains("Image processing failed")
}

func TestMemoryCardProcessing_MemoryCardWithProcessingMedia_ShowsFailureIndicatorForFailedVideos(t *testing.T) {
	res, _ := feedWithMedia(t, testkit.MediaMOV(), testkit.MediaFailed())
	res.Contains("Video processing failed")
}

func TestMemoryCardProcessing_MemoryCardWithProcessingMedia_RendersNormalImgTagForCompleteImages(t *testing.T) {
	res, m := feedWithMedia(t, testkit.MediaImage(), testkit.MediaStatus(store.ProcessingComplete))
	if strings.Contains(res.Text(), "Processing image") {
		t.Error("the feed shows a processing placeholder")
	}
	res.Contains(`<img src="/media/` + m.Filename + `">`)
}
