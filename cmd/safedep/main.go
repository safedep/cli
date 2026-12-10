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
		err = normalizeRunError(err)
		tuierrors.ErrorExitWithCode(err, exitCode(err))
	}
}

// exitCode returns the exit code that an error asks for, such as 3 for an
// install that refused and changed nothing, or 1. A script tells a refusal
// from a failure by the code alone.
func exitCode(err error) int {
	var coded interface{ ExitCode() int }
	if errors.As(err, &coded) && coded.ExitCode() > 1 {
		return coded.ExitCode()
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
