package setup

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/safedep/dry/cloud"
	"github.com/safedep/dry/toolcontract"
	"github.com/safedep/dry/tui/icon"
	"github.com/safedep/dry/tui/output"
	"github.com/safedep/dry/tui/section"
	"github.com/safedep/dry/tui/style"
	"github.com/safedep/dry/tui/table"
	"github.com/safedep/dry/tui/theme"

	"github.com/safedep/cli/internal/account"
	"github.com/safedep/cli/internal/cloudpolicy"
	"github.com/safedep/cli/internal/toolinstall"
	clitui "github.com/safedep/cli/internal/tui"
)

type useCaseRow struct {
	ID   string `json:"id"`
	Tool string `json:"tool,omitempty"`
	// From is the installed version of the tool.
	From    string `json:"from,omitempty"`
	Version string `json:"version,omitempty"`
	// Action is a change of toolinstall for a tool, configure for the MCP
	// server entries, or skip.
	Action string `json:"action"`
	// Reason says why the run skips the use case.
	Reason string   `json:"reason,omitempty"`
	Steps  []string `json:"steps"`
	// Agents are the AI agents of the MCP server entries.
	Agents []string `json:"agents"`
	// CodeFolders are the folders whose repositories the daily audit scans.
	// Only the inventory row has them, and an empty list means none.
	CodeFolders []string `json:"code_folders,omitempty"`
	// Outcome is empty in a plan.
	Outcome string `json:"outcome,omitempty"`
	Error   string `json:"error,omitempty"`
}

// summary is the action of the row in words, as in "update pmg 0.38.0 to 0.39.0".
func (u useCaseRow) summary() string {
	switch {
	case u.Action == actionSkip:
		return "skip (" + u.Reason + ")"
	case u.Tool == "":
		return u.Action + " " + strings.Join(u.Agents, ", ")
	case u.Action == toolinstall.ChangeUpdate || u.Action == toolinstall.ChangeDowngrade:
		return fmt.Sprintf("%s %s %s to %s", u.Action, u.Tool, u.From, u.Version)
	}
	return fmt.Sprintf("%s %s %s", u.actionLabel(), u.Tool, u.Version)
}

// actionLabel is the action that a person reads. A tool that stays at its
// version is kept, and its setup steps still run.
func (u useCaseRow) actionLabel() string {
	if u.Action == toolinstall.ChangeNone {
		return "keep"
	}
	return u.Action
}

// endpointPlan is the endpoint of the run and what the run stores.
type endpointPlan struct {
	endpointIdentity
	// StoredID is cloud.endpoint_id of the user cloud file before the run.
	StoredID string `json:"stored_id,omitempty"`
	// Store is true when the run writes ID to the user cloud file.
	Store bool `json:"store"`
}

// line is the plan line of the endpoint.
func (p *endpointPlan) line() string {
	switch {
	case p.Store && p.StoredID != "":
		return "Set endpoint ID to " + p.ID + " (was " + p.StoredID + ")"
	case p.Store:
		return "Save endpoint ID " + p.ID + " for all SafeDep tools"
	case p.ID == "":
		return "Identify this machine by its hostname and machine ID"
	}
	return "Endpoint ID: " + p.label()
}

type installReport struct {
	Check bool `json:"check"`
	// Applied is false for a plan that changed nothing.
	Applied bool   `json:"applied"`
	Suite   string `json:"suite,omitempty"`
	// KeyStorage is where the sign-in keeps the credential: keychain or file.
	KeyStorage  string          `json:"key_storage"`
	Endpoint    *endpointPlan   `json:"endpoint"`
	AccountPlan []string        `json:"account_plan,omitempty"`
	Account     *account.Result `json:"account,omitempty"`
	UseCases    []useCaseRow    `json:"use_cases"`
	PathChanged []string        `json:"path_changed"`
	Next        []string        `json:"next"`
	// home shows the code folders as ~/...
	home string
}

func (r *installReport) RenderJSON() ([]byte, error) {
	return json.MarshalIndent(r, "", "  ")
}

func (r *installReport) RenderTable() string {
	if r.Applied {
		return r.renderResult()
	}
	return r.renderPlan()
}

// The account comes first, because the sign-in runs first and can create a
// tenant.
func (r *installReport) renderPlan() string {
	e := clitui.EscapeLine
	title := "Setup plan"
	if r.Suite != "" {
		title += ": suite " + r.Suite
	}
	parts := []string{style.Heading(e(title))}

	var acct []string
	for _, line := range r.AccountPlan {
		acct = append(acct, bulleted(e(line)))
	}
	if r.Endpoint != nil {
		acct = append(acct, bulleted(e(r.Endpoint.line())))
	}
	if r.KeyStorage == string(cloud.KeyStorageFile) {
		acct = append(acct, "  "+style.Warning("Your credential will be saved in a plaintext file only you can read"))
	}
	if len(acct) > 0 {
		parts = append(parts, section.Titled("SafeDep Cloud", strings.Join(acct, "\n")))
	}

	for _, u := range r.UseCases {
		steps := make([]string, 0, len(u.Steps))
		for _, step := range u.Steps {
			steps = append(steps, bulleted(e(step)))
		}
		if line := r.codeFolderLine(u); line != "" {
			steps = append(steps, bulleted(e(line)))
		}
		parts = append(parts, section.Titled(e(u.ID+": "+u.summary()), strings.Join(steps, "\n")))
	}
	if r.Check {
		parts = append(parts, section.Hint("Run without --check to apply"))
	}
	return section.Join(parts...)
}

func (r *installReport) codeFolderLine(u useCaseRow) string {
	if u.ID != toolcontract.UseCaseInventory || u.Action == actionSkip || u.CodeFolders == nil {
		return ""
	}
	if len(u.CodeFolders) == 0 {
		return "code folders aren't scanned. To scan them: safedep setup install --inventory-projects <folder>"
	}
	shown := make([]string, 0, len(u.CodeFolders))
	for _, dir := range u.CodeFolders {
		shown = append(shown, displayPath(r.home, dir))
	}
	return "scan code folders in the background: " + strings.Join(shown, ", ")
}

func (r *installReport) renderResult() string {
	e := clitui.EscapeLine
	rows := make([][]string, 0, len(r.UseCases))
	var notes []string
	for _, u := range r.UseCases {
		detail := cloudpolicy.EmptyDash(strings.Join(u.Agents, ", "))
		if u.Tool != "" {
			detail = u.Tool + " " + cloudpolicy.EmptyDash(u.Version)
		}
		outcome := cloudpolicy.EmptyDash(u.Outcome)
		if u.Reason != "" {
			outcome += " (" + u.Reason + ")"
		}
		rows = append(rows, []string{u.ID, detail, u.actionLabel(), outcome})
		if u.Error != "" {
			notes = append(notes, style.Error(e(u.ID+" failed: "+u.Error)))
		}
	}

	var facts []string
	if r.Suite != "" {
		facts = append(facts, "suite "+r.Suite)
	}
	if r.Account != nil {
		facts = append(facts, "tenant "+r.Account.Tenant, "SafeDep Cloud "+cloudStateLabel(r.Account.Cloud))
		if r.Endpoint != nil && r.Endpoint.ID != "" {
			facts = append(facts, "endpoint "+r.Endpoint.ID)
		}
		for _, issue := range r.Account.Issues {
			notes = append(notes, style.Warning(e(issue.Message)))
		}
	}
	title := "SafeDep setup"
	if len(facts) > 0 {
		title += ": " + strings.Join(facts, ", ")
	}

	parts := []string{table.New().
		Title(e(title)).
		Headers("USE CASE", "TOOL OR AGENTS", "ACTION", "OUTCOME").
		Rows(clitui.EscapeCells(rows)...).
		Render()}
	parts = append(parts, notes...)
	for _, step := range r.Next {
		parts = append(parts, section.Hint(e(step)))
	}
	return strings.Join(parts, "\n")
}

// bulleted starts each item with a capital letter, so the step texts read
// like the account lines.
func bulleted(text string) string {
	ic, _ := theme.Default().Icons().Get(icon.KeyBullet)
	first, size := utf8.DecodeRuneInString(text)
	return "  " + ic.Resolve(output.CurrentMode()) + " " + string(unicode.ToUpper(first)) + text[size:]
}

func (r *installReport) RenderPlain() string {
	var b strings.Builder
	b.WriteString(clitui.PlainRow("check", fmt.Sprint(r.Check)) + "\n")
	b.WriteString(clitui.PlainRow("applied", fmt.Sprint(r.Applied)) + "\n")
	b.WriteString(clitui.PlainRow("suite", r.Suite) + "\n")
	b.WriteString(clitui.PlainRow("key_storage", r.KeyStorage) + "\n")
	if r.Endpoint != nil {
		b.WriteString(clitui.PlainRow("endpoint", r.Endpoint.ID, r.Endpoint.Source, r.Endpoint.StoredID, fmt.Sprint(r.Endpoint.Store)) + "\n")
	}
	for _, line := range r.AccountPlan {
		b.WriteString(clitui.PlainRow("account_plan", line) + "\n")
	}
	if r.Account != nil {
		b.WriteString(clitui.PlainRow("tenant", r.Account.Tenant) + "\n")
		b.WriteString(clitui.PlainRow("cloud", r.Account.Cloud) + "\n")
	}
	b.WriteString(clitui.PlainRow("path_changed", strings.Join(r.PathChanged, ",")) + "\n")
	b.WriteString("use_case\ttool\tfrom\tversion\taction\tagents\toutcome\terror\treason")
	for _, u := range r.UseCases {
		b.WriteString("\n" + clitui.PlainRow(u.ID, u.Tool, u.From, u.Version, u.Action, strings.Join(u.Agents, ","), u.Outcome, u.Error, u.Reason))
	}
	for _, u := range r.UseCases {
		for _, dir := range u.CodeFolders {
			b.WriteString("\n" + clitui.PlainRow("code_folder", dir))
		}
	}
	for _, step := range r.Next {
		b.WriteString("\n" + clitui.PlainRow("next", step))
	}
	return b.String()
}
