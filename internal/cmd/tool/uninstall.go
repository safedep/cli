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
	"github.com/safedep/cli/internal/toolrelease"
	"github.com/safedep/cli/internal/toolsetup"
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
			inst, err := userInstaller()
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
	Tool     string     `json:"tool"`
	Version  string     `json:"version"`
	Check    bool       `json:"check"`
	Removed  []string   `json:"removed"`
	Kept     []string   `json:"kept"`
	Leftover []string   `json:"leftover"`
	Setup    [][]string `json:"setup"`
}

func (i *installer) uninstall(ctx context.Context, tool string, check bool) (*uninstallResult, error) {
	if err := i.UserScope(); err != nil {
		return nil, err
	}
	if err := toolrelease.CheckTool(tool); err != nil {
		return nil, err
	}
	// A tool of another owner refuses before the lock, which creates the tool cache.
	r, err := i.Store.Receipt(tool)
	switch {
	case errors.Is(err, toolcache.ErrNoReceipt):
		return nil, i.notOwned(tool, err)
	case err != nil:
		return nil, err
	case check:
		res := newUninstallResult(r, true)
		for n := len(r.Actions) - 1; n >= 0; n-- {
			if a := r.Actions[n]; a.Kind != toolcache.ActionSetup {
				res.Removed = append(res.Removed, a.Path)
			}
		}
		return res, nil
	}
	r, out, err := i.Setup.Uninstall(ctx, tool, toolinstall.WaitNotice)
	if errors.Is(err, toolcache.ErrNoReceipt) {
		return nil, i.notOwned(tool, err)
	}
	if err != nil {
		return nil, err
	}
	return uninstalled(r, out), nil
}

func newUninstallResult(r toolcache.Receipt, check bool) *uninstallResult {
	return &uninstallResult{Tool: r.Tool, Version: r.Version, Check: check, Removed: []string{}, Kept: []string{},
		Leftover: []string{}, Setup: toolsetup.SetupActions(r)}
}

func uninstalled(r toolcache.Receipt, out toolcache.UninstallResult) *uninstallResult {
	res := newUninstallResult(r, false)
	res.Removed = append(res.Removed, out.Removed...)
	res.Kept = append(res.Kept, out.Kept...)
	res.Leftover = append(res.Leftover, out.Leftover...)
	return res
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
			fmt.Fprintf(&b, "\nUndo the setup step: %s %s", r.Tool, strings.Join(args, " "))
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
	if len(r.Leftover) > 0 {
		fmt.Fprintf(&b, "\nThe running safedep holds these copies. Delete them after safedep exits: %s", strings.Join(r.Leftover, ", "))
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
		clitui.PlainRow("leftover", strings.Join(r.Leftover, ",")),
		clitui.PlainRow("setup", strings.Join(setup, ",")),
	}, "\n")
}
