package tool

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/safedep/cli/internal/app"
	"github.com/safedep/cli/internal/toolcache"
	"github.com/safedep/cli/internal/toolowner"
	"github.com/safedep/cli/internal/toolrelease"
	"github.com/safedep/cli/internal/toolstate"
)

// A person who asks why a tool runs an old or a changed binary reads tool show.
func TestShowReportsTheReceiptAndTheManifestStateOfTheVersion(t *testing.T) {
	layout, _ := userHome(t)
	installLocal(t, layout, "pmg", "0.36.0")
	require.NoError(t, toolcache.New(layout).RecordSetup("pmg", []string{"setup", "install"}))
	cacheManifest(t, layout)

	var res showResult
	require.NoError(t, runJSON(t, showCmd, &res, "pmg"))

	file := filepath.Join(layout.Tools, "pmg", "0.36.0", binName("pmg"))
	link := filepath.Join(layout.Links, binName("pmg"))
	assert.Equal(t, "safedep", res.Owner)
	assert.Equal(t, "0.36.0", res.Version)
	assert.Equal(t, &toolstate.ManifestState{Latest: "0.38.0", State: "revoked"}, res.Manifest)
	assert.True(t, res.Outdated)
	require.NotNil(t, res.Receipt)
	assert.Equal(t, toolcache.ReceiptFormat, res.Receipt.Format)
	require.NotNil(t, res.Receipt.InstalledAt)
	info, err := os.Stat(filepath.Dir(file))
	require.NoError(t, err)
	assert.True(t, info.ModTime().Equal(*res.Receipt.InstalledAt))
	require.Len(t, res.Receipt.Files, 1)
	assert.Equal(t, file, res.Receipt.Files[0].Path)
	assert.Len(t, res.Receipt.Files[0].SHA256, 64)
	require.Len(t, res.Receipt.Links, 1)
	assert.Equal(t, link, res.Receipt.Links[0].Path)
	assert.Equal(t, [][]string{{"setup", "install"}}, res.Receipt.Setup)
}

// tampered has one meaning: the binary that the CLI installed no longer has the digest of its receipt.
func TestShowReportsTheIntegrityOfTheInstalledBinary(t *testing.T) {
	tests := []struct {
		name   string
		change func(t *testing.T, file, link string)
		want   string
	}{
		{name: "unchanged", change: func(*testing.T, string, string) {}, want: "verified"},
		{
			name: "binary changed",
			change: func(t *testing.T, file, _ string) {
				require.NoError(t, os.WriteFile(file, []byte("#!/bin/sh\necho changed\n"), 0o700)) //nolint:gosec // a tool binary is executable
			},
			want: "tampered",
		},
		{
			// On Windows the link folder holds a copy, which stays when the cached binary goes.
			name:   "cached binary removed",
			change: func(t *testing.T, file, _ string) { require.NoError(t, os.Remove(file)) },
			want:   "missing",
		},
		{
			name:   "link removed",
			change: func(t *testing.T, _, link string) { require.NoError(t, os.Remove(link)) },
			want:   "missing",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			layout, _ := userHome(t)
			installLocal(t, layout, "vet", "1.0.0")
			tc.change(t, filepath.Join(layout.Tools, "vet", "1.0.0", binName("vet")), filepath.Join(layout.Links, binName("vet")))

			var res showResult
			require.NoError(t, runJSON(t, showCmd, &res, "vet"))

			assert.Equal(t, "safedep", res.Owner, "the receipt still names the tool")
			assert.Equal(t, tc.want, res.Integrity)
		})
	}
}

// A script reads one exit code for a tool name that the CLI does not know, whatever the command.
func TestCommandsRefuseAToolOutsideTheCatalog(t *testing.T) {
	tests := []struct {
		name   string
		newCmd func(*app.App) *cobra.Command
	}{
		{name: "tool show", newCmd: showCmd},
		{name: "tool uninstall", newCmd: uninstallCmd},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			userHome(t)

			err := runJSON(t, tc.newCmd, &struct{}{}, "gryph")

			require.ErrorIs(t, err, toolrelease.ErrUnknownTool)
			assert.Contains(t, err.Error(), `unknown tool "gryph"`)
			assert.Equal(t, toolowner.ExitCodeRefused, exitCodeOf(t, err))
		})
	}
}

// A person compares the suite with the installed versions before tool update.
func TestSuiteShowListsTheChangeFromTheInstalledVersions(t *testing.T) {
	layout, bin := userHome(t)
	installLocal(t, layout, "pmg", "0.37.0")
	placeForeign(t, bin, "vet")
	m := cacheManifest(t, layout)

	var res suiteResult
	require.NoError(t, runJSON(t, suiteShowCmd, &res))

	assert.Equal(t, m.Suite, res.Suite)
	assert.Equal(t, uint64(9), res.Serial)
	assert.Equal(t, fmt.Sprintf("https://github.com/safedep/packages/blob/main/releases/%s.md", m.Suite), res.ReleaseReport)
	assert.Equal(t, []suiteTool{
		{Name: "pmg", Version: "0.38.0", Installed: "0.37.0", Owner: "safedep", Change: "update"},
		{Name: "safedep", Version: "1.0.0", Change: "install"},
		{Name: "vet", Version: "1.0.0", Owner: "external", Change: "other_owner"},
	}, res.Tools)
}
