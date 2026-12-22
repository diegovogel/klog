package web_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/clippings"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// GET /settings/screenshots/status (ScreenshotSettingsController::status)
// and the memory card's screenshot.

func screenshotStatus(t *testing.T, a *testkit.App) string {
	t.Helper()
	admin := a.CreateUser(t, "admin@example.test", store.RoleAdmin)
	return a.Client(t).ActingAs(admin).Get("/settings/screenshots/status", "Accept", "application/json").
		Status(200).Text()
}

func writeStore(t *testing.T, a *testkit.App, fn func(ctx context.Context, tx *store.Tx) error) {
	t.Helper()
	if err := a.Store.Write(context.Background(), func(tx *store.Tx) error { return fn(tx.Context(), tx) }); err != nil {
		t.Fatal(err)
	}
}

func TestScreenshotSettings_InstallUninstallDispatch_ExposesStatusAsJSON(t *testing.T) {
	a := testkit.New(t)
	writeStore(t, a, func(ctx context.Context, tx *store.Tx) error {
		return a.Screenshots().Mark(ctx, tx, clippings.StateRunning, "Working\u2026")
	})
	want := `{"status":{"state":"running","message":"Working\u2026","action":"install"},"installed":false,"enabled":true}`
	if got := screenshotStatus(t, a); got != want {
		t.Errorf("%s, want %s", got, want)
	}
}

// No operation yet, a passed check and the switch off.
func TestScreenshotStatus_Idle(t *testing.T) {
	a := testkit.New(t)
	writeStore(t, a, func(ctx context.Context, tx *store.Tx) error {
		if err := a.Screenshots().SetEnabled(ctx, tx, false); err != nil {
			return err
		}
		return a.Screenshots().SaveCheck(ctx, tx, clippings.CheckRecord{OK: true})
	})
	want := `{"status":{"state":"idle","message":null,"action":null},"installed":true,"enabled":false}`
	if got := screenshotStatus(t, a); got != want {
		t.Errorf("%s, want %s", got, want)
	}
}

// Go never stores PHP's "uninstall" action, so the test stores it itself: the
// endpoint passes on whichever action is stuck.
func TestScreenshotStuckQueued_ExposesStuckStateThroughTheStatusJSONEndpoint(t *testing.T) {
	a := testkit.New(t)
	now := a.Clock().Now()
	saved := fmt.Sprintf(`{"state":"queued","message":"Waiting for worker","action":"uninstall","state_changed_at":%d}`,
		now.Unix()-301)
	writeStore(t, a, func(ctx context.Context, tx *store.Tx) error {
		return store.PutKV(ctx, tx, "screenshots.install.status", saved, now.Add(time.Hour))
	})
	want := `{"status":{"state":"stuck","message":"The check hasn't finished. Klog may still be busy, for example converting media. Reload this page in a few minutes, and if nothing changes, restart klog serve.","action":"uninstall"},"installed":false,"enabled":true}`
	if got := screenshotStatus(t, a); got != want {
		t.Errorf("%s, want %s", got, want)
	}
}

func TestMemoryCardScreenshot_RendersAScreenshotAsAClickableThumbnailThatOpensADialog(t *testing.T) {
	a := testkit.New(t)
	cl := signedInMember(t, a, "member@example.test")
	c := a.CreateClipping(t, a.CreateMemory(t).ID, "http://example.com/")
	m := a.CreateMedia(t, store.MediableWebClipping, c.ID)

	cl.Get("/").Status(200).
		Contains("memory-card__clipping-screenshot-btn").
		Contains("memory-card__clipping-thumbnail").
		Contains("clipping-screenshot-dialog").
		Contains(`"/media/` + m.Filename + `"`)
}

func TestMemoryCardScreenshot_DoesNotRenderScreenshotMarkupWhenClippingHasNoScreenshot(t *testing.T) {
	a := testkit.New(t)
	cl := signedInMember(t, a, "member@example.test")
	a.CreateClipping(t, a.CreateMemory(t).ID, "http://example.com/")

	body := cl.Get("/").Status(200).Text()
	for _, markup := range []string{"memory-card__clipping-screenshot-btn", "clipping-screenshot-dialog"} {
		if strings.Contains(body, markup) {
			t.Errorf("the feed holds %s", markup)
		}
	}
}
