//go:build klogparity

package app

// schedulerOn is off in the parity harness's build: its cases write the
// times of the rows they then read, and the tasks, on the real clock, would
// act on some of them between 01:00 and 04:30 UTC. The PHP app under test
// runs no schedule.
const schedulerOn = false
