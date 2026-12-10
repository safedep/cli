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
	"github.com/safedep/cli/internal/cloudmode"
	"github.com/safedep/cli/internal/cmd"
	"github.com/safedep/cli/internal/config"
	"github.com/safedep/cli/internal/toolowner"
	"github.com/safedep/cli/internal/toolrelease"
	"github.com/safedep/cli/internal/tui"
)

func main() {
	if err := run(); err != nil {
		tuierrors.ErrorExitWithCode(normalizeRunError(err), exitCode(err))
	}
}

// exitCode returns 3 for a refusal of the CLI that changed nothing, and 1
// for any other error. An agent reads the code to tell a refusal from a
// failure. Only the refusal types of the CLI count: an *exec.ExitError of
// an editor also has an ExitCode method, and its code must not leak out.
func exitCode(err error) int {
	var managed *cloudmode.ManagedEndpointError
	if errors.As(err, &managed) {
		return managed.ExitCode()
	}
	var existing *toolowner.ExistingInstallError
	if errors.As(err, &existing) {
		return existing.ExitCode()
	}
	var refused *toolrelease.RefusalError
	if errors.As(err, &refused) {
		return refused.ExitCode()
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
