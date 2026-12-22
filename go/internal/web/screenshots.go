package web

import "net/http"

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
