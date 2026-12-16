package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/diegovogel/klog/internal/config"
)

// TestNew_LockRefusesASecondServer: with Lock, New on a data folder whose
// lock another holder has fails with config.ErrDataDirInUse before it
// creates the database or tmp/; once that holder lets go, New starts, and
// its Close releases the lock again.
func TestNew_LockRefusesASecondServer(t *testing.T) {
	cfg := testConfig(t)
	ctx := context.Background()
	root, err := os.OpenRoot(cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	held, err := config.LockDataDir(root, cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := New(ctx, cfg, Options{Migrate: true, Lock: true}); !errors.Is(err, config.ErrDataDirInUse) {
		t.Fatalf("New while the lock is held: %v, want config.ErrDataDirInUse", err)
	}
	for _, name := range []string{"klog.sqlite", "tmp"} {
		if _, err := os.Stat(filepath.Join(cfg.DataDir, name)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the refused New made %s: %v", name, err)
		}
	}
	if err := held.Close(); err != nil {
		t.Fatal(err)
	}

	a, err := New(ctx, cfg, Options{Migrate: true, Lock: true})
	if err != nil {
		t.Fatalf("New once the lock is free: %v", err)
	}
	if _, err := config.LockDataDir(root, cfg.DataDir); !errors.Is(err, config.ErrDataDirInUse) {
		t.Fatalf("lock while the app runs: %v, want config.ErrDataDirInUse", err)
	}
	if err := a.Close(ctx); err != nil {
		t.Fatal(err)
	}
	again, err := config.LockDataDir(root, cfg.DataDir)
	if err != nil {
		t.Fatalf("lock after Close: %v", err)
	}
	_ = again.Close()
}
