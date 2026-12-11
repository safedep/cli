package setup

import (
	"os"
	"strings"

	"github.com/safedep/dry/cloud"
	"github.com/safedep/dry/tui/prompt"
	"github.com/spf13/cobra"

	"github.com/safedep/cli/internal/account"
	"github.com/safedep/cli/internal/agent"
	"github.com/safedep/cli/internal/app"
	"github.com/safedep/cli/internal/cloudmode"
	"github.com/safedep/cli/internal/endpoint"
	"github.com/safedep/cli/internal/setuprecord"
	"github.com/safedep/cli/internal/toolcache"
	"github.com/safedep/cli/internal/toolinstall"
	clitui "github.com/safedep/cli/internal/tui"
)

func installCmd(a *app.App) *cobra.Command {
	var in installInput
	cmd := &cobra.Command{
		Use:   "install",
		Short: "Set up SafeDep for the current user",
		Long:  "Sign in to SafeDep Cloud, install the tools of a suite and set up each use case for the current user.",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			layout, err := toolcache.UserLayout()
			if err != nil {
				return err
			}
			inst, err := toolinstall.New(layout)
			if err != nil {
				return err
			}
			svc := &installService{
				inst:        inst,
				keyStorage:  func() (cloud.KeyStorage, error) { return cloudmode.CheckKeyStorage(a.InsecureKeychainFallback()) },
				accountDeps: func() (account.Deps, error) { return account.NewDeps(a, os.Stdin) },
				agents:      agent.NewRegistry(),
				endpoint:    newEndpointResolver(),
				mcpURL:      endpoint.DefaultMCPServerURL,
				interactive: clitui.IsInteractive() && clitui.StderrIsTerminal(),
				confirm: func(r *installReport) (bool, error) {
					if err := a.Output.Print(r); err != nil {
						return false, err
					}
					return prompt.Confirm("Apply this plan?", true)
				},
				ask:        func(question string) (bool, error) { return prompt.Confirm(question, true) },
				recordPath: setuprecord.Path(layout),
				command:    cmd.CommandPath(),
				profile:    a.Profile(),
			}
			rep, err := svc.run(cmd.Context(), in)
			if rep != nil {
				if perr := a.Output.Print(rep); perr != nil {
					return perr
				}
			}
			return err
		},
	}
	f := cmd.Flags()
	f.StringVar(&in.Suite, "suite", "", "install the tool versions of this suite, as in 26.12.1 (default: the newest suite)")
	f.StringSliceVar(&in.Without, "without", nil, "skip these use cases: "+strings.Join(useCaseIDs(), ", "))
	f.BoolVar(&in.Yes, "yes", false, "accept the plan without a prompt. Without a terminal, no trial starts and no tenant is created")
	f.BoolVar(&in.StartTrial, "start-trial", false, "start the trial of a tenant with no subscription when no prompt can ask")
	f.BoolVar(&in.Check, "check", false, "print the plan and change nothing")
	f.StringVar(&in.EndpointID, "endpoint-id", "", "name this endpoint for every SafeDep tool of the user, as in build-box-7. Setup stores it in the user cloud file")
	account.AddBillingFlags(f, &in.Billing)
	return cmd
}
