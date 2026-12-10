package tool

import (
	"bytes"
	"cmp"
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/safedep/dry/release/schema"
	"github.com/safedep/dry/tui/output"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/safedep/cli/internal/app"
	"github.com/safedep/cli/internal/cloudmode"
	"github.com/safedep/cli/internal/config"
	"github.com/safedep/cli/internal/orchestrator"
	"github.com/safedep/cli/internal/testutil/pkghost"
	"github.com/safedep/cli/internal/toolcache"
	"github.com/safedep/cli/internal/toolinstall"
	"github.com/safedep/cli/internal/toolowner"
	"github.com/safedep/cli/internal/toolrelease"
	"github.com/safedep/cli/internal/toolsetup"
)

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
	client := toolrelease.NewClient(h.URL(), toolrelease.NewHTTPFetcher(h.Client()), h.Verifier(),
		toolrelease.Dirs{Cache: t.TempDir(), State: filepath.Dir(layout.Tools)})
	store := toolcache.New(layout)
	return &installer{&toolinstall.Installer{
		UserScope: func() error { return nil },
		NewClient: func(context.Context) (*toolrelease.Client, error) { return client, nil },
		Store:     store,
		Layout:    layout,
		Env:       toolowner.Env{GOOS: "linux", Home: home},
		Setup:     toolsetup.New(store, layout, &fakeRunner{}, nil),
		Platform:  "linux/amd64",
		TempDir:   t.TempDir(),
	}}
}

// fakeRunner stands for the setup commands of the tools. It fails each
// command whose arguments are in fail, with exit code 1.
type fakeRunner struct {
	calls [][]string
	fail  [][]string
}

func (f *fakeRunner) Run(_ context.Context, c orchestrator.Command) (orchestrator.Result, error) {
	f.calls = append(f.calls, c.Args)
	if slices.ContainsFunc(f.fail, func(args []string) bool { return slices.Equal(args, c.Args) }) {
		return orchestrator.Result{}, &orchestrator.ExitError{Command: c.String(), ExitCode: 1}
	}
	return orchestrator.Result{}, nil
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

// A second run of the install script must change nothing.
func TestInstallPutsTheVerifiedReleaseOnPath(t *testing.T) {
	h := pkghost.New(t)
	publishPMG(h)
	inst := testInstaller(t, h, "zsh")

	res, err := inst.install(context.Background(), installInput{Tool: "pmg"})

	require.NoError(t, err)
	link := filepath.Join(inst.Layout.Links, "pmg")
	zshrc := filepath.Join(inst.Layout.Home, ".zshrc")
	assert.Equal(t, &installResult{Tool: "pmg", Version: "0.38.0", Link: link, Changed: true, PathChanged: []string{zshrc}}, res)
	target, err := os.Readlink(link)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(inst.Layout.Tools, "pmg", "0.38.0", "pmg"), target)
	got, err := os.ReadFile(link)
	require.NoError(t, err)
	assert.Equal(t, "#!/bin/sh\necho pmg 0.38.0\n", string(got))
	rc, err := os.ReadFile(zshrc)
	require.NoError(t, err)
	assert.Contains(t, string(rc), `export PATH="$HOME/.local/bin:$PATH"`)
	receipt, err := inst.Store.Receipt("pmg")
	require.NoError(t, err)
	assert.Equal(t, "0.38.0", receipt.Version)
	assert.Equal(t, "26.12.1", receipt.Suite, "the receipt records the suite that names the version")
	assertEmptyDir(t, inst.TempDir)

	res, err = inst.install(context.Background(), installInput{Tool: "pmg", Version: "0.38.0"})

	require.NoError(t, err)
	assert.Equal(t, &installResult{Tool: "pmg", Version: "0.38.0", Link: link, Changed: false, PathChanged: []string{}}, res)
}

// With two copies of a tool, the PATH order decides which copy runs.
func TestInstallRefusesACopyOfAnotherOwner(t *testing.T) {
	tests := []struct {
		name  string
		place func(t *testing.T, inst *installer) string
	}{
		{
			name: "a pmg on PATH",
			place: func(t *testing.T, inst *installer) string {
				dir := t.TempDir()
				inst.Env.PATH = dir
				return dir
			},
		},
		{
			name: "a pmg in the link folder that PATH does not name",
			place: func(t *testing.T, inst *installer) string {
				require.NoError(t, os.MkdirAll(inst.Layout.Links, 0o700))
				return inst.Layout.Links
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
			_, err = inst.Store.Receipt("pmg")
			assert.ErrorIs(t, err, toolcache.ErrNoReceipt)
			assert.NoFileExists(t, filepath.Join(inst.Layout.Home, ".zshrc"))
		})
	}
}

// On a managed endpoint IT owns the tools. A user install would fight that setup.
func TestInstallRefusesOnAManagedEndpoint(t *testing.T) {
	h := pkghost.New(t)
	publishPMG(h)
	inst := testInstaller(t, h, "zsh")
	inst.UserScope = func() error {
		return &cloudmode.ManagedEndpointError{Source: "/etc/safedep/cloud.yml"}
	}

	_, err := inst.install(context.Background(), installInput{Tool: "pmg"})

	var managed *cloudmode.ManagedEndpointError
	require.ErrorAs(t, err, &managed)
	assert.Equal(t, cloudmode.CodeManagedEndpoint, managed.Code())
	assert.Equal(t, toolowner.ExitCodeRefused, managed.ExitCode())
	assert.Empty(t, h.Requests(), "a refusal fetches nothing")
	assert.NoDirExists(t, inst.Layout.Tools)
	assert.NoDirExists(t, inst.Layout.Links)
	assert.NoFileExists(t, filepath.Join(inst.Layout.Home, ".zshrc"))
	assertEmptyDir(t, inst.TempDir)
}

func TestInstallWritesNothingWhenTheReleaseFailsVerification(t *testing.T) {
	h := pkghost.New(t)
	publishPMG(h)
	h.Serve("/pmg/0.38.0/pmg_linux_amd64.tar.gz", pkghost.TarGz(t, map[string]string{"pmg": "evil"}))
	inst := testInstaller(t, h, "zsh")

	_, err := inst.install(context.Background(), installInput{Tool: "pmg"})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "pmg_linux_amd64.tar.gz: digest")
	assert.NoDirExists(t, inst.Layout.Tools)
	assert.NoDirExists(t, inst.Layout.Links)
	assert.NoFileExists(t, filepath.Join(inst.Layout.Home, ".zshrc"))
	assertEmptyDir(t, inst.TempDir)
}

type stderrRecorder struct {
	mu    sync.Mutex
	buf   bytes.Buffer
	wrote chan struct{}
}

func (r *stderrRecorder) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	select {
	case r.wrote <- struct{}{}:
	default:
	}
	return r.buf.Write(p)
}

func (r *stderrRecorder) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.buf.String()
}

// The wait has no bound, so without a line on stderr the command seems to hang.
func TestInstallWaitsForAnotherRunAndSaysSo(t *testing.T) {
	h := pkghost.New(t)
	publishPMG(h)
	inst := testInstaller(t, h, "zsh")
	stderr := &stderrRecorder{wrote: make(chan struct{}, 1)}
	output.SetWriters(io.Discard, stderr)
	t.Cleanup(func() { output.SetWriters(os.Stdout, os.Stderr) })
	_, unlock, err := toolcache.New(inst.Layout).Lock(t.Context(), nil)
	require.NoError(t, err)

	type result struct {
		res *installResult
		err error
	}
	done := make(chan result, 1)
	go func() {
		res, err := inst.install(context.Background(), installInput{Tool: "pmg"})
		done <- result{res, err}
	}()
	select {
	case <-stderr.wrote:
	case r := <-done:
		unlock()
		require.Failf(t, "the install did not wait for the lock", "error: %v", r.err)
	case <-time.After(5 * time.Second):
		unlock()
		require.Fail(t, "the install did not say that it waits")
	}

	assert.Contains(t, stderr.String(), "safedep waits for another safedep run to finish")
	_, err = inst.Store.Receipt("pmg")
	require.ErrorIs(t, err, toolcache.ErrNoReceipt, "the install writes no receipt while it waits")
	assert.NoDirExists(t, inst.Layout.Links)
	zshrc := filepath.Join(inst.Layout.Home, ".zshrc")
	assert.NoFileExists(t, zshrc)

	unlock()
	select {
	case r := <-done:
		require.NoError(t, r.err)
		link := filepath.Join(inst.Layout.Links, "pmg")
		assert.Equal(t, &installResult{Tool: "pmg", Version: "0.38.0", Link: link, Changed: true, PathChanged: []string{zshrc}}, r.res)
	case <-time.After(5 * time.Second):
		require.Fail(t, "the install did not finish after the lock was released")
	}
}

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

// The install script reads exit code 3 as a refusal that changed nothing.
func TestInstallCommandRefusesBeforeItFetchesOrWrites(t *testing.T) {
	tests := []struct {
		name    string
		tool    string
		foreign bool
		want    any
	}{
		{name: "a tool outside the catalog", tool: "gryph", want: new(*toolrelease.RefusalError)},
		{name: "a copy of another owner on PATH", tool: "pmg", foreign: true, want: new(*toolowner.ExistingInstallError)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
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
			if tc.foreign {
				name := "pmg"
				if runtime.GOOS == "windows" {
					name = "pmg.exe"
				}
				foreign := filepath.Join(bin, name)
				require.NoError(t, os.WriteFile(foreign, []byte("#!/bin/sh\n"), 0o600))
				require.NoError(t, os.Chmod(foreign, 0o700)) //nolint:gosec // a tool on PATH must be executable
			}
			// The command uses the real client, so a missed refusal would edit the real user PATH.
			requireRefusalWithoutNetwork(t, tc.tool)
			prev := output.CurrentMode()
			output.SetMode(output.Agent)
			defer output.SetMode(prev)
			cmd := installCmd(app.New(&config.Config{}))
			cmd.SetArgs([]string{tc.tool})
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)

			err := cmd.ExecuteContext(context.Background())

			require.ErrorAs(t, err, tc.want)
			var coded interface{ ExitCode() int }
			require.ErrorAs(t, err, &coded)
			assert.Equal(t, toolowner.ExitCodeRefused, coded.ExitCode())
			entries, err := os.ReadDir(home)
			require.NoError(t, err)
			assert.Empty(t, entries, "a refusal writes nothing in the home folder")
		})
	}
}

func requireRefusalWithoutNetwork(t *testing.T, tool string) {
	t.Helper()
	if toolrelease.CheckTool(tool) != nil {
		return
	}
	env, err := toolowner.CurrentEnv()
	require.NoError(t, err)
	copies, err := toolowner.Finder{Env: env}.Find(tool)
	require.NoError(t, err)
	require.NotEmpty(t, copies, "the owner check must find the copy of %s on PATH", tool)
}

// The receipt records a suite only for the version of that suite, so the plan must not promise more.
func TestInstallCheckNamesTheSuiteOnlyForTheVersionOfTheSuite(t *testing.T) {
	tests := []struct {
		name    string
		version string
		want    string
	}{
		{name: "the version of the suite", want: "26.12.2"},
		{name: "an older allowed version", version: "0.37.0"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := pkghost.New(t)
			publishSuite(h, 5, "26.12.2", "0.38.0", "0.37.0")
			inst := testInstaller(t, h, "zsh")

			res, err := inst.checkInstall(context.Background(), installInput{Tool: "pmg", Version: tc.version})

			require.NoError(t, err)
			assert.Equal(t, tc.want, res.Suite)
			assert.Equal(t, []toolPlan{{Name: "pmg", To: cmp.Or(tc.version, "0.38.0"), Action: toolinstall.ChangeInstall}}, res.Tools)
		})
	}
}
