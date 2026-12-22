package jobs

import "time"

// Unexported names the external tests check.
var (
	IsPermanent            = isPermanent
	ErrStoppedWhileRunning = errStoppedWhileRunning
)

// SetSettleTimeout shortens how long one try at an outcome waits.
func (w *Worker) SetSettleTimeout(d time.Duration) { w.settleTimeout = d }

// SetSettleRetry changes the first wait before an outcome is written again.
func (w *Worker) SetSettleRetry(d time.Duration) { w.settleRetry = d }
