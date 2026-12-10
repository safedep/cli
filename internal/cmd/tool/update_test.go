package tool

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/safedep/dry/release/schema"
	"github.com/safedep/dry/tui/output"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/safedep/cli/internal/app"
	"github.com/safedep/cli/internal/cloudmode"
	"github.com/safedep/cli/internal/testutil/pkghost"
	"github.com/safedep/cli/internal/toolcache"
	"github.com/safedep/cli/internal/toolinstall"
	"github.com/safedep/cli/internal/toolowner"
)

// publishSuite publishes a manifest where pmg has current as its suite
// version and every other version of versions as allowed. vet has 1.0.0.
func publishSuite(h *pkghost.Host, serial uint64, suite, current string, versions ...string) {
	arts := map[string]map[string]schema.ManifestArtifact{}
	for _, v := range append([]string{current}, versions...) {
		arts[v] = map[string]schema.ManifestArtifact{"linux/amd64": h.Release("pmg", v, "linux/amd64", pkghost.PMG(v),
			map[string]string{"pmg": "#!/bin/sh\necho pmg " + v + "\n"})}
	}
	var older []schema.AllowedVersion
	for _, v := range versions {
		older = append(older, h.Older("pmg", v, arts[v]))
	}
	m := h.Manifest(serial, map[string]schema.ManifestTool{
		"pmg": pkghost.Tool(current, "0.30.0", arts[current], older...),
		"vet": pkghost.Tool("1.0.0", "1.0.0", arts[current]),
	})
	m.Suite = suite
	h.Publish(m)
}

// snapshot maps each path under the folders to its content or link target.
func snapshot(t *testing.T, dirs ...string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, dir := range dirs {
		root, err := os.OpenRoot(dir)
		if os.IsNotExist(err) {
			continue
		}
		require.NoError(t, err)
		err = fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			key := filepath.Join(dir, p)
			switch {
			case d.Type()&fs.ModeSymlink != 0:
				target, err := root.Readlink(p)
				out[key] = "-> " + target
				return err
			case d.IsDir():
				out[key] = "dir"
			default:
				data, err := root.ReadFile(p)
				out[key] = string(data)
				return err
			}
			return nil
		})
		require.NoError(t, root.Close())
		require.NoError(t, err)
	}
	return out
}

// tool update must move only the tools that safedep owns. A person runs the
// owner's own command for any other copy.
func TestUpdateMovesOwnedToolsAndLeavesOtherOwners(t *testing.T) {
	h := pkghost.New(t)
	publishSuite(h, 4, "26.12.1", "0.37.0")
	inst := testInstaller(t, h, "zsh")
	_, err := inst.install(context.Background(), installInput{Tool: "pmg"})
	require.NoError(t, err)
	publishSuite(h, 5, "26.12.2", "0.38.0", "0.37.0")
	dir := t.TempDir()
	inst.Env.PATH = dir
	vet := placeForeign(t, dir, "vet")

	res, err := inst.update(context.Background(), false)

	require.NoError(t, err)
	assert.Equal(t, &planResult{
		Check: false,
		Suite: "26.12.2",
		Tools: []toolPlan{
			{Name: "pmg", Owner: "safedep", From: "0.37.0", To: "0.38.0", Action: toolinstall.ChangeUpdate},
			{Name: "safedep", Action: changeNotInstalled},
			{Name: "vet", Owner: "external", To: "1.0.0", Action: toolinstall.ChangeOtherOwner, OwnerSteps: []string{"rm '" + vet + "'"}},
		},
		PathChanged: []string{},
	}, res)
	target, err := os.Readlink(filepath.Join(inst.Layout.Links, "pmg"))
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(inst.Layout.Tools, "pmg", "0.38.0", "pmg"), target)
	r, err := inst.Store.Receipt("pmg")
	require.NoError(t, err)
	assert.Equal(t, "0.38.0", r.Version)
	assert.Equal(t, "26.12.2", r.Suite)
	assert.NoDirExists(t, filepath.Join(inst.Layout.Tools, "pmg", "0.37.0"))
	got, err := os.ReadFile(vet)
	require.NoError(t, err)
	assert.Equal(t, "#!/bin/sh\n", string(got), "the copy of another owner stays as it is")
}

// A new suite can keep the version of a tool. The receipt then names the new base suite.
func TestUpdateMovesTheSuiteOfAToolThatIsCurrent(t *testing.T) {
	h := pkghost.New(t)
	publishSuite(h, 4, "26.12.1", "0.38.0")
	inst := testInstaller(t, h, "zsh")
	_, err := inst.install(context.Background(), installInput{Tool: "pmg"})
	require.NoError(t, err)
	publishSuite(h, 5, "26.12.2", "0.38.0")

	res, err := inst.update(context.Background(), false)

	require.NoError(t, err)
	assert.Equal(t, toolPlan{Name: "pmg", Owner: "safedep", From: "0.38.0", To: "0.38.0", Action: toolinstall.ChangeNone}, res.Tools[0])
	r, err := inst.Store.Receipt("pmg")
	require.NoError(t, err)
	assert.Equal(t, "26.12.2", r.Suite)
}

// A person can delete the link or the cached binary. The receipt alone must
// not make tool update report the tool as up to date.
func TestUpdateRepairsAToolWhoseCopyIsGone(t *testing.T) {
	h := pkghost.New(t)
	publishSuite(h, 4, "26.12.1", "0.38.0")
	inst := testInstaller(t, h, "zsh")
	_, err := inst.install(context.Background(), installInput{Tool: "pmg"})
	require.NoError(t, err)
	link := filepath.Join(inst.Layout.Links, "pmg")
	require.NoError(t, os.Remove(link))
	require.NoError(t, os.Remove(filepath.Join(inst.Layout.Tools, "pmg", "0.38.0", "pmg")))

	res, err := inst.update(context.Background(), false)

	require.NoError(t, err)
	assert.Equal(t, changeRepair, res.Tools[0].Action)
	assert.Equal(t, "0.38.0", res.Tools[0].To)
	got, err := os.ReadFile(link)
	require.NoError(t, err)
	assert.Equal(t, "#!/bin/sh\necho pmg 0.38.0\n", string(got))
}

// A suite version with no archive for this platform makes the download take
// an older allowed version. tool update must never install it as an update.
func TestUpdateKeepsAToolWhenOnlyALowerVersionHasAnArchive(t *testing.T) {
	h := pkghost.New(t)
	publishSuite(h, 4, "26.12.1", "0.37.0", "0.36.0")
	inst := testInstaller(t, h, "zsh")
	_, err := inst.install(context.Background(), installInput{Tool: "pmg"})
	require.NoError(t, err)
	arm := func(v string) map[string]schema.ManifestArtifact {
		return map[string]schema.ManifestArtifact{"linux/arm64": h.Release("pmg", v, "linux/arm64", pkghost.PMG(v),
			map[string]string{"pmg": "pmg " + v})}
	}
	linux := map[string]schema.ManifestArtifact{"linux/amd64": h.Release("pmg", "0.36.0", "linux/amd64", pkghost.PMG("0.36.0"),
		map[string]string{"pmg": "#!/bin/sh\necho pmg 0.36.0\n"})}
	m := h.Manifest(5, map[string]schema.ManifestTool{
		"pmg": pkghost.Tool("0.38.0", "0.30.0", arm("0.38.0"), h.Older("pmg", "0.37.0", arm("0.37.0")), h.Older("pmg", "0.36.0", linux)),
	})
	m.Suite = "26.12.2"
	h.Publish(m)

	res, err := inst.update(context.Background(), false)

	require.NoError(t, err)
	pmg := res.Tools[0]
	assert.Equal(t, toolinstall.ChangeNone, pmg.Action)
	assert.Equal(t, "0.37.0", pmg.To)
	assert.NotEmpty(t, pmg.Note)
	r, err := inst.Store.Receipt("pmg")
	require.NoError(t, err)
	assert.Equal(t, "0.37.0", r.Version)
	assert.Equal(t, "26.12.1", r.Suite, "the receipt keeps the suite of its version")
	target, err := os.Readlink(filepath.Join(inst.Layout.Links, "pmg"))
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(inst.Layout.Tools, "pmg", "0.37.0", "pmg"), target)
}

// Rollback is a separate, explicit command. tool update only moves forward.
func TestUpdateNeverMovesAToolToALowerVersion(t *testing.T) {
	h := pkghost.New(t)
	publishSuite(h, 4, "26.12.1", "0.38.0")
	inst := testInstaller(t, h, "zsh")
	_, err := inst.install(context.Background(), installInput{Tool: "pmg"})
	require.NoError(t, err)
	publishSuite(h, 5, "26.12.2", "0.37.0", "0.38.0")

	res, err := inst.update(context.Background(), false)

	require.NoError(t, err)
	pmg := res.Tools[0]
	assert.Equal(t, toolinstall.ChangeNone, pmg.Action)
	assert.Equal(t, "0.38.0", pmg.To)
	assert.Contains(t, pmg.Note, "0.37.0")
	target, err := os.Readlink(filepath.Join(inst.Layout.Links, "pmg"))
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(inst.Layout.Tools, "pmg", "0.38.0", "pmg"), target)
}

// Without the floor record a host can replay an old signed manifest. Its
// suite is older than the base suite of the receipts. A month with a leading
// zero is not a semantic version, so the compare must not fail open on it.
func TestUpdateRefusesAManifestOlderThanTheBaseSuite(t *testing.T) {
	tests := []struct {
		name     string
		old, new string
	}{
		{name: "an older serial in the same month", old: "26.12.1", new: "26.12.2"},
		{name: "a base suite with a zero-padded month", old: "26.12.9", new: "27.01.1"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := pkghost.New(t)
			publishSuite(h, 4, tc.old, "0.37.0")
			inst := testInstaller(t, h, "zsh")
			_, err := inst.install(context.Background(), installInput{Tool: "pmg"})
			require.NoError(t, err)
			publishSuite(h, 5, tc.new, "0.38.0", "0.37.0")
			_, err = inst.update(context.Background(), false)
			require.NoError(t, err)
			require.NoError(t, os.Remove(filepath.Join(filepath.Dir(inst.Layout.Tools), "manifest", "stable.json")))
			publishSuite(h, 4, tc.old, "0.37.0")
			before := snapshot(t, inst.Layout.Tools, inst.Layout.Links)

			_, err = inst.update(context.Background(), false)

			var rollback *suiteRollbackError
			require.ErrorAs(t, err, &rollback)
			assert.Equal(t, CodeSuiteRollback, rollback.Code())
			assert.Equal(t, tc.new, rollback.Base)
			assert.Equal(t, toolowner.ExitCodeRefused, exitCodeOf(t, err))
			assert.Equal(t, before, snapshot(t, inst.Layout.Tools, inst.Layout.Links))
		})
	}
}

// --check is how a person or an agent sees the change before it happens.
func TestCheckPrintsThePlanAndChangesNoToolFile(t *testing.T) {
	tests := []struct {
		name string
		run  func(inst *installer) (*planResult, error)
	}{
		{name: "tool update --check", run: func(inst *installer) (*planResult, error) {
			return inst.update(context.Background(), true)
		}},
		{name: "tool install --check", run: func(inst *installer) (*planResult, error) {
			return inst.checkInstall(context.Background(), installInput{Tool: "pmg"})
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := pkghost.New(t)
			publishSuite(h, 4, "26.12.1", "0.37.0")
			inst := testInstaller(t, h, "zsh")
			_, err := inst.install(context.Background(), installInput{Tool: "pmg"})
			require.NoError(t, err)
			publishSuite(h, 5, "26.12.2", "0.38.0", "0.37.0")
			zshrc, err := os.ReadFile(filepath.Join(inst.Layout.Home, ".zshrc"))
			require.NoError(t, err)
			before := snapshot(t, inst.Layout.Tools, inst.Layout.Links)

			res, err := tc.run(inst)

			require.NoError(t, err)
			assert.True(t, res.Check)
			assert.Equal(t, "26.12.2", res.Suite)
			assert.Contains(t, res.Tools, toolPlan{Name: "pmg", Owner: "safedep", From: "0.37.0", To: "0.38.0", Action: toolinstall.ChangeUpdate})
			assert.Equal(t, before, snapshot(t, inst.Layout.Tools, inst.Layout.Links))
			after, err := os.ReadFile(filepath.Join(inst.Layout.Home, ".zshrc"))
			require.NoError(t, err)
			assert.Equal(t, string(zshrc), string(after))
		})
	}
}

// On a managed endpoint IT owns the tools. The refusal comes before any request.
func TestLifecycleCommandsRefuseOnAManagedEndpoint(t *testing.T) {
	tests := []struct {
		name string
		run  func(inst *installer) error
	}{
		{name: "tool update", run: func(inst *installer) error {
			_, err := inst.update(context.Background(), false)
			return err
		}},
		{name: "tool update --check", run: func(inst *installer) error {
			_, err := inst.update(context.Background(), true)
			return err
		}},
		{name: "tool install --check", run: func(inst *installer) error {
			_, err := inst.checkInstall(context.Background(), installInput{Tool: "pmg"})
			return err
		}},
		{name: "tool uninstall", run: func(inst *installer) error {
			_, err := inst.uninstall(context.Background(), "pmg", false)
			return err
		}},
		{name: "tool uninstall --check", run: func(inst *installer) error {
			_, err := inst.uninstall(context.Background(), "pmg", true)
			return err
		}},
	}
	for _, tc := range tests {
		for _, receipt := range []string{"a valid receipt", "a receipt of format 9"} {
			t.Run(tc.name+" with "+receipt, func(t *testing.T) {
				h := pkghost.New(t)
				publishSuite(h, 4, "26.12.1", "0.37.0")
				inst := testInstaller(t, h, "zsh")
				_, err := inst.install(context.Background(), installInput{Tool: "pmg"})
				require.NoError(t, err)
				if receipt != "a valid receipt" {
					root, err := os.OpenRoot(inst.Layout.Tools)
					require.NoError(t, err)
					data, err := root.ReadFile("pmg/receipt.json")
					require.NoError(t, err)
					require.Contains(t, string(data), `"format": 2`)
					data = bytes.Replace(data, []byte(`"format": 2`), []byte(`"format": 9`), 1)
					require.NoError(t, root.WriteFile("pmg/receipt.json", data, 0o600))
					require.NoError(t, root.Close())
				}
				publishSuite(h, 5, "26.12.2", "0.38.0", "0.37.0")
				requests := len(h.Requests())
				before := snapshot(t, inst.Layout.Tools, inst.Layout.Links)
				inst.UserScope = func() error {
					return &cloudmode.ManagedEndpointError{Source: "/etc/safedep/cloud.yml"}
				}

				err = tc.run(inst)

				var managed *cloudmode.ManagedEndpointError
				require.ErrorAs(t, err, &managed)
				assert.Equal(t, cloudmode.CodeManagedEndpoint, managed.Code())
				assert.Equal(t, toolowner.ExitCodeRefused, exitCodeOf(t, err))
				assert.Len(t, h.Requests(), requests, "a refusal fetches nothing")
				assert.Equal(t, before, snapshot(t, inst.Layout.Tools, inst.Layout.Links))
			})
		}
	}
}

// The managed check comes first in each command. A missing home folder or a
// scheduler that fails to start must not hide the refusal with exit code 1.
func TestLifecycleCommandsCheckTheManagedEndpointFirst(t *testing.T) {
	tests := []struct {
		name   string
		newCmd func(*app.App) *cobra.Command
		args   []string
	}{
		{name: "tool install", newCmd: installCmd, args: []string{"pmg"}},
		{name: "tool update", newCmd: updateCmd},
		{name: "tool uninstall", newCmd: uninstallCmd, args: []string{"pmg"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			for _, k := range []string{"HOME", "USERPROFILE", "LOCALAPPDATA"} {
				t.Setenv(k, "")
			}
			prev := userScope
			userScope = func() error { return &cloudmode.ManagedEndpointError{Source: "/etc/safedep/cloud.yml"} }
			t.Cleanup(func() { userScope = prev })

			err := runJSON(t, tc.newCmd, &struct{}{}, tc.args...)

			var managed *cloudmode.ManagedEndpointError
			require.ErrorAs(t, err, &managed)
			assert.Equal(t, toolowner.ExitCodeRefused, exitCodeOf(t, err))
		})
	}
}

func exitCodeOf(t *testing.T, err error) int {
	t.Helper()
	var coded interface {
		ExitCode() int
		Refusal()
	}
	if !assert.ErrorAs(t, err, &coded) {
		return 1
	}
	return coded.ExitCode()
}

// holdLock takes the lock of the tool cache, runs start, waits until start
// says that it waits, runs change with the locked store, and releases the lock.
func holdLock(t *testing.T, inst *installer, start func(), change func(store *toolcache.Store)) {
	t.Helper()
	stderr := &stderrRecorder{wrote: make(chan struct{}, 1)}
	output.SetWriters(io.Discard, stderr)
	t.Cleanup(func() { output.SetWriters(os.Stdout, os.Stderr) })
	store, unlock, err := toolcache.New(inst.Layout).Lock(t.Context(), nil)
	require.NoError(t, err)
	defer unlock()
	go start()
	select {
	case <-stderr.wrote:
	case <-time.After(5 * time.Second):
		require.Fail(t, "the command did not wait for the lock")
	}
	change(store)
}

func installOther(t *testing.T, store *toolcache.Store, version string) {
	t.Helper()
	src := filepath.Join(t.TempDir(), "pmg")
	require.NoError(t, os.WriteFile(src, []byte("#!/bin/sh\necho pmg "+version+"\n"), 0o600))
	_, err := store.Install(toolcache.Release{Tool: "pmg", Version: version, Files: []toolcache.File{{Name: "pmg", Source: src, Link: true}}})
	require.NoError(t, err)
}

// Another run can change a tool between the plan and the lock. The update
// must not replace the version that the other run installed.
func TestUpdateSkipsAToolThatAnotherRunChanged(t *testing.T) {
	h := pkghost.New(t)
	publishSuite(h, 4, "26.12.1", "0.37.0")
	inst := testInstaller(t, h, "zsh")
	_, err := inst.install(context.Background(), installInput{Tool: "pmg"})
	require.NoError(t, err)
	publishSuite(h, 5, "26.12.2", "0.38.0", "0.37.0")
	type result struct {
		res *planResult
		err error
	}
	done := make(chan result, 1)

	holdLock(t, inst, func() {
		res, err := inst.update(context.Background(), false)
		done <- result{res, err}
	}, func(store *toolcache.Store) { installOther(t, store, "0.39.0") })

	r := <-done
	require.NoError(t, r.err)
	assert.Equal(t, changeSkipped, r.res.Tools[0].Action)
	receipt, err := inst.Store.Receipt("pmg")
	require.NoError(t, err)
	assert.Equal(t, "0.39.0", receipt.Version)
}

// The uninstall undoes the receipt that it read under the lock.
func TestUninstallReadsTheReceiptUnderTheLock(t *testing.T) {
	h := pkghost.New(t)
	publishPMG(h)
	inst := testInstaller(t, h, "zsh")
	_, err := inst.install(context.Background(), installInput{Tool: "pmg"})
	require.NoError(t, err)
	type result struct {
		res *uninstallResult
		err error
	}
	done := make(chan result, 1)

	holdLock(t, inst, func() {
		res, err := inst.uninstall(context.Background(), "pmg", false)
		done <- result{res, err}
	}, func(store *toolcache.Store) { installOther(t, store, "0.39.0") })

	r := <-done
	require.NoError(t, r.err)
	assert.Equal(t, "0.39.0", r.res.Version)
	assert.Contains(t, r.res.Removed, filepath.Join(inst.Layout.Tools, "pmg", "0.39.0", "pmg"))
}

// A move of the suite alone also writes a receipt under the lock. Without a
// line on stderr the wait seems to hang.
func TestUpdateOfTheSuiteAloneWaitsForAnotherRunAndSaysSo(t *testing.T) {
	h := pkghost.New(t)
	publishSuite(h, 4, "26.12.1", "0.38.0")
	inst := testInstaller(t, h, "zsh")
	_, err := inst.install(context.Background(), installInput{Tool: "pmg"})
	require.NoError(t, err)
	publishSuite(h, 5, "26.12.2", "0.38.0")
	type result struct {
		res *planResult
		err error
	}
	done := make(chan result, 1)

	holdLock(t, inst, func() {
		res, err := inst.update(context.Background(), false)
		done <- result{res, err}
	}, func(store *toolcache.Store) { installOther(t, store, "0.39.0") })

	r := <-done
	require.NoError(t, r.err)
	assert.Equal(t, changeSkipped, r.res.Tools[0].Action)
	receipt, err := inst.Store.Receipt("pmg")
	require.NoError(t, err)
	assert.Equal(t, "0.39.0", receipt.Version)
}

// The suite need not allow a version above it. A repair of such a version
// would be refused after other tools changed.
func TestUpdateDoesNotRepairAToolAboveTheVersionOfTheSuite(t *testing.T) {
	h := pkghost.New(t)
	publishSuite(h, 4, "26.12.1", "0.37.0")
	inst := testInstaller(t, h, "zsh")
	_, err := inst.install(context.Background(), installInput{Tool: "pmg"})
	require.NoError(t, err)
	src := filepath.Join(t.TempDir(), "vet")
	require.NoError(t, os.WriteFile(src, []byte("#!/bin/sh\necho vet 1.1.0\n"), 0o600))
	_, err = inst.Store.Install(toolcache.Release{Tool: "vet", Version: "1.1.0", Suite: "26.12.1",
		Files: []toolcache.File{{Name: "vet", Source: src, Link: true}}})
	require.NoError(t, err)
	require.NoError(t, os.Remove(filepath.Join(inst.Layout.Links, "vet")))
	publishSuite(h, 5, "26.12.2", "0.38.0", "0.37.0")

	res, err := inst.update(context.Background(), false)

	require.NoError(t, err)
	assert.Equal(t, toolPlan{Name: "pmg", Owner: "safedep", From: "0.37.0", To: "0.38.0", Action: toolinstall.ChangeUpdate}, res.Tools[0])
	vet := res.Tools[2]
	assert.Equal(t, toolinstall.ChangeNone, vet.Action)
	assert.Equal(t, "1.1.0", vet.To)
	assert.Contains(t, vet.Note, "safedep tool install vet")
	r, err := inst.Store.Receipt("vet")
	require.NoError(t, err)
	assert.Equal(t, "1.1.0", r.Version)
}

// When a later tool fails, a person must still see the tools that changed
// before it. The exit code says that the command changed files.
func TestUpdateReturnsTheToolsThatChangedBeforeAFailure(t *testing.T) {
	h := pkghost.New(t)
	publishSuite(h, 4, "26.12.1", "0.37.0")
	inst := testInstaller(t, h, "zsh")
	_, err := inst.install(context.Background(), installInput{Tool: "pmg"})
	require.NoError(t, err)
	src := filepath.Join(t.TempDir(), "vet")
	require.NoError(t, os.WriteFile(src, []byte("#!/bin/sh\necho vet 0.9.0\n"), 0o600))
	_, err = inst.Store.Install(toolcache.Release{Tool: "vet", Version: "0.9.0", Files: []toolcache.File{{Name: "vet", Source: src, Link: true}}})
	require.NoError(t, err)
	// The vet entry of this suite names an archive of pmg, which the catalog pin of vet refuses.
	publishSuite(h, 5, "26.12.2", "0.38.0", "0.37.0")

	res, err := inst.update(context.Background(), false)

	var partial *partialUpdateError
	require.ErrorAs(t, err, &partial)
	assert.Equal(t, "vet", partial.Tool)
	var refusal interface{ Refusal() }
	assert.False(t, errors.As(err, &refusal), "exit code 1, because tools changed")
	require.NotNil(t, res)
	assert.Equal(t, []toolPlan{
		{Name: "pmg", Owner: "safedep", From: "0.37.0", To: "0.38.0", Action: toolinstall.ChangeUpdate},
		{Name: "safedep", Action: changeNotInstalled},
		{Name: "vet", Owner: "safedep", From: "0.9.0", To: "1.0.0", Action: changeFailed},
	}, res.Tools)
	r, err := inst.Store.Receipt("pmg")
	require.NoError(t, err)
	assert.Equal(t, "0.38.0", r.Version)
}
