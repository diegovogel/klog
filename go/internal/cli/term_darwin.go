package cli

import "syscall"

// The terminal attribute ioctls on darwin.
const (
	ioctlGetTermios = syscall.TIOCGETA
	ioctlSetTermios = syscall.TIOCSETA
)
