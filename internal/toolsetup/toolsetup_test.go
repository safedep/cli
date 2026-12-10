package toolsetup

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/safedep/cli/internal/orchestrator"
	"github.com/safedep/cli/internal/schedule"
	"github.com/safedep/cli/internal/toolcache"
	"github.com/safedep/cli/internal/toolsetup/mocks"
)

// fakeRunner records each command. A reply is keyed by the base name of the
// program and the arguments, such as "pmg setup install".
type fakeRunner struct {
	calls   []orchestrator.Command
	replies map[string]reply
}

type reply struct {
	stdout   string
	exitCode int
}

func (f *fakeRunner) Run(_ context.Context, c orchestrator.Command) (orchestrator.Result, error) {
	f.calls = append(f.calls, c)
	// os/exec fails this way for a program path that does not exist.
	if _, err := os.Stat(c.Path); err != nil {
		return orchestrator.Result{}, &fs.PathError{Op: "fork/exec", Path: c.Path, Err: fs.ErrNotExist}
	}
	r := f.replies[key(c)]
	res := orchestrator.Result{Stdout: []byte(r.stdout)}
	if r.exitCode != 0 {
		return res, &orchestrator.ExitError{Command: key(c), ExitCode: r.exitCode}
	}
	return res, nil
}

func key(c orchestrator.Command) string {
	return strings.Join(append([]string{strings.TrimSuffix(filepath.Base(c.Path), ".exe")}, c.Args...), " ")
}

func (f *fakeRunner) commands() []string {
	out := make([]string, 0, len(f.calls))
	for _, c := range f.calls {
		out = append(out, key(c))
	}
	return out
}

type fixture struct {
	layout toolcache.Layout
	store  *toolcache.Store
	run    *fakeRunner
	jobs   *mocks.JobSchedulerMock
	svc    *Service
}

// newFixture installs each tool in a user tool cache over a temporary home
// folder, as tool install does.
func newFixture(t *testing.T, goos string, tools ...string) *fixture {
	t.Helper()
	home := t.TempDir()
	layout := toolcache.Layout{
		Tools: filepath.Join(home, ".local", "share", "safedep", "tools"),
		Links: filepath.Join(home, ".local", "bin"),
		Home:  home,
		GOOS:  goos,
		Shell: "zsh",
	}
	store := toolcache.New(layout)
	for _, tool := range tools {
		name := tool
		if goos == "windows" {
			name += ".exe"
		}
		src := filepath.Join(t.TempDir(), name)
		require.NoError(t, os.WriteFile(src, []byte("#!/bin/sh\n"), 0o600))
		_, err := store.Install(toolcache.Release{Tool: tool, Version: "1.0.0", Files: []toolcache.File{{Name: name, Source: src, Link: true}}})
		require.NoError(t, err)
	}
	run := &fakeRunner{replies: map[string]reply{"pmg config get cloud.enabled": {stdout: "false\n"}}}
	jobs := mocks.NewJobSchedulerMock(t)
	return &fixture{layout: layout, store: store, run: run, jobs: jobs, svc: New(store, layout, run, jobs)}
}

func (f *fixture) setupActions(t *testing.T, tool string) [][]string {
	t.Helper()
	r, err := f.store.Receipt(tool)
	require.NoError(t, err)
	var out [][]string
	for _, a := range r.Actions {
		if a.Kind == toolcache.ActionSetup {
			out = append(out, a.Args)
		}
	}
	return out
}

// pmg writes the path of the pmg that PATH finds into its shims. With a
// version folder of the tool cache there, the shims break at the next
// update. So each setup command runs the link with the link folder first.
func TestPmgSetupRunsTheLinkWithTheLinkFolderFirstOnPath(t *testing.T) {
	cases := map[string]struct {
		goos, sep, binary string
	}{
		"unix":    {"linux", ":", "pmg"},
		"windows": {"windows", ";", "pmg.exe"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, tc.goos, "pmg")
			t.Setenv("PATH", strings.Join([]string{"/usr/local/bin", f.layout.Links, "/usr/bin"}, tc.sep))

			_, err := f.svc.Setup(context.Background(), "pmg")

			require.NoError(t, err)
			wantPath := "PATH=" + strings.Join([]string{f.layout.Links, "/usr/local/bin", "/usr/bin"}, tc.sep)
			require.Len(t, f.run.calls, 3)
			for _, c := range f.run.calls {
				assert.Equal(t, filepath.Join(f.layout.Links, tc.binary), c.Path)
				assert.Equal(t, []string{wantPath}, c.Env)
			}
			assert.Equal(t, []string{
				"pmg config get cloud.enabled",
				"pmg config set cloud.enabled true",
				"pmg setup install",
			}, f.run.commands())
		})
	}
}

// tool uninstall hands Undo to the uninstall of the tool cache. It must
// reverse each recorded change while the pmg binary is still there, in
// reverse order, and leave no receipt.
func TestPmgUninstallUndoesEachRecordedChangeInReverseOrder(t *testing.T) {
	f := newFixture(t, "linux", "pmg")
	res, err := f.svc.Setup(context.Background(), "pmg")
	require.NoError(t, err)
	plan, err := Plan("pmg")
	require.NoError(t, err)
	assert.Equal(t, plan, res.Done, "the plan that a person confirms lists the steps that ran")
	assert.Equal(t, [][]string{{"config", "set", "cloud.enabled", "true"}, {"setup", "install"}}, f.setupActions(t, "pmg"))
	f.run.calls = nil

	_, err = f.store.Uninstall("pmg", f.svc.Undo(context.Background(), "pmg"))

	require.NoError(t, err)
	assert.Equal(t, []string{"pmg setup remove", "pmg config set cloud.enabled false"}, f.run.commands())
	_, err = f.store.Receipt("pmg")
	assert.ErrorIs(t, err, toolcache.ErrNoReceipt)
}

// A user who turned on the cloud connection keeps it after an uninstall.
func TestPmgSetupDoesNotRecordACloudConnectionThatWasOn(t *testing.T) {
	f := newFixture(t, "linux", "pmg")
	f.run.replies["pmg config get cloud.enabled"] = reply{stdout: "true\n"}

	_, err := f.svc.Setup(context.Background(), "pmg")
	require.NoError(t, err)
	assert.Equal(t, []string{"pmg config get cloud.enabled", "pmg setup install"}, f.run.commands())
	assert.Equal(t, [][]string{{"setup", "install"}}, f.setupActions(t, "pmg"))
	f.run.calls = nil

	_, err = f.store.Uninstall("pmg", f.svc.Undo(context.Background(), "pmg"))

	require.NoError(t, err)
	assert.Equal(t, []string{"pmg setup remove"}, f.run.commands())
}

// An uninstall reads the receipt. A step whose undo is safe when nothing is
// there goes in the receipt before it runs, because it can fail half way.
// Any other step goes in only after it succeeds, so an uninstall never undoes
// a change that setup never made.
func TestAFailedStepStopsTheSetupAndRecordsOnlyWhatUndoNeeds(t *testing.T) {
	t.Run("pmg config", func(t *testing.T) {
		f := newFixture(t, "linux", "pmg")
		f.run.replies["pmg config set cloud.enabled true"] = reply{exitCode: 1}

		res, err := f.svc.Setup(context.Background(), "pmg")

		require.Error(t, err)
		assert.Empty(t, res.Done)
		assert.Empty(t, f.setupActions(t, "pmg"))
		assert.NotContains(t, f.run.commands(), "pmg setup install")
	})
	t.Run("pmg setup", func(t *testing.T) {
		// pmg setup install can fail after it wrote some shims. The
		// uninstall then runs pmg setup remove.
		f := newFixture(t, "linux", "pmg")
		f.run.replies["pmg setup install"] = reply{exitCode: 1}

		res, err := f.svc.Setup(context.Background(), "pmg")

		require.Error(t, err)
		assert.Equal(t, []string{"pmg config set cloud.enabled true"}, res.Done)
		assert.Equal(t, [][]string{{"config", "set", "cloud.enabled", "true"}, {"setup", "install"}}, f.setupActions(t, "pmg"))
		f.run.calls = nil
		_, err = f.store.Uninstall("pmg", f.svc.Undo(context.Background(), "pmg"))
		require.NoError(t, err)
		assert.Equal(t, []string{"pmg setup remove", "pmg config set cloud.enabled false"}, f.run.commands())
	})
	t.Run("vet audit", func(t *testing.T) {
		f := newFixture(t, "linux", "vet")
		f.run.replies["vet endpoint audit"] = reply{exitCode: 2}

		_, err := f.svc.Setup(context.Background(), "vet")

		require.Error(t, err)
		assert.Empty(t, f.setupActions(t, "vet"))
		f.jobs.AssertNotCalled(t, "Install", mock.Anything, mock.Anything)
	})
	t.Run("vet job", func(t *testing.T) {
		// A job install can fail after it wrote a part of the job. The
		// action is in the receipt before the install, and the undo
		// removes what is there.
		f := newFixture(t, "linux", "vet")
		f.jobs.EXPECT().Install(mock.Anything, mock.Anything).Return(schedule.State{}, schedule.ErrBrokenBlock)

		_, err := f.svc.Setup(context.Background(), "vet")

		require.ErrorIs(t, err, schedule.ErrBrokenBlock)
		assert.Equal(t, [][]string{{"safedep:job", "user-inventory"}}, f.setupActions(t, "vet"))
		f.jobs.EXPECT().Remove(mock.Anything, "user-inventory").Return(schedule.State{}, nil)
		_, err = f.store.Uninstall("vet", f.svc.Undo(context.Background(), "vet"))
		require.NoError(t, err)
	})
}

// The inventory use case audits the machine once at setup, then each day.
// The job names vet through the link folder, so a vet update keeps it.
func TestVetSetupAuditsOnceAndInstallsTheDailyJob(t *testing.T) {
	f := newFixture(t, "linux", "vet")
	job := schedule.Job{
		ID:          "user-inventory",
		Description: "SafeDep endpoint inventory",
		Command:     []string{filepath.Join(f.layout.Links, "vet"), "endpoint", "audit"},
	}
	f.jobs.EXPECT().Install(mock.Anything, job).Return(schedule.State{Scheduler: "launchd", Installed: true, Next: "launchctl bootstrap gui/501 x.plist"}, nil)

	res, err := f.svc.Setup(context.Background(), "vet")

	require.NoError(t, err)
	assert.Equal(t, []string{"vet endpoint audit"}, f.run.commands())
	assert.Equal(t, []string{"launchctl bootstrap gui/501 x.plist"}, res.Next)
	assert.Equal(t, [][]string{{"safedep:job", "user-inventory"}}, f.setupActions(t, "vet"))

	f.jobs.EXPECT().Remove(mock.Anything, "user-inventory").Return(schedule.State{Changed: true}, nil)
	_, err = f.store.Uninstall("vet", f.svc.Undo(context.Background(), "vet"))
	require.NoError(t, err)
}

// A receipt can come from a newer CLI or from a person. An action with no
// known undo stays in the receipt, so a later CLI can undo it.
func TestUndoKeepsAnActionThatItDoesNotKnow(t *testing.T) {
	f := newFixture(t, "linux", "pmg")
	require.NoError(t, f.store.RecordSetup("pmg", []string{"proxy", "install"}))

	_, err := f.store.Uninstall("pmg", f.svc.Undo(context.Background(), "pmg"))

	require.Error(t, err)
	assert.Equal(t, [][]string{{"proxy", "install"}}, f.setupActions(t, "pmg"))
	assert.Empty(t, f.run.calls)
}

// Setup records each change in the receipt, so it needs the receipt of a
// tool that the CLI installed. Without one it changes nothing.
func TestSetupOfAToolWithNoReceiptRunsNothing(t *testing.T) {
	f := newFixture(t, "linux")

	_, err := f.svc.Setup(context.Background(), "pmg")

	require.ErrorIs(t, err, toolcache.ErrNoReceipt)
	assert.Empty(t, f.run.calls)
}

func TestPmgStatus(t *testing.T) {
	f := newFixture(t, "linux", "pmg")
	f.run.replies["pmg setup info --json"] = reply{stdout: `{
		"health": "degraded",
		"cloud": {"enabled": false},
		"checks": [
			{"name": "shim-in-path", "status": "warn", "message": "The shims are not first on PATH", "fix": "Restart the shell"},
			{"name": "config-file", "status": "pass", "message": "ok"}
		]}`}

	st, err := f.svc.Status(context.Background(), "pmg")

	require.NoError(t, err)
	assert.Equal(t, Status{Tool: "pmg", UseCase: "packages", State: StateDegraded, Issues: []Issue{
		{Code: "shim-in-path", Detail: "The shims are not first on PATH", Fix: "Restart the shell"},
		{Code: IssueCloudOff, Detail: "pmg does not apply the cloud policy of the tenant", Fix: "safedep setup install"},
	}}, st)
	assert.Nil(t, f.run.calls[0].Env, "status reads the PATH of the current shell")
}

func TestStatusOfAMissingToolIsBroken(t *testing.T) {
	f := newFixture(t, "linux")

	st, err := f.svc.Status(context.Background(), "vet")

	require.NoError(t, err)
	assert.Equal(t, StateBroken, st.State)
	require.Len(t, st.Issues, 1)
	assert.Equal(t, IssueToolMissing, st.Issues[0].Code)
	assert.Empty(t, f.run.calls)
}

// setup status makes no network call, so the inventory state comes from
// the daily job alone.
func TestVetStatusComesFromTheDailyJob(t *testing.T) {
	cases := map[string]struct {
		job  schedule.State
		want Status
	}{
		"in place": {
			job:  schedule.State{Scheduler: "systemd", Installed: true, Enabled: true},
			want: Status{Tool: "vet", UseCase: "inventory", State: StateReady},
		},
		"missing": {
			job: schedule.State{Scheduler: "systemd"},
			want: Status{Tool: "vet", UseCase: "inventory", State: StateDegraded, Issues: []Issue{
				{Code: IssuePerUserJobMissing, Detail: "the daily audit job is not in the systemd scheduler", Fix: "safedep setup install"},
			}},
		},
		"not loaded": {
			job: schedule.State{Scheduler: "launchd", Installed: true},
			want: Status{Tool: "vet", UseCase: "inventory", State: StateDegraded, Issues: []Issue{
				{Code: IssuePerUserJobMissing, Detail: "the launchd scheduler does not run the daily audit job", Fix: "safedep setup install"},
			}},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, "linux", "vet")
			f.jobs.EXPECT().Check(mock.Anything, mock.Anything).Return(tc.job, nil)

			st, err := f.svc.Status(context.Background(), "vet")

			require.NoError(t, err)
			assert.Equal(t, tc.want, st)
			assert.Empty(t, f.run.calls, "status runs no vet command")
		})
	}
}

// A person can delete the pmg link before the uninstall. The uninstall
// must still finish and remove the receipt.
func TestPmgUninstallFinishesWhenTheLinkIsGone(t *testing.T) {
	f := newFixture(t, "linux", "pmg")
	_, err := f.svc.Setup(context.Background(), "pmg")
	require.NoError(t, err)
	require.NoError(t, os.Remove(filepath.Join(f.layout.Links, "pmg")))

	_, err = f.store.Uninstall("pmg", f.svc.Undo(context.Background(), "pmg"))

	require.NoError(t, err)
	_, err = f.store.Receipt("pmg")
	assert.ErrorIs(t, err, toolcache.ErrNoReceipt)
}
