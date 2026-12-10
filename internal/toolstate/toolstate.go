// Package toolstate reads the install state of each tool of the catalog for
// the current user: the owner, the version, the integrity of the copy that
// the CLI placed, the other copies on PATH and the state of the version in
// the cached tool manifest. It reads local files only, so tool list and
// setup status show the same facts with no network call.
package toolstate

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/safedep/dry/release/schema"

	"github.com/safedep/cli/internal/toolcache"
	"github.com/safedep/cli/internal/toolinstall"
	"github.com/safedep/cli/internal/toolowner"
	"github.com/safedep/cli/internal/toolrelease"
)

// The integrity of a tool that the CLI placed, from its receipt and the
// copies that the CLI finds.
const (
	IntegrityVerified = "verified"
	IntegrityTampered = "tampered"
	IntegrityMissing  = "missing"
)

// Inspector reads the install state of the tools of one user.
type Inspector struct {
	Store  *toolcache.Store
	Layout toolcache.Layout
	Env    toolowner.Env
	Dirs   toolrelease.Dirs
}

// NewInspector returns an Inspector for the current user.
func NewInspector() (*Inspector, error) {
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
	return &Inspector{Store: toolcache.New(layout), Layout: layout, Env: env, Dirs: dirs}, nil
}

// Manifest returns the cached tool manifest, or nil when the cache holds
// none.
func (i *Inspector) Manifest(ctx context.Context) (*schema.Manifest, error) {
	m, err := toolrelease.CachedManifest(ctx, i.Dirs)
	if errors.Is(err, toolrelease.ErrNoCachedManifest) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// ManifestInfo identifies a tool manifest.
type ManifestInfo struct {
	Channel   string    `json:"channel"`
	Serial    uint64    `json:"serial"`
	Suite     string    `json:"suite"`
	IssuedAt  time.Time `json:"issued_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

// NewManifestInfo returns nil for a nil manifest.
func NewManifestInfo(m *schema.Manifest) *ManifestInfo {
	if m == nil {
		return nil
	}
	return &ManifestInfo{Channel: m.Channel, Serial: m.Serial, Suite: m.Suite, IssuedAt: m.IssuedAt, ExpiresAt: m.ExpiresAt}
}

// Tool is the install state of one tool. Owner is empty for a tool that is
// not installed. Version, Suite and Integrity are set only for a tool that
// the CLI placed, because the CLI does not run a copy of another owner.
type Tool struct {
	Name      string `json:"name"`
	Owner     string `json:"owner"`
	Version   string `json:"version"`
	Suite     string `json:"suite"`
	Path      string `json:"path"`
	Integrity string `json:"integrity"`
	// Manifest is nil when the cached manifest does not name the tool.
	Manifest *ManifestState `json:"manifest"`
	Outdated bool           `json:"outdated"`
	Copies   []Copy         `json:"copies"`

	receipt *toolcache.Receipt
}

// ManifestState is how the cached manifest treats the installed version.
type ManifestState struct {
	Latest string `json:"latest"`
	// State is a toolrelease.VersionState. It is empty for a tool that the
	// CLI did not place.
	State string `json:"state"`
}

// Copy is one copy of the tool on PATH or in the user link folder.
type Copy struct {
	Path    string `json:"path"`
	Owner   string `json:"owner"`
	Channel string `json:"channel"`
	Package string `json:"package,omitempty"`
	// Shadow is true for a copy of another owner that comes before the copy
	// of the CLI on PATH, so it runs in place of that copy.
	Shadow bool     `json:"shadow"`
	Steps  []string `json:"steps,omitempty"`
}

// Receipt returns the receipt of a tool that the CLI placed, or nil.
func (t Tool) Receipt() *toolcache.Receipt { return t.receipt }

// LatestVersion returns the latest version in the cached manifest, or "".
func (t Tool) LatestVersion() string {
	if t.Manifest == nil {
		return ""
	}
	return t.Manifest.Latest
}

// VersionState returns the manifest state of the installed version, or "".
func (t Tool) VersionState() string {
	if t.Manifest == nil {
		return ""
	}
	return t.Manifest.State
}

// Tools returns the state of each tool of the catalog. m is nil when the
// cache holds no manifest.
func (i *Inspector) Tools(m *schema.Manifest) ([]Tool, error) {
	names := toolrelease.Tools()
	out := make([]Tool, 0, len(names))
	for _, name := range names {
		s, err := i.Tool(m, name)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}

// Tool returns the state of one tool of the catalog.
func (i *Inspector) Tool(m *schema.Manifest, name string) (Tool, error) {
	s := Tool{Name: name, Copies: []Copy{}}
	r, err := i.Store.Receipt(name)
	switch {
	case err == nil:
		s.receipt = &r
		s.Owner, s.Version, s.Suite = string(toolowner.OwnerSafedep), r.Version, r.Suite
		s.Path = LinkPath(r)
	case !errors.Is(err, toolcache.ErrNoReceipt):
		return Tool{}, err
	}

	copies, err := toolinstall.LinkFolderFinder(i.Env, i.Layout, i.Store).Find(name)
	if err != nil {
		return Tool{}, err
	}
	own := -1
	for n, c := range copies {
		if c.Owner == toolowner.OwnerSafedep && own < 0 {
			own = n
		}
	}
	for n, c := range copies {
		s.Copies = append(s.Copies, Copy{
			Path: c.Path, Owner: string(c.Owner), Channel: string(c.Channel), Package: c.Package,
			Shadow: c.Owner != toolowner.OwnerSafedep && n < own, Steps: c.Steps,
		})
	}

	switch {
	case s.receipt != nil:
		present, intact := i.Store.CheckFiles(name)
		s.Integrity = Integrity(*s.receipt, copies, present, intact)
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
	s.Manifest = &ManifestState{Latest: latest}
	if s.Version != "" {
		state, _ := toolrelease.StateOf(*m, name, s.Version)
		s.Manifest.State = string(state)
		s.Outdated = toolrelease.Older(s.Version, latest)
	}
	return s, nil
}

// BaseSuite is the newest suite that a receipt names. A receipt names the
// suite that installed its version, so the receipts can name older suites.
func BaseSuite(tools []Tool) (string, error) {
	base := ""
	for _, t := range tools {
		if t.Suite == "" {
			continue
		}
		if base != "" {
			cmp, err := toolrelease.CompareSuites(t.Suite, base)
			if err != nil {
				return "", fmt.Errorf("receipt of %s: %w", t.Name, err)
			}
			if cmp <= 0 {
				continue
			}
		}
		base = t.Suite
	}
	return base, nil
}

// LinkPath returns the user link of the tool that r names. During an update
// the receipt names the new link first.
func LinkPath(r toolcache.Receipt) string {
	for _, a := range r.Actions {
		if a.Kind == toolcache.ActionLink || a.Kind == toolcache.ActionCopy {
			return a.Path
		}
	}
	return ""
}

// Integrity compares the receipt of a tool with its cached files and with
// the copies on PATH and in the link folder.
func Integrity(r toolcache.Receipt, copies []toolowner.Copy, present, intact bool) string {
	switch {
	case !present:
		return IntegrityMissing
	case !intact:
		return IntegrityTampered
	case slices.ContainsFunc(copies, func(c toolowner.Copy) bool { return c.Owner == toolowner.OwnerSafedep }):
		return IntegrityVerified
	case slices.ContainsFunc(copies, func(c toolowner.Copy) bool { return c.Path == LinkPath(r) }):
		return IntegrityTampered
	}
	return IntegrityMissing
}
