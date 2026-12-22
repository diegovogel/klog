package clippings

import "time"

// For the tests against a real browser, which live outside the package: they
// use testkit, which imports it.

type Refusal = refusal

type CaptureProxy = captureProxy

var StartProxy = startProxy

// SetNavigationTimeout shortens c's wait for a page.
func SetNavigationTimeout(c *Chrome, d time.Duration) { c.limits.navigation = d }
