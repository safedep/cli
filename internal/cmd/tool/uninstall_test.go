package tool

import (
	"context"
	"encoding/json"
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
	"github.com/safedep/cli/internal/toolsetup"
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
				inst.Env.PATH = dir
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
				inst.Env = toolowner.Env{GOOS: "windows", Home: inst.Layout.Home, PATH: dir, ProgramFiles: programFiles}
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
			assert.NoDirExists(t, inst.Layout.Tools)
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
	link := filepath.Join(inst.Layout.Links, "pmg")
	file := filepath.Join(inst.Layout.Tools, "pmg", "0.38.0", "pmg")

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
	assert.NoDirExists(t, filepath.Join(inst.Layout.Tools, "pmg"))
	_, err = inst.Store.Receipt("pmg")
	assert.ErrorIs(t, err, toolcache.ErrNoReceipt)
}

// A setup action that is not undone would leave shims and hooks that run a removed binary.
func TestUninstallRunsTheUndoOfEachSetupAction(t *testing.T) {
	tests := []struct {
		name string
		fail [][]string
	}{
		{name: "the tool refuses the undo", fail: [][]string{{"setup", "remove"}}},
		{name: "the tool undoes the setup"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := pkghost.New(t)
			publishPMG(h)
			inst := testInstaller(t, h, "zsh")
			_, err := inst.install(context.Background(), installInput{Tool: "pmg"})
			require.NoError(t, err)
			require.NoError(t, inst.Store.RecordSetup("pmg", []string{"setup", "install"}))
			run := &fakeRunner{fail: tc.fail}
			inst.Setup = toolsetup.New(inst.Store, inst.Layout, run, nil)
			link := filepath.Join(inst.Layout.Links, "pmg")

			res, err := inst.uninstall(context.Background(), "pmg", false)

			assert.Equal(t, [][]string{{"setup", "remove"}}, run.calls)
			if tc.fail != nil {
				require.ErrorContains(t, err, "setup remove")
				r, rerr := inst.Store.Receipt("pmg")
				require.NoError(t, rerr, "the receipt keeps the actions that are not undone")
				assert.Contains(t, r.Actions, toolcache.Action{Kind: toolcache.ActionSetup, Args: []string{"setup", "install"}})
				assert.FileExists(t, link)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, [][]string{{"setup", "install"}}, res.Setup)
			assert.NoFileExists(t, link)
		})
	}
}

// The check shows the setup step that the uninstall undoes. It must not
// read as the command that the undo runs.
func TestUninstallCheckNamesTheSetupStepThatItUndoes(t *testing.T) {
	h := pkghost.New(t)
	publishPMG(h)
	inst := testInstaller(t, h, "zsh")
	_, err := inst.install(context.Background(), installInput{Tool: "pmg"})
	require.NoError(t, err)
	require.NoError(t, inst.Store.RecordSetup("pmg", []string{"setup", "install"}))

	plan, err := inst.uninstall(context.Background(), "pmg", true)

	require.NoError(t, err)
	assert.Contains(t, plan.RenderTable(), "Undo the setup step: pmg setup install")
}

// On Windows a copy of the running CLI can stay under another name. A person
// must learn its path to delete it after safedep exits.
func TestUninstallReportsTheCopiesThatStayWhileTheCLIRuns(t *testing.T) {
	r := toolcache.Receipt{Tool: "safedep", Version: "1.0.0"}
	aside := `C:\Users\me\AppData\Local\safedep\bin\.safedep.exe.old-ABC`

	res := uninstalled(r, toolcache.UninstallResult{Removed: []string{`C:\Users\me\AppData\Local\safedep\bin\safedep.exe`}, Leftover: []string{aside}})

	data, err := res.RenderJSON()
	require.NoError(t, err)
	var got struct {
		Leftover []string `json:"leftover"`
	}
	require.NoError(t, json.Unmarshal(data, &got))
	assert.Equal(t, []string{aside}, got.Leftover)
	assert.Contains(t, res.RenderTable(), "Delete them after safedep exits: "+aside)
	assert.Contains(t, res.RenderPlain(), "leftover\t"+aside)
}
