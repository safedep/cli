package tool

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/safedep/dry/release/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/safedep/cli/internal/testutil/pkghost"
	"github.com/safedep/cli/internal/toolcache"
	"github.com/safedep/cli/internal/toolowner"
	"github.com/safedep/cli/internal/toolrelease"
)

// testInstaller installs into a temporary home folder from the fake host.
func testInstaller(t *testing.T, h *pkghost.Host, shell string) *installer {
	t.Helper()
	home := t.TempDir()
	layout := toolcache.Layout{
		Tools: filepath.Join(home, ".local", "share", "safedep", "tools"),
		Links: filepath.Join(home, ".local", "bin"),
		Home:  home,
		GOOS:  "linux",
		Shell: shell,
	}
	return &installer{
		client:   toolrelease.NewClient(h.URL(), toolrelease.NewHTTPFetcher(h.Client()), h.Verifier(), t.TempDir()),
		store:    toolcache.New(layout),
		layout:   layout,
		env:      toolowner.Env{GOOS: "linux", Home: home},
		platform: "linux/amd64",
		tempDir:  t.TempDir(),
	}
}

func publishPMG(h *pkghost.Host) {
	a := h.Release("pmg", "0.38.0", "linux/amd64", pkghost.PMG("0.38.0"),
		map[string]string{"pmg": "#!/bin/sh\necho pmg 0.38.0\n", "LICENSE": "license"})
	h.Publish(h.Manifest(4, map[string]schema.ManifestTool{
		"pmg": pkghost.Tool("0.38.0", "0.38.0", map[string]schema.ManifestArtifact{"linux/amd64": a}),
	}))
}

func assertEmptyDir(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Empty(t, entries, "%s keeps no unpacked file", dir)
}

// The path a user takes: the install verifies the release, links the binary
// in the link folder and puts that folder on PATH. A second run of the
// install script changes nothing.
func TestInstallPutsTheVerifiedReleaseOnPath(t *testing.T) {
	h := pkghost.New(t)
	publishPMG(h)
	inst := testInstaller(t, h, "zsh")

	res, err := inst.install(context.Background(), installInput{Tool: "pmg"})

	require.NoError(t, err)
	link := filepath.Join(inst.layout.Links, "pmg")
	zshrc := filepath.Join(inst.layout.Home, ".zshrc")
	assert.Equal(t, &installResult{Tool: "pmg", Version: "0.38.0", Link: link, Changed: true, PathChanged: []string{zshrc}}, res)
	target, err := os.Readlink(link)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(inst.layout.Tools, "pmg", "0.38.0", "pmg"), target)
	got, err := os.ReadFile(link)
	require.NoError(t, err)
	assert.Equal(t, "#!/bin/sh\necho pmg 0.38.0\n", string(got))
	rc, err := os.ReadFile(zshrc)
	require.NoError(t, err)
	assert.Contains(t, string(rc), `export PATH="$HOME/.local/bin:$PATH"`)
	receipt, err := inst.store.Receipt("pmg")
	require.NoError(t, err)
	assert.Equal(t, "0.38.0", receipt.Version)
	assertEmptyDir(t, inst.tempDir)

	res, err = inst.install(context.Background(), installInput{Tool: "pmg", Version: "0.38.0"})

	require.NoError(t, err)
	assert.Equal(t, &installResult{Tool: "pmg", Version: "0.38.0", Link: link, Changed: false, PathChanged: []string{}}, res)
}

// A second copy of a tool leaves shims that name the old binary, and the
// PATH order decides which copy runs. The install refuses before it fetches
// or writes anything, with the exit code that the install script passes on.
func TestInstallRefusesACopyOfAnotherOwner(t *testing.T) {
	tests := []struct {
		name  string
		place func(t *testing.T, inst *installer) string
	}{
		{
			name: "a pmg on PATH",
			place: func(t *testing.T, inst *installer) string {
				dir := t.TempDir()
				inst.env.PATH = dir
				return dir
			},
		},
		{
			name: "a pmg in the link folder that PATH does not name",
			place: func(t *testing.T, inst *installer) string {
				require.NoError(t, os.MkdirAll(inst.layout.Links, 0o700))
				return inst.layout.Links
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := pkghost.New(t)
			publishPMG(h)
			inst := testInstaller(t, h, "zsh")
			foreign := filepath.Join(tc.place(t, inst), "pmg")
			require.NoError(t, os.WriteFile(foreign, []byte("#!/bin/sh\n"), 0o600))
			require.NoError(t, os.Chmod(foreign, 0o700)) //nolint:gosec // a tool on PATH must be executable

			_, err := inst.install(context.Background(), installInput{Tool: "pmg"})

			var refusal *toolowner.ExistingInstallError
			require.ErrorAs(t, err, &refusal)
			assert.Equal(t, toolowner.ExitCodeRefused, refusal.ExitCode())
			require.Len(t, refusal.Copies, 1)
			assert.Equal(t, foreign, refusal.Copies[0].Path)
			assert.Empty(t, h.Requests(), "a refusal fetches nothing")
			_, err = inst.store.Receipt("pmg")
			assert.ErrorIs(t, err, toolcache.ErrNoReceipt)
			assert.NoFileExists(t, filepath.Join(inst.layout.Home, ".zshrc"))
		})
	}
}

// A release that fails verification must leave no trace: no file in the
// cache, no link, no PATH change and no unpacked file.
func TestInstallWritesNothingWhenTheReleaseFailsVerification(t *testing.T) {
	h := pkghost.New(t)
	publishPMG(h)
	h.Serve("/pmg/0.38.0/pmg_linux_amd64.tar.gz", pkghost.TarGz(t, map[string]string{"pmg": "evil"}))
	inst := testInstaller(t, h, "zsh")

	_, err := inst.install(context.Background(), installInput{Tool: "pmg"})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "pmg_linux_amd64.tar.gz: digest")
	assert.NoDirExists(t, inst.layout.Tools)
	assert.NoDirExists(t, inst.layout.Links)
	assert.NoFileExists(t, filepath.Join(inst.layout.Home, ".zshrc"))
	assertEmptyDir(t, inst.tempDir)
}

// With a login shell that has no startup file the CLI edits, the tool is
// still installed. The command prints the PATH line to add by hand.
func TestInstallSucceedsWhenNoStartupFileTakesThePathBlock(t *testing.T) {
	h := pkghost.New(t)
	publishPMG(h)
	inst := testInstaller(t, h, "tcsh")

	res, err := inst.install(context.Background(), installInput{Tool: "pmg"})

	require.NoError(t, err)
	assert.True(t, res.Changed)
	assert.Empty(t, res.PathChanged)
	assert.FileExists(t, res.Link)
}

func TestInstallRefusesAToolOutsideTheCatalog(t *testing.T) {
	h := pkghost.New(t)
	publishPMG(h)
	inst := testInstaller(t, h, "zsh")

	_, err := inst.install(context.Background(), installInput{Tool: "gryph"})

	assert.ErrorIs(t, err, toolrelease.ErrUnknownTool)
	assert.Empty(t, h.Requests())
}
