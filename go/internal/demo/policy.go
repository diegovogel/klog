// Package demo is the one place that knows whether demo mode is on
// (architecture 15). Every demo behavior asks a Policy, built from config.
package demo

import "github.com/diegovogel/klog/internal/config"

// Policy is config/klog.php's demo keys and what the app derives from them.
type Policy struct {
	on        bool
	email     string
	password  string
	resetCron string
}

// New builds the policy from the demo settings.
func New(c config.Demo) Policy {
	return Policy{on: c.Enabled, email: c.Email, password: c.Password, resetCron: c.ResetCron}
}

// On is config('klog.is_demo').
func (p Policy) On() bool { return p.on }

// LoginAccount is the shared demo account, config('klog.demo_email') and
// config('klog.demo_password'). Like those keys it has a value whether or
// not demo mode is on; callers ask On first (LoginController,
// DemoLoginController).
func (p Policy) LoginAccount() (email, password string) { return p.email, p.password }

// demoMaxUploadSize is config/klog.php's demo default for max_file_size:
// 25 MB, so one upload stays within the demo-chunks limiter.
const demoMaxUploadSize = 25 * 1024 * 1024

// MaxUploadSize is the upload cap to use when KLOG_UPLOAD_MAX_FILE_SIZE is
// unset: normal, or 25 MB in demo mode (config/klog.php). A set value wins
// in demo mode too, so the caller (app) asks only when it is unset.
func (p Policy) MaxUploadSize(normal int64) int64 {
	if p.on {
		return demoMaxUploadSize
	}
	return normal
}

// ScreenshotsAllowed is whether screenshots may run given the admin's
// setting: never in demo mode (routes/console.php's `! is_demo` condition
// on clippings:screenshot).
func (p Policy) ScreenshotsAllowed(setting bool) bool { return setting && !p.on }

// ContentFetchScheduled is whether clippings:fetch-content is scheduled:
// routes/console.php skips it in demo mode, where visitors save arbitrary
// URLs.
func (p Policy) ContentFetchScheduled() bool { return !p.on }

// ResetSchedule is the cron expression of the demo reset
// (config('klog.demo_reset_cron')), or "" when demo mode is off and the
// reset is not scheduled (routes/console.php).
func (p Policy) ResetSchedule() string {
	if !p.on {
		return ""
	}
	return p.resetCron
}

// The demo limiters of AppServiceProvider::configureDemoRateLimiters, keyed
// by client IP, active only in demo mode (Limit::none() otherwise).
const (
	WritesPerMinute = 30  // demo-writes
	ChunksPerMinute = 300 // demo-chunks
)

// BlockedMessage is the flash `error` BlockInDemo sends back with.
const BlockedMessage = "This action is disabled in the demo."
