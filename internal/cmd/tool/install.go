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
	"github.com/safedep/dry/tui"
	"github.com/safedep/dry/tui/prompt"
	"github.com/spf13/cobra"

	"github.com/safedep/cli/internal/app"
	"github.com/safedep/cli/internal/toolcache"
	"github.com/safedep/cli/internal/toolowner"
	"github.com/safedep/cli/internal/toolrelease"
	clitui "github.com/safedep/cli/internal/tui"
)

func installCmd(a *app.App) *cobra.Command {
	return &cobra.Command{
		Use:   "install <tool> [version]",
		Short: "Install a SafeDep tool for the current user",
		Long: "Install safedep, pmg or vet for the current user. The command verifies the tool manifest, " +
			"picks the current version of the manifest (or the version you name), and verifies the " +
			"archive: the Sigstore signature of its checksums.txt against the identity pin of the tool, " +
			"then its digest. It puts the files in the user tool cache, links the binary in the user link " +
			"folder and puts that folder on PATH. A copy of the tool on PATH that another owner installed, " +
			"such as Homebrew or npm, stops the install with exit code 3. The command names the commands " +
			"that remove that copy and changes nothing. A tool outside the catalog and a version that the " +
			"manifest refuses also give exit code 3.",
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
			res, err := inst.install(cmd.Context(), in)
			if err != nil {
				return err
			}
			return a.Output.Print(res)
		},
	}
}

type installInput struct {
	Tool    string
	Version string
}

// installer holds the collaborators of one install. A check of the install
// mode chooses the layout before newInstaller builds the store.
type installer struct {
	// newClient builds the client after the checks that need no network,
	// because the client fetches the Sigstore trusted root and writes the
	// CLI cache.
	newClient func(ctx context.Context) (*toolrelease.Client, error)
	store     *toolcache.Store
	layout    toolcache.Layout
	env       toolowner.Env
	confirm   func(question string) (bool, error)
	platform  string
	// tempDir holds the unpacked archive until toolcache copies it. Empty
	// is the temporary folder of the OS.
	tempDir string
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
	inst := &installer{
		newClient: func(ctx context.Context) (*toolrelease.Client, error) { return newClient(ctx, layout) },
		store:     toolcache.New(layout),
		layout:    layout,
		env:       env,
		platform:  platform,
	}
	// Without a terminal, as in CI, an agent or the install script, the
	// owner check refuses at once and the exit code tells the caller.
	if clitui.IsInteractive() {
		inst.confirm = func(question string) (bool, error) { return prompt.Confirm(question, false) }
	}
	return inst, nil
}

type installResult struct {
	Tool    string `json:"tool"`
	Version string `json:"version"`
	// Link is the entry in the user link folder that runs the tool.
	Link    string `json:"link"`
	Changed bool   `json:"changed"`
	// PathChanged names each startup file, or the Windows user PATH, that
	// the install edited to put the link folder on PATH.
	PathChanged []string `json:"path_changed"`
}

// install runs the steps in this order: the owner check, the manifest sync,
// the download and its checks, the placement in the tool cache, and PATH.
// The tool check and the owner check come first, so a refusal fetches and
// writes nothing.
func (i *installer) install(ctx context.Context, in installInput) (*installResult, error) {
	if err := toolrelease.CheckTool(in.Tool); err != nil {
		return nil, err
	}
	// The link folder joins the PATH of the check. A file there that
	// another owner placed stops the install, also when PATH lacks the
	// folder.
	owners := toolowner.Finder{Env: i.env, Receipts: i.store}
	owners.Env.PATH = strings.Join([]string{i.env.PATH, i.layout.Links}, pathListSeparator(i.env.GOOS))
	if err := owners.Check(i.confirm, in.Tool); err != nil {
		return nil, err
	}

	client, err := i.newClient(ctx)
	if err != nil {
		return nil, err
	}
	m, err := client.SyncManifest(ctx)
	if err != nil {
		return nil, err
	}
	dest, err := os.MkdirTemp(i.tempDir, "safedep-tool-")
	if err != nil {
		return nil, err
	}
	defer func() {
		if err := os.RemoveAll(dest); err != nil {
			log.Warnf("tool install: remove %s: %v", dest, err)
		}
	}()
	rel, err := client.Download(ctx, m, in.Tool, in.Version, i.platform, dest)
	if err != nil {
		return nil, err
	}
	// One lock spans the install and the PATH edit, because another run can
	// change the same receipts, links and startup files. The wait has no
	// bound, so the line tells the person why the command does not finish.
	store, unlock, err := i.store.Lock(ctx, func() {
		tui.Info("safedep waits for another safedep run to finish")
	})
	if err != nil {
		return nil, err
	}
	defer unlock()
	changed, err := store.Install(rel)
	if err != nil {
		return nil, fmt.Errorf("install %s %s: %w", rel.Tool, rel.Version, err)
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
			return nil, lerr
		}
		tui.Warning("No shell startup file puts %s on PATH. Add this line to the startup file of your shell: %s", i.layout.Links, line)
		return res, nil
	}
	if err != nil {
		return nil, fmt.Errorf("put %s on PATH: %w", i.layout.Links, err)
	}
	res.PathChanged = append(res.PathChanged, path.Changed...)
	return res, nil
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
