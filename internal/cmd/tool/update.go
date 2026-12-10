package tool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/safedep/dry/release/schema"
	"github.com/safedep/dry/tui/table"
	"github.com/safedep/dry/usefulerror"
	"github.com/spf13/cobra"

	"github.com/safedep/cli/internal/app"
	"github.com/safedep/cli/internal/cloudpolicy"
	"github.com/safedep/cli/internal/toolcache"
	"github.com/safedep/cli/internal/toolowner"
	"github.com/safedep/cli/internal/toolrelease"
	clitui "github.com/safedep/cli/internal/tui"
)

const (
	changeNotInstalled = "not_installed"
	// changeRepair installs the version of the receipt again, because its link or its binary is gone.
	changeRepair = "repair"
	// changeSkipped is a tool that another run changed after the plan.
	changeSkipped = "skipped"
)

// CodeSuiteRollback is the issue code of an update that refused a manifest
// whose suite is older than the base suite.
const CodeSuiteRollback = "SUITE_ROLLBACK"

func updateCmd(a *app.App) *cobra.Command {
	var check bool
	cmd := &cobra.Command{
		Use:   "update",
		Short: "Move the installed SafeDep tools to the newest suite",
		Long: "Move each tool that this CLI installed to its version in the newest suite of the signed tool manifest. " +
			"A tool of another owner stays as it is, and the command prints the commands of its owner.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			layout, err := toolcache.UserLayout()
			if err != nil {
				return err
			}
			inst, err := newInstaller(layout)
			if err != nil {
				return err
			}
			res, err := inst.update(cmd.Context(), check)
			if err != nil {
				return err
			}
			return a.Output.Print(res)
		},
	}
	cmd.Flags().BoolVar(&check, "check", false, "print the plan and change no tool file, link or PATH")
	return cmd
}

type planResult struct {
	Check       bool       `json:"check"`
	Suite       string     `json:"suite"`
	Tools       []toolPlan `json:"tools"`
	PathChanged []string   `json:"path_changed"`
}

type toolPlan struct {
	Name   string `json:"name"`
	Owner  string `json:"owner"`
	From   string `json:"from"`
	To     string `json:"to"`
	Action string `json:"action"`
	Note   string `json:"note,omitempty"`
	// OwnerSteps are the commands of the owner of a tool that safedep does not own.
	OwnerSteps []string `json:"owner_steps,omitempty"`

	missing bool
}

func planChange(owner, from, to string) string {
	switch {
	case to == "":
		return changeNotInSuite
	case owner == "":
		return changeInstall
	case owner != string(toolowner.OwnerSafedep):
		return changeOtherOwner
	case toolrelease.Older(from, to):
		return changeUpdate
	case toolrelease.Older(to, from):
		return changeDowngrade
	}
	return changeNone
}

func (i *installer) update(ctx context.Context, check bool) (*planResult, error) {
	if err := i.userScope(); err != nil {
		return nil, err
	}
	plans, owned, base, err := i.owned()
	if err != nil {
		return nil, err
	}
	client, m, err := i.prepare(ctx, owned...)
	if err != nil {
		return nil, err
	}
	// A replayed old manifest, for example after a person deleted the floor
	// record, must not move the tools back.
	if toolrelease.Older(m.Suite, base) {
		return nil, &suiteRollbackError{Manifest: m.Suite, Base: base}
	}
	res := &planResult{Check: check, Suite: m.Suite, Tools: plans, PathChanged: []string{}}
	for n := range res.Tools {
		p := &res.Tools[n]
		p.To, _ = toolrelease.Latest(m, p.Name)
		p.Action = planChange(p.Owner, p.From, p.To)
		switch {
		case p.Owner == "":
			p.Action = changeNotInstalled
		case p.Action == changeDowngrade:
			p.Note = fmt.Sprintf("The suite names %s. tool update does not move a tool to a lower version.", p.To)
			p.Action, p.To = changeNone, p.From
		}
		if p.Action == changeNone && p.missing {
			p.Action = changeRepair
		}
	}
	if check {
		return res, nil
	}
	for n := range res.Tools {
		if err := i.apply(ctx, client, m, &res.Tools[n], res); err != nil {
			return nil, err
		}
	}
	return res, nil
}

func (i *installer) apply(ctx context.Context, client *toolrelease.Client, m schema.Manifest, p *toolPlan, res *planResult) error {
	var version string
	switch p.Action {
	case changeUpdate:
	case changeRepair:
		version = p.From
	case changeNone:
		if m.Tools[p.Name].Version != p.From {
			return nil
		}
		// The version stays, so the receipt moves to the new suite alone.
		err := i.store.RecordSuite(p.Name, p.From, m.Suite)
		if errors.Is(err, toolcache.ErrReceiptChanged) {
			p.Action, p.Note = changeSkipped, noteChanged
			return nil
		}
		return err
	default:
		return nil
	}
	placed, kept, err := i.place(ctx, client, m, p.Name, version, keepUnless(p.Action, p.From))
	if err != nil {
		return err
	}
	switch kept {
	case "":
		p.To = placed.Version
		res.PathChanged = appendNew(res.PathChanged, placed.PathChanged...)
	case changeSkipped:
		p.Action, p.To, p.Note = changeSkipped, p.From, noteChanged
	default:
		p.Action, p.To = kept, p.From
		p.Note = fmt.Sprintf("No newer version than %s has an archive for this platform.", p.From)
	}
	return nil
}

const noteChanged = "Another safedep run changed the tool after the plan."

// keepUnless accepts a release only while the receipt still names from. An
// update accepts only a higher version, because the fallback of a version
// with no archive for this platform can give a lower one.
func keepUnless(action, from string) accept {
	return func(r *toolcache.Receipt, rel toolcache.Release) string {
		switch {
		case r == nil || r.Version != from:
			return changeSkipped
		case action == changeUpdate && !toolrelease.Older(from, rel.Version):
			return changeNone
		}
		return ""
	}
}

// owned returns a plan row for each tool of the catalog with its owner and
// installed version, the tools that safedep owns, and the base suite. It
// reads local files only.
func (i *installer) owned() ([]toolPlan, []string, string, error) {
	finder := i.owners()
	var plans []toolPlan
	var owned []string
	base := ""
	for _, name := range toolrelease.Tools() {
		p := toolPlan{Name: name}
		r, err := i.store.Receipt(name)
		if err != nil && !errors.Is(err, toolcache.ErrNoReceipt) {
			return nil, nil, "", err
		}
		copies, ferr := finder.Find(name)
		if ferr != nil {
			return nil, nil, "", ferr
		}
		if err == nil {
			p.Owner, p.From = string(toolowner.OwnerSafedep), r.Version
			p.missing = integrity(r, copies) == integrityMissing
			owned = append(owned, name)
			if r.Suite != "" && (base == "" || toolrelease.Older(base, r.Suite)) {
				base = r.Suite
			}
			plans = append(plans, p)
			continue
		}
		if len(copies) > 0 {
			p.Owner = string(copies[0].Owner)
		}
		for _, c := range copies {
			p.OwnerSteps = append(p.OwnerSteps, c.Steps...)
		}
		plans = append(plans, p)
	}
	return plans, owned, base, nil
}

type suiteRollbackError struct {
	Manifest string
	Base     string
}

var _ usefulerror.UsefulError = (*suiteRollbackError)(nil)

func (e *suiteRollbackError) Error() string { return e.HumanError() }

func (e *suiteRollbackError) HumanError() string {
	return fmt.Sprintf("The tool manifest names suite %s, which is older than the base suite %s of the installed tools. safedep changed nothing.", e.Manifest, e.Base)
}

func (e *suiteRollbackError) Help() string {
	return "A mirror or a proxy can serve an old manifest. Check the network path to the SafeDep package host, then run the command again."
}

func (e *suiteRollbackError) AdditionalHelp() string { return "" }

func (e *suiteRollbackError) ReferenceURL() string { return "" }

func (e *suiteRollbackError) Code() string { return CodeSuiteRollback }

func (e *suiteRollbackError) ExitCode() int { return toolowner.ExitCodeRefused }

func (e *suiteRollbackError) Refusal() {}

func appendNew(list []string, items ...string) []string {
	for _, item := range items {
		if !slices.Contains(list, item) {
			list = append(list, item)
		}
	}
	return list
}

func (r *planResult) RenderJSON() ([]byte, error) {
	return json.MarshalIndent(r, "", "  ")
}

func (r *planResult) RenderTable() string {
	rows := make([][]string, 0, len(r.Tools))
	var notes []string
	for _, t := range r.Tools {
		rows = append(rows, []string{t.Name, ownerLabel(t.Owner), cloudpolicy.EmptyDash(t.From),
			cloudpolicy.EmptyDash(t.To), actionLabel(t.Action, r.Check)})
		if t.Note != "" {
			notes = append(notes, t.Name+": "+t.Note)
		}
		if t.Action == changeOtherOwner {
			note := fmt.Sprintf("safedep does not change %s. Its owner is %s.", t.Name, t.Owner)
			if len(t.OwnerSteps) > 0 {
				note += " The commands of the owner: " + strings.Join(t.OwnerSteps, ", then ")
			}
			notes = append(notes, note)
		}
	}
	title := fmt.Sprintf("Suite %s", r.Suite)
	if r.Check {
		title += ", plan only, nothing changed"
	}
	if len(r.PathChanged) > 0 {
		notes = append(notes, fmt.Sprintf("PATH changed in %s. Open a new terminal.", strings.Join(r.PathChanged, ", ")))
	}
	return table.New().
		Title(clitui.EscapeText(title)).
		Headers("TOOL", "OWNER", "FROM", "TO", "ACTION").
		Rows(clitui.EscapeCells(rows)...).
		Footer(clitui.EscapeText(strings.Join(notes, "\n"))).
		Render()
}

func actionLabel(action string, check bool) string {
	switch action {
	case changeNone:
		return "up to date"
	case changeOtherOwner:
		return "other owner, no change"
	case changeNotInstalled:
		return "not installed"
	case changeNotInSuite:
		return "not in the suite"
	case changeSkipped:
		return "skipped"
	}
	if check {
		return action
	}
	return action + " done"
}

func (r *planResult) RenderPlain() string {
	var b strings.Builder
	b.WriteString(clitui.PlainRow("check", fmt.Sprint(r.Check)) + "\n")
	b.WriteString(clitui.PlainRow("suite", r.Suite) + "\n")
	b.WriteString(clitui.PlainRow("path_changed", strings.Join(r.PathChanged, ",")) + "\n")
	b.WriteString("tool\towner\tfrom\tto\taction\tnote\towner_steps")
	for _, t := range r.Tools {
		b.WriteString("\n" + clitui.PlainRow(t.Name, t.Owner, t.From, t.To, t.Action, t.Note, strings.Join(t.OwnerSteps, ",")))
	}
	return b.String()
}
