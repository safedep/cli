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
	"github.com/safedep/cli/internal/toolinstall"
	"github.com/safedep/cli/internal/toolowner"
	"github.com/safedep/cli/internal/toolrelease"
	"github.com/safedep/cli/internal/toolstate"
	clitui "github.com/safedep/cli/internal/tui"
)

const (
	changeNotInstalled = "not_installed"
	changeRepair       = "repair"
	changeSkipped      = "skipped"
	changeFailed       = "failed"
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
			inst, err := userInstaller()
			if err != nil {
				return err
			}
			res, err := inst.update(cmd.Context(), check)
			if res != nil {
				if perr := a.Output.Print(res); perr != nil && err == nil {
					return perr
				}
			}
			return err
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
	Name       string   `json:"name"`
	Owner      string   `json:"owner"`
	From       string   `json:"from"`
	To         string   `json:"to"`
	Action     string   `json:"action"`
	Note       string   `json:"note,omitempty"`
	OwnerSteps []string `json:"owner_steps,omitempty"`

	missing bool
}

func newPlan(t toolstate.Tool) toolPlan {
	p := toolPlan{Name: t.Name, Owner: t.Owner, From: t.Version, missing: t.Integrity == toolstate.IntegrityMissing}
	if t.Receipt() == nil {
		for _, c := range t.Copies {
			p.OwnerSteps = append(p.OwnerSteps, c.Steps...)
		}
	}
	return p
}

func (i *installer) update(ctx context.Context, check bool) (*planResult, error) {
	if err := i.UserScope(); err != nil {
		return nil, err
	}
	tools, err := i.inspector().Tools(nil)
	if err != nil {
		return nil, err
	}
	base, err := toolstate.BaseSuite(tools)
	if err != nil {
		return nil, err
	}
	plans := make([]toolPlan, 0, len(tools))
	var owned []string
	for _, t := range tools {
		plans = append(plans, newPlan(t))
		if t.Receipt() != nil {
			owned = append(owned, t.Name)
		}
	}
	client, m, err := i.Prepare(ctx, owned...)
	if err != nil {
		return nil, err
	}
	// A replayed old manifest, for example after a person deleted the floor
	// record, must not move the tools back.
	if base != "" {
		cmp, err := toolrelease.CompareSuites(m.Suite, base)
		if err != nil {
			return nil, fmt.Errorf("tool manifest: %w", err)
		}
		if cmp < 0 {
			return nil, &suiteRollbackError{Manifest: m.Suite, Base: base}
		}
	}
	res := &planResult{Check: check, Suite: m.Suite, Tools: plans, PathChanged: []string{}}
	for n := range res.Tools {
		planUpdate(&res.Tools[n], m)
	}
	if check {
		return res, nil
	}
	changed := false
	for n := range res.Tools {
		p := &res.Tools[n]
		did, err := i.apply(ctx, client, m, p, res)
		if err != nil {
			p.Action = changeFailed
			res.Tools = res.Tools[:n+1]
			if changed {
				err = &partialUpdateError{Tool: p.Name, Err: err}
			}
			return res, err
		}
		changed = changed || did
	}
	return res, nil
}

func planUpdate(p *toolPlan, m schema.Manifest) {
	p.To, _ = toolrelease.Latest(m, p.Name)
	p.Action = toolinstall.PlanChange(p.Owner, p.From, p.To)
	switch {
	case p.Owner == "":
		p.Action = changeNotInstalled
	case p.Action == toolinstall.ChangeDowngrade:
		// The suite does not allow every version above it, so a repair of such a version can be refused.
		p.Note = fmt.Sprintf("The suite names %s. tool update does not move a tool to a lower version.", p.To)
		if p.missing {
			p.Note += fmt.Sprintf(" The link or the binary of %s is gone. Run safedep tool install %s to install the version of the suite.", p.Name, p.Name)
		}
		p.Action, p.To = toolinstall.ChangeNone, p.From
	case p.Action == toolinstall.ChangeNone && p.missing:
		p.Action = changeRepair
	}
}

func (i *installer) apply(ctx context.Context, client *toolrelease.Client, m schema.Manifest, p *toolPlan, res *planResult) (changed bool, err error) {
	var version string
	switch p.Action {
	case toolinstall.ChangeUpdate:
	case changeRepair:
		version = p.From
	case toolinstall.ChangeNone:
		return i.moveSuite(ctx, m, p)
	default:
		return false, nil
	}
	placed, kept, err := i.Place(ctx, client, m, p.Name, version, "", keepUnless(p.Action, p.From))
	if err != nil {
		return false, err
	}
	switch kept {
	case "":
		p.To = placed.Version
		res.PathChanged = appendNew(res.PathChanged, placed.PathChanged...)
		return true, nil
	case changeSkipped:
		p.Action, p.To, p.Note = changeSkipped, p.From, noteChanged
	default:
		p.Action, p.To = kept, p.From
		p.Note = fmt.Sprintf("No newer version than %s has an archive for this platform.", p.From)
	}
	return false, nil
}

func (i *installer) moveSuite(ctx context.Context, m schema.Manifest, p *toolPlan) (changed bool, err error) {
	if m.Tools[p.Name].Version != p.From {
		return false, nil
	}
	store, unlock, err := i.Store.Lock(ctx, toolinstall.WaitNotice)
	if err != nil {
		return false, err
	}
	defer unlock()
	err = store.RecordSuite(p.Name, p.From, m.Suite)
	if errors.Is(err, toolcache.ErrReceiptChanged) {
		p.Action, p.Note = changeSkipped, noteChanged
		return false, nil
	}
	return err == nil, err
}

const noteChanged = "Another safedep run changed the tool after the plan."

func keepUnless(action, from string) toolinstall.Accept {
	return func(r *toolcache.Receipt, rel toolcache.Release) string {
		switch {
		case r == nil || r.Version != from:
			return changeSkipped
		// The fallback of a version with no archive for this platform can give a lower version.
		case action == toolinstall.ChangeUpdate && !toolrelease.Older(from, rel.Version):
			return toolinstall.ChangeNone
		}
		return ""
	}
}

// partialUpdateError has no Unwrap. Tools changed before the failure, so a
// refusal inside it must not give the exit code of a refusal that changed nothing.
type partialUpdateError struct {
	Tool string
	Err  error
}

var _ usefulerror.UsefulError = (*partialUpdateError)(nil)

func (e *partialUpdateError) Error() string { return e.HumanError() }

func (e *partialUpdateError) HumanError() string {
	cause := e.Err.Error()
	var u usefulerror.UsefulError
	if errors.As(e.Err, &u) {
		cause = u.HumanError()
	}
	return fmt.Sprintf("safedep tool update changed other tools and then stopped at %s: %s", e.Tool, cause)
}

func (e *partialUpdateError) Help() string {
	return "The result lists each tool that changed. Fix the cause, then run safedep tool update again."
}

func (e *partialUpdateError) AdditionalHelp() string { return "" }

func (e *partialUpdateError) ReferenceURL() string { return "" }

func (e *partialUpdateError) Code() string {
	var u usefulerror.UsefulError
	if errors.As(e.Err, &u) {
		return u.Code()
	}
	return "unknown"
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
		if t.Action == toolinstall.ChangeOtherOwner {
			note := fmt.Sprintf("safedep does not change %s. Its owner is %s.", t.Name, t.Owner)
			if len(t.OwnerSteps) > 0 {
				note += " The commands of the owner: " + strings.Join(t.OwnerSteps, ", then ")
			}
			notes = append(notes, note)
		}
	}
	title := "Suite " + r.Suite
	if r.Suite == "" {
		title = "Version outside the suite"
	}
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
	case toolinstall.ChangeNone:
		return "up to date"
	case toolinstall.ChangeOtherOwner:
		return "other owner, no change"
	case changeNotInstalled:
		return "not installed"
	case toolinstall.ChangeNotInSuite:
		return "not in the suite"
	case changeSkipped:
		return "skipped"
	case changeFailed:
		return "failed"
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
