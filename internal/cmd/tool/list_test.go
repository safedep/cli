package tool

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/safedep/dry/release/schema"
	"github.com/safedep/dry/tui/output"
	"github.com/safedep/dry/usefulerror"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/safedep/cli/internal/app"
	"github.com/safedep/cli/internal/config"
	"github.com/safedep/cli/internal/testutil/pkghost"
	"github.com/safedep/cli/internal/toolcache"
	"github.com/safedep/cli/internal/toolrelease"
	"github.com/safedep/cli/internal/toolstate"
	"github.com/safedep/cli/internal/toolupdate"
	clitui "github.com/safedep/cli/internal/tui"
	"github.com/safedep/cli/internal/version"
)

// userHome points the user folders and PATH of the process at temporary
// folders. It returns the layout that the commands read and the PATH folder.
func userHome(t *testing.T) (toolcache.Layout, string) {
	t.Helper()
	home := t.TempDir()
	bin := t.TempDir()
	for _, k := range []string{"XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_CONFIG_HOME", "SAFEDEP_DATA_DIR", "ZDOTDIR"} {
		t.Setenv(k, "")
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("LOCALAPPDATA", filepath.Join(home, "AppData", "Local"))
	t.Setenv("SHELL", "/bin/zsh")
	t.Setenv("PATH", bin)
	layout, err := toolcache.UserLayout()
	require.NoError(t, err)
	return layout, bin
}

func binName(tool string) string {
	if runtime.GOOS == "windows" {
		return tool + ".exe"
	}
	return tool
}

func installLocal(t *testing.T, layout toolcache.Layout, tool, version string) {
	t.Helper()
	src := filepath.Join(t.TempDir(), binName(tool))
	require.NoError(t, os.WriteFile(src, []byte("#!/bin/sh\necho "+tool+" "+version+"\n"), 0o600))
	_, err := toolcache.New(layout).Install(toolcache.Release{
		Tool: tool, Version: version, Files: []toolcache.File{{Name: binName(tool), Source: src, Link: true}},
	})
	require.NoError(t, err)
}

func placeForeign(t *testing.T, dir, tool string) string {
	t.Helper()
	p := filepath.Join(dir, binName(tool))
	require.NoError(t, os.WriteFile(p, []byte("#!/bin/sh\n"), 0o600))
	require.NoError(t, os.Chmod(p, 0o700)) //nolint:gosec // a tool on PATH must be executable
	return p
}

// cacheManifest syncs a signed manifest into the cache that the commands
// read. pmg has 0.38.0 as current, 0.37.0 as allowed and 0.36.0 as revoked.
// vet and safedep have 1.0.0.
func cacheManifest(t *testing.T, layout toolcache.Layout) schema.Manifest {
	t.Helper()
	h := pkghost.New(t)
	art := map[string]schema.ManifestArtifact{
		"linux/amd64": h.Release("pmg", "0.38.0", "linux/amd64", pkghost.PMG("0.38.0"), map[string]string{"pmg": "pmg"}),
	}
	m := h.Manifest(9, map[string]schema.ManifestTool{
		"pmg":     pkghost.Tool("0.38.0", "0.36.0", art, h.Older("pmg", "0.37.0", art), h.Older("pmg", "0.36.0", art)),
		"vet":     pkghost.Tool("1.0.0", "1.0.0", art),
		"safedep": pkghost.Tool("1.0.0", "1.0.0", art),
	})
	m.Revoked = map[string][]string{"pmg": {"0.36.0"}}
	h.Publish(m)
	dirs, err := toolrelease.UserDirs(layout)
	require.NoError(t, err)
	_, err = toolrelease.NewClient(h.URL(), toolrelease.NewHTTPFetcher(h.Client()), h.Verifier(), dirs).
		SyncManifest(context.Background())
	require.NoError(t, err)
	return m
}

// runJSON runs a command with -o json and decodes its stdout into out.
func runJSON(t *testing.T, newCmd func(*app.App) *cobra.Command, out any, args ...string) error {
	t.Helper()
	var stdout bytes.Buffer
	output.SetWriters(&stdout, io.Discard)
	t.Cleanup(func() { output.SetWriters(os.Stdout, os.Stderr) })
	a := app.New(&config.Config{})
	t.Cleanup(a.Close)
	a.Output = clitui.NewPrinter(clitui.ModeJSON)
	cmd := newCmd(a)
	cmd.SetArgs(args)
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	if err := cmd.ExecuteContext(context.Background()); err != nil {
		return err
	}
	require.NoError(t, json.Unmarshal(stdout.Bytes(), out))
	return nil
}

func toolByName(t *testing.T, tools []listTool, name string) listTool {
	t.Helper()
	for _, s := range tools {
		if s.Name == name {
			return s
		}
	}
	require.Failf(t, "tool missing", "no %s in %v", name, tools)
	return listTool{}
}

// An agent reads tool list -o json to learn what to install and what another owner holds.
func TestListReportsTheOwnerVersionAndManifestStateOfEachTool(t *testing.T) {
	layout, bin := userHome(t)
	installLocal(t, layout, "pmg", "0.37.0")
	require.NoError(t, toolcache.New(layout).RecordSuite("pmg", "0.37.0", "26.11.2"))
	shadow := placeForeign(t, bin, "pmg")
	foreignVet := placeForeign(t, bin, "vet")
	m := cacheManifest(t, layout)

	var res listResult
	require.NoError(t, runJSON(t, listCmd, &res))

	assert.Equal(t, "26.11.2", res.BaseSuite, "the base suite comes from the receipts, not from the manifest")
	require.NotNil(t, res.Manifest)
	assert.Equal(t, toolstate.ManifestInfo{Channel: "stable", Serial: 9, Suite: m.Suite, IssuedAt: m.IssuedAt, ExpiresAt: m.ExpiresAt}, *res.Manifest)
	require.Len(t, res.Tools, 3)

	link := filepath.Join(layout.Links, binName("pmg"))
	pmg := toolByName(t, res.Tools, "pmg")
	assert.Equal(t, "safedep", pmg.Owner)
	assert.Equal(t, "0.37.0", pmg.Version)
	assert.Equal(t, "26.11.2", pmg.Suite)
	assert.Equal(t, link, pmg.Path)
	assert.Equal(t, "verified", pmg.Integrity)
	assert.Equal(t, &toolstate.ManifestState{Latest: "0.38.0", State: "allowed"}, pmg.Manifest)
	assert.True(t, pmg.Outdated)
	require.Len(t, pmg.Copies, 2)
	assert.Equal(t, shadow, pmg.Copies[0].Path)
	assert.Equal(t, "external", pmg.Copies[0].Owner)
	assert.True(t, pmg.Copies[0].Shadow, "a copy of another owner before the copy of safedep runs instead of it")
	assert.Equal(t, link, pmg.Copies[1].Path)
	assert.Equal(t, "safedep", pmg.Copies[1].Owner)
	assert.False(t, pmg.Copies[1].Shadow)

	vet := toolByName(t, res.Tools, "vet")
	assert.Equal(t, "external", vet.Owner)
	assert.Equal(t, foreignVet, vet.Path)
	assert.Empty(t, vet.Version, "the CLI does not run a copy of another owner to learn its version")
	assert.Empty(t, vet.Integrity)
	assert.Equal(t, &toolstate.ManifestState{Latest: "1.0.0"}, vet.Manifest)
	assert.False(t, vet.Outdated)
	require.Len(t, vet.Copies, 1)
	assert.False(t, vet.Copies[0].Shadow)

	safedep := toolByName(t, res.Tools, "safedep")
	assert.Empty(t, safedep.Owner)
	assert.Empty(t, safedep.Path)
	assert.Empty(t, safedep.Copies)
	assert.Equal(t, &toolstate.ManifestState{Latest: "1.0.0"}, safedep.Manifest)
}

// The base suite is the floor that tool update holds a manifest to. A month
// with a leading zero is not a semantic version, and a receipt suite that is
// not a suite name must not drop out of the compare.
func TestListBaseSuiteIsTheNewestSuiteOfTheReceipts(t *testing.T) {
	tests := []struct {
		name    string
		suites  map[string]string
		want    string
		wantErr bool
	}{
		{name: "a zero-padded month of the next year", suites: map[string]string{"pmg": "26.12.9", "safedep": "27.01.1"}, want: "27.01.1"},
		{name: "an older year after a zero-padded month", suites: map[string]string{"pmg": "27.01.1", "safedep": "26.12.9"}, want: "27.01.1"},
		{name: "a receipt suite that is not a suite name", suites: map[string]string{"pmg": "26.12.9", "safedep": "1.2"}, wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			layout, _ := userHome(t)
			for tool, suite := range tc.suites {
				installLocal(t, layout, tool, "1.0.0")
				require.NoError(t, toolcache.New(layout).RecordSuite(tool, "1.0.0", suite))
			}

			var res listResult
			err := runJSON(t, listCmd, &res)

			if tc.wantErr {
				require.ErrorIs(t, err, toolrelease.ErrInvalidSuite)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, res.BaseSuite)
		})
	}
}

// An agent learns from tool list -o json which copy is old and which command
// updates it. A field that is there only when an update exists keeps the
// agent from acting on a current copy.
func TestListJSONCarriesTheUpdatesOfTheCLIAndOfEachTool(t *testing.T) {
	tests := []struct {
		name    string
		running string
		pmg     string
		wantCLI *toolupdate.Update
		wantPMG *toolupdate.Update
	}{
		{
			name: "an older CLI and an older pmg", running: "v0.9.0", pmg: "0.37.0",
			wantCLI: &toolupdate.Update{Current: "0.9.0", Latest: "1.0.0"},
			wantPMG: &toolupdate.Update{Current: "0.37.0", Latest: "0.38.0", Command: "safedep tool update"},
		},
		{name: "the latest versions", running: "1.0.0", pmg: "0.38.0"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			old := version.Version
			version.Version = tc.running
			t.Cleanup(func() { version.Version = old })
			layout, _ := userHome(t)
			installLocal(t, layout, "pmg", tc.pmg)
			cacheManifest(t, layout)

			var raw map[string]json.RawMessage
			require.NoError(t, runJSON(t, listCmd, &raw))

			cli, ok := raw["cli_update"]
			if tc.wantCLI == nil {
				assert.False(t, ok, "a current CLI has no cli_update field")
			} else {
				var got toolupdate.Update
				require.NoError(t, json.Unmarshal(cli, &got))
				assert.Equal(t, tc.wantCLI.Current, got.Current)
				assert.Equal(t, tc.wantCLI.Latest, got.Latest)
			}
			var tools []map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(raw["tools"], &tools))
			require.Len(t, tools, 3)
			for _, tool := range tools {
				update, ok := tool["update"]
				if string(tool["name"]) != `"pmg"` {
					assert.False(t, ok, "a tool that the tool cache does not hold has no update")
					continue
				}
				if tc.wantPMG == nil {
					assert.False(t, ok, "a current tool has no update field")
					continue
				}
				var got toolupdate.Update
				require.NoError(t, json.Unmarshal(update, &got))
				assert.Equal(t, *tc.wantPMG, got)
			}
		})
	}
}

// --outdated is the list of tools that tool update would move.
func TestListOutdatedShowsOnlyToolsBelowTheLatestVersion(t *testing.T) {
	tests := []struct {
		name      string
		installed string
		want      []string
	}{
		{name: "an allowed older version", installed: "0.37.0", want: []string{"pmg"}},
		{name: "a revoked version", installed: "0.36.0", want: []string{"pmg"}},
		{name: "the latest version", installed: "0.38.0", want: []string{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			layout, bin := userHome(t)
			installLocal(t, layout, "pmg", tc.installed)
			placeForeign(t, bin, "vet")
			cacheManifest(t, layout)

			var res listResult
			require.NoError(t, runJSON(t, listCmd, &res, "--outdated"))

			names := []string{}
			for _, s := range res.Tools {
				names = append(names, s.Name)
			}
			assert.Equal(t, tc.want, names)
		})
	}
}

// The commands make no network call, so without a cached manifest they cannot know the latest versions.
func TestCommandsWithoutACachedManifest(t *testing.T) {
	layout, _ := userHome(t)
	installLocal(t, layout, "pmg", "0.37.0")
	before := treeOf(t, layout.Home)

	var res listResult
	require.NoError(t, runJSON(t, listCmd, &res))
	assert.Nil(t, res.Manifest)
	pmg := toolByName(t, res.Tools, "pmg")
	assert.Equal(t, "0.37.0", pmg.Version)
	assert.Nil(t, pmg.Manifest)
	assert.False(t, pmg.Outdated)

	for _, run := range []struct {
		cmd  func(*app.App) *cobra.Command
		args []string
	}{{listCmd, []string{"--outdated"}}, {suiteShowCmd, nil}} {
		err := runJSON(t, run.cmd, &struct{}{}, run.args...)
		require.ErrorIs(t, err, toolrelease.ErrNoCachedManifest)
		useful, ok := usefulerror.AsUsefulError(err)
		require.True(t, ok)
		assert.Contains(t, useful.Help(), "safedep tool manifest sync")
	}
	assert.Equal(t, before, treeOf(t, layout.Home), "the commands write nothing")
}

func treeOf(t *testing.T, root string) []string {
	t.Helper()
	var paths []string
	require.NoError(t, filepath.WalkDir(root, func(p string, _ os.DirEntry, err error) error {
		paths = append(paths, p)
		return err
	}))
	return paths
}
