package proc

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ErrNotFound is Resolve's error for a program that is not there or not
// executable.
var ErrNotFound = errors.New("proc: program not found")

// Resolve finds a program once, at startup, so a Cmd always names an
// absolute path. An absolute name is checked as it is; a bare name is
// searched in searchPath (colon-separated, as PATH), skipping empty and
// relative entries, since a relative entry would resolve against whatever
// folder the process runs in. A relative name with a slash is refused. The
// program must be a regular file (after symlinks) with an execute bit.
func Resolve(name, searchPath string) (string, error) {
	if filepath.IsAbs(name) {
		if executable(name) {
			return name, nil
		}
		return "", fmt.Errorf("%w: %s", ErrNotFound, name)
	}
	if name == "" || strings.Contains(name, "/") {
		return "", fmt.Errorf("%w: %q is neither absolute nor a bare name", ErrNotFound, name)
	}
	for _, dir := range filepath.SplitList(searchPath) {
		if !filepath.IsAbs(dir) {
			continue
		}
		if p := filepath.Join(dir, name); executable(p) {
			return p, nil
		}
	}
	return "", fmt.Errorf("%w: %s in %s", ErrNotFound, name, searchPath)
}

func executable(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.Mode().IsRegular() && fi.Mode().Perm()&0o111 != 0
}
