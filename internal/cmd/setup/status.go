package setup

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/safedep/dry/cloud"
	"github.com/safedep/dry/tui/panel"
	"github.com/safedep/dry/tui/table"
	"github.com/spf13/cobra"

	"github.com/safedep/cli/internal/agent"
	"github.com/safedep/cli/internal/app"
	"github.com/safedep/cli/internal/cloudmode"
	"github.com/safedep/cli/internal/cloudpolicy"
	"github.com/safedep/cli/internal/orchestrator"
	"github.com/safedep/cli/internal/schedule"
	"github.com/safedep/cli/internal/setuprecord"
	"github.com/safedep/cli/internal/toolsetup"
	"github.com/safedep/cli/internal/toolstate"
	clitui "github.com/safedep/cli/internal/tui"
)

func statusCmd(a *app.App) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show the SafeDep setup and its compliance for the current user",
		Long: "Show the SafeDep setup for the current user. Reads local files and the API key in the keychain, " +
			"with no network call. Exits non-zero when the setup is not compliant.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			insp, err := toolstate.NewInspector()
			if err != nil {
				return err
			}
			run := orchestrator.Exec{}
			jobs, err := schedule.New(run)
			if err != nil {
				return err
			}
			svc := &statusService{
				insp:       insp,
				setup:      toolsetup.New(insp.Store, insp.Layout, run, jobs),
				mode:       cloudmode.UserScopeMode,
				keyStorage: cloud.ReadKeyStorage,
				apiKey:     a.StoredAPIKeyOf,
				endpoint:   newEndpointResolver(),
				agents:     agent.NewRegistry(),
				recordPath: setuprecord.Path(insp.Layout),
			}
			rep, err := svc.run(cmd.Context())
			if err != nil {
				return err
			}
			if err := a.Output.Print(rep); err != nil {
				return err
			}
			return rep.exitError()
		},
	}
}

type complianceError struct {
	compliance string
	fix        string
}

func (e *complianceError) Error() string {
	return "SafeDep on this machine is " + strings.ReplaceAll(e.compliance, "_", " ")
}
func (e *complianceError) HumanError() string     { return e.Error() }
func (e *complianceError) Help() string           { return e.fix }
func (e *complianceError) AdditionalHelp() string { return "" }
func (e *complianceError) ReferenceURL() string   { return "" }
func (e *complianceError) Code() string           { return strings.ToUpper(e.compliance) }
func (e *complianceError) ExitCode() int          { return complianceExit[e.compliance] }

// main returns the exit code of a Refusal as is. setup status changes nothing.
func (e *complianceError) Refusal() {}

func (r *statusReport) exitError() error {
	if r.Compliance == complianceCompliant {
		return nil
	}
	fix := repairCommand
	for _, i := range r.Issues {
		if i.compliance != "" && i.Fix != "" {
			fix = i.Fix
			break
		}
	}
	return &complianceError{compliance: r.Compliance, fix: "See the issues above, or run: " + fix}
}

func (r *statusReport) RenderJSON() ([]byte, error) {
	return json.MarshalIndent(r, "", "  ")
}

// cloudStateLabel is a cloud state of the setup record as a person reads it,
// as in "not in plan".
func cloudStateLabel(state string) string {
	return strings.ReplaceAll(state, "-", " ")
}

func (r *statusReport) endpointLabel() string {
	if r.Endpoint == nil {
		return ""
	}
	return r.Endpoint.label()
}

func (r *statusReport) modeLabel() string {
	if r.Config.Source == "" {
		return r.Mode
	}
	return r.Mode + " (" + r.Config.Source + ")"
}

func (r *statusReport) cliLabel() string {
	u := r.CLIUpdate
	if u == nil {
		return ""
	}
	if !u.Available {
		return u.Current + ", latest"
	}
	label := fmt.Sprintf("%s, %s is available", u.Current, u.Latest)
	if u.Command != "" {
		label += ": " + u.Command
	}
	return label
}

func (r *statusReport) codeFolderLabel() string {
	if len(r.CodeFolders) == 0 {
		return "not scanned"
	}
	shown := make([]string, 0, len(r.CodeFolders))
	for _, dir := range r.CodeFolders {
		shown = append(shown, displayPath(r.home, dir))
	}
	return strings.Join(shown, ", ")
}

func (r *statusReport) RenderTable() string {
	e := clitui.EscapeLine
	p := panel.New("SafeDep setup: "+strings.ReplaceAll(r.Compliance, "_", " ")).
		Field("Mode", e(r.modeLabel())).
		FieldIf(r.Config.Tenant != "", "Tenant", e(r.Config.Tenant)).
		Field("Base suite", e(cloudpolicy.EmptyDash(r.Suite.Installed))).
		Field("Cloud", e(cloudStateLabel(r.Cloud.State))).
		Field("Key storage", e(r.Cloud.KeyStorage)).
		FieldIf(r.Endpoint != nil, "Endpoint", e(r.endpointLabel())).
		Field("Code folders", e(r.codeFolderLabel())).
		FieldIf(r.CLIUpdate != nil, "CLI", e(r.cliLabel()))
	parts := []string{p.Render()}

	rows := make([][]string, 0, len(r.UseCases))
	for _, uc := range r.UseCases {
		codes := make([]string, 0, len(uc.Issues))
		for _, i := range uc.Issues {
			codes = append(codes, i.Code)
		}
		rows = append(rows, []string{uc.ID, cloudpolicy.EmptyDash(uc.Tool), uc.State, cloudpolicy.EmptyDash(strings.Join(codes, ", "))})
	}
	parts = append(parts, table.New().Title("Use cases").Headers("USE CASE", "TOOL", "STATE", "ISSUES").
		Rows(clitui.EscapeCells(rows)...).Render())

	rows = make([][]string, 0, len(r.Tools))
	for _, t := range r.Tools {
		latest := ""
		if t.Update != nil {
			latest = t.Update.Latest
		}
		owner := t.Owner
		if owner == "" {
			owner = "not installed"
		}
		rows = append(rows, []string{t.Name, cloudpolicy.EmptyDash(t.Version), owner,
			cloudpolicy.EmptyDash(t.Integrity), cloudpolicy.EmptyDash(latest), cloudpolicy.EmptyDash(t.Path)})
	}
	parts = append(parts, table.New().Title("Tools").Headers("TOOL", "VERSION", "OWNER", "INTEGRITY", "LATEST", "PATH").
		Rows(clitui.EscapeCells(rows)...).Render())

	if notes := r.issueLines(); len(notes) > 0 {
		parts = append(parts, clitui.EscapeText(strings.Join(notes, "\n")))
	}
	return strings.Join(parts, "\n")
}

func (r *statusReport) issueLines() []string {
	var lines []string
	line := func(subject, code, detail, fix string) {
		l := code + ": " + detail
		if subject != "" {
			l = fmt.Sprintf("%s (%s): %s", code, subject, detail)
		}
		if fix != "" {
			l += ". Fix: " + fix
		}
		lines = append(lines, l)
	}
	for _, uc := range r.UseCases {
		for _, i := range uc.Issues {
			line(uc.ID, i.Code, i.Detail, i.Fix)
		}
	}
	for _, i := range r.Issues {
		subject := i.Tool
		if i.Feature != "" {
			subject = i.Feature
		}
		line(subject, i.Code, i.Detail, i.Fix)
	}
	return lines
}

func (r *statusReport) RenderPlain() string {
	var b strings.Builder
	for _, kv := range [][2]string{
		{"compliance", r.Compliance}, {"mode", r.Mode}, {"source", r.Config.Source}, {"tenant", r.Config.Tenant},
		{"base_suite", r.Suite.Installed}, {"cloud", r.Cloud.State}, {"key_storage", r.Cloud.KeyStorage},
	} {
		b.WriteString(clitui.PlainRow(kv[0], kv[1]) + "\n")
	}
	if r.Endpoint != nil {
		b.WriteString(clitui.PlainRow("endpoint", r.Endpoint.ID, r.Endpoint.Source) + "\n")
	}
	if u := r.CLIUpdate; u != nil {
		b.WriteString(clitui.PlainRow("cli_update", u.Current, u.Latest, fmt.Sprint(u.Available), u.Command) + "\n")
	}
	for _, uc := range r.UseCases {
		b.WriteString(clitui.PlainRow("use_case", uc.ID, uc.Tool, uc.State) + "\n")
	}
	for _, dir := range r.CodeFolders {
		b.WriteString(clitui.PlainRow("code_folder", dir) + "\n")
	}
	for _, t := range r.Tools {
		latest, available := "", ""
		if t.Update != nil {
			latest, available = t.Update.Latest, fmt.Sprint(t.Update.Available)
		}
		b.WriteString(clitui.PlainRow("tool", t.Name, t.Version, t.Owner, t.Integrity, latest, available, t.Path) + "\n")
	}
	for _, uc := range r.UseCases {
		for _, i := range uc.Issues {
			b.WriteString(clitui.PlainRow("issue", i.Code, uc.ID, i.Detail, i.Fix) + "\n")
		}
	}
	for _, i := range r.Issues {
		b.WriteString(clitui.PlainRow("issue", i.Code, i.Tool+i.Feature, i.Detail, i.Fix) + "\n")
	}
	return strings.TrimSuffix(b.String(), "\n")
}
