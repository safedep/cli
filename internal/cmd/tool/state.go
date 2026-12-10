package tool

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/safedep/dry/release/schema"
	"github.com/safedep/dry/usefulerror"

	"github.com/safedep/cli/internal/toolcache"
	"github.com/safedep/cli/internal/toolinstall"
	"github.com/safedep/cli/internal/toolowner"
	"github.com/safedep/cli/internal/toolrelease"
	"github.com/safedep/cli/internal/toolupdate"
)

const (
	integrityVerified = "verified"
	integrityTampered = "tampered"
	integrityMissing  = "missing"
)

type inspector struct {
	store  *toolcache.Store
	layout toolcache.Layout
	env    toolowner.Env
	dirs   toolrelease.Dirs
}

func newInspector() (*inspector, error) {
	layout, err := toolcache.UserLayout()
	if err != nil {
		return nil, err
	}
	env, err := toolowner.CurrentEnv()
	if err != nil {
		return nil, err
	}
	dirs, err := toolrelease.UserDirs(layout)
	if err != nil {
		return nil, err
	}
	return &inspector{store: toolcache.New(layout), layout: layout, env: env, dirs: dirs}, nil
}

func (i *inspector) manifest(ctx context.Context) (*schema.Manifest, error) {
	m, err := toolrelease.CachedManifest(ctx, i.dirs)
	if errors.Is(err, toolrelease.ErrNoCachedManifest) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &m, nil
}

func noManifestError(err error) error {
	return usefulerror.NewUsefulError().
		Wrap(err).
		WithCode(usefulerror.ErrNotFound).
		WithHumanError("No verified tool manifest is in the cache.").
		WithHelp("Run safedep tool manifest sync, then run this command again.")
}

type manifestInfo struct {
	Channel   string    `json:"channel"`
	Serial    uint64    `json:"serial"`
	Suite     string    `json:"suite"`
	IssuedAt  time.Time `json:"issued_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

func newManifestInfo(m *schema.Manifest) *manifestInfo {
	if m == nil {
		return nil
	}
	return &manifestInfo{Channel: m.Channel, Serial: m.Serial, Suite: m.Suite, IssuedAt: m.IssuedAt, ExpiresAt: m.ExpiresAt}
}

type toolState struct {
	Name      string             `json:"name"`
	Owner     string             `json:"owner"`
	Version   string             `json:"version"`
	Suite     string             `json:"suite"`
	Path      string             `json:"path"`
	Integrity string             `json:"integrity"`
	Manifest  *toolManifest      `json:"manifest"`
	Outdated  bool               `json:"outdated"`
	Update    *toolupdate.Update `json:"update,omitempty"`
	Copies    []copyState        `json:"copies"`

	receipt *toolcache.Receipt
}

type toolManifest struct {
	Latest string `json:"latest"`
	State  string `json:"state"`
}

type copyState struct {
	Path    string   `json:"path"`
	Owner   string   `json:"owner"`
	Channel string   `json:"channel"`
	Package string   `json:"package,omitempty"`
	Shadow  bool     `json:"shadow"`
	Steps   []string `json:"steps,omitempty"`
}

func (i *inspector) tools(m *schema.Manifest) ([]toolState, error) {
	names := toolrelease.Tools()
	out := make([]toolState, 0, len(names))
	for _, name := range names {
		s, err := i.tool(m, name)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}

func (i *inspector) tool(m *schema.Manifest, name string) (toolState, error) {
	s := toolState{Name: name, Copies: []copyState{}}
	r, err := i.store.Receipt(name)
	switch {
	case err == nil:
		s.receipt = &r
		s.Owner, s.Version, s.Suite = string(toolowner.OwnerSafedep), r.Version, r.Suite
		s.Path = linkPath(r)
	case !errors.Is(err, toolcache.ErrNoReceipt):
		return toolState{}, err
	}

	copies, err := toolinstall.LinkFolderFinder(i.env, i.layout, i.store).Find(name)
	if err != nil {
		return toolState{}, err
	}
	own := -1
	for n, c := range copies {
		if c.Owner == toolowner.OwnerSafedep && own < 0 {
			own = n
		}
	}
	for n, c := range copies {
		s.Copies = append(s.Copies, copyState{
			Path: c.Path, Owner: string(c.Owner), Channel: string(c.Channel), Package: c.Package,
			Shadow: c.Owner != toolowner.OwnerSafedep && n < own, Steps: c.Steps,
		})
	}

	switch {
	case s.receipt != nil:
		s.Integrity = integrity(*s.receipt, copies)
	case len(copies) > 0:
		s.Owner, s.Path = string(copies[0].Owner), copies[0].Path
	}

	if m == nil {
		return s, nil
	}
	if _, ok := m.Tools[name]; !ok {
		return s, nil
	}
	latest, _ := toolrelease.Latest(*m, name)
	s.Manifest = &toolManifest{Latest: latest}
	if s.Version != "" {
		state, _ := toolrelease.StateOf(*m, name, s.Version)
		s.Manifest.State = string(state)
		s.Outdated = toolrelease.Older(s.Version, latest)
	}
	return s, nil
}

// baseSuite is the newest suite that a receipt names. A receipt names the
// suite that installed its version, so the receipts can name older suites.
func baseSuite(tools []toolState) string {
	base := ""
	for _, t := range tools {
		if t.Suite != "" && (base == "" || toolrelease.Older(base, t.Suite)) {
			base = t.Suite
		}
	}
	return base
}

func baseSuiteLabel(suite string) string {
	if suite == "" {
		return "none"
	}
	return suite
}

// During an update the receipt names the new link first.
func linkPath(r toolcache.Receipt) string {
	for _, a := range r.Actions {
		if a.Kind == toolcache.ActionLink || a.Kind == toolcache.ActionCopy {
			return a.Path
		}
	}
	return ""
}

// integrity compares the receipt of a tool with the copies on PATH and in
// the link folder.
func integrity(r toolcache.Receipt, copies []toolowner.Copy) string {
	switch {
	case slices.ContainsFunc(copies, func(c toolowner.Copy) bool { return c.Owner == toolowner.OwnerSafedep }):
		return integrityVerified
	case containsPath(copies, linkPath(r)):
		return integrityTampered
	}
	return integrityMissing
}

func containsPath(copies []toolowner.Copy, path string) bool {
	for _, c := range copies {
		if c.Path == path {
			return true
		}
	}
	return false
}

func checkCatalogTool(tool string) error {
	if errors.Is(toolrelease.CheckTool(tool), toolrelease.ErrUnknownTool) {
		return fmt.Errorf("%w %q: the CLI knows %s", toolrelease.ErrUnknownTool, tool, strings.Join(toolrelease.Tools(), ", "))
	}
	return nil
}
