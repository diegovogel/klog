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
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	code := cli.Main(ctx, os.Args[1:], cli.StdIO())
	stop()
	os.Exit(code)
}
