package tool

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/safedep/dry/release/schema"
	"github.com/safedep/dry/tui/output"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/safedep/cli/internal/app"
	"github.com/safedep/cli/internal/config"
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
	client := toolrelease.NewClient(h.URL(), toolrelease.NewHTTPFetcher(h.Client()), h.Verifier(),
		toolrelease.Dirs{Cache: t.TempDir(), State: filepath.Dir(layout.Tools)})
	return &installer{
		newClient: func(context.Context) (*toolrelease.Client, error) { return client, nil },
		store:     toolcache.New(layout),
		layout:    layout,
		env:       toolowner.Env{GOOS: "linux", Home: home},
		platform:  "linux/amd64",
		tempDir:   t.TempDir(),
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

// stderrRecorder records the messages of the command and signals the first
// one. The test reads it while the install runs in another goroutine.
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

// A second install waits while another run changes the tool cache. The wait
// has no bound, so without a line on stderr the person sees a command that
// hangs. The install takes the lock before it places a file, so the other
// run cannot change the receipt, the links or PATH between the install and
// the PATH edit.
func TestInstallWaitsForAnotherRunAndSaysSo(t *testing.T) {
	h := pkghost.New(t)
	publishPMG(h)
	inst := testInstaller(t, h, "zsh")
	stderr := &stderrRecorder{wrote: make(chan struct{}, 1)}
	output.SetWriters(io.Discard, stderr)
	t.Cleanup(func() { output.SetWriters(os.Stdout, os.Stderr) })
	_, unlock, err := toolcache.New(inst.layout).Lock(t.Context(), nil)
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
	_, err = inst.store.Receipt("pmg")
	require.ErrorIs(t, err, toolcache.ErrNoReceipt, "the install writes no receipt while it waits")
	assert.NoDirExists(t, inst.layout.Links)
	zshrc := filepath.Join(inst.layout.Home, ".zshrc")
	assert.NoFileExists(t, zshrc)

	unlock()
	select {
	case r := <-done:
		require.NoError(t, r.err)
		link := filepath.Join(inst.layout.Links, "pmg")
		assert.Equal(t, &installResult{Tool: "pmg", Version: "0.38.0", Link: link, Changed: true, PathChanged: []string{zshrc}}, r.res)
	case <-time.After(5 * time.Second):
		require.Fail(t, "the install did not finish after the lock was released")
	}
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

// The install script runs the command on a new machine. A refusal of the
// tool or of a copy on PATH must change nothing there: the command checks
// the tool and the owners of the copies on PATH before it fetches the
// Sigstore trusted root, which writes the CLI cache. The exit code 3 tells
// the script that the command refused.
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
				// Windows finds a tool on PATH only by its extension.
				name := "pmg"
				if runtime.GOOS == "windows" {
					name = "pmg.exe"
				}
				foreign := filepath.Join(bin, name)
				require.NoError(t, os.WriteFile(foreign, []byte("#!/bin/sh\n"), 0o600))
				require.NoError(t, os.Chmod(foreign, 0o700)) //nolint:gosec // a tool on PATH must be executable
			}
			// The command builds the real client. A fixture that the
			// refusal does not see would fetch real releases and edit the
			// real user PATH, so the test stops first.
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

// requireRefusalWithoutNetwork checks that tool fails a check that needs no
// network on this OS: the catalog check, or the owner check of the copies on
// the PATH of the process.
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
