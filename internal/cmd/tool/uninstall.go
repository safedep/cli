package tool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/safedep/dry/usefulerror"
	"github.com/spf13/cobra"

	"github.com/safedep/cli/internal/app"
	"github.com/safedep/cli/internal/toolcache"
	"github.com/safedep/cli/internal/toolinstall"
	"github.com/safedep/cli/internal/toolowner"
	clitui "github.com/safedep/cli/internal/tui"
)

func uninstallCmd(a *app.App) *cobra.Command {
	var check bool
	cmd := &cobra.Command{
		Use:   "uninstall <tool>",
		Short: "Remove a SafeDep tool that this CLI installed",
		Long: "Undo each change that the receipt of the tool names. A tool of another owner, " +
			"or a managed endpoint, stops the command with exit code 3.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			layout, err := toolcache.UserLayout()
			if err != nil {
				return err
			}
			inst, err := newInstaller(layout)
			if err != nil {
				return err
			}
			res, err := inst.uninstall(cmd.Context(), args[0], check)
			if err != nil {
				return err
			}
			return a.Output.Print(res)
		},
	}
	cmd.Flags().BoolVar(&check, "check", false, "print what the command would remove and change nothing")
	return cmd
}

type uninstallResult struct {
	Tool    string `json:"tool"`
	Version string `json:"version"`
	Check   bool   `json:"check"`
	// Removed holds the paths that the command removed, or with Check the
	// paths that the receipt names.
	Removed []string   `json:"removed"`
	Kept    []string   `json:"kept"`
	Setup   [][]string `json:"setup"`
}

func (i *installer) uninstall(ctx context.Context, tool string, check bool) (*uninstallResult, error) {
	if err := i.UserScope(); err != nil {
		return nil, err
	}
	if err := checkCatalogTool(tool); err != nil {
		return nil, err
	}
	// A tool of another owner refuses before the lock, which creates the tool cache.
	if _, err := i.Store.Receipt(tool); errors.Is(err, toolcache.ErrNoReceipt) {
		return nil, i.notOwned(tool, err)
	}
	store := i.Store
	if !check {
		// The receipt that the uninstall undoes is the one read under the lock.
		locked, unlock, err := i.Store.Lock(ctx, toolinstall.WaitNotice)
		if err != nil {
			return nil, err
		}
		defer unlock()
		store = locked
	}
	r, err := store.Receipt(tool)
	if errors.Is(err, toolcache.ErrNoReceipt) {
		return nil, i.notOwned(tool, err)
	}
	if err != nil {
		return nil, err
	}
	res := &uninstallResult{Tool: tool, Version: r.Version, Check: check, Removed: []string{}, Kept: []string{}, Setup: [][]string{}}
	for n := len(r.Actions) - 1; n >= 0; n-- {
		if a := r.Actions[n]; a.Kind == toolcache.ActionSetup {
			res.Setup = append(res.Setup, a.Args)
		} else if check {
			res.Removed = append(res.Removed, a.Path)
		}
	}
	if check {
		return res, nil
	}
	out, err := store.Uninstall(tool, i.Setup.Undo(ctx, tool))
	if err != nil {
		return nil, fmt.Errorf("uninstall %s: %w", tool, err)
	}
	res.Removed = append(res.Removed, out.Removed...)
	res.Kept = append(res.Kept, out.Kept...)
	return res, nil
}

func (i *installer) notOwned(tool string, cause error) error {
	copies, err := i.Owners().Find(tool)
	if err != nil {
		return err
	}
	if len(copies) > 0 {
		return &toolowner.OwnedByOtherError{Tool: tool, Copies: copies}
	}
	return usefulerror.NewUsefulError().
		Wrap(cause).
		WithCode(usefulerror.ErrNotFound).
		WithHumanError(fmt.Sprintf("%s is not installed.", tool)).
		WithHelp("Run safedep tool list to see the installed tools.")
}

func (r *uninstallResult) RenderJSON() ([]byte, error) {
	return json.MarshalIndent(r, "", "  ")
}

func (r *uninstallResult) RenderTable() string {
	var b strings.Builder
	if r.Check {
		fmt.Fprintf(&b, "safedep would remove %s %s and its receipt. Nothing changed.", r.Tool, r.Version)
		for _, args := range r.Setup {
			fmt.Fprintf(&b, "\nUndo: %s %s", r.Tool, strings.Join(args, " "))
		}
		for _, p := range r.Removed {
			fmt.Fprintf(&b, "\nRemove: %s", p)
		}
		return clitui.EscapeText(b.String())
	}
	fmt.Fprintf(&b, "%s %s is uninstalled.", r.Tool, r.Version)
	if len(r.Kept) > 0 {
		fmt.Fprintf(&b, "\nsafedep kept these paths, because it did not place what they hold now: %s", strings.Join(r.Kept, ", "))
	}
	return clitui.EscapeText(b.String())
}

func (r *uninstallResult) RenderPlain() string {
	setup := make([]string, 0, len(r.Setup))
	for _, args := range r.Setup {
		setup = append(setup, strings.Join(args, " "))
	}
	return strings.Join([]string{
		clitui.PlainRow("tool", r.Tool),
		clitui.PlainRow("version", r.Version),
		clitui.PlainRow("check", fmt.Sprint(r.Check)),
		clitui.PlainRow("removed", strings.Join(r.Removed, ",")),
		clitui.PlainRow("kept", strings.Join(r.Kept, ",")),
		clitui.PlainRow("setup", strings.Join(setup, ",")),
	}, "\n")
}
