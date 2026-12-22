//go:build !klogparity

package app

import "testing"

// The tests that run the server's scheduler skip without it, so only this one
// notices a normal build that starts none.
func TestServe_SchedulerIsOn(t *testing.T) {
	if !schedulerOn {
		t.Error("serve starts no scheduler")
	}
}
