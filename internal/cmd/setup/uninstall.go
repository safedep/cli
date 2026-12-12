package setup

import (
	"github.com/safedep/dry/cloud"
	"github.com/safedep/dry/tui/prompt"
	"github.com/spf13/cobra"

	"github.com/safedep/cli/internal/agent"
	"github.com/safedep/cli/internal/app"
	"github.com/safedep/cli/internal/cloudmode"
	"github.com/safedep/cli/internal/orchestrator"
	"github.com/safedep/cli/internal/schedule"
	"github.com/safedep/cli/internal/setuprecord"
	"github.com/safedep/cli/internal/toolcache"
	"github.com/safedep/cli/internal/toolowner"
	"github.com/safedep/cli/internal/toolsetup"
	clitui "github.com/safedep/cli/internal/tui"
)

func uninstallCmd(a *app.App) *cobra.Command {
	var in uninstallInput
	cmd := &cobra.Command{
		Use:   "uninstall",
		Short: "Remove the SafeDep setup of the current user",
		Long:  "Undo every change that setup made for the current user, newest first. Tools installed by something else are left alone.",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			u, err := newUninstaller(a)
			if err != nil {
				return err
			}
			res, err := u.run(cmd.Context(), in)
			if res != nil {
				if perr := a.Output.Print(res); perr != nil {
					return perr
				}
			}
			return err
		},
	}
	cmd.Flags().BoolVar(&in.Purge, "purge", false, "also remove saved credentials and cloud.yml")
	cmd.Flags().BoolVar(&in.Yes, "yes", false, "skip the confirmation prompt")
	return cmd
}

func newUninstaller(a *app.App) (*uninstaller, error) {
	layout, err := toolcache.UserLayout()
	if err != nil {
		return nil, err
	}
	env, err := toolowner.CurrentEnv()
	if err != nil {
		return nil, err
	}
	run := orchestrator.Exec{}
	jobs, err := schedule.New(run)
	if err != nil {
		return nil, err
	}
	u := &uninstaller{
		userScope: cloudmode.CheckUserScope,
		store:     toolcache.New(layout),
		layout:    layout,
		env:       env,
		newSetup: func(store *toolcache.Store) *toolsetup.Service {
			return toolsetup.New(store, layout, run, jobs)
		},
		recordPath:    setuprecord.Path(layout),
		agents:        agent.NewRegistry(),
		credentials:   a.CredentialStore,
		userCloudFile: cloud.UserCloudFilePath,
	}
	if clitui.IsInteractive() && clitui.StderrIsTerminal() {
		u.confirm = func(question string) (bool, error) { return prompt.Confirm(question, false) }
	}
	return u, nil
}
