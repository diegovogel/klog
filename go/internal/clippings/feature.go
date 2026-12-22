package clippings

// The screenshot feature's switch and status (ScreenshotFeatureService) and
// the check that the browser works (VerifyScreenshotPipeline). PHP installs
// and removes packages; here the browser is the server's own, so "installed"
// is a last check that passed.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"io/fs"
	"log/slog"
	"strconv"
	"time"

	"github.com/diegovogel/klog/internal/store"
)

const (
	enabledSetting = "screenshots_enabled"
	statusKey      = "screenshots.install.status"
	stuckKey       = statusKey + ".stuck_logged."
	checkKey       = "screenshots.chromium_check"

	statusTTL = time.Hour
	// A queued job older than this, or a running one, reads as stuck
	// (STUCK_QUEUED_AFTER_SECONDS, STUCK_RUNNING_AFTER_SECONDS).
	stuckQueuedAfter  = 300 * time.Second
	stuckRunningAfter = 900 * time.Second
)

// The states of the status, which the settings script reads.
const (
	StateIdle    = "idle"
	StateQueued  = "queued"
	StateRunning = "running"
	StateSuccess = "success"
	StateFailed  = "failed"
	StateStuck   = "stuck"
)

// CheckJobKind is the job that checks the browser. It stands where PHP's
// package install does.
const CheckJobKind = "chromium_check"

// CheckAction is the status's action. The settings script knows PHP's
// "install", which the check stands in for.
const CheckAction = "install"

// stuckMessage stands for PHP's, which names a queue worker Go has not got
// (planned difference 2). The job worker runs inside the server that shows it,
// so the likely cause is a worker busy with a long job.
const stuckMessage = "The check hasn't finished. Klog may still be busy, for example converting media. Reload this page in a few minutes, and if nothing changes, restart klog serve."

// Feature is the screenshot feature's state.
type Feature struct {
	DB  *store.DB
	Now func() time.Time
	Log *slog.Logger
}

// Status is what the settings page shows of the last operation.
type Status struct {
	State   string
	Message *string // nil is PHP's null
	Action  *string
}

// savedStatus is the stored status.
type savedStatus struct {
	State     string  `json:"state"`
	Message   *string `json:"message"`
	Action    *string `json:"action"`
	ChangedAt int64   `json:"state_changed_at"`
}

// Enabled is the admin's switch, on until it is turned off. A read that fails
// is on, as PHP.
func (f *Feature) Enabled(ctx context.Context) bool {
	v, ok, err := store.Setting(ctx, f.DB.Read(), enabledSetting)
	return err != nil || !ok || v == "true" || v == "1"
}

// SetEnabled stores the switch.
func (f *Feature) SetEnabled(ctx context.Context, tx *store.Tx, on bool) error {
	return store.SetSetting(ctx, tx, enabledSetting, store.NewText(strconv.FormatBool(on)), f.Now())
}

func (f *Feature) saved(ctx context.Context, q store.Querier) (savedStatus, bool, error) {
	var s savedStatus
	v, ok, err := store.GetKV(ctx, q, statusKey, f.Now())
	if err != nil || !ok {
		return s, false, err
	}
	// What cannot be read is no status, as a cache entry that is not an array.
	if json.Unmarshal([]byte(v), &s) != nil {
		return savedStatus{}, false, nil
	}
	return s, true, nil
}

func (f *Feature) stuck(s savedStatus) bool {
	age := time.Duration(f.Now().Unix()-s.ChangedAt) * time.Second
	switch s.State {
	case StateQueued:
		return age > stuckQueuedAfter
	case StateRunning:
		return age > stuckRunningAfter
	}
	return false
}

// Status is the current status: idle when there is none, stuck when a job was
// not picked up or did not end. A stuck one is logged once.
func (f *Feature) Status(ctx context.Context) (Status, error) {
	s, ok, err := f.saved(ctx, f.DB.Read())
	if err != nil || !ok {
		return Status{State: StateIdle}, err
	}
	if !f.stuck(s) {
		return Status{State: s.State, Message: s.Message, Action: s.Action}, nil
	}
	if err := f.logStuck(ctx, s); err != nil {
		return Status{}, err
	}
	message := stuckMessage
	return Status{State: StateStuck, Message: &message, Action: s.Action}, nil
}

// logStuck warns once for each stuck status, so the two-second poll does not
// fill the log.
func (f *Feature) logStuck(ctx context.Context, s savedStatus) error {
	key, now := stuckKey+strconv.FormatInt(s.ChangedAt, 10), f.Now()
	if _, logged, err := store.GetKV(ctx, f.DB.Read(), key, now); err != nil || logged {
		return err
	}
	var first bool
	err := f.DB.Write(ctx, func(tx *store.Tx) (err error) {
		first, err = store.AddKV(tx.Context(), tx, key, "1", now.Add(statusTTL), now)
		return err
	})
	if err != nil || !first {
		return err
	}
	var action any
	if s.Action != nil {
		action = *s.Action
	}
	f.Log.Warn("Screenshot toolchain job appears stuck \u2014 queue worker likely not running.",
		"action", action, "previous_state", s.State, "state_changed_at", s.ChangedAt, "age_seconds", now.Unix()-s.ChangedAt)
	return nil
}

// Mark stores the status for an hour.
func (f *Feature) Mark(ctx context.Context, tx *store.Tx, state, message string) error {
	action := CheckAction
	raw, err := json.Marshal(savedStatus{State: state, Message: &message, Action: &action, ChangedAt: f.Now().Unix()})
	if err != nil {
		return err
	}
	return store.PutKV(ctx, tx, statusKey, string(raw), f.Now().Add(statusTTL))
}

// Reserve is tryReserve: it marks an operation queued and reports true, or
// false when one is queued or running and not stuck.
func (f *Feature) Reserve(ctx context.Context, tx *store.Tx) (bool, error) {
	s, ok, err := f.saved(ctx, tx)
	if err != nil {
		return false, err
	}
	if ok && (s.State == StateQueued || s.State == StateRunning) && !f.stuck(s) {
		return false, nil
	}
	return true, f.Mark(ctx, tx, StateQueued, "Waiting for worker\u2026")
}

// QueueCheck queues the browser check. autoEnable marks one that switching
// screenshots on asked for: it does nothing once they are off again.
func (f *Feature) QueueCheck(ctx context.Context, tx *store.Tx, autoEnable bool) error {
	payload := `{"auto_enable":` + strconv.FormatBool(autoEnable) + `}`
	// Two attempts, so a server killed during the check runs it again.
	return store.EnqueueJob(ctx, tx, CheckJobKind, payload, 2, f.Now())
}

// Clear forgets the status.
func (f *Feature) Clear(ctx context.Context, tx *store.Tx) error {
	return store.DeleteKV(ctx, tx, statusKey)
}

// CheckRecord is the result of the last check of the browser.
type CheckRecord struct {
	OK        bool   `json:"ok"`
	CheckedAt int64  `json:"checked_at"`
	Path      string `json:"path"`
	Version   string `json:"version"`
	Message   string `json:"message"` // why it failed
}

// LastCheck returns the stored result.
func (f *Feature) LastCheck(ctx context.Context) (r CheckRecord, ok bool, err error) {
	v, ok, err := store.GetKV(ctx, f.DB.Read(), checkKey, f.Now())
	if err != nil || !ok || json.Unmarshal([]byte(v), &r) != nil {
		return CheckRecord{}, false, err
	}
	return r, true, nil
}

// SaveCheck stores the result; it does not expire.
func (f *Feature) SaveCheck(ctx context.Context, tx *store.Tx, r CheckRecord) error {
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return store.PutKV(ctx, tx, checkKey, string(raw), time.Time{})
}

// Installed stands for PHP's "are the packages there": the last check passed.
func (f *Feature) Installed(ctx context.Context) (bool, error) {
	r, _, err := f.LastCheck(ctx)
	return r.OK, err
}

// ScheduleDue is whether the daily screenshot run should start, demo mode
// aside: the switch is on and the browser works.
func (f *Feature) ScheduleDue(ctx context.Context) (bool, error) {
	if !f.Enabled(ctx) {
		return false, nil
	}
	return f.Installed(ctx)
}

// ErrNoOutput is a check the browser answered with an empty file.
var ErrNoOutput = errors.New("Chromium saved no output. It may have started but produced an empty file.")

// checkPage needs no network.
const checkPage = "data:text/html,%3Chtml%3E%3Cbody%3E%3Ch1%3EKlog%20Screenshot%20Test%3C/h1%3E%3C/body%3E%3C/html%3E"

// Check takes a picture of a small page to see that screenshots work
// (testPipeline). The record is filled in as far as the check got, failed or
// not.
func (s *Screenshotter) Check(ctx context.Context) (r CheckRecord, err error) {
	r.CheckedAt = s.Now().Unix()
	defer func() {
		r.OK = err == nil
		if err != nil {
			r.Message = err.Error()
		}
	}()
	if r.Path, err = s.Browser.Path(); err != nil {
		return r, err
	}
	folder, err := s.newFolder()
	if err != nil {
		return r, err
	}
	defer folder.remove()
	if r.Version, err = s.Browser.Version(ctx, folder.browser); err != nil {
		return r, err
	}
	if _, err := s.shoot(ctx, Shot{URL: checkPage, Dir: folder.browser, Plain: true}, folder.picture); err != nil {
		return r, err
	}
	picture, err := fs.ReadFile(s.Data.FS(), folder.picture)
	if err != nil {
		return r, fmt.Errorf("reading the screenshot: %w", err)
	}
	if len(picture) == 0 {
		return r, ErrNoOutput
	}
	if _, err := png.Decode(bytes.NewReader(picture)); err != nil {
		return r, fmt.Errorf("the screenshot is not a PNG: %w", err)
	}
	return r, nil
}
