//go:build darwin || linux

package cli

import (
	"syscall"
	"unsafe"
)

// Password prompts turn the terminal's echo off in process, with the
// ioctls of the syscall package, never stty through proc: proc starts
// children in their own process group, and a background group that
// changes terminal settings is stopped by SIGTTOU (architecture 12).

func getTermios(fd uintptr) (syscall.Termios, error) {
	var t syscall.Termios
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, ioctlGetTermios, uintptr(unsafe.Pointer(&t))); errno != 0 {
		return t, errno
	}
	return t, nil
}

func setTermios(fd uintptr, t *syscall.Termios) error {
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, ioctlSetTermios, uintptr(unsafe.Pointer(t))); errno != 0 {
		return errno
	}
	return nil
}

// isTerminal is "the get-ioctl succeeds": /dev/null is a character device
// but not a terminal.
func isTerminal(fd uintptr) bool {
	_, err := getTermios(fd)
	return err == nil
}

// echoOff turns echo off on the terminal fd and returns what restores it.
// The caller restores on return; a SIGINT cancels the command's context,
// which ends the read, so the restore runs then too.
func echoOff(fd uintptr) (restore func(), err error) {
	old, err := getTermios(fd)
	if err != nil {
		return nil, err
	}
	t := old
	t.Lflag &^= syscall.ECHO
	if err := setTermios(fd, &t); err != nil {
		return nil, err
	}
	return func() { _ = setTermios(fd, &old) }, nil
}
