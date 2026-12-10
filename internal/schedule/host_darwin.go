package schedule

import (
	"os"
	"path/filepath"

	"github.com/safedep/cli/internal/orchestrator"
)

func hostBackend(run orchestrator.Runner) (backend, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	return &launchd{dir: filepath.Join(home, "Library", "LaunchAgents"), uid: os.Getuid(), run: run}, nil
}
