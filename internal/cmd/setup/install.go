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
		Long:  "Sign in to SafeDep Cloud, install pmg and vet, and set up each use case for the current user.",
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
				askText:    prompt.Prompt,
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
	f.StringVar(&in.Suite, "suite", "", "suite to install, e.g. 26.12.1 (default: latest)")
	f.StringSliceVar(&in.Without, "without", nil, "skip these use cases: "+strings.Join(useCaseIDs(), ", "))
	f.BoolVar(&in.Yes, "yes", false, "skip the confirmation prompt")
	f.BoolVar(&in.StartTrial, "start-trial", false, "start the free trial without asking")
	f.BoolVar(&in.Check, "check", false, "show the plan without changing anything")
	f.StringVar(&in.EndpointID, "endpoint-id", "", "endpoint ID for this machine, e.g. build-box-7 (saved for all SafeDep tools)")
	f.StringArrayVar(&in.InventoryProjects, "inventory-projects", nil, "code folder to scan each day (repeatable)")
	account.AddBillingFlags(f, &in.Billing)
	return cmd
}
