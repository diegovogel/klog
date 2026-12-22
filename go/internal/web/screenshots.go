package web

import (
	"context"
	"net/http"

	"github.com/diegovogel/klog/internal/clippings"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/validate"
)

// screenshotStatus is ScreenshotSettingsController::status, which the
// settings page polls. installed is whether the last check of the browser
// passed, where PHP looks for its packages.
func (s *Server) screenshotStatus(w http.ResponseWriter, r *Request) error {
	ctx := r.R.Context()
	status, err := s.d.Shots.Status(ctx)
	if err != nil {
		return err
	}
	installed, err := s.d.Shots.Installed(ctx)
	if err != nil {
		return err
	}
	orNull := func(p *string) any {
		if p == nil {
			return nil
		}
		return *p
	}
	return s.json(w, http.StatusOK, jsonObject{
		{"status", jsonObject{
			{"state", status.State}, {"message", orNull(status.Message)}, {"action", orNull(status.Action)},
		}},
		{"installed", installed},
		{"enabled", s.d.Shots.Enabled(ctx)},
	})
}

// updateScreenshots is ScreenshotSettingsController::updateFlag. Switching
// screenshots on while Chromium has not passed its check queues one, where
// PHP queues its package install (planned difference 2).
func (s *Server) updateScreenshots(w http.ResponseWriter, rq *Request) error {
	ctx, f := rq.R.Context(), s.d.Shots
	v, _ := rq.Input.Get("enabled")
	enabled := validate.FilterBool(v)
	ready, err := f.Installed(ctx)
	if err != nil {
		return err
	}
	queued := false
	err = s.d.DB.Write(ctx, func(tx *store.Tx) error {
		tctx := tx.Context()
		if err := f.SetEnabled(tctx, tx, enabled); err != nil {
			return err
		}
		if !enabled || ready {
			return nil
		}
		ok, err := f.Reserve(tctx, tx)
		if err != nil || !ok {
			return err
		}
		queued = true
		return f.QueueCheck(tctx, tx, true)
	})
	if err != nil {
		return err
	}
	switch {
	case queued:
		s.wakeJobs()
		return s.settingsDone(w, rq, "Screenshots enabled. Checking Chromium now.")
	case enabled:
		return s.settingsDone(w, rq, "Screenshots enabled.")
	}
	return s.settingsDone(w, rq, "Screenshots disabled.")
}

// installScreenshots is ScreenshotSettingsController::install: it checks
// Chromium again, also when the last check passed.
func (s *Server) installScreenshots(w http.ResponseWriter, rq *Request) error {
	f := s.d.Shots
	reserved := false
	err := s.d.DB.Write(rq.R.Context(), func(tx *store.Tx) (err error) {
		if reserved, err = f.Reserve(tx.Context(), tx); err != nil || !reserved {
			return err
		}
		return f.QueueCheck(tx.Context(), tx, false)
	})
	if err != nil {
		return err
	}
	if !reserved {
		return s.settingsRefused(w, rq, "screenshots", "A screenshot operation is already in progress.")
	}
	s.wakeJobs()
	return s.settingsDone(w, rq, "Checking Chromium now.")
}

// screenshotsView is what the settings page shows of the feature.
func (s *Server) screenshotsView(ctx context.Context) (ScreenshotsView, error) {
	f := s.d.Shots
	status, err := f.Status(ctx)
	if err != nil {
		return ScreenshotsView{}, err
	}
	ready, err := f.Installed(ctx)
	if err != nil {
		return ScreenshotsView{}, err
	}
	v := ScreenshotsView{
		Enabled: f.Enabled(ctx), Ready: ready,
		InProgress: status.State == clippings.StateQueued || status.State == clippings.StateRunning,
		Failed:     status.State == clippings.StateFailed,
		Stuck:      status.State == clippings.StateStuck,
	}
	v.ShowWarning = v.Enabled && !v.Ready && !v.InProgress
	if status.Message != nil {
		v.Message = *status.Message
	}
	return v, nil
}
