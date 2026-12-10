package schedule

import (
	"os"
	"path/filepath"

	"github.com/safedep/cli/internal/orchestrator"
)

func hostBackend(run orchestrator.Runner) (backend, error) {
	config, err := os.UserConfigDir()
	if err != nil {
		return nil, err
	}
	return &systemd{dir: filepath.Join(config, "systemd", "user"), run: run, cron: &cron{run: run}}, nil
}
