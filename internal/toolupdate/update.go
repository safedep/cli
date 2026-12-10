// Package toolupdate finds the newer versions that the cached tool manifest
// offers for the running CLI and for each tool, with the command of the owner
// that installs them. It reads the manifest and never the GitHub API. It
// carries no release notes, because an agent reads its result and release
// notes are text from outside.
package toolupdate

import (
	"errors"
	"os"
	"strings"

	"github.com/safedep/dry/release/schema"
	"github.com/safedep/dry/updater/install"

	"github.com/safedep/cli/internal/toolcache"
	"github.com/safedep/cli/internal/toolrelease"
	"github.com/safedep/cli/internal/version"
)

// Command updates each tool that the user tool cache holds.
const Command = "safedep tool update"

const (
	cliTool = "safedep"
	// A build without the release linker flags keeps this version.
	unstamped = "v0.0.0"
)

var cliSpec = install.Spec{
	Binary:   cliTool,
	Homebrew: install.Homebrew{Cask: "safedep/tap/cli"},
	NPM:      install.NPM{Package: "@safedep/cli"},
}

var (
	executable    = os.Executable
	detectInstall = func() install.Install { return install.Detect(cliSpec) }
)

// Update is a newer version and the command of the owner that installs it.
type Update struct {
	Current string `json:"current"`
	Latest  string `json:"latest"`
	// Command is empty when the owner of the copy is not certain.
	Command string `json:"command,omitempty"`
}

// Updates are the updates of the running CLI and of each tool, by tool name.
// A nil CLI and a missing tool mean no update.
type Updates struct {
	CLI   *Update
	Tools map[string]*Update
}

// Find returns the updates that m offers. A tool has an update when its
// receipt in store names a version older than the latest version of m.
func Find(m schema.Manifest, store *toolcache.Store) (Updates, error) {
	u := Updates{Tools: map[string]*Update{}}
	for _, name := range toolrelease.Tools() {
		r, err := store.Receipt(name)
		if errors.Is(err, toolcache.ErrNoReceipt) {
			continue
		}
		if err != nil {
			return Updates{}, err
		}
		if up := offer(m, name, r.Version); up != nil {
			up.Command = Command
			u.Tools[name] = up
		}
	}
	if version.Version != unstamped {
		u.CLI = offer(m, cliTool, version.Version)
	}
	if u.CLI != nil {
		u.CLI.Command = cliCommand(store)
	}
	return u, nil
}

func offer(m schema.Manifest, tool, current string) *Update {
	latest, ok := toolrelease.Latest(m, tool)
	if !ok || !toolrelease.Older(current, latest) {
		return nil
	}
	return &Update{Current: strings.TrimPrefix(current, "v"), Latest: latest}
}

func cliCommand(store *toolcache.Store) string {
	if runsFromCache(store) {
		return Command
	}
	return detectInstall().Command
}

func runsFromCache(store *toolcache.Store) bool {
	exe, err := executable()
	return err == nil && store.Holds(cliTool, exe)
}

// State is the update state of the running CLI or of one tool for a status
// report. Available is false for a copy that runs the latest version.
type State struct {
	// Current is empty for a tool. The status row of the tool holds its version.
	Current   string `json:"current,omitempty"`
	Latest    string `json:"latest"`
	Available bool   `json:"available"`
	Command   string `json:"command,omitempty"`
}

// CLIState returns the update state of the running CLI in m, the manifest of
// u. It returns nil when m does not name the CLI.
func (u Updates) CLIState(m schema.Manifest) *State {
	latest, ok := toolrelease.Latest(m, cliTool)
	if !ok {
		return nil
	}
	return state(strings.TrimPrefix(version.Version, "v"), latest, u.CLI)
}

// ToolState returns the update state of tool in m, the manifest of u. It
// returns nil when m does not name the tool.
func (u Updates) ToolState(m schema.Manifest, tool string) *State {
	latest, ok := toolrelease.Latest(m, tool)
	if !ok {
		return nil
	}
	return state("", latest, u.Tools[tool])
}

func state(current, latest string, up *Update) *State {
	s := &State{Current: current, Latest: latest}
	if up != nil {
		s.Available, s.Command = true, up.Command
	}
	return s
}
