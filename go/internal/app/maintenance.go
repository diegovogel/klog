package app

import (
	"errors"
	"io/fs"
	"os"

	"github.com/diegovogel/klog/internal/config"
)

// InMaintenance reports whether maintenance mode is on (architecture 8.4):
// the scheduler then starts no task and the worker takes no job.
func (a *App) InMaintenance() bool {
	_, err := a.Data.Stat(config.MaintenanceMarker)
	return err == nil
}

// SetMaintenance turns maintenance mode on or off in the data folder data,
// for `klog maintenance` too, which opens no app.
func SetMaintenance(data *os.Root, on bool) error {
	if !on {
		if err := data.Remove(config.MaintenanceMarker); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	f, err := data.OpenFile(config.MaintenanceMarker, os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	return f.Close()
}
