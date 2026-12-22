package web_test

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/clippings"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
	"github.com/diegovogel/klog/internal/web"
)

const (
	screenshotsPath = "/settings/screenshots"
	installPath     = "/settings/screenshots/install"
	busy            = "A screenshot operation is already in progress."
)

func screenshotsWrite(t *testing.T, a *testkit.App, fn func(ctx context.Context, f *clippings.Feature, tx *store.Tx) error) {
	t.Helper()
	err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
		return fn(tx.Context(), a.Screenshots(), tx)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func mark(t *testing.T, a *testkit.App, state, message string) {
	t.Helper()
	screenshotsWrite(t, a, func(ctx context.Context, f *clippings.Feature, tx *store.Tx) error {
		return f.Mark(ctx, tx, state, message)
	})
}

func checked(t *testing.T, a *testkit.App, ok bool) {
	t.Helper()
	screenshotsWrite(t, a, func(ctx context.Context, f *clippings.Feature, tx *store.Tx) error {
		return f.SaveCheck(ctx, tx, clippings.CheckRecord{OK: ok})
	})
}

// checkJobs are the queued checks' payloads, oldest first.
func checkJobs(t *testing.T, a *testkit.App) []string {
	t.Helper()
	rows, err := a.Store.Read().QueryContext(context.Background(),
		"SELECT payload FROM jobs WHERE kind = ? ORDER BY id", clippings.CheckJobKind)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			t.Fatal(err)
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func toggle(cl *testkit.Client, enabled string) *testkit.Response {
	return cl.Patch(screenshotsPath, url.Values{"enabled": {enabled}})
}

func TestScreenshotConcurrency_RefusesToEnqueueASecondInstallWhileOneIsAlreadyInProgress(t *testing.T) {
	a := testkit.New(t)
	_, cl := adminClient(t, a)
	cl.Post(installPath, nil).RedirectsTo(settingsPage).SessionHasNoErrors("default")
	if n := len(checkJobs(t, a)); n != 1 {
		t.Fatalf("%d jobs", n)
	}
	cl.Post(installPath, nil).RedirectsTo(settingsPage)
	if n := len(checkJobs(t, a)); n != 1 {
		t.Errorf("%d jobs after the second click", n)
	}
	if got := pageError(cl, "default", "screenshots"); got != busy {
		t.Errorf("error %q", got)
	}
}

func TestScreenshotConcurrency_AllowsANewInstallOnceThePriorOperationFinishes(t *testing.T) {
	a := testkit.New(t)
	_, cl := adminClient(t, a)
	cl.Post(installPath, nil).RedirectsTo(settingsPage)
	mark(t, a, clippings.StateSuccess, "done")
	screenshotsWrite(t, a, func(ctx context.Context, f *clippings.Feature, tx *store.Tx) error { return f.Clear(ctx, tx) })
	cl.Post(installPath, nil).RedirectsTo(settingsPage).SessionHasNoErrors("default")
	if n := len(checkJobs(t, a)); n != 2 {
		t.Errorf("%d jobs", n)
	}
}

func TestScreenshotSettings_FlagToggle_TogglesTheScreenshotsEnabledFlag(t *testing.T) {
	a := testkit.New(t)
	_, cl := adminClient(t, a)
	for value, want := range map[string]string{"0": "false", "1": "true"} {
		toggle(cl, value).RedirectsTo(settingsPage)
		if got, _ := setting(t, a, "screenshots_enabled"); got != want {
			t.Errorf("%s stored %q", value, got)
		}
	}
}

func TestScreenshotSettings_FlagToggle_ForbidsNonAdmins(t *testing.T) {
	a := testkit.New(t)
	_, cl := settingsClient(t, a)
	toggle(cl, "1").Status(403)
	cl.Post(installPath, nil).Status(403)
	if _, ok := setting(t, a, "screenshots_enabled"); ok || len(checkJobs(t, a)) != 0 {
		t.Error("a member changed the feature")
	}
}

// Go checks its browser where PHP installs packages (planned difference 2).
func TestScreenshotSettings_FlagToggle_AutoInstallsTheToolchainWhenEnablingOnASystemWithoutIt(t *testing.T) {
	a := testkit.New(t)
	_, cl := adminClient(t, a)
	toggle(cl, "1").RedirectsTo(settingsPage)
	if got := flashed(t, cl, "success"); got != "Screenshots enabled. Checking Chromium now." {
		t.Errorf("success %q", got)
	}
	if got, _ := setting(t, a, "screenshots_enabled"); got != "true" {
		t.Errorf("stored %q", got)
	}
	if got := checkJobs(t, a); len(got) != 1 || got[0] != `{"auto_enable":true}` {
		t.Errorf("jobs %q", got)
	}
}

func toggledWithoutACheck(t *testing.T, value, success string, before func(a *testkit.App)) {
	t.Helper()
	a := testkit.New(t)
	_, cl := adminClient(t, a)
	before(a)
	toggle(cl, value).RedirectsTo(settingsPage)
	if got := flashed(t, cl, "success"); got != success {
		t.Errorf("success %q", got)
	}
	if got := checkJobs(t, a); len(got) != 0 {
		t.Errorf("jobs %q", got)
	}
}

func TestScreenshotSettings_FlagToggle_DoesNotAutoInstallWhenTheToolchainIsAlreadyInstalled(t *testing.T) {
	toggledWithoutACheck(t, "1", "Screenshots enabled.", func(a *testkit.App) { checked(t, a, true) })
}

func TestScreenshotSettings_FlagToggle_DoesNotAutoInstallWhenDisabling(t *testing.T) {
	toggledWithoutACheck(t, "0", "Screenshots disabled.", func(*testkit.App) {})
}

func TestScreenshotSettings_FlagToggle_SkipsAutoInstallWhenAnotherOperationIsAlreadyInProgress(t *testing.T) {
	toggledWithoutACheck(t, "1", "Screenshots enabled.", func(a *testkit.App) { mark(t, a, clippings.StateQueued, "x") })
}

func TestScreenshotSettings_InstallUninstallDispatch_QueuesAnInstallJobAndMarksStatus(t *testing.T) {
	a := testkit.New(t)
	_, cl := adminClient(t, a)
	cl.Post(installPath, nil).RedirectsTo(settingsPage)
	if got := checkJobs(t, a); len(got) != 1 || got[0] != `{"auto_enable":false}` {
		t.Errorf("jobs %q", got)
	}
	s, err := a.Screenshots().Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if s.State != clippings.StateQueued || s.Action == nil || *s.Action != "install" {
		t.Errorf("status %+v", s)
	}
}

func TestScreenshotStuckQueued_RendersTheStuckAlertOnTheSettingsPageWhenAnOperationIsStuck(t *testing.T) {
	a := testkit.New(t)
	_, cl := adminClient(t, a)
	mark(t, a, clippings.StateQueued, "Waiting for worker\u2026")
	a.Clock().Advance(301 * time.Second)
	page := cl.Get(settingsPage).Status(200).Contains("Chromium check stuck.").Contains("Klog may still be busy, for example converting media.").Text()
	if strings.Contains(page, "Waiting for worker") {
		t.Error("the queued message is still on the page")
	}
}

func TestScreenshotsErrorRendering_RendersAScreenshotsErrorOnTheSettingsPageWhenReservationIsRejected(t *testing.T) {
	a := testkit.New(t)
	_, cl := adminClient(t, a)
	mark(t, a, clippings.StateQueued, "Waiting for worker\u2026")
	cl.Post(installPath, nil).RedirectsTo(settingsPage)
	cl.Get(settingsPage).Status(200).Contains("A screenshot operation is already in progress")
}

// screenshotsSectionOf is the section on an admin's settings page.
func screenshotsSectionOf(t *testing.T, cl *testkit.Client) string {
	t.Helper()
	got := screenshotsSection.FindString(cl.Get(settingsPage).Status(200).Text())
	if got == "" {
		t.Fatal("no screenshots section")
	}
	return strings.Join(strings.Fields(got), " ")
}

func TestSettings_ScreenshotsSection(t *testing.T) {
	const (
		ready   = "Chromium ready </span>"
		notYet  = "Chromium not ready </span>"
		on      = "Enabled </span>"
		off     = "Disabled </span>"
		warning = "Screenshots are enabled but Chromium has not passed its check. Run the check below."
		failed  = "<strong>Last check failed.</strong>"
		stuck   = "<strong>Chromium check stuck.</strong> <p>The check hasn&#39;t finished. Klog may still be busy, for example converting media. Reload this page in a few minutes, and if nothing changes, restart klog serve.</p>"
		working = "data-screenshot-status"
		script  = "<script>"
	)
	for _, c := range []struct {
		name   string
		set    func(t *testing.T, a *testkit.App)
		shows  []string
		hidden []string
	}{
		{"never checked", func(*testing.T, *testkit.App) {},
			[]string{notYet, on, warning, "Disable </button>", "Check Chromium"}, []string{failed, stuck, working, script}},
		{"checked and on", func(t *testing.T, a *testkit.App) { checked(t, a, true) },
			[]string{ready, on, "Disable </button>", `name="enabled" value="0"`}, []string{warning, failed, stuck, working, script}},
		{"switched off", func(t *testing.T, a *testkit.App) {
			screenshotsWrite(t, a, func(ctx context.Context, f *clippings.Feature, tx *store.Tx) error {
				return f.SetEnabled(ctx, tx, false)
			})
		}, []string{notYet, off, "Enable </button>", `name="enabled" value="1"`}, []string{warning, failed, stuck, working, script}},
		{"queued", func(t *testing.T, a *testkit.App) { mark(t, a, clippings.StateQueued, "Waiting for worker\u2026") },
			[]string{"<strong>Working\u2026</strong> Waiting for worker\u2026", working, script}, []string{warning, failed, stuck}},
		{"running", func(t *testing.T, a *testkit.App) { mark(t, a, clippings.StateRunning, "Checking the browser") },
			[]string{"<strong>Working\u2026</strong> Checking the browser", working, script}, []string{warning, failed, stuck}},
		{"failed", func(t *testing.T, a *testkit.App) { mark(t, a, clippings.StateFailed, "no <browser>") },
			[]string{failed, "no &lt;browser&gt;</pre>", warning}, []string{stuck, working, script}},
		{"stuck", func(t *testing.T, a *testkit.App) {
			mark(t, a, clippings.StateRunning, "Checking the browser")
			a.Clock().Advance(901 * time.Second)
		}, []string{stuck, warning}, []string{failed, working, script}},
		{"done", func(t *testing.T, a *testkit.App) {
			checked(t, a, true)
			mark(t, a, clippings.StateSuccess, "Chromium works.")
		}, []string{ready}, []string{warning, failed, stuck, working, script, "Chromium works."}},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := testkit.New(t)
			_, cl := adminClient(t, a)
			c.set(t, a)
			got := screenshotsSectionOf(t, cl)
			for _, want := range c.shows {
				if !strings.Contains(got, want) {
					t.Errorf("lacks %q", want)
				}
			}
			for _, not := range c.hidden {
				if strings.Contains(got, not) {
					t.Errorf("shows %q", not)
				}
			}
		})
	}
}

// The button queues a check which the worker runs, and the poll reports it.
func TestSettings_ScreenshotCheckRunsFromTheButton(t *testing.T) {
	a := testkit.New(t, testkit.WithBrowser(testkit.NewBrowser()))
	_, cl := adminClient(t, a)
	if err := a.StartScreenshots(context.Background()); err != nil {
		t.Fatal(err)
	}
	a.DrainJobs(t)
	cl.Post(installPath, nil).RedirectsTo(settingsPage)
	if got := flashed(t, cl, "success"); got != "Checking Chromium now." {
		t.Errorf("success %q", got)
	}
	if n := a.DrainJobs(t); n != 1 {
		t.Fatalf("%d jobs ran", n)
	}
	var got struct {
		Status struct{ State, Message string }
	}
	if err := json.Unmarshal(cl.Get("/settings/screenshots/status").Status(200).Body, &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.State != clippings.StateSuccess || got.Status.Message != "Chromium works." {
		t.Errorf("status %+v", got.Status)
	}
	if s := screenshotsSectionOf(t, cl); !strings.Contains(s, "Chromium ready </span>") {
		t.Error("the page does not show a ready browser")
	}
}

// The button's job is picked up at once, not at the worker's next poll.
func TestSettings_CheckChromiumWakesTheWorker(t *testing.T) {
	a := testkit.New(t)
	deps := a.Deps(t)
	woken := 0
	deps.JobsWake = func() { woken++ }
	srv, err := web.New(deps)
	if err != nil {
		t.Fatal(err)
	}
	cl := testkit.NewClient(t, a, srv)
	cl.ActingAs(a.CreateUser(t, "ada@example.test", store.RoleAdmin))
	cl.Post(installPath, nil).RedirectsTo(settingsPage)
	if woken != 1 {
		t.Errorf("woken %d times", woken)
	}
}

func TestScreenshotSettings_StatusPoll_DoesNotReloadThePageWhileRecoveryCodesAreShown(t *testing.T) {
	a := testkit.New(t)
	_, cl := adminClient(t, a)
	mark(t, a, clippings.StateRunning, "Checking")
	cl.Get(settingsPage).Status(200).Contains("window.location.reload")

	cl.Post(enablePath, url.Values{"method": {"email"}, "password": {"password"}}).RedirectsTo(settingsPage)
	page := cl.Get(settingsPage).Status(200).Contains("reload this page to see the result")
	body := page.Text()
	if len(shownCodes(t, a, body)) == 0 {
		t.Fatal("no codes on the page")
	}
	if strings.Contains(body, "window.location.reload") {
		t.Error("the page would reload and drop the codes")
	}
}
