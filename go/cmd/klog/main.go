// Command klog is the Go port of Klog. Everything happens in package cli;
// main only turns signals into a cancelled context and the result into the
// exit code.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/diegovogel/klog/internal/cli"
)

func main() {
	signals := []os.Signal{syscall.SIGTERM, os.Interrupt}
	// A closed terminal stops a command as the others do, so it cleans up.
	// Under nohup the hangup stays ignored.
	if !signal.Ignored(syscall.SIGHUP) {
		signals = append(signals, syscall.SIGHUP)
	}
	ctx, stop := signal.NotifyContext(context.Background(), signals...)
	// After the first signal the default handling comes back, so a second
	// one kills the process at once (architecture 8.3 step 1).
	go func() {
		<-ctx.Done()
		stop()
	}()
	code := cli.Main(ctx, os.Args[1:], cli.StdIO())
	stop()
	os.Exit(code)
}
