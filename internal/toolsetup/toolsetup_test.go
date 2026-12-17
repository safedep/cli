package toolsetup

import (
	"context"
	"errors"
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
		assert.Equal(t, []string{"connect pmg to SafeDep Cloud"}, res.Done)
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
		writeErr := errors.New("write the timer: permission denied")
		f.jobs.EXPECT().Install(mock.Anything, mock.Anything).Return(schedule.State{}, writeErr)

		_, err := f.svc.Setup(context.Background(), "vet")

		require.ErrorIs(t, err, writeErr)
		assert.Equal(t, [][]string{{"safedep:job", "user-inventory"}}, f.setupActions(t, "vet"))
		f.jobs.EXPECT().Remove(mock.Anything, "user-inventory").Return(schedule.State{}, nil)
		_, err = f.store.Uninstall("vet", f.svc.Undo(context.Background(), "vet"))
		require.NoError(t, err)
	})
}

// The inventory use case audits the machine once at setup, then each day.
// The job names vet through the link folder, so a vet update keeps it. Both
// audits name the profile that setup signed in with. The scheduler starts
// the job without the login shell, and vet would read another profile from
// its own config or the environment.
func TestVetSetupAuditsOnceAndInstallsTheDailyJob(t *testing.T) {
	f := newFixture(t, "linux", "vet")
	job := schedule.Job{
		ID:          "user-inventory",
		Description: "SafeDep endpoint inventory",
		Command:     []string{filepath.Join(f.layout.Links, "vet"), "endpoint", "audit", "--profile", "work"},
	}
	f.jobs.EXPECT().Install(mock.Anything, job).Return(schedule.State{Scheduler: "launchd", Installed: true, Next: "launchctl bootstrap gui/501 x.plist"}, nil)

	res, err := f.svc.WithProfile("work").Setup(context.Background(), "vet")

	require.NoError(t, err)
	assert.Equal(t, []string{"vet endpoint audit --profile work"}, f.run.commands())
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

// setup status must stay offline and read no keychain, and pmg setup info
// can do both. So the pmg use case comes from the receipt alone, and a link
// that the receipt does not verify is reported before any other fact.
func TestPmgStatusComesFromTheReceiptAndRunsNoPmg(t *testing.T) {
	cases := map[string]struct {
		actions [][]string
		replace bool
		want    Status
	}{
		"setup turned the cloud on": {
			actions: [][]string{pmgCloudAction, pmgShimsAction},
			want:    Status{Tool: "pmg", UseCase: "packages", State: StateReady},
		},
		"the cloud was already on": {
			actions: [][]string{pmgShimsAction},
			want:    Status{Tool: "pmg", UseCase: "packages", State: StateReady},
		},
		"the shims are not recorded": {
			actions: [][]string{pmgCloudAction},
			want: Status{Tool: "pmg", UseCase: "packages", State: StateBroken, Issues: []Issue{
				{Code: IssueSetupStepMissing, Detail: "pmg shims are not installed", Fix: "safedep setup install"},
			}},
		},
		"setup did not run": {
			want: Status{Tool: "pmg", UseCase: "packages", State: StateBroken, Issues: []Issue{
				{Code: IssueCloudOff, Detail: "pmg is not connected to SafeDep Cloud", Fix: "safedep setup install"},
				{Code: IssueSetupStepMissing, Detail: "pmg shims are not installed", Fix: "safedep setup install"},
			}},
		},
		"a person replaced the link": {
			actions: [][]string{pmgCloudAction, pmgShimsAction},
			replace: true,
			want:    Status{Tool: "pmg", UseCase: "packages", State: StateBroken},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, "linux", "pmg")
			for _, a := range tc.actions {
				require.NoError(t, f.store.RecordSetup("pmg", a))
			}
			link := filepath.Join(f.layout.Links, "pmg")
			if tc.replace {
				require.NoError(t, os.Remove(link))
				require.NoError(t, os.WriteFile(link, []byte("#!/bin/sh\n"), 0o600))
				tc.want.Issues = []Issue{{Code: IssueToolTampered, Detail: link + " was changed after install", Fix: "safedep setup install"}}
			}

			st, err := f.svc.Status(context.Background(), "pmg")

			require.NoError(t, err)
			assert.Equal(t, tc.want, st)
			assert.Empty(t, f.run.calls, "status runs no pmg command")
		})
	}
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
				{Code: IssuePerUserJobMissing, Detail: "the daily audit job is missing from systemd", Fix: "safedep setup install"},
			}},
		},
		"not loaded": {
			job: schedule.State{Scheduler: "launchd", Installed: true},
			want: Status{Tool: "vet", UseCase: "inventory", State: StateDegraded, Issues: []Issue{
				{Code: IssuePerUserJobMissing, Detail: "the daily audit job is not enabled in launchd", Fix: "safedep setup install"},
			}},
		},
		"no scheduler to start it": {
			job: schedule.State{Scheduler: "systemd", Installed: true, Next: "systemctl --user enable --now safedep-user-inventory.timer"},
			want: Status{Tool: "vet", UseCase: "inventory", State: StateDegraded, Issues: []Issue{
				{Code: IssuePerUserJobMissing, Detail: "the daily audit job is not enabled in systemd", Fix: "systemctl --user enable --now safedep-user-inventory.timer"},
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

// A person can delete the pmg link, or point it at another pmg. The undo
// must still remove the shims and the aliases, with the pmg that the
// receipt verifies, and never with another program.
func TestPmgUninstallUndoesWithTheVerifiedFileOfTheReceipt(t *testing.T) {
	cases := map[string]func(t *testing.T, link string){
		"the link is gone": func(t *testing.T, link string) {
			require.NoError(t, os.Remove(link))
		},
		"the link points at another pmg": func(t *testing.T, link string) {
			other := filepath.Join(t.TempDir(), "pmg")
			require.NoError(t, os.WriteFile(other, []byte("#!/bin/sh\n"), 0o600))
			require.NoError(t, os.Remove(link))
			require.NoError(t, os.Symlink(other, link))
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, "linux", "pmg")
			_, err := f.svc.Setup(context.Background(), "pmg")
			require.NoError(t, err)
			change(t, filepath.Join(f.layout.Links, "pmg"))
			f.run.calls = nil

			_, err = f.store.Uninstall("pmg", f.svc.Undo(context.Background(), "pmg"))

			require.NoError(t, err)
			assert.Equal(t, []string{"pmg setup remove", "pmg config set cloud.enabled false"}, f.run.commands())
			for _, c := range f.run.calls {
				assert.Equal(t, filepath.Join(f.layout.Tools, "pmg", "1.0.0", "pmg"), c.Path)
			}
			_, err = f.store.Receipt("pmg")
			assert.ErrorIs(t, err, toolcache.ErrNoReceipt)
		})
	}
}

// With no pmg that the receipt verifies, the shims and the aliases stay.
// The uninstall must not report them as undone. The receipt keeps the setup
// actions and the error names the command that restores a verified pmg.
func TestPmgUninstallKeepsTheUndoWhenNoVerifiedFileRemains(t *testing.T) {
	f := newFixture(t, "linux", "pmg")
	_, err := f.svc.Setup(context.Background(), "pmg")
	require.NoError(t, err)
	file := filepath.Join(f.layout.Tools, "pmg", "1.0.0", "pmg")
	require.NoError(t, os.WriteFile(file, []byte("#!/bin/sh\nexit 0\n"), 0o600))
	f.run.calls = nil

	_, err = f.store.Uninstall("pmg", f.svc.Undo(context.Background(), "pmg"))

	require.ErrorContains(t, err, "the CLI did not run pmg setup remove: run safedep tool install pmg, then uninstall again")
	assert.Empty(t, f.run.calls)
	assert.Equal(t, [][]string{{"config", "set", "cloud.enabled", "true"}, {"setup", "install"}}, f.setupActions(t, "pmg"))
	assert.FileExists(t, file)
}

// With code folders, the daily job scans them with no package lookups, and
// setup starts it once so the first scan runs in the background. The setup
// audit stays on the machine, so setup never waits for the scan. A job that
// the scheduler did not take is not started, and a refused start leaves the
// command for the person.
func TestVetSetupWithCodeFoldersStartsTheJobInTheBackground(t *testing.T) {
	cases := map[string]struct {
		installed schedule.State
		start     bool
		startNext string
		startErr  error
		wantNext  []string
		wantInfo  []string
	}{
		"the scheduler took the job": {
			installed: schedule.State{Installed: true, Enabled: true},
			start:     true,
			wantInfo:  []string{"Your code folders are being scanned in the background. The packages show at https://app.safedep.io/endpoints in a few minutes"},
		},
		"the scheduler refused the start": {
			installed: schedule.State{Installed: true, Enabled: true},
			start:     true,
			startNext: "launchctl kickstart gui/501/io.safedep.user.inventory",
			wantNext:  []string{"launchctl kickstart gui/501/io.safedep.user.inventory"},
		},
		"the start failed": {
			installed: schedule.State{Installed: true, Enabled: true},
			start:     true,
			startErr:  errors.New("read the SID of the user: access denied"),
		},
		"the scheduler did not take the job": {
			installed: schedule.State{Installed: true, Next: "launchctl bootstrap gui/501 x.plist"},
			wantNext:  []string{"launchctl bootstrap gui/501 x.plist"},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, "linux", "vet")
			code := filepath.Join(f.layout.Home, "my code")
			job := schedule.Job{
				ID:          "user-inventory",
				Description: "SafeDep endpoint inventory",
				Command: []string{filepath.Join(f.layout.Links, "vet"), "endpoint", "audit", "--profile", "work",
					"--preset", "inventory", "--projects", code, "--projects", "/srv/oss"},
			}
			f.jobs.EXPECT().Install(mock.Anything, job).Return(tc.installed, nil)
			if tc.start {
				f.jobs.EXPECT().Start(mock.Anything, "user-inventory").Return(tc.startNext, tc.startErr)
			}

			res, err := f.svc.WithProfile("work").WithCodeFolders([]string{code, "/srv/oss"}).Setup(context.Background(), "vet")

			require.NoError(t, err)
			assert.Equal(t, []string{"vet endpoint audit --profile work"}, f.run.commands())
			assert.Equal(t, tc.wantNext, res.Next)
			assert.Equal(t, tc.wantInfo, res.Info)
		})
	}
}

// vet stops the whole audit for a --projects folder that is gone, so status
// must say so even when the job is in place, and name the folders to keep,
// quoted for the shell of the person.
func TestVetStatusNamesACodeFolderThatIsGone(t *testing.T) {
	cases := map[string]struct {
		goos      string
		profile   string
		keep      bool
		underFile bool
		wantFix   func(kept string) string
	}{
		"a folder stays on Linux": {goos: "linux", keep: true,
			wantFix: func(kept string) string { return "safedep setup install --inventory-projects '" + kept + "'" }},
		"a folder stays on Windows": {goos: "windows", keep: true,
			wantFix: func(kept string) string { return "safedep setup install --inventory-projects '" + kept + "'" }},
		"no folder stays": {goos: "linux",
			wantFix: func(string) string { return "safedep setup install --inventory-projects=" }},
		"the fix keeps the profile": {goos: "linux", profile: "work team", keep: true,
			wantFix: func(kept string) string {
				return "safedep setup install --profile 'work team' --inventory-projects '" + kept + "'"
			}},
		"a file took the place of a parent folder": {goos: "linux", underFile: true,
			wantFix: func(string) string { return "safedep setup install --inventory-projects=" }},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, tc.goos, "vet")
			kept := filepath.Join(f.layout.Home, "R&D code")
			require.NoError(t, os.Mkdir(kept, 0o700))
			gone := filepath.Join(f.layout.Home, "old")
			if tc.underFile {
				require.NoError(t, os.WriteFile(gone, nil, 0o600))
				gone = filepath.Join(gone, "code")
			}
			folders := []string{gone}
			if tc.keep {
				folders = []string{kept, gone}
			}
			f.jobs.EXPECT().Check(mock.Anything, mock.Anything).Return(schedule.State{Scheduler: "systemd", Installed: true, Enabled: true}, nil)

			st, err := f.svc.WithProfile(tc.profile).WithCodeFolders(folders).Status(context.Background(), "vet")

			require.NoError(t, err)
			assert.Equal(t, StateDegraded, st.State)
			assert.Equal(t, []Issue{{Code: IssueCodeFolderMissing,
				Detail: "the code folder " + gone + " is missing, isn't a folder, or isn't on the drive of the home folder, so the daily audit fails",
				Fix:    tc.wantFix(kept)}}, st.Issues)
		})
	}
}
