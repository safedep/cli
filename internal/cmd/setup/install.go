package setup

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/safedep/dry/cloud"
	"github.com/safedep/dry/cloud/endpointsync"
	"github.com/safedep/dry/tui/prompt"
	"github.com/safedep/dry/tui/table"
	"github.com/spf13/cobra"

	"github.com/safedep/cli/internal/account"
	"github.com/safedep/cli/internal/agent"
	"github.com/safedep/cli/internal/app"
	"github.com/safedep/cli/internal/cloudmode"
	"github.com/safedep/cli/internal/cloudpolicy"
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
		Long: "Sign in to SafeDep Cloud, install the tools of a suite for the current user and set up each use case. " +
			"A managed endpoint, a tool of another owner or a suite that the manifest does not allow stops it with exit code 3.",
		Args: cobra.NoArgs,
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
				resolver:    endpointsync.NewEndpointIdentityResolver(),
				mcpURL:      endpoint.DefaultMCPServerURL,
				interactive: clitui.IsInteractive() && clitui.StderrIsTerminal(),
				confirm: func(r *installReport) (bool, error) {
					if err := a.Output.Print(r); err != nil {
						return false, err
					}
					return prompt.Confirm("Apply this plan?", true)
				},
				recordPath: setuprecord.Path(layout),
				command:    cmd.CommandPath(),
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
	account.AddBillingFlags(f, &in.Billing)
	return cmd
}

type useCaseRow struct {
	ID   string `json:"id"`
	Tool string `json:"tool,omitempty"`
	// From is the installed version of the tool.
	From    string `json:"from,omitempty"`
	Version string `json:"version,omitempty"`
	// Action is a change of toolinstall for a tool, configure for the MCP
	// server entries, or skip for a use case that --without names.
	Action string   `json:"action"`
	Steps  []string `json:"steps"`
	// Agents are the AI agents of the MCP server entries.
	Agents []string `json:"agents"`
	// Outcome is empty in a plan.
	Outcome string `json:"outcome,omitempty"`
	Error   string `json:"error,omitempty"`
}

type installReport struct {
	Check bool `json:"check"`
	// Applied is false for a plan that changed nothing.
	Applied     bool            `json:"applied"`
	Suite       string          `json:"suite,omitempty"`
	AccountPlan []string        `json:"account_plan,omitempty"`
	Account     *account.Result `json:"account,omitempty"`
	UseCases    []useCaseRow    `json:"use_cases"`
	PathChanged []string        `json:"path_changed"`
	Next        []string        `json:"next"`
}

func (r *installReport) RenderJSON() ([]byte, error) {
	return json.MarshalIndent(r, "", "  ")
}

func (r *installReport) RenderTable() string {
	rows := make([][]string, 0, len(r.UseCases))
	var notes []string
	for _, u := range r.UseCases {
		detail := cloudpolicy.EmptyDash(strings.Join(u.Agents, ", "))
		if u.Tool != "" {
			detail = u.Tool + " " + cloudpolicy.EmptyDash(u.Version)
		}
		rows = append(rows, []string{u.ID, detail, u.Action, cloudpolicy.EmptyDash(u.Outcome)})
		for _, step := range u.Steps {
			notes = append(notes, u.ID+": "+step)
		}
		if u.Error != "" {
			notes = append(notes, u.ID+" failed: "+u.Error)
		}
	}
	notes = append(notes, r.AccountPlan...)
	if r.Account != nil {
		notes = append(notes, fmt.Sprintf("Tenant %s, SafeDep Cloud %s", r.Account.Tenant, r.Account.Cloud))
		for _, issue := range r.Account.Issues {
			notes = append(notes, issue.Message)
		}
	}
	for _, step := range r.Next {
		notes = append(notes, "Next: "+step)
	}
	title := "Setup"
	if r.Suite != "" {
		title += " with suite " + r.Suite
	}
	if !r.Applied {
		title += ", plan only, nothing changed"
	}
	return table.New().
		Title(clitui.EscapeText(title)).
		Headers("USE CASE", "TOOL OR AGENTS", "ACTION", "OUTCOME").
		Rows(clitui.EscapeCells(rows)...).
		Footer(clitui.EscapeText(strings.Join(notes, "\n"))).
		Render()
}

func (r *installReport) RenderPlain() string {
	var b strings.Builder
	b.WriteString(clitui.PlainRow("check", fmt.Sprint(r.Check)) + "\n")
	b.WriteString(clitui.PlainRow("applied", fmt.Sprint(r.Applied)) + "\n")
	b.WriteString(clitui.PlainRow("suite", r.Suite) + "\n")
	if r.Account != nil {
		b.WriteString(clitui.PlainRow("tenant", r.Account.Tenant) + "\n")
		b.WriteString(clitui.PlainRow("cloud", r.Account.Cloud) + "\n")
	}
	b.WriteString(clitui.PlainRow("path_changed", strings.Join(r.PathChanged, ",")) + "\n")
	b.WriteString("use_case\ttool\tfrom\tversion\taction\tagents\toutcome\terror")
	for _, u := range r.UseCases {
		b.WriteString("\n" + clitui.PlainRow(u.ID, u.Tool, u.From, u.Version, u.Action, strings.Join(u.Agents, ","), u.Outcome, u.Error))
	}
	for _, step := range r.Next {
		b.WriteString("\n" + clitui.PlainRow("next", step))
	}
	return b.String()
}
