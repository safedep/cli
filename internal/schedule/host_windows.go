package schedule

import (
	"os"

	"github.com/safedep/cli/internal/orchestrator"
)

func hostBackend(run orchestrator.Runner) (backend, error) {
	return &taskScheduler{run: run, tempDir: os.TempDir(), userSID: userSID}, nil
}
