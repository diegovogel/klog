package clippings_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/clippings"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// The screenshot feature's status (ScreenshotFeatureService). PHP reserves
// for an install or an uninstall; Go has one operation, the browser check.

type feature struct {
	*clippings.Feature
	app *testkit.App
}

func newFeature(t *testing.T) *feature {
	t.Helper()
	a := testkit.New(t)
	return &feature{Feature: a.Screenshots(), app: a}
}

func (f *feature) write(t *testing.T, fn func(tx *store.Tx) error) {
	t.Helper()
	if err := f.app.Store.Write(context.Background(), fn); err != nil {
		t.Fatal(err)
	}
}

func (f *feature) reserve(t *testing.T) (ok bool) {
	t.Helper()
	f.write(t, func(tx *store.Tx) (err error) {
		ok, err = f.Reserve(tx.Context(), tx)
		return err
	})
	return ok
}

func (f *feature) mark(t *testing.T, state, message string) {
	t.Helper()
	f.write(t, func(tx *store.Tx) error { return f.Mark(tx.Context(), tx, state, message) })
}

func (f *feature) status(t *testing.T) (state, message, action string) {
	t.Helper()
	s, err := f.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if s.Message != nil {
		message = *s.Message
	}
	if s.Action != nil {
		action = *s.Action
	}
	return s.State, message, action
}

// later moves the clock, which is what ages a status.
func (f *feature) later(d time.Duration) { f.app.Clock().Advance(d) }

func TestInstallPreservesAdminFlag_AFreshInstallStillEndsUpEffectivelyEnabledViaIsEnabledDefault(t *testing.T) {
	f := newFeature(t)
	if !f.Enabled(context.Background()) {
		t.Error("off with no stored value")
	}
	for _, on := range []bool{false, true} {
		f.write(t, func(tx *store.Tx) error { return f.SetEnabled(tx.Context(), tx, on) })
		if got := f.Enabled(context.Background()); got != on {
			t.Errorf("enabled %v after setting %v", got, on)
		}
	}
}

func TestScreenshotReserveAfterCompletion_LetsANewOperationStartAfterThePreviousOneFinishedSuccessfully(t *testing.T) {
	f := newFeature(t)
	if !f.reserve(t) {
		t.Fatal("not reserved")
	}
	f.mark(t, clippings.StateSuccess, "done")
	if !f.reserve(t) {
		t.Error("not reserved after a success")
	}
}

func TestScreenshotReserveAfterCompletion_LetsANewOperationStartAfterThePreviousOneFailed(t *testing.T) {
	f := newFeature(t)
	if !f.reserve(t) {
		t.Fatal("not reserved")
	}
	f.mark(t, clippings.StateFailed, "oops")
	if !f.reserve(t) {
		t.Error("not reserved after a failure")
	}
}

func TestScreenshotReserveAfterCompletion_StillRejectsAReservationWhileAJobIsQueuedOrRunning(t *testing.T) {
	f := newFeature(t)
	if !f.reserve(t) || f.reserve(t) {
		t.Fatal("a queued operation did not hold the slot")
	}
	f.mark(t, clippings.StateRunning, "working\u2026")
	if f.reserve(t) {
		t.Error("a running operation did not hold the slot")
	}
}

func TestScreenshotReserveAtomicity_ExclusivelyReservesOnlyOneOfTwoSimultaneousReservationAttempts(t *testing.T) {
	f := newFeature(t)
	results := make(chan bool)
	for range 8 {
		go func() {
			var ok bool
			err := f.app.Store.Write(context.Background(), func(tx *store.Tx) (err error) {
				ok, err = f.Reserve(tx.Context(), tx)
				return err
			})
			if err != nil {
				t.Error(err)
			}
			results <- ok
		}()
	}
	reserved := 0
	for range 8 {
		if <-results {
			reserved++
		}
	}
	if reserved != 1 {
		t.Errorf("%d reservations succeeded", reserved)
	}
}

func TestScreenshotStuckQueued_AllowsReReservationWhenThePriorReservationIsStuckInQueuedState(t *testing.T) {
	f := newFeature(t)
	if !f.reserve(t) || f.reserve(t) {
		t.Fatal("not held")
	}
	f.later(300 * time.Second)
	if f.reserve(t) {
		t.Error("stuck at the threshold itself")
	}
	f.later(time.Second)
	if !f.reserve(t) {
		t.Error("a stuck reservation held the slot")
	}
}

func TestScreenshotStuckQueued_DoesNOTAllowReReservationWhileAWorkerIsActivelyRunningWithinTheThreshold(t *testing.T) {
	f := newFeature(t)
	if !f.reserve(t) {
		t.Fatal("not reserved")
	}
	f.mark(t, clippings.StateRunning, "working\u2026")
	f.later((900 - 60) * time.Second)
	if f.reserve(t) {
		t.Error("a running operation lost the slot")
	}
}

func TestScreenshotStuckQueued_AllowsReReservationWhenRunningHasBeenStuckLongerThanTheWorkerTimeout(t *testing.T) {
	f := newFeature(t)
	if !f.reserve(t) {
		t.Fatal("not reserved")
	}
	f.mark(t, clippings.StateRunning, "working\u2026")
	f.later(901 * time.Second)
	if !f.reserve(t) {
		t.Error("a stuck run held the slot")
	}
}

func TestScreenshotStuckQueued_ReportsStuckViaStatusWhenQueuedPastTheThreshold(t *testing.T) {
	f := newFeature(t)
	if state, message, action := f.status(t); state != "idle" || message != "" || action != "" {
		t.Errorf("%q %q %q with no status", state, message, action)
	}
	if !f.reserve(t) {
		t.Fatal("not reserved")
	}
	if state, message, _ := f.status(t); state != "queued" || message != "Waiting for worker\u2026" {
		t.Errorf("state %q, message %q", state, message)
	}
	f.later(301 * time.Second)
	// PHP's message names its queue worker (planned difference 2).
	state, message, action := f.status(t)
	if state != "stuck" || action != "install" || !strings.Contains(message, "klog serve") {
		t.Errorf("%q %q %q", state, message, action)
	}
}

func TestScreenshotStuckQueued_ReportsStuckViaStatusWhenRunningPastTheWorkerTimeout(t *testing.T) {
	f := newFeature(t)
	f.mark(t, clippings.StateRunning, "working\u2026")
	f.later(901 * time.Second)
	if state, _, action := f.status(t); state != "stuck" || action != "install" {
		t.Errorf("state %q, action %q", state, action)
	}
}

func TestScreenshotStuckQueued_LogsAWarningOncePerStuckEventIgnoringRepeatStatusPolls(t *testing.T) {
	f := newFeature(t)
	f.mark(t, clippings.StateQueued, "Waiting for worker\u2026")
	f.later(301 * time.Second)
	for range 3 {
		f.status(t)
	}
	const warning = `Screenshot toolchain job appears stuck \u2014 queue worker likely not running.`
	logs := strings.ReplaceAll(f.app.Logs(), "\u2014", `\u2014`)
	if n := strings.Count(logs, warning); n != 1 {
		t.Fatalf("%d warnings:\n%s", n, logs)
	}
	for _, want := range []string{`"level":"WARN"`, `"action":"install"`, `"previous_state":"queued"`, `"age_seconds":301`} {
		if !strings.Contains(logs, want) {
			t.Errorf("log lacks %s:\n%s", want, logs)
		}
	}
}

// A check that passed is kept, and only it counts as installed.
func TestFeature_Installed(t *testing.T) {
	f := newFeature(t)
	for _, c := range []struct {
		record clippings.CheckRecord
		want   bool
	}{{clippings.CheckRecord{Message: "no browser"}, false}, {clippings.CheckRecord{OK: true}, true}} {
		f.write(t, func(tx *store.Tx) error { return f.SaveCheck(tx.Context(), tx, c.record) })
		// Kept for good.
		f.later(365 * 24 * time.Hour)
		if got, err := f.Installed(context.Background()); err != nil || got != c.want {
			t.Errorf("installed %v, %v after %+v", got, err, c.record)
		}
	}
}

// The settings the PHP app wrote hold "1" for on, and a status is kept for an
// hour.
func TestFeature_StoredValues(t *testing.T) {
	f := newFeature(t)
	f.write(t, func(tx *store.Tx) error {
		return store.SetSetting(tx.Context(), tx, "screenshots_enabled", store.NewText("1"), f.app.Clock().Now())
	})
	if !f.Enabled(context.Background()) {
		t.Error(`"1" reads as off`)
	}
	f.mark(t, clippings.StateSuccess, "done")
	f.later(59 * time.Minute)
	if state, _, _ := f.status(t); state != clippings.StateSuccess {
		t.Errorf("state %q within the hour", state)
	}
	f.later(2 * time.Minute)
	if state, _, _ := f.status(t); state != clippings.StateIdle {
		t.Errorf("state %q after the hour", state)
	}
}
