package toolupdate

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/safedep/dry/release/schema"
	"github.com/safedep/dry/tui/output"
	"github.com/safedep/dry/updater/install"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/safedep/cli/internal/testutil/pkghost"
	"github.com/safedep/cli/internal/toolcache"
	"github.com/safedep/cli/internal/toolrelease"
	"github.com/safedep/cli/internal/version"
)

const brewCommand = "brew upgrade --cask safedep/tap/cli"

// machine points the user folders at temporary folders and stands in for
// the running CLI: its version, its path and the channel that installed it.
// A person sits at a terminal on a machine that is not managed.
func machine(t *testing.T, running string) toolcache.Layout {
	t.Helper()
	home := t.TempDir()
	for _, k := range []string{"XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_CONFIG_HOME", "SAFEDEP_DATA_DIR"} {
		t.Setenv(k, "")
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("LOCALAPPDATA", filepath.Join(home, "AppData", "Local"))
	layout, err := toolcache.UserLayout()
	require.NoError(t, err)

	set(t, &version.Version, running)
	set(t, &executable, func() (string, error) { return filepath.Join(home, "downloads", "safedep"), nil })
	set(t, &detectInstall, func() install.Install { return install.Install{Method: install.MethodHomebrew, Command: brewCommand} })
	set(t, &stderrIsTerminal, func() bool { return true })
	set(t, &quiet, func() bool { return false })
	set(t, &refreshWait, time.Minute)
	mode := output.CurrentMode()
	output.SetMode(output.Rich)
	t.Cleanup(func() { output.SetMode(mode) })
	return layout
}

func set[T any](t *testing.T, p *T, v T) {
	t.Helper()
	old := *p
	*p = v
	t.Cleanup(func() { *p = old })
}

// syncManifest verifies and caches a manifest whose latest CLI is 1.1.0 and
// whose latest pmg is 0.38.0, as tool manifest sync does.
func syncManifest(t *testing.T, layout toolcache.Layout) schema.Manifest {
	t.Helper()
	h := pkghost.New(t)
	art := map[string]schema.ManifestArtifact{
		"linux/amd64": h.Release("pmg", "0.38.0", "linux/amd64", pkghost.PMG("0.38.0"), map[string]string{"pmg": "pmg"}),
	}
	m := h.Manifest(3, map[string]schema.ManifestTool{
		"pmg":     pkghost.Tool("0.38.0", "0.30.0", art, h.Older("pmg", "0.37.0", art)),
		"safedep": pkghost.Tool("1.1.0", "1.0.0", art),
	})
	h.Publish(m)
	dirs, err := toolrelease.UserDirs(layout)
	require.NoError(t, err)
	_, err = toolrelease.NewClient(h.URL(), toolrelease.NewHTTPFetcher(h.Client()), h.Verifier(), dirs).
		SyncManifest(context.Background())
	require.NoError(t, err)
	return m
}

func binName(tool string) string {
	if runtime.GOOS == "windows" {
		return tool + ".exe"
	}
	return tool
}

func installLocal(t *testing.T, layout toolcache.Layout, tool, version string) {
	t.Helper()
	name := binName(tool)
	src := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.WriteFile(src, []byte(tool+" "+version), 0o600))
	_, err := toolcache.New(layout).Install(toolcache.Release{
		Tool: tool, Version: version, Files: []toolcache.File{{Name: name, Source: src, Link: true}},
	})
	require.NoError(t, err)
}

// runCommand runs one command of the CLI as the root command does, and
// returns what the notice wrote on stderr.
func runCommand(t *testing.T, jsonOutput bool) string {
	t.Helper()
	var stderr bytes.Buffer
	output.SetWriters(io.Discard, &stderr)
	t.Cleanup(func() { output.SetWriters(os.Stdout, os.Stderr) })
	StartNotice(context.Background(), jsonOutput).Show()
	return stderr.String()
}

// A person learns of a new CLI and of the command that updates their copy,
// but a notice on each command would train them to ignore it.
func TestNoticeShowsANewCLIOnceADay(t *testing.T) {
	layout := machine(t, "v1.0.0")
	syncManifest(t, layout)

	first := runCommand(t, false)
	assert.Contains(t, first, "SafeDep CLI 1.1.0 is available. You have 1.0.0. To update, run: "+brewCommand)

	assert.Empty(t, runCommand(t, false), "the second command of the day shows no notice")
}

// A copy of the CLI in the user tool cache does not update a copy from
// Homebrew. The person who runs the Homebrew copy still needs its notice.
func TestNoticeShowsANewCLIForACopyOutsideTheCache(t *testing.T) {
	layout := machine(t, "v1.0.0")
	syncManifest(t, layout)
	installLocal(t, layout, "safedep", "1.1.0")

	assert.Contains(t, runCommand(t, false), "SafeDep CLI 1.1.0 is available. You have 1.0.0. To update, run: "+brewCommand)
}

// An agent, a script or a managed endpoint must not get text on stderr that
// it did not ask for, and a managed endpoint gets no new file in the home
// folder. A check that fails must not show an offer it cannot back. The CLI
// that tool update just moved still runs as the old version until it exits.
func TestNoticeStaysQuiet(t *testing.T) {
	tests := []struct {
		name          string
		jsonOutput    bool
		setup         func(t *testing.T, layout toolcache.Layout)
		noManifest    bool
		writesNothing bool
	}{
		{name: "in agent mode", setup: func(*testing.T, toolcache.Layout) { output.SetMode(output.Agent) }, writesNothing: true},
		{name: "with JSON output", jsonOutput: true, writesNothing: true},
		{name: "with no terminal on stderr", setup: func(t *testing.T, _ toolcache.Layout) {
			set(t, &stderrIsTerminal, func() bool { return false })
		}, writesNothing: true},
		{name: "when IT or the package manager of the system owns the update", setup: func(t *testing.T, _ toolcache.Layout) {
			set(t, &quiet, func() bool { return true })
		}, writesNothing: true},
		{name: "for a build without a release version", setup: func(*testing.T, toolcache.Layout) { version.Version = unstamped }, writesNothing: true},
		{name: "when the check fails", noManifest: true},
		{name: "right after tool update moved the copy in the user tool cache", setup: func(t *testing.T, layout toolcache.Layout) {
			installLocal(t, layout, "safedep", "1.1.0")
			link := filepath.Join(layout.Links, binName("safedep"))
			set(t, &executable, func() (string, error) { return link, nil })
		}},
		{name: "in the CLI that tool update just replaced", setup: func(t *testing.T, layout toolcache.Layout) {
			installLocal(t, layout, "safedep", "1.0.0")
			installLocal(t, layout, "safedep", "1.1.0")
			removed := filepath.Join(layout.Tools, "safedep", "1.0.0", binName("safedep"))
			require.NoFileExists(t, removed)
			set(t, &executable, func() (string, error) { return removed, nil })
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			layout := machine(t, "v1.0.0")
			if !tc.noManifest {
				syncManifest(t, layout)
			}
			if tc.setup != nil {
				tc.setup(t, layout)
			}

			assert.Empty(t, runCommand(t, tc.jsonOutput))
			if tc.writesNothing {
				dirs, err := toolrelease.UserDirs(layout)
				require.NoError(t, err)
				assert.NoFileExists(t, filepath.Join(dirs.Cache, "cli-update.json"))
			}
		})
	}
}

// An agent reads the same facts as the notice, with the command of the owner
// of each copy, so it never updates a copy with the wrong tool.
func TestFindOffersEachUpdateWithTheCommandOfTheOwner(t *testing.T) {
	tests := []struct {
		name      string
		running   string
		cliInHome bool
		detected  string
		pmg       string
		want      Updates
	}{
		{
			name: "a CLI from Homebrew and an older pmg in the tool cache", running: "v1.0.0", detected: brewCommand, pmg: "0.37.0",
			want: Updates{
				CLI:   &Update{Current: "1.0.0", Latest: "1.1.0", Command: brewCommand},
				Tools: map[string]*Update{"pmg": {Current: "0.37.0", Latest: "0.38.0", Command: "safedep tool update"}},
			},
		},
		{
			name: "a CLI in the tool cache", running: "1.0.0", cliInHome: true, detected: brewCommand,
			want: Updates{
				CLI:   &Update{Current: "1.0.0", Latest: "1.1.0", Command: "safedep tool update"},
				Tools: map[string]*Update{"safedep": {Current: "1.0.0", Latest: "1.1.0", Command: "safedep tool update"}},
			},
		},
		{
			name: "a CLI whose owner is not certain", running: "1.0.0",
			want: Updates{CLI: &Update{Current: "1.0.0", Latest: "1.1.0"}, Tools: map[string]*Update{}},
		},
		{
			name: "the latest versions", running: "1.1.0", pmg: "0.38.0",
			want: Updates{Tools: map[string]*Update{}},
		},
		{
			name: "a build without a release version", running: unstamped,
			want: Updates{Tools: map[string]*Update{}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			layout := machine(t, tc.running)
			set(t, &detectInstall, func() install.Install { return install.Install{Command: tc.detected} })
			m := syncManifest(t, layout)
			if tc.pmg != "" {
				installLocal(t, layout, "pmg", tc.pmg)
			}
			if tc.cliInHome {
				installLocal(t, layout, "safedep", "1.0.0")
				link := filepath.Join(layout.Links, binName("safedep"))
				set(t, &executable, func() (string, error) { return link, nil })
			}

			got, err := Find(m, toolcache.New(layout))

			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}
