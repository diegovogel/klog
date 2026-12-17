package proc

import (
	"runtime"
	"syscall"
)

// sysProcAttr puts the child in its own process group, which Cancel kills
// whole, and asks the kernel to SIGKILL it when its parent goes, so a
// server killed with SIGKILL takes its ffmpeg with it (design Q7; phase 8's
// leftover-process scan covers the rest).
func sysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
}

// lockThread pins the goroutine to its OS thread from start to wait. The
// parent-death signal fires when the thread that started the child exits,
// not the process, and Go ends a thread when a goroutine locked to it
// returns without unlocking: holding the thread for the child's whole run
// keeps any other goroutine from running, and ending, on it.
func lockThread() (unlock func()) {
	runtime.LockOSThread()
	return runtime.UnlockOSThread
}
