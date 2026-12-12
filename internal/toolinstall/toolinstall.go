// Package toolinstall places verified releases of SafeDep tools in the user
// tool cache. tool install, tool update and setup install share it, so each
// one checks the owners, the manifest and the archives in the same order.
package toolinstall

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/safedep/dry/log"
	"github.com/safedep/dry/release/schema"
	"github.com/safedep/dry/tui"
	"github.com/safedep/dry/tui/prompt"

	"github.com/safedep/cli/internal/cloudmode"
	"github.com/safedep/cli/internal/orchestrator"
	"github.com/safedep/cli/internal/schedule"
	"github.com/safedep/cli/internal/toolcache"
	"github.com/safedep/cli/internal/toolowner"
	"github.com/safedep/cli/internal/toolrelease"
	"github.com/safedep/cli/internal/toolsetup"
	clitui "github.com/safedep/cli/internal/tui"
)

// The changes of a plan row, from the owner and the versions of a tool.
const (
	ChangeNone       = "none"
	ChangeInstall    = "install"
	ChangeUpdate     = "update"
	ChangeDowngrade  = "downgrade"
	ChangeOtherOwner = "other_owner"
	ChangeNotInSuite = "not_in_suite"
)

// PlanChange returns the change that moves a tool of owner from version from
// to version to. An empty owner is a tool that is not installed.
func PlanChange(owner, from, to string) string {
	switch {
	case to == "":
		return ChangeNotInSuite
	case owner == "":
		return ChangeInstall
	case owner != string(toolowner.OwnerSafedep):
		return ChangeOtherOwner
	case toolrelease.Older(from, to):
		return ChangeUpdate
	case toolrelease.Older(to, from):
		return ChangeDowngrade
	}
	return ChangeNone
}

// Installer places tool releases for the current user. New fills it for the
// current user. A test fills it over a temporary home folder.
type Installer struct {
	// UserScope refuses on a managed endpoint.
	UserScope func() error
	// NewClient is called after the offline checks, so a refusal fetches and
	// writes nothing.
	NewClient func(ctx context.Context) (*toolrelease.Client, error)
	Store     *toolcache.Store
	Layout    toolcache.Layout
	Env       toolowner.Env
	// Confirm asks the person a question. It is nil when no person can
	// answer, as in CI or in agent mode.
	Confirm  func(question string) (bool, error)
	Setup    *toolsetup.Service
	Platform string
	// TempDir holds the unpacked archives. Empty is the temporary folder of the OS.
	TempDir string
}

// New returns an Installer for the user of layout.
func New(layout toolcache.Layout) (*Installer, error) {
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
	inst := &Installer{
		UserScope: cloudmode.CheckUserScope,
		NewClient: func(ctx context.Context) (*toolrelease.Client, error) { return NewClient(ctx, layout) },
		Store:     store,
		Layout:    layout,
		Env:       env,
		Setup:     toolsetup.New(store, layout, run, jobs),
		Platform:  platform,
	}
	if clitui.IsInteractive() {
		inst.Confirm = func(question string) (bool, error) { return prompt.Confirm(question, false) }
	}
	return inst, nil
}

// NewClient returns a client of pkg.safedep.io for the user of layout.
func NewClient(ctx context.Context, layout toolcache.Layout) (*toolrelease.Client, error) {
	dirs, err := toolrelease.UserDirs(layout)
	if err != nil {
		return nil, err
	}
	httpClient := &http.Client{Timeout: 10 * time.Minute}
	v, err := toolrelease.NewVerifier(ctx, dirs.Cache, httpClient)
	if err != nil {
		return nil, err
	}
	fetcher := toolrelease.NewHTTPFetcher(httpClient)
	return toolrelease.NewClient(toolrelease.DefaultBaseURL, fetcher, v, dirs), nil
}

// Placed is one release that Place put in the user tool cache.
type Placed struct {
	Tool        string   `json:"tool"`
	Version     string   `json:"version"`
	Link        string   `json:"link"`
	Changed     bool     `json:"changed"`
	PathChanged []string `json:"path_changed"`
}

// Prepare runs the offline checks first, so a refusal fetches and writes
// nothing. Then it syncs the manifest. The caller checks the user scope
// before it reads a receipt.
func (i *Installer) Prepare(ctx context.Context, tools ...string) (*toolrelease.Client, schema.Manifest, error) {
	for _, tool := range tools {
		if err := toolrelease.CheckTool(tool); err != nil {
			return nil, schema.Manifest{}, err
		}
	}
	if len(tools) > 0 {
		if err := i.Owners().Check(i.Confirm, tools...); err != nil {
			return nil, schema.Manifest{}, err
		}
	}
	client, err := i.NewClient(ctx)
	if err != nil {
		return nil, schema.Manifest{}, err
	}
	m, err := client.SyncManifest(ctx)
	if err != nil {
		return nil, schema.Manifest{}, err
	}
	return client, m, nil
}

// Owners finds the copies of the tools on PATH and in the link folder.
func (i *Installer) Owners() toolowner.Finder {
	return LinkFolderFinder(i.Env, i.Layout, i.Store)
}

// LinkFolderFinder finds copies also in the link folder, because a copy
// there from another owner stops an install even when PATH lacks the folder.
func LinkFolderFinder(env toolowner.Env, layout toolcache.Layout, store *toolcache.Store) toolowner.Finder {
	f := toolowner.Finder{Env: env, Receipts: store}
	f.Env.PATH = strings.Join([]string{env.PATH, layout.Links}, pathListSeparator(env.GOOS))
	return f
}

// Accept decides under the lock of the tool cache, from the receipt of the
// tool and the verified release, whether Place installs the release. It
// returns "" to install, or the action to report for a tool that stays.
type Accept func(r *toolcache.Receipt, rel toolcache.Release) string

// Place downloads and verifies one release of tool from m and installs it
// when ok accepts it. A nil ok accepts each release. A non-empty suite goes
// to the receipt in place of the suite of m. It returns the action of ok for
// a release that it does not install.
func (i *Installer) Place(ctx context.Context, client *toolrelease.Client, m schema.Manifest, tool, version, suite string, ok Accept) (*Placed, string, error) {
	dest, err := os.MkdirTemp(i.TempDir, "safedep-tool-")
	if err != nil {
		return nil, "", err
	}
	defer func() {
		if err := os.RemoveAll(dest); err != nil {
			log.Warnf("tool install: remove %s: %v", dest, err)
		}
	}()
	rel, err := client.Download(ctx, m, tool, version, i.Platform, dest)
	if err != nil {
		return nil, "", err
	}
	if suite != "" {
		rel.Suite = suite
	}
	// Another run can change the same receipts, links and startup files.
	store, unlock, err := i.Store.Lock(ctx, WaitNotice)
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
			return &Placed{Tool: tool, Version: rel.Version, PathChanged: []string{}}, action, nil
		}
	}
	changed, err := store.Install(rel)
	if err != nil {
		return nil, "", fmt.Errorf("install %s %s: %w", rel.Tool, rel.Version, err)
	}
	res := &Placed{Tool: rel.Tool, Version: rel.Version, Changed: changed, PathChanged: []string{}}
	for _, f := range rel.Files {
		if f.Link {
			res.Link = filepath.Join(i.Layout.Links, f.Name)
		}
	}

	path, err := store.EnsurePath()
	if errors.Is(err, toolcache.ErrNoStartupFile) {
		line, lerr := store.PathLine()
		if lerr != nil {
			return nil, "", lerr
		}
		tui.Warning("No shell startup file puts %s on PATH. Add this line to the startup file of your shell: %s", i.Layout.Links, line)
		return res, "", nil
	}
	if err != nil {
		return nil, "", fmt.Errorf("put %s on PATH: %w", i.Layout.Links, err)
	}
	res.PathChanged = append(res.PathChanged, path.Changed...)
	return res, "", nil
}

// WaitNotice tells the person that the run waits for the lock of the tool cache.
func WaitNotice() {
	tui.Info("Waiting for another safedep process to finish...")
}

func pathListSeparator(goos string) string {
	if goos == "windows" {
		return ";"
	}
	return ":"
}

// Locked returns a copy of i whose Store and Setup hold the lock of the tool
// cache until the release, so no other run comes between Place and Setup.
func (i *Installer) Locked(ctx context.Context) (*Installer, func(), error) {
	store, unlock, err := i.Store.Lock(ctx, WaitNotice)
	if err != nil {
		return nil, nil, err
	}
	locked := *i
	locked.Store = store
	locked.Setup = i.Setup.WithStore(store)
	return &locked, unlock, nil
}
