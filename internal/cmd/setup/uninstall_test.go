package setup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/safedep/dry/cloud"
	"github.com/safedep/dry/release/schema"
	"github.com/safedep/dry/usefulerror"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/safedep/cli/internal/agent"
	authmocks "github.com/safedep/cli/internal/auth/mocks"
	"github.com/safedep/cli/internal/cloudmode"
	"github.com/safedep/cli/internal/orchestrator"
	"github.com/safedep/cli/internal/schedule"
	"github.com/safedep/cli/internal/setuprecord"
	"github.com/safedep/cli/internal/testutil/pkghost"
	"github.com/safedep/cli/internal/toolcache"
	"github.com/safedep/cli/internal/toolowner"
	"github.com/safedep/cli/internal/toolrelease"
	"github.com/safedep/cli/internal/toolsetup"
	"github.com/safedep/cli/internal/toolsetup/mocks"
)

// fixture is a user tool cache over a temporary home folder, with fakes for
// the tool commands and the OS scheduler that write one shared event log.
type fixture struct {
	u      *uninstaller
	layout toolcache.Layout
	store  *toolcache.Store
	run    *eventRunner
	events *[]string
	client *toolrelease.Client
	m      schema.Manifest
}

type eventRunner struct {
	events *[]string
	fail   []string
}

// Run answers "pmg config get cloud.enabled" with false, so setup turns the
// cloud connection on and records it.
func (f *eventRunner) Run(_ context.Context, c orchestrator.Command) (orchestrator.Result, error) {
	cmd := strings.Join(append([]string{filepath.Base(c.Path)}, c.Args...), " ")
	*f.events = append(*f.events, cmd)
	if slices.Contains(f.fail, cmd) {
		return orchestrator.Result{}, &orchestrator.ExitError{Command: cmd, ExitCode: 1}
	}
	if cmd == "pmg config get cloud.enabled" {
		return orchestrator.Result{Stdout: []byte("false\n")}, nil
	}
	return orchestrator.Result{}, nil
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	home := t.TempDir()
	layout := toolcache.Layout{
		Tools: filepath.Join(home, ".local", "share", "safedep", "tools"),
		Links: filepath.Join(home, ".local", "bin"),
		Home:  home,
		GOOS:  "linux",
		Shell: "zsh",
	}
	require.NoError(t, os.WriteFile(filepath.Join(home, ".zshrc"), []byte("alias ll='ls -l'\n"), 0o600))

	h := pkghost.New(t)
	pmg := h.Release("pmg", "0.38.0", "linux/amd64", pkghost.PMG("0.38.0"), map[string]string{"pmg": "#!/bin/sh\n"})
	vet := h.Release("vet", "2.0.0", "linux/amd64",
		pkghost.Source{Repository: "safedep/vet", RepositoryID: "583528771", Workflow: ".github/workflows/release.yml", Ref: "refs/tags/v2.0.0"},
		map[string]string{"vet": "#!/bin/sh\n"})
	h.Publish(h.Manifest(4, map[string]schema.ManifestTool{
		"pmg": pkghost.Tool("0.38.0", "0.38.0", map[string]schema.ManifestArtifact{"linux/amd64": pmg}),
		"vet": pkghost.Tool("2.0.0", "2.0.0", map[string]schema.ManifestArtifact{"linux/amd64": vet}),
	}))
	client := toolrelease.NewClient(h.URL(), toolrelease.NewHTTPFetcher(h.Client()), h.Verifier(),
		toolrelease.Dirs{Cache: t.TempDir(), State: filepath.Dir(layout.Tools)})
	m, err := client.SyncManifest(context.Background())
	require.NoError(t, err)

	events := &[]string{}
	run := &eventRunner{events: events}
	jobs := mocks.NewJobSchedulerMock(t)
	jobs.EXPECT().Install(mock.Anything, mock.Anything).Return(schedule.State{Installed: true, Enabled: true}, nil).Maybe()
	jobs.EXPECT().Remove(mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, id string) (schedule.State, error) {
		*events = append(*events, "job remove "+id)
		return schedule.State{}, nil
	}).Maybe()
	store := toolcache.New(layout)
	return &fixture{
		u: &uninstaller{
			userScope:     func() error { return nil },
			store:         store,
			layout:        layout,
			env:           toolowner.Env{GOOS: "linux", Home: home},
			newSetup:      func(s *toolcache.Store) *toolsetup.Service { return toolsetup.New(s, layout, run, jobs) },
			recordPath:    setuprecord.Path(layout),
			userCloudFile: func() (string, error) { return filepath.Join(home, ".config", "safedep", "cloud.yml"), nil },
		},
		layout: layout,
		store:  store,
		run:    run,
		events: events,
		client: client,
		m:      m,
	}
}

// install installs a verified release of each tool, puts the link folder on
// PATH and runs the setup of the tool, as setup install does.
func (f *fixture) install(t *testing.T, tools ...string) {
	t.Helper()
	ctx := context.Background()
	for _, tool := range tools {
		rel, err := f.client.Download(ctx, f.m, tool, "", "linux/amd64", t.TempDir())
		require.NoError(t, err)
		_, err = f.store.Install(rel)
		require.NoError(t, err)
		_, err = f.store.EnsurePath()
		require.NoError(t, err)
		_, err = f.u.newSetup(f.store).Setup(ctx, tool)
		require.NoError(t, err)
	}
	*f.events = nil
}

func (f *fixture) zshrc(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.layout.Home, ".zshrc"))
	require.NoError(t, err)
	return string(data)
}

func stepNames(res *uninstallResult) []string {
	var out []string
	for _, st := range res.Steps {
		out = append(out, st.State+" "+st.Name)
	}
	return out
}

func assertRefusal(t *testing.T, err error, code string) {
	t.Helper()
	var r interface {
		ExitCode() int
		Refusal()
	}
	require.ErrorAs(t, err, &r)
	assert.Equal(t, toolowner.ExitCodeRefused, r.ExitCode())
	useful, ok := usefulerror.AsUsefulError(err)
	require.True(t, ok)
	assert.Equal(t, code, useful.Code())
}

// A user-mode command never writes against a managed install, so IT keeps control of the machine.
func TestSetupUninstallRefusesAManagedEndpoint(t *testing.T) {
	f := newFixture(t)
	f.install(t, "pmg")
	f.u.userScope = func() error { return &cloudmode.ManagedEndpointError{Source: "/etc/safedep/cloud.yml"} }

	res, err := f.u.run(context.Background(), uninstallInput{Yes: true})

	assertRefusal(t, err, cloudmode.CodeManagedEndpoint)
	assert.Nil(t, res)
	assert.Empty(t, *f.events)
	assert.FileExists(t, filepath.Join(f.layout.Links, "pmg"))
}

// An agent must see what the command removes before a person allows it.
func TestSetupUninstallWithNoConfirmationPrintsThePlanAndChangesNothing(t *testing.T) {
	f := newFixture(t)
	f.install(t, "pmg", "vet")

	res, err := f.u.run(context.Background(), uninstallInput{})

	assertRefusal(t, err, issueConfirmationRequired)
	require.NotNil(t, res)
	assert.True(t, res.Plan)
	assert.Equal(t, []string{
		"planned uninstall vet 2.0.0",
		"planned uninstall pmg 0.38.0",
		"planned remove the PATH block",
	}, stepNames(res))
	assert.Equal(t, [][]string{{"setup", "install"}, {"config", "set", "cloud.enabled", "true"}}, res.Steps[1].Undo)
	assert.Contains(t, res.Steps[1].Paths, filepath.Join(f.layout.Links, "pmg"))
	assert.Empty(t, *f.events)
	assert.FileExists(t, filepath.Join(f.layout.Links, "pmg"))
	assert.FileExists(t, filepath.Join(f.layout.Links, "vet"))
	assert.Contains(t, f.zshrc(t), "safedep")
}

// The tools undo their setup while their binaries are there, and nothing that
// setup wrote stays: no link, no file, no receipt, no PATH block.
func TestSetupUninstallUndoesEachToolInReverseOrder(t *testing.T) {
	f := newFixture(t)
	f.install(t, "pmg", "vet")

	res, err := f.u.run(context.Background(), uninstallInput{Yes: true})

	require.NoError(t, err)
	assert.False(t, res.Plan)
	assert.Equal(t, []string{
		"done uninstall vet 2.0.0",
		"done uninstall pmg 0.38.0",
		"done remove the PATH block",
	}, stepNames(res))
	assert.Equal(t, []string{"job remove user-inventory", "pmg setup remove", "pmg config set cloud.enabled false"}, *f.events)
	for _, tool := range []string{"pmg", "vet"} {
		assert.NoFileExists(t, filepath.Join(f.layout.Links, tool))
		assert.NoDirExists(t, filepath.Join(f.layout.Tools, tool))
	}
	tools, err := f.store.Tools()
	require.NoError(t, err)
	assert.Empty(t, tools)
	assert.Equal(t, "alias ll='ls -l'\n", f.zshrc(t))
	assert.Equal(t, []string{filepath.Join(f.layout.Home, ".zshrc")}, res.Steps[2].Paths)
}

// A refused undo must not lose the record of the change, or the shims of a
// tool would outlive its binary with no way to remove them.
func TestSetupUninstallKeepsTheReceiptOfARefusedUndoAndASecondRunFinishes(t *testing.T) {
	f := newFixture(t)
	f.install(t, "pmg", "vet")
	f.run.fail = []string{"pmg setup remove"}

	res, err := f.u.run(context.Background(), uninstallInput{Yes: true})

	require.ErrorContains(t, err, `"uninstall pmg 0.38.0"`)
	var refusal interface{ Refusal() }
	assert.False(t, errors.As(err, &refusal), "exit code 1, not the refusal code")
	assert.Equal(t, []string{
		"done uninstall vet 2.0.0",
		"failed uninstall pmg 0.38.0",
		"not_run remove the PATH block",
	}, stepNames(res))
	r, rerr := f.store.Receipt("pmg")
	require.NoError(t, rerr)
	assert.Contains(t, r.Actions, toolcache.Action{Kind: toolcache.ActionSetup, Args: []string{"setup", "install"}})
	assert.FileExists(t, filepath.Join(f.layout.Links, "pmg"))
	assert.NoFileExists(t, filepath.Join(f.layout.Links, "vet"))
	assert.Contains(t, f.zshrc(t), "safedep", "the PATH block stays while a tool is installed")

	f.run.fail = nil
	res, err = f.u.run(context.Background(), uninstallInput{Yes: true})

	require.NoError(t, err)
	assert.Equal(t, []string{"done uninstall pmg 0.38.0", "done remove the PATH block"}, stepNames(res))
	assert.NoFileExists(t, filepath.Join(f.layout.Links, "pmg"))
	assert.Equal(t, "alias ll='ls -l'\n", f.zshrc(t))
}

// A run that fails must leave the CLI, or the person has no CLI to run the
// uninstall again.
func TestSetupUninstallRemovesTheCLIAfterEveryOtherStep(t *testing.T) {
	f := newFixture(t)
	f.install(t, "pmg")
	src := filepath.Join(t.TempDir(), "safedep")
	require.NoError(t, os.WriteFile(src, []byte("#!/bin/sh\n"), 0o600))
	_, err := f.store.Install(toolcache.Release{Tool: "safedep", Version: "1.0.0", Files: []toolcache.File{{Name: "safedep", Source: src, Link: true}}})
	require.NoError(t, err)
	f.u.agents = []agent.Agent{&fakeAgent{name: "claude-code", stuck: true}}
	require.NoError(t, setuprecord.Write(f.u.recordPath, setuprecord.Record{
		MCPEntries: map[string]string{"claude-code": "/home/me/.claude-code.json"},
	}))

	res, err := f.u.run(context.Background(), uninstallInput{Yes: true})

	require.ErrorContains(t, err, `"remove the MCP entries"`)
	assert.Equal(t, []string{
		"done uninstall pmg 0.38.0",
		"done remove the PATH block",
		"failed remove the MCP entries",
		"not_run remove the setup record",
		"not_run uninstall safedep 1.0.0",
	}, stepNames(res))
	assert.FileExists(t, filepath.Join(f.layout.Links, "safedep"))
}

// The CLI never deletes a copy of another owner. It names the owner's commands instead.
func TestSetupUninstallLeavesACopyOfAnotherOwner(t *testing.T) {
	f := newFixture(t)
	f.install(t, "vet")
	dir := t.TempDir()
	f.u.env.PATH = dir
	foreign := filepath.Join(dir, "pmg")
	require.NoError(t, os.WriteFile(foreign, []byte("#!/bin/sh\n"), 0o700)) //nolint:gosec // a tool on PATH must be executable

	res, err := f.u.run(context.Background(), uninstallInput{Yes: true})

	require.NoError(t, err)
	assert.FileExists(t, foreign)
	require.Len(t, res.OtherOwners, 1)
	assert.Equal(t, foreign, res.OtherOwners[0].Path)
	assert.Equal(t, toolowner.OwnerExternal, res.OtherOwners[0].Owner)
	assert.NotEmpty(t, res.OtherOwners[0].Steps)
	assert.NoFileExists(t, filepath.Join(f.layout.Links, "vet"))
	assert.NotContains(t, *f.events, "pmg setup remove")
}

// --purge leaves no SafeDep sign-in on the machine. Without it, a later setup
// install finds the tenant and the credential again.
func TestSetupUninstallPurgeRemovesTheCredentialAndTheUserCloudFile(t *testing.T) {
	for _, purge := range []bool{true, false} {
		t.Run(map[bool]string{true: "purge", false: "no purge"}[purge], func(t *testing.T) {
			f := newFixture(t)
			t.Setenv("HOME", f.layout.Home)
			t.Setenv("XDG_CONFIG_HOME", filepath.Join(f.layout.Home, ".config"))
			require.NoError(t, cloud.WriteUserCloudFile("acme.safedep.io", cloud.KeyStorageKeychain))
			file, err := cloud.UserCloudFilePath()
			require.NoError(t, err)
			f.u.userCloudFile = cloud.UserCloudFilePath
			creds := authmocks.NewCredentialStoreMock(t)
			if purge {
				creds.EXPECT().Clear().Return(nil).Once()
			}
			f.u.credentials = func() (cloud.CredentialStore, error) { return creds, nil }

			res, err := f.u.run(context.Background(), uninstallInput{Purge: purge, Yes: true})

			require.NoError(t, err)
			if !purge {
				assert.FileExists(t, file)
				assert.Empty(t, res.Steps)
				return
			}
			assert.NoFileExists(t, file)
			assert.Equal(t, []string{"done clear the stored credential", "done remove cloud.yml"}, stepNames(res))
		})
	}
}

// An MCP entry that setup wrote would keep an API key in the config of an
// agent after the uninstall. A step that cannot remove an entry fails and
// keeps the record, so a second run tries again.
func TestSetupUninstallRemovesTheMCPEntriesThatTheRecordNames(t *testing.T) {
	tests := []struct {
		name        string
		written     *fakeAgent
		recordAs    string
		wantSteps   []string
		wantRemoved bool
	}{
		{
			name:        "a detected agent",
			written:     &fakeAgent{name: "claude-code"},
			wantSteps:   []string{"done remove the MCP entries", "done remove the setup record"},
			wantRemoved: true,
		},
		{
			// A person can remove the agent and keep its config file.
			name:        "an agent that is no longer detected",
			written:     &fakeAgent{name: "claude-code", undetected: true},
			wantSteps:   []string{"done remove the MCP entries", "done remove the setup record"},
			wantRemoved: true,
		},
		{
			name:      "an agent that this CLI does not know",
			written:   &fakeAgent{name: "claude-code"},
			recordAs:  "windsurf",
			wantSteps: []string{"failed remove the MCP entries", "not_run remove the setup record"},
		},
		{
			name:      "an entry that stays after the remove",
			written:   &fakeAgent{name: "claude-code", stuck: true},
			wantSteps: []string{"failed remove the MCP entries", "not_run remove the setup record"},
		},
		{
			name:      "an agent that keeps its config in another file now",
			written:   &fakeAgent{name: "claude-code", path: "/home/me/.config/claude/claude.json"},
			wantSteps: []string{"failed remove the MCP entries", "not_run remove the setup record"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			other := &fakeAgent{name: "cursor"}
			f.u.agents = []agent.Agent{tc.written, other}
			name := tc.written.name
			if tc.recordAs != "" {
				name = tc.recordAs
			}
			require.NoError(t, setuprecord.Write(f.u.recordPath, setuprecord.Record{
				MCPEntries: map[string]string{name: "/home/me/.claude-code.json"},
			}))

			res, err := f.u.run(context.Background(), uninstallInput{Yes: true})

			assert.Equal(t, tc.wantSteps, stepNames(res))
			assert.Equal(t, tc.wantRemoved, tc.written.removed)
			assert.False(t, other.removed, "setup did not write the entry of this agent")
			if tc.wantRemoved {
				require.NoError(t, err)
				assert.NoFileExists(t, f.u.recordPath)
				return
			}
			require.Error(t, err)
			assert.FileExists(t, f.u.recordPath)
		})
	}
}

// A newer CLI can record changes that this CLI does not know how to undo, so
// a partial uninstall would leave them behind with no record.
func TestSetupUninstallRefusesASetupRecordOfANewerFormat(t *testing.T) {
	f := newFixture(t)
	f.install(t, "pmg")
	written := &fakeAgent{name: "claude-code"}
	f.u.agents = []agent.Agent{written}
	require.NoError(t, os.WriteFile(f.u.recordPath, []byte(`{"format": 99, "mcp_entries": {"claude-code": "/home/me/.claude.json"}}`), 0o600))

	res, err := f.u.run(context.Background(), uninstallInput{Yes: true})

	assertRefusal(t, err, issueNewerSetupRecord)
	assert.Nil(t, res)
	assert.Empty(t, *f.events)
	assert.False(t, written.removed)
	assert.FileExists(t, f.u.recordPath)
	_, err = f.store.Receipt("pmg")
	assert.NoError(t, err)
}

type fakeAgent struct {
	name       string
	undetected bool
	path       string
	stuck      bool
	removed    bool
	onInject   func()
}

func (a *fakeAgent) Name() string   { return a.name }
func (a *fakeAgent) Detected() bool { return !a.undetected }

func (a *fakeAgent) GlobalConfigPath() string {
	if a.path != "" {
		return a.path
	}
	return "/home/me/." + a.name + ".json"
}

func (a *fakeAgent) InjectGlobal(agent.MCPConfig) error {
	if a.onInject != nil {
		a.onInject()
	}
	return nil
}

func (a *fakeAgent) GlobalConfigured() (bool, error) { return !a.removed, nil }

func (a *fakeAgent) GlobalEntry() (*agent.MCPConfig, error) {
	if a.removed {
		return nil, nil
	}
	return &agent.MCPConfig{}, nil
}

func (a *fakeAgent) SetGlobalHeaders(map[string]string) error { return errors.New("not used") }

func (a *fakeAgent) RemoveGlobal() error {
	a.removed = !a.stuck
	return nil
}

func (a *fakeAgent) AsGlobalInjector() (agent.GlobalInjector, bool) { return a, true }

func (a *fakeAgent) AsWorkspaceInjector() (agent.WorkspaceInjector, bool) { return nil, false }
