//go:build unix && !linux

package proc

import "syscall"

// sysProcAttr puts the child in its own process group, which Cancel kills
// whole.
func sysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}

// lockThread is a no-op where there is no parent-death signal.
func lockThread() (unlock func()) {
	return func() {}
}
