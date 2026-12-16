package demo

import (
	"testing"

	"github.com/diegovogel/klog/internal/config"
)

func TestPolicy_Off(t *testing.T) {
	p := New(config.Demo{Enabled: false, Email: "demo@example.com", Password: "demo1234", ResetCron: "0 */2 * * *"})
	if p.On() {
		t.Fatal("On")
	}
	if e, pw := p.LoginAccount(); e != "demo@example.com" || pw != "demo1234" {
		t.Fatalf("LoginAccount = %q, %q", e, pw)
	}
	if got := p.MaxUploadSize(524288000); got != 524288000 {
		t.Fatalf("MaxUploadSize = %d", got)
	}
	if !p.ScreenshotsAllowed(true) || p.ScreenshotsAllowed(false) {
		t.Fatal("ScreenshotsAllowed should follow the setting")
	}
	if !p.ContentFetchScheduled() {
		t.Fatal("ContentFetchScheduled")
	}
	if s := p.ResetSchedule(); s != "" {
		t.Fatalf("ResetSchedule = %q", s)
	}
}

func TestPolicy_On(t *testing.T) {
	p := New(config.Demo{Enabled: true, Email: "d@example.com", Password: "secret99", ResetCron: "*/5 * * * *"})
	if !p.On() {
		t.Fatal("not On")
	}
	if e, pw := p.LoginAccount(); e != "d@example.com" || pw != "secret99" {
		t.Fatalf("LoginAccount = %q, %q", e, pw)
	}
	// config/klog.php: 25 MB in demo mode.
	if got := p.MaxUploadSize(524288000); got != 26214400 {
		t.Fatalf("MaxUploadSize = %d", got)
	}
	if p.ScreenshotsAllowed(true) || p.ScreenshotsAllowed(false) {
		t.Fatal("screenshots allowed in demo mode")
	}
	if p.ContentFetchScheduled() {
		t.Fatal("content fetch scheduled in demo mode")
	}
	if s := p.ResetSchedule(); s != "*/5 * * * *" {
		t.Fatalf("ResetSchedule = %q", s)
	}
}

func TestPolicy_ZeroIsOff(t *testing.T) {
	var p Policy
	if p.On() || !p.ContentFetchScheduled() || p.MaxUploadSize(7) != 7 {
		t.Fatal("the zero Policy should be off")
	}
}
