package main

import (
	"errors"
	"fmt"

	tuierrors "github.com/safedep/dry/tui/errors"
	drytheme "github.com/safedep/dry/tui/theme"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/safedep/cli/internal/app"
	cliauth "github.com/safedep/cli/internal/auth"
	"github.com/safedep/cli/internal/cmd"
	"github.com/safedep/cli/internal/config"
	"github.com/safedep/cli/internal/tui"
)

func main() {
	if err := run(); err != nil {
		tuierrors.ErrorExitWithCode(normalizeRunError(err), exitCode(err))
	}
}

// refusal is a refusal of the CLI that changed nothing. Only the refusal
// types of the CLI have the Refusal method: an *exec.ExitError of an editor
// also has an ExitCode method, and its code must not leak out.
type refusal interface {
	ExitCode() int
	Refusal()
}

// exitCode returns 3 for a refusal of the CLI and 1 for any other error. An
// agent reads the code to tell a refusal from a failure.
func exitCode(err error) int {
	var r refusal
	if errors.As(err, &r) {
		return r.ExitCode()
	}
	return 1
}

func normalizeRunError(err error) error {
	if err == nil {
		return nil
	}

	st, ok := status.FromError(err)
	if ok && st.Code() == codes.Unauthenticated {
		return cliauth.LoginRequiredError(err)
	}
	return err
}

func run() error {
	drytheme.SetDefault(tui.CLITheme())

	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("failed to load config: %w", err)
	}

	a := app.New(cfg)
	defer a.Close()

	return cmd.NewSafedep(a).Execute()
}
