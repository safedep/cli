//go:build !darwin && !linux && !windows

package schedule

import (
	"errors"
	"runtime"

	"github.com/safedep/cli/internal/orchestrator"
)

func hostBackend(orchestrator.Runner) (backend, error) {
	return nil, errors.New("schedule: no per-user scheduler on " + runtime.GOOS)
}
