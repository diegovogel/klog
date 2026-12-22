package testkit

import (
	"context"
	"testing"
	"time"
)

// Tick sets the clock to at and runs the scheduled tasks due at that minute,
// one after another, before it returns, like `schedule:run`.
func (a *App) Tick(t testing.TB, at time.Time) {
	t.Helper()
	a.clock.Set(at)
	s, err := a.Scheduler()
	if err != nil {
		t.Fatalf("testkit: Tick: %v", err)
	}
	s.RunDue(context.Background(), at)
}
