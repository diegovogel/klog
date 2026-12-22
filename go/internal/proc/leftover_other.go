//go:build !linux

package proc

// KillUsing finds nothing where there is no /proc to search: macOS is for
// development only.
func KillUsing(string, ...string) (int, error) { return 0, nil }
