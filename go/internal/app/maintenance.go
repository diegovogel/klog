package app

import "github.com/diegovogel/klog/internal/config"

// InMaintenance reports whether maintenance mode is on (architecture 8.4):
// the scheduler then starts no task and the worker takes no job.
func (a *App) InMaintenance() bool { return config.InMaintenance(a.Data) }
