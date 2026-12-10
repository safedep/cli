package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/safedep/cli/internal/app"
	"github.com/safedep/cli/internal/cloudmode"
	"github.com/safedep/cli/internal/toolcache"
	"github.com/safedep/cli/internal/toolinstall"
	"github.com/safedep/cli/internal/toolrelease"
	"github.com/safedep/cli/internal/toolstate"
	clitui "github.com/safedep/cli/internal/tui"
)

func installCmd(a *app.App) *cobra.Command {
	var check bool
	cmd := &cobra.Command{
		Use:   "install <tool> [version]",
		Short: "Install a SafeDep tool for the current user",
		Long: "Install a verified release of a SafeDep tool and put it on PATH. A copy of the tool " +
			"that another owner installed, or a managed endpoint, stops the install with exit code 3.",
		Args: cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			inst, err := userInstaller()
			if err != nil {
				return err
			}
			in := installInput{Tool: args[0]}
			if len(args) == 2 {
				in.Version = args[1]
			}
			if check {
				plan, err := inst.checkInstall(cmd.Context(), in)
				if err != nil {
					return err
				}
				return a.Output.Print(plan)
			}
			res, err := inst.install(cmd.Context(), in)
			if err != nil {
				return err
			}
			return a.Output.Print(res)
		},
	}
	cmd.Flags().BoolVar(&check, "check", false, "print the plan and change no tool file, link or PATH")
	return cmd
}

type installInput struct {
	Tool    string
	Version string
}

type installer struct {
	*toolinstall.Installer
}

var userScope = cloudmode.CheckUserScope

func userInstaller() (*installer, error) {
	// A managed endpoint refuses before a home folder or a scheduler error can hide the refusal.
	if err := userScope(); err != nil {
		return nil, err
	}
	layout, err := toolcache.UserLayout()
	if err != nil {
		return nil, err
	}
	inst, err := toolinstall.New(layout)
	if err != nil {
		return nil, err
	}
	return &installer{inst}, nil
}

func (i *installer) inspector() *toolstate.Inspector {
	return &toolstate.Inspector{Store: i.Store, Layout: i.Layout, Env: i.Env}
}

type installResult toolinstall.Placed

func (i *installer) install(ctx context.Context, in installInput) (*installResult, error) {
	if err := i.UserScope(); err != nil {
		return nil, err
	}
	client, m, err := i.Prepare(ctx, in.Tool)
	if err != nil {
		return nil, err
	}
	res, _, err := i.Place(ctx, client, m, in.Tool, in.Version, "", nil)
	if err != nil {
		return nil, err
	}
	return (*installResult)(res), nil
}

func (i *installer) checkInstall(ctx context.Context, in installInput) (*planResult, error) {
	if err := i.UserScope(); err != nil {
		return nil, err
	}
	_, m, err := i.Prepare(ctx, in.Tool)
	if err != nil {
		return nil, err
	}
	to, err := toolrelease.Resolve(m, in.Tool, in.Version)
	if err != nil {
		return nil, err
	}
	t, err := i.inspector().Tool(nil, in.Tool)
	if err != nil {
		return nil, err
	}
	p := newPlan(t)
	p.To = to
	p.Action = toolinstall.PlanChange(p.Owner, p.From, p.To)
	res := &planResult{Check: true, Tools: []toolPlan{p}, PathChanged: []string{}}
	if m.Tools[in.Tool].Version == to {
		res.Suite = m.Suite
	}
	return res, nil
}

func (r *installResult) RenderJSON() ([]byte, error) {
	return json.MarshalIndent(r, "", "  ")
}

func (r *installResult) RenderTable() string {
	var b strings.Builder
	state := "is up to date"
	if r.Changed {
		state = "is installed"
	}
	fmt.Fprintf(&b, "%s %s %s at %s", r.Tool, r.Version, state, r.Link)
	if len(r.PathChanged) > 0 {
		fmt.Fprintf(&b, "\nPATH changed in %s. Open a new terminal to use %s.", strings.Join(r.PathChanged, ", "), r.Tool)
	}
	return clitui.EscapeText(b.String())
}

func (r *installResult) RenderPlain() string {
	return strings.Join([]string{
		clitui.PlainRow("tool", r.Tool),
		clitui.PlainRow("version", r.Version),
		clitui.PlainRow("link", r.Link),
		clitui.PlainRow("changed", fmt.Sprint(r.Changed)),
		clitui.PlainRow("path_changed", strings.Join(r.PathChanged, ",")),
	}, "\n")
}
