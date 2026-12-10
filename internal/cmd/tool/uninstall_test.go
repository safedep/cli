package tool

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/safedep/dry/usefulerror"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/safedep/cli/internal/testutil/pkghost"
	"github.com/safedep/cli/internal/toolcache"
	"github.com/safedep/cli/internal/toolowner"
)

// The CLI never deletes a copy of another owner. It names the owner's commands instead.
func TestUninstallRefusesAToolOfAnotherOwner(t *testing.T) {
	tests := []struct {
		name string
		// place puts a copy of pmg where its owner puts it and returns its path.
		place    func(t *testing.T, inst *installer) string
		wantCode string
		wantStep string
	}{
		{
			name: "external",
			place: func(t *testing.T, inst *installer) string {
				dir := t.TempDir()
				inst.env.PATH = dir
				return placeForeign(t, dir, "pmg")
			},
			wantCode: toolowner.CodeOwnedByExternal,
			wantStep: "rm '",
		},
		{
			name: "package",
			place: func(t *testing.T, inst *installer) string {
				programFiles := t.TempDir()
				dir := filepath.Join(programFiles, "safedep", "pmg")
				require.NoError(t, os.MkdirAll(dir, 0o700))
				inst.env = toolowner.Env{GOOS: "windows", Home: inst.layout.Home, PATH: dir, ProgramFiles: programFiles}
				p := filepath.Join(dir, "pmg.exe")
				require.NoError(t, os.WriteFile(p, []byte("MZ"), 0o600))
				return p
			},
			wantCode: toolowner.CodeOwnedByPackage,
			wantStep: "Uninstall pmg in Settings",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := pkghost.New(t)
			inst := testInstaller(t, h, "zsh")
			copyPath := tc.place(t, inst)

			_, err := inst.uninstall(context.Background(), "pmg", false)

			var owned *toolowner.OwnedByOtherError
			require.ErrorAs(t, err, &owned)
			assert.Equal(t, tc.wantCode, owned.Code())
			assert.Equal(t, toolowner.ExitCodeRefused, exitCodeOf(t, err))
			assert.Contains(t, owned.Help(), tc.wantStep)
			assert.FileExists(t, copyPath)
			assert.NoDirExists(t, inst.layout.Tools)
			assert.Empty(t, h.Requests())
		})
	}
}

// A script tells a tool that is not there from a refusal by the exit code.
func TestUninstallOfAToolThatIsNotInstalledFails(t *testing.T) {
	inst := testInstaller(t, pkghost.New(t), "zsh")

	_, err := inst.uninstall(context.Background(), "pmg", false)

	require.ErrorIs(t, err, toolcache.ErrNoReceipt)
	useful, ok := usefulerror.AsUsefulError(err)
	require.True(t, ok)
	assert.Equal(t, usefulerror.ErrNotFound, useful.Code())
	var refusal interface{ Refusal() }
	assert.False(t, errors.As(err, &refusal), "exit code 1, not the refusal code")
}

// tool uninstall undoes the receipt, so no link runs a binary that is gone.
func TestUninstallRemovesTheLinkTheCopyAndTheReceipt(t *testing.T) {
	h := pkghost.New(t)
	publishPMG(h)
	inst := testInstaller(t, h, "zsh")
	_, err := inst.install(context.Background(), installInput{Tool: "pmg"})
	require.NoError(t, err)
	link := filepath.Join(inst.layout.Links, "pmg")
	file := filepath.Join(inst.layout.Tools, "pmg", "0.38.0", "pmg")

	plan, err := inst.uninstall(context.Background(), "pmg", true)

	require.NoError(t, err)
	assert.True(t, plan.Check)
	assert.Contains(t, plan.Removed, link)
	assert.Contains(t, plan.Removed, file)
	assert.FileExists(t, link, "--check removes nothing")

	res, err := inst.uninstall(context.Background(), "pmg", false)

	require.NoError(t, err)
	assert.Equal(t, "0.38.0", res.Version)
	assert.Contains(t, res.Removed, link)
	assert.Contains(t, res.Removed, file)
	assert.Empty(t, res.Kept)
	assert.NoFileExists(t, link)
	assert.NoDirExists(t, filepath.Join(inst.layout.Tools, "pmg"))
	_, err = inst.store.Receipt("pmg")
	assert.ErrorIs(t, err, toolcache.ErrNoReceipt)
}

// A setup action that is not undone would leave shims and hooks that run a removed binary.
func TestUninstallHandsEachSetupActionToTheUndo(t *testing.T) {
	tests := []struct {
		name    string
		undo    func(got *[][]string) func(toolcache.Action) error
		wantErr string
	}{
		{
			name: "the default undo refuses",
			undo: func(*[][]string) func(toolcache.Action) error {
				return noSetupUndo
			},
			wantErr: `setup action "setup install"`,
		},
		{
			name: "the undo succeeds",
			undo: func(got *[][]string) func(toolcache.Action) error {
				return func(a toolcache.Action) error {
					*got = append(*got, a.Args)
					return nil
				}
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := pkghost.New(t)
			publishPMG(h)
			inst := testInstaller(t, h, "zsh")
			_, err := inst.install(context.Background(), installInput{Tool: "pmg"})
			require.NoError(t, err)
			require.NoError(t, inst.store.RecordSetup("pmg", []string{"setup", "install"}))
			var got [][]string
			inst.undoSetup = tc.undo(&got)
			link := filepath.Join(inst.layout.Links, "pmg")

			res, err := inst.uninstall(context.Background(), "pmg", false)

			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				r, rerr := inst.store.Receipt("pmg")
				require.NoError(t, rerr, "the receipt keeps the actions that are not undone")
				assert.Contains(t, r.Actions, toolcache.Action{Kind: toolcache.ActionSetup, Args: []string{"setup", "install"}})
				assert.FileExists(t, link)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, [][]string{{"setup", "install"}}, got)
			assert.Equal(t, [][]string{{"setup", "install"}}, res.Setup)
			assert.NoFileExists(t, link)
		})
	}
}
