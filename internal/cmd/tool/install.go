package tool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/safedep/dry/log"
	"github.com/safedep/dry/release/schema"
	"github.com/safedep/dry/tui"
	"github.com/safedep/dry/tui/prompt"
	"github.com/spf13/cobra"

	"github.com/safedep/cli/internal/app"
	"github.com/safedep/cli/internal/cloudmode"
	"github.com/safedep/cli/internal/orchestrator"
	"github.com/safedep/cli/internal/schedule"
	"github.com/safedep/cli/internal/toolcache"
	"github.com/safedep/cli/internal/toolowner"
	"github.com/safedep/cli/internal/toolrelease"
	"github.com/safedep/cli/internal/toolsetup"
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
			in := installInput{Tool: args[0]}
			if len(args) == 2 {
				in.Version = args[1]
			}
			layout, err := toolcache.UserLayout()
			if err != nil {
				return err
			}
			inst, err := newInstaller(layout)
			if err != nil {
				return err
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
	userScope func() error
	// Called after the offline checks, so a refusal fetches and writes nothing.
	newClient func(ctx context.Context) (*toolrelease.Client, error)
	store     *toolcache.Store
	layout    toolcache.Layout
	env       toolowner.Env
	confirm   func(question string) (bool, error)
	setup     *toolsetup.Service
	platform  string
	tempDir   string
}

func newInstaller(layout toolcache.Layout) (*installer, error) {
	env, err := toolowner.CurrentEnv()
	if err != nil {
		return nil, err
	}
	platform, err := toolrelease.Platform(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		return nil, err
	}
	run := orchestrator.Exec{}
	jobs, err := schedule.New(run)
	if err != nil {
		return nil, err
	}
	store := toolcache.New(layout)
	inst := &installer{
		userScope: cloudmode.CheckUserScope,
		newClient: func(ctx context.Context) (*toolrelease.Client, error) { return newClient(ctx, layout) },
		store:     store,
		layout:    layout,
		env:       env,
		setup:     toolsetup.New(store, layout, run, jobs),
		platform:  platform,
	}
	if clitui.IsInteractive() {
		inst.confirm = func(question string) (bool, error) { return prompt.Confirm(question, false) }
	}
	return inst, nil
}

type installResult struct {
	Tool        string   `json:"tool"`
	Version     string   `json:"version"`
	Link        string   `json:"link"`
	Changed     bool     `json:"changed"`
	PathChanged []string `json:"path_changed"`
}

func (i *installer) install(ctx context.Context, in installInput) (*installResult, error) {
	if err := i.userScope(); err != nil {
		return nil, err
	}
	client, m, err := i.prepare(ctx, in.Tool)
	if err != nil {
		return nil, err
	}
	res, _, err := i.place(ctx, client, m, in.Tool, in.Version, nil)
	return res, err
}

func (i *installer) checkInstall(ctx context.Context, in installInput) (*planResult, error) {
	if err := i.userScope(); err != nil {
		return nil, err
	}
	_, m, err := i.prepare(ctx, in.Tool)
	if err != nil {
		return nil, err
	}
	to, err := toolrelease.Resolve(m, in.Tool, in.Version)
	if err != nil {
		return nil, err
	}
	p := toolPlan{Name: in.Tool, To: to}
	r, err := i.store.Receipt(in.Tool)
	switch {
	case err == nil:
		p.Owner, p.From = string(toolowner.OwnerSafedep), r.Version
	case !errors.Is(err, toolcache.ErrNoReceipt):
		return nil, err
	}
	p.Action = planChange(p.Owner, p.From, p.To)
	return &planResult{Check: true, Suite: m.Suite, Tools: []toolPlan{p}, PathChanged: []string{}}, nil
}

// prepare runs the offline checks first, so a refusal fetches and writes
// nothing. The caller checks the user scope before it reads a receipt.
func (i *installer) prepare(ctx context.Context, tools ...string) (*toolrelease.Client, schema.Manifest, error) {
	for _, tool := range tools {
		if err := toolrelease.CheckTool(tool); err != nil {
			return nil, schema.Manifest{}, err
		}
	}
	if len(tools) > 0 {
		if err := i.owners().Check(i.confirm, tools...); err != nil {
			return nil, schema.Manifest{}, err
		}
	}
	client, err := i.newClient(ctx)
	if err != nil {
		return nil, schema.Manifest{}, err
	}
	m, err := client.SyncManifest(ctx)
	if err != nil {
		return nil, schema.Manifest{}, err
	}
	return client, m, nil
}

// A copy in the link folder from another owner stops an install even when PATH lacks the folder.
func (i *installer) owners() toolowner.Finder {
	return linkFolderFinder(i.env, i.layout, i.store)
}

func linkFolderFinder(env toolowner.Env, layout toolcache.Layout, store *toolcache.Store) toolowner.Finder {
	f := toolowner.Finder{Env: env, Receipts: store}
	f.Env.PATH = strings.Join([]string{env.PATH, layout.Links}, pathListSeparator(env.GOOS))
	return f
}

// accept decides under the lock of the tool cache, from the receipt of the
// tool and the verified release, whether place installs the release. It
// returns "" to install, or the action to report for a tool that stays.
type accept func(r *toolcache.Receipt, rel toolcache.Release) string

// place downloads and verifies one release of tool from m and installs it
// when ok accepts it. A nil ok accepts each release. It returns the action
// of ok for a release that it does not install.
func (i *installer) place(ctx context.Context, client *toolrelease.Client, m schema.Manifest, tool, version string, ok accept) (*installResult, string, error) {
	dest, err := os.MkdirTemp(i.tempDir, "safedep-tool-")
	if err != nil {
		return nil, "", err
	}
	defer func() {
		if err := os.RemoveAll(dest); err != nil {
			log.Warnf("tool install: remove %s: %v", dest, err)
		}
	}()
	rel, err := client.Download(ctx, m, tool, version, i.platform, dest)
	if err != nil {
		return nil, "", err
	}
	// Another run can change the same receipts, links and startup files.
	store, unlock, err := i.store.Lock(ctx, waitNotice)
	if err != nil {
		return nil, "", err
	}
	defer unlock()
	if ok != nil {
		var current *toolcache.Receipt
		r, err := store.Receipt(tool)
		switch {
		case err == nil:
			current = &r
		case !errors.Is(err, toolcache.ErrNoReceipt):
			return nil, "", err
		}
		if action := ok(current, rel); action != "" {
			return &installResult{Tool: tool, Version: rel.Version, PathChanged: []string{}}, action, nil
		}
	}
	changed, err := store.Install(rel)
	if err != nil {
		return nil, "", fmt.Errorf("install %s %s: %w", rel.Tool, rel.Version, err)
	}
	res := &installResult{Tool: rel.Tool, Version: rel.Version, Changed: changed, PathChanged: []string{}}
	for _, f := range rel.Files {
		if f.Link {
			res.Link = filepath.Join(i.layout.Links, f.Name)
		}
	}

	path, err := store.EnsurePath()
	if errors.Is(err, toolcache.ErrNoStartupFile) {
		line, lerr := store.PathLine()
		if lerr != nil {
			return nil, "", lerr
		}
		tui.Warning("No shell startup file puts %s on PATH. Add this line to the startup file of your shell: %s", i.layout.Links, line)
		return res, "", nil
	}
	if err != nil {
		return nil, "", fmt.Errorf("put %s on PATH: %w", i.layout.Links, err)
	}
	res.PathChanged = append(res.PathChanged, path.Changed...)
	return res, "", nil
}

func waitNotice() {
	tui.Info("safedep waits for another safedep run to finish")
}

func pathListSeparator(goos string) string {
	if goos == "windows" {
		return ";"
	}
	return ":"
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
