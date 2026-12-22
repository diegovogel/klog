package proc

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// klogPrograms are the programs klog starts, by the names their processes go
// by: the only ones KillUsing may kill, beside those its caller names.
var klogPrograms = []string{
	"chrome", "chrome-headless-shell", "headless_shell", "chromium", "chromium-browser",
	"ffmpeg", "ffprobe", "heif-info", "heif-dec", "heif-convert", "prlimit",
}

// KillUsing SIGKILLs every process of this user, but this one, that runs one
// of klog's programs (or one of programs) with a path inside dir in its
// command line, and returns how many it found. It is for programs a killed
// klog left running: their process groups are not klog's, so whatever stops
// klog does not stop them. Someone's tail or editor on a file in dir is not
// one of those programs and is left alone.
//
// A found program's whole group goes with it when the group's leader is
// found too or has ended (Chromium's helpers); this process's own group is
// never signalled. dir is absolute, spelled as the programs were given it.
func KillUsing(dir string, programs ...string) (int, error) {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) == "/" {
		return 0, fmt.Errorf("proc: %q is not a work folder", dir)
	}
	inside := []byte(filepath.Clean(dir) + "/")
	names := append(slices.Clone(klogPrograms), programs...)
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return 0, fmt.Errorf("proc: listing the processes: %w", err)
	}
	found := map[int]bool{}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 1 || pid == os.Getpid() {
			continue
		}
		if usesFolder(pid, inside, names) {
			found[pid] = true
		}
	}

	own := syscall.Getpgrp()
	var errs []error
	for pid := range found {
		target := pid
		if _, group, ok := procStat(pid); ok && group > 1 && group != own {
			// An ended leader, a zombie included, has no command line left.
			if state, _, alive := procStat(group); found[group] || !alive || state == 'Z' {
				target = -group
			}
		}
		if err := syscall.Kill(target, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			errs = append(errs, fmt.Errorf("proc: killing process %d: %w", pid, err))
		}
	}
	// What a killed program was writing may be about to be removed.
	deadline := time.After(2 * time.Second)
	for pid := range found {
		for {
			if state, _, alive := procStat(pid); !alive || state == 'Z' {
				break
			}
			select {
			case <-deadline:
				errs = append(errs, fmt.Errorf("proc: process %d did not end", pid))
				return len(found), errors.Join(errs...)
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	return len(found), errors.Join(errs...)
}

// usesFolder reports whether pid is one of this user's, runs one of names and
// names a path inside the folder.
func usesFolder(pid int, inside []byte, names []string) bool {
	root := "/proc/" + strconv.Itoa(pid)
	cmdline, err := os.ReadFile(root + "/cmdline")
	if err != nil || !bytes.Contains(cmdline, inside) {
		return false
	}
	status, err := os.ReadFile(root + "/status")
	if err != nil || !ownedByUs(status) {
		return false
	}
	comm, err := os.ReadFile(root + "/comm")
	if err != nil {
		return false
	}
	program := strings.TrimSuffix(string(comm), "\n")
	// Chromium rewrites its children's command lines into one string.
	first, _, _ := strings.Cut(string(cmdline), "\x00")
	first, _, _ = strings.Cut(first, " --")
	base := filepath.Base(first)
	return slices.ContainsFunc(names, func(name string) bool {
		// The kernel keeps 15 bytes of a program's name.
		return name != "" && (program == name[:min(len(name), 15)] || base == name)
	})
}

// ownedByUs reads the real user id of a /proc status file.
func ownedByUs(status []byte) bool {
	for line := range strings.SplitSeq(string(status), "\n") {
		if rest, ok := strings.CutPrefix(line, "Uid:"); ok {
			fields := strings.Fields(rest)
			return len(fields) > 0 && fields[0] == strconv.Itoa(os.Getuid())
		}
	}
	return false
}

// procStat is pid's state and process group; ok is false for a process that
// is gone.
func procStat(pid int) (state byte, group int, ok bool) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, 0, false
	}
	// The name before the state is in parentheses and may hold anything.
	i := bytes.LastIndexByte(b, ')')
	if i < 0 {
		return 0, 0, false
	}
	fields := strings.Fields(string(b[i+1:]))
	if len(fields) < 3 {
		return 0, 0, false
	}
	group, err = strconv.Atoi(fields[2])
	if err != nil {
		return 0, 0, false
	}
	return fields[0][0], group, true
}
