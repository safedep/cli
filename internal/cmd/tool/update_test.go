package tool

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/safedep/dry/release/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/safedep/cli/internal/cloudmode"
	"github.com/safedep/cli/internal/testutil/pkghost"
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
	inst.env.PATH = dir
	vet := placeForeign(t, dir, "vet")

	res, err := inst.update(context.Background(), false)

	require.NoError(t, err)
	assert.Equal(t, &planResult{
		Check: false,
		Suite: "26.12.2",
		Tools: []toolPlan{
			{Name: "pmg", Owner: "safedep", From: "0.37.0", To: "0.38.0", Action: changeUpdate},
			{Name: "safedep", Action: changeNotInstalled},
			{Name: "vet", Owner: "external", To: "1.0.0", Action: changeOtherOwner, OwnerSteps: []string{"rm '" + vet + "'"}},
		},
		PathChanged: []string{},
	}, res)
	target, err := os.Readlink(filepath.Join(inst.layout.Links, "pmg"))
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(inst.layout.Tools, "pmg", "0.38.0", "pmg"), target)
	r, err := inst.store.Receipt("pmg")
	require.NoError(t, err)
	assert.Equal(t, "0.38.0", r.Version)
	assert.Equal(t, "26.12.2", r.Suite)
	assert.NoDirExists(t, filepath.Join(inst.layout.Tools, "pmg", "0.37.0"))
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
	assert.Equal(t, toolPlan{Name: "pmg", Owner: "safedep", From: "0.38.0", To: "0.38.0", Action: changeNone}, res.Tools[0])
	r, err := inst.store.Receipt("pmg")
	require.NoError(t, err)
	assert.Equal(t, "26.12.2", r.Suite)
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
			zshrc, err := os.ReadFile(filepath.Join(inst.layout.Home, ".zshrc"))
			require.NoError(t, err)
			before := snapshot(t, inst.layout.Tools, inst.layout.Links)

			res, err := tc.run(inst)

			require.NoError(t, err)
			assert.True(t, res.Check)
			assert.Equal(t, "26.12.2", res.Suite)
			assert.Contains(t, res.Tools, toolPlan{Name: "pmg", Owner: "safedep", From: "0.37.0", To: "0.38.0", Action: changeUpdate})
			assert.Equal(t, before, snapshot(t, inst.layout.Tools, inst.layout.Links))
			after, err := os.ReadFile(filepath.Join(inst.layout.Home, ".zshrc"))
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
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := pkghost.New(t)
			publishSuite(h, 4, "26.12.1", "0.37.0")
			inst := testInstaller(t, h, "zsh")
			_, err := inst.install(context.Background(), installInput{Tool: "pmg"})
			require.NoError(t, err)
			publishSuite(h, 5, "26.12.2", "0.38.0", "0.37.0")
			requests := len(h.Requests())
			before := snapshot(t, inst.layout.Tools, inst.layout.Links)
			inst.userScope = func() error {
				return &cloudmode.ManagedEndpointError{Source: "/etc/safedep/cloud.yml"}
			}

			err = tc.run(inst)

			var managed *cloudmode.ManagedEndpointError
			require.ErrorAs(t, err, &managed)
			assert.Equal(t, cloudmode.CodeManagedEndpoint, managed.Code())
			assert.Equal(t, toolowner.ExitCodeRefused, exitCodeOf(t, err))
			assert.Len(t, h.Requests(), requests, "a refusal fetches nothing")
			assert.Equal(t, before, snapshot(t, inst.layout.Tools, inst.layout.Links))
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
