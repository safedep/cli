package tool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/safedep/dry/tui/table"
	"github.com/spf13/cobra"

	"github.com/safedep/cli/internal/app"
	"github.com/safedep/cli/internal/cloudpolicy"
	"github.com/safedep/cli/internal/toolcache"
	"github.com/safedep/cli/internal/toolowner"
	"github.com/safedep/cli/internal/toolrelease"
	clitui "github.com/safedep/cli/internal/tui"
)

const changeNotInstalled = "not_installed"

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
	// OwnerSteps are the commands of the owner of a tool that safedep does not own.
	OwnerSteps []string `json:"owner_steps,omitempty"`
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
	plans, owned, err := i.owned()
	if err != nil {
		return nil, err
	}
	client, m, err := i.prepare(ctx, owned...)
	if err != nil {
		return nil, err
	}
	res := &planResult{Check: check, Suite: m.Suite, Tools: plans, PathChanged: []string{}}
	for n := range res.Tools {
		p := &res.Tools[n]
		p.To, _ = toolrelease.Latest(m, p.Name)
		p.Action = planChange(p.Owner, p.From, p.To)
		if p.Owner == "" {
			p.Action = changeNotInstalled
		}
	}
	if check {
		return res, nil
	}
	for n := range res.Tools {
		p := &res.Tools[n]
		switch p.Action {
		case changeUpdate, changeDowngrade:
			placed, err := i.place(ctx, client, m, p.Name, "")
			if err != nil {
				return nil, err
			}
			p.To = placed.Version
			res.PathChanged = appendNew(res.PathChanged, placed.PathChanged...)
		case changeNone:
			// The version stays, so the receipt moves to the new suite alone.
			if m.Tools[p.Name].Version == p.To {
				if err := i.store.RecordSuite(p.Name, m.Suite); err != nil {
					return nil, err
				}
			}
		}
	}
	return res, nil
}

// owned returns a plan row for each tool of the catalog with its owner and
// installed version, and the tools that safedep owns. It reads local files only.
func (i *installer) owned() ([]toolPlan, []string, error) {
	finder := i.owners()
	var plans []toolPlan
	var owned []string
	for _, name := range toolrelease.Tools() {
		p := toolPlan{Name: name}
		r, err := i.store.Receipt(name)
		switch {
		case err == nil:
			p.Owner, p.From = string(toolowner.OwnerSafedep), r.Version
			owned = append(owned, name)
		case errors.Is(err, toolcache.ErrNoReceipt):
			copies, err := finder.Find(name)
			if err != nil {
				return nil, nil, err
			}
			if len(copies) > 0 {
				p.Owner = string(copies[0].Owner)
			}
			for _, c := range copies {
				p.OwnerSteps = append(p.OwnerSteps, c.Steps...)
			}
		default:
			return nil, nil, err
		}
		plans = append(plans, p)
	}
	return plans, owned, nil
}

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
	b.WriteString("tool\towner\tfrom\tto\taction\towner_steps")
	for _, t := range r.Tools {
		b.WriteString("\n" + clitui.PlainRow(t.Name, t.Owner, t.From, t.To, t.Action, strings.Join(t.OwnerSteps, ",")))
	}
	return b.String()
}
