package setup

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unicode"

	"github.com/safedep/dry/release/schema"
	"github.com/safedep/dry/tui/output"
	"github.com/safedep/dry/tui/prompt"
	"github.com/safedep/dry/usefulerror"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/safedep/cli/internal/schedule"
	"github.com/safedep/cli/internal/setuprecord"
	"github.com/safedep/cli/internal/toolsetup/mocks"
)

const scanStarted = "Your code folders are being scanned in the background. The packages show at https://app.safedep.io/endpoints in a few minutes"

// codeFolderJobs holds the daily audit job of the profile work. A job with
// code folders scans them with no package lookups, and setup starts it once.
func codeFolderJobs(t *testing.T) *mocks.JobSchedulerMock {
	jobs := mocks.NewJobSchedulerMock(t)
	jobs.EXPECT().Install(mock.Anything, mock.Anything).Return(schedule.State{Installed: true, Enabled: true}, nil).Maybe()
	jobs.EXPECT().Start(mock.Anything, "user-inventory").Return("", nil).Maybe()
	return jobs
}

func installedJob(t *testing.T, jobs *mocks.JobSchedulerMock) []string {
	t.Helper()
	var last []string
	for _, call := range jobs.Calls {
		if call.Method == "Install" {
			last = call.Arguments.Get(1).(schedule.Job).Command[1:]
		}
	}
	return last
}

func recordAnswer(t *testing.T, path string) *[]string {
	t.Helper()
	rec, err := setuprecord.Read(path)
	require.NoError(t, err)
	return rec.InventoryProjects
}

// A person names the folders where they keep code. The daily job scans them,
// setup starts it once at the end, and the setup audit stays on the machine,
// so setup waits for no scan. A later run keeps the folders, and an empty
// value stops the scan.
func TestSetupInstallScansTheCodeFoldersThatThePersonNames(t *testing.T) {
	jobs := codeFolderJobs(t)
	h := newHarness(t, jobs)
	code := filepath.Join(h.home, "code")
	require.NoError(t, os.Mkdir(code, 0o700))
	withFolders := []string{"endpoint", "audit", "--profile", "work", "--preset", "inventory", "--projects", code}

	rep, err := h.svc.run(context.Background(), installInput{Yes: true, InventoryProjects: []string{"~/code", code}})

	require.NoError(t, err)
	assert.Equal(t, []string{code}, rep.UseCases[1].CodeFolders)
	assert.Contains(t, h.run.calls, []string{"vet", "endpoint", "audit", "--profile", "work"}, "the setup audit reads only the machine")
	assert.Equal(t, withFolders, installedJob(t, jobs))
	jobs.AssertCalled(t, "Start", mock.Anything, "user-inventory")
	assert.Contains(t, rep.Next, scanStarted)
	assert.Contains(t, rep.renderPlan(), "Scan code folders in the background: "+filepath.Join("~", "code"))
	assert.Contains(t, rep.RenderPlain(), "code_folder\t"+code)
	assert.Equal(t, &[]string{code}, recordAnswer(t, h.svc.recordPath))

	h.svc.interactive = true
	h.svc.confirm = func(*installReport) (bool, error) { return true, nil }
	_, err = h.svc.run(context.Background(), installInput{})

	require.NoError(t, err, "a later run keeps the folders and asks nothing")
	assert.Equal(t, withFolders, installedJob(t, jobs))

	_, err = h.svc.run(context.Background(), installInput{Yes: true, InventoryProjects: []string{""}})

	require.NoError(t, err)
	assert.Equal(t, []string{"endpoint", "audit", "--profile", "work"}, installedJob(t, jobs))
	assert.Equal(t, &[]string{}, recordAnswer(t, h.svc.recordPath))
}

// The person answers the question once. A blank answer is an answer too, so
// a later run asks nothing. A folder that does not exist gets the question
// again, and Ctrl-C stops setup with nothing changed.
func TestSetupInstallAsksForTheCodeFoldersOnceAtATerminal(t *testing.T) {
	tests := []struct {
		name        string
		answers     []string
		cancel      bool
		wantFolders func(home string) *[]string
	}{
		{name: "two folders", answers: []string{"~/code, ~/oss"},
			wantFolders: func(home string) *[]string {
				return &[]string{filepath.Join(home, "code"), filepath.Join(home, "oss")}
			}},
		{name: "a typo, then a folder", answers: []string{"~/cdoe", "~/code"},
			wantFolders: func(home string) *[]string { return &[]string{filepath.Join(home, "code")} }},
		{name: "no folder", answers: []string{""},
			wantFolders: func(string) *[]string { return &[]string{} }},
		{name: "Ctrl-C", cancel: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, codeFolderJobs(t))
			for _, dir := range []string{"code", "oss"} {
				require.NoError(t, os.Mkdir(filepath.Join(h.home, dir), 0o700))
			}
			h.svc.interactive = true
			h.svc.confirm = func(*installReport) (bool, error) { return true, nil }
			asked := 0
			h.svc.askText = func(string) (string, error) {
				asked++
				if tc.cancel {
					return "", prompt.ErrCancelled
				}
				return tc.answers[asked-1], nil
			}

			_, err := h.svc.run(context.Background(), installInput{})

			if tc.cancel {
				uerr, ok := usefulerror.AsUsefulError(err)
				require.True(t, ok, "error %v", err)
				assert.Equal(t, issuePlanDeclined, uerr.Code())
				assert.Empty(t, h.run.calls)
				assert.NoFileExists(t, h.svc.recordPath)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, len(tc.answers), asked)
			assert.Equal(t, tc.wantFolders(h.home), recordAnswer(t, h.svc.recordPath))

			_, err = h.svc.run(context.Background(), installInput{})

			require.NoError(t, err)
			assert.Equal(t, len(tc.answers), asked, "the record holds the answer, so the second run asks nothing")
		})
	}
}

// With --yes and no flag, nobody can answer. The run keeps the machine audit,
// names the flag in the plan, and leaves the record with no answer, so a
// later run at a terminal asks.
func TestSetupInstallWithoutAnAnswerKeepsTheMachineAuditAndAsksLater(t *testing.T) {
	jobs := expectDailyJob(t)
	h := newHarness(t, jobs)

	rep, err := h.svc.run(context.Background(), installInput{Yes: true})

	require.NoError(t, err)
	assert.Contains(t, rep.renderPlan(), "To scan them: safedep setup install --inventory-projects <folder>")
	assert.Nil(t, recordAnswer(t, h.svc.recordPath))
	jobs.AssertNotCalled(t, "Start", mock.Anything, mock.Anything)
}

// A folder that the daily job can't scan fails the setup before it changes
// anything, so the person fixes the command and runs it again.
func TestSetupInstallRefusesCodeFoldersThatItCantScan(t *testing.T) {
	tests := []struct {
		name    string
		in      func(home string) installInput
		prepare func(t *testing.T, h *harness)
	}{
		{name: "a folder that does not exist",
			in: func(string) installInput { return installInput{Yes: true, InventoryProjects: []string{"~/nope"}} }},
		{name: "a file", in: func(home string) installInput {
			return installInput{Yes: true, InventoryProjects: []string{filepath.Join(home, ".bashrc")}}
		}, prepare: func(t *testing.T, h *harness) {
			require.NoError(t, os.WriteFile(filepath.Join(h.home, ".bashrc"), nil, 0o600))
		}},
		{name: "an empty value next to a folder",
			in: func(string) installInput { return installInput{Yes: true, InventoryProjects: []string{"", "~"}} }},
		{name: "a skipped inventory", in: func(string) installInput {
			return installInput{Yes: true, InventoryProjects: []string{"~"}, Without: []string{"inventory"}}
		}},
		{name: "a suite whose vet can't scan them",
			in: func(string) installInput { return installInput{Yes: true, InventoryProjects: []string{"~"}} },
			prepare: func(t *testing.T, h *harness) {
				h.host.Publish(h.host.Manifest(5, map[string]schema.ManifestTool{
					"pmg": release(h.host, "pmg", "0.38.0"), "vet": release(h.host, "vet", "2.0.0-alpha.20261212040508"),
				}))
			}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, mocks.NewJobSchedulerMock(t))
			if tc.prepare != nil {
				tc.prepare(t, h)
			}

			_, err := h.svc.run(context.Background(), tc.in(h.home))

			uerr, ok := usefulerror.AsUsefulError(err)
			require.True(t, ok, "error %v", err)
			assert.Equal(t, usefulerror.ErrBadRequest, uerr.Code())
			assert.Empty(t, h.run.calls)
			assert.NoFileExists(t, h.svc.recordPath)
		})
	}
}

func TestCodeFoldersExpandsTheHomeFolder(t *testing.T) {
	home := t.TempDir()
	code := filepath.Join(home, "code")
	require.NoError(t, os.Mkdir(code, 0o700))

	got, err := codeFolders(home, "windows", []string{"~/code", `~\code`, " ~ ", code + string(filepath.Separator)})

	require.NoError(t, err)
	assert.Equal(t, []string{code, home}, got)
}

// A person types the folders. Whatever they type, codeFolders gives back
// only folders that exist, as absolute paths that the scheduler can hold.
func FuzzCodeFolders(f *testing.F) {
	for _, seed := range []string{"", "~", "~/", "~/code", `~\code`, "~user", ".", "..", "code,oss", "a\x00b", "a\nb", `say "hi"`, "/", "\t~\t"} {
		f.Add(seed, "linux")
		f.Add(seed, "windows")
	}
	home := f.TempDir()
	require.NoError(f, os.Mkdir(filepath.Join(home, "code"), 0o700))
	f.Fuzz(func(t *testing.T, in, goos string) {
		got, err := codeFolders(home, goos, []string{in})
		if err != nil {
			var ue usefulerror.UsefulError
			assert.True(t, errors.As(err, &ue), "error %v", err)
			return
		}
		for _, dir := range got {
			assert.True(t, filepath.IsAbs(dir), dir)
			assert.Equal(t, -1, strings.IndexFunc(dir, unicode.IsControl), dir)
			if goos == "windows" {
				assert.NotContains(t, dir, `"`)
			}
			info, err := os.Stat(dir)
			require.NoError(t, err)
			assert.True(t, info.IsDir(), dir)
		}
	})
}

// Until a suite has a vet that scans code folders, setup at a terminal asks
// nothing about them, and the flag gets a fix that fits how the suite was
// picked.
func TestSetupInstallWithAnOldVetAsksNothingAndNamesTheRightFix(t *testing.T) {
	oldVet := func(h *harness) {
		h.host.Publish(h.host.Manifest(5, map[string]schema.ManifestTool{
			"pmg": release(h.host, "pmg", "0.38.0"), "vet": release(h.host, "vet", "2.0.0-alpha.20261212040508"),
		}))
	}

	t.Run("at a terminal", func(t *testing.T) {
		h := newHarness(t, expectDailyJob(t))
		oldVet(h)
		h.svc.interactive = true
		h.svc.confirm = func(*installReport) (bool, error) { return true, nil }
		h.svc.askText = func(string) (string, error) { return "", errors.New("the old vet can't scan code folders") }

		rep, err := h.svc.run(context.Background(), installInput{})

		require.NoError(t, err)
		assert.Nil(t, recordAnswer(t, h.svc.recordPath), "a later run with a newer suite asks")
		assert.NotContains(t, rep.renderPlan(), "--inventory-projects", "the plan names no flag that this suite refuses")
	})
	for _, tc := range []struct {
		suite    string
		wantHelp string
	}{
		{wantHelp: "Run safedep setup install --inventory-projects= to stop scanning code folders, then try again"},
		{suite: "26.12.1", wantHelp: "Drop --suite, then try again"},
	} {
		t.Run("recorded folders with suite "+tc.suite, func(t *testing.T) {
			h := newHarness(t, mocks.NewJobSchedulerMock(t))
			oldVet(h)
			require.NoError(t, setuprecord.Write(h.svc.recordPath, setuprecord.Record{InventoryProjects: &[]string{h.home}}))

			_, err := h.svc.run(context.Background(), installInput{Yes: true, Suite: tc.suite})

			uerr, ok := usefulerror.AsUsefulError(err)
			require.True(t, ok, "error %v", err)
			assert.Equal(t, tc.wantHelp, uerr.Help())
			assert.Empty(t, h.run.calls)
		})
	}
	for _, tc := range []struct {
		suite    string
		wantHelp string
	}{
		{wantHelp: "Leave out --inventory-projects for now, then try again"},
		{suite: "26.12.1", wantHelp: "Drop --suite, then try again"},
	} {
		t.Run("the flag with suite "+tc.suite, func(t *testing.T) {
			h := newHarness(t, mocks.NewJobSchedulerMock(t))
			oldVet(h)

			_, err := h.svc.run(context.Background(), installInput{Yes: true, Suite: tc.suite, InventoryProjects: []string{"~"}})

			uerr, ok := usefulerror.AsUsefulError(err)
			require.True(t, ok, "error %v", err)
			assert.Equal(t, tc.wantHelp, uerr.Help())
		})
	}
}

// A repair run drops a recorded folder that is gone, because vet stops the
// whole daily audit for it, and keeps the others.
func TestSetupInstallDropsARecordedCodeFolderThatIsGone(t *testing.T) {
	jobs := codeFolderJobs(t)
	h := newHarness(t, jobs)
	code, old := filepath.Join(h.home, "code"), filepath.Join(h.home, "old")
	require.NoError(t, os.Mkdir(code, 0o700))
	require.NoError(t, setuprecord.Write(h.svc.recordPath, setuprecord.Record{InventoryProjects: &[]string{code, old}}))

	_, err := h.svc.run(context.Background(), installInput{Yes: true})

	require.NoError(t, err)
	assert.Equal(t, []string{"endpoint", "audit", "--profile", "work", "--preset", "inventory", "--projects", code}, installedJob(t, jobs))
	assert.Equal(t, &[]string{code}, recordAnswer(t, h.svc.recordPath))
}

// The record names the folders of the job. A run whose inventory setup failed
// leaves the job as it was, so it records no new folders.
func TestSetupInstallRecordsNoCodeFoldersWhenTheInventoryFails(t *testing.T) {
	jobs := mocks.NewJobSchedulerMock(t)
	jobs.EXPECT().Install(mock.Anything, mock.Anything).Return(schedule.State{}, errors.New("write the timer: permission denied"))
	h := newHarness(t, jobs)
	code := filepath.Join(h.home, "code")
	require.NoError(t, os.Mkdir(code, 0o700))

	_, err := h.svc.run(context.Background(), installInput{Yes: true, InventoryProjects: []string{code}})

	require.Error(t, err)
	assert.Nil(t, recordAnswer(t, h.svc.recordPath))
}

// --check changes nothing and asks nothing, also at a terminal.
func TestSetupInstallCheckAsksNoCodeFolderQuestion(t *testing.T) {
	h := newHarness(t, mocks.NewJobSchedulerMock(t))
	h.svc.interactive = true
	h.svc.askText = func(string) (string, error) { return "", errors.New("--check must not ask") }

	rep, err := h.svc.run(context.Background(), installInput{Check: true})

	require.NoError(t, err)
	assert.False(t, rep.Applied)
}

// macOS asks the person before a background job reads these folders, so the
// plan warns before setup writes the job.
func TestPlanWarnsAboutAFolderThatMacOSGuards(t *testing.T) {
	var stderr bytes.Buffer
	output.SetWriters(io.Discard, &stderr)
	t.Cleanup(func() { output.SetWriters(os.Stdout, os.Stderr) })
	home := filepath.Join(string(filepath.Separator), "Users", "a")

	warnProtectedFolders(home, "darwin", []string{filepath.Join(home, "code"), filepath.Join(home, "Documents", "GitHub")})
	warnProtectedFolders(home, "linux", []string{filepath.Join(home, "Documents")})

	assert.Equal(t, 1, strings.Count(stderr.String(), "macOS asks before"), stderr.String())
	assert.Contains(t, stderr.String(), filepath.Join("~", "Documents", "GitHub"))
}

// Task Scheduler refuses a quote in an argument, so a Windows folder with one
// fails at the flag, before setup changes anything.
func TestCodeFoldersRefusesWhatTheSchedulerCantHold(t *testing.T) {
	home := t.TempDir()
	quoted := filepath.Join(home, `say "hi"`)

	_, err := codeFolders(home, "windows", []string{quoted})
	require.Error(t, err)
	_, err = codeFolders(home, "linux", []string{"   "})
	require.Error(t, err)

	if runtime.GOOS == "windows" {
		return
	}
	require.NoError(t, os.Mkdir(quoted, 0o700))
	got, err := codeFolders(home, "linux", []string{quoted})
	require.NoError(t, err)
	assert.Equal(t, []string{quoted}, got)

	// The current folder gives "." its name, so the check reads the absolute path.
	newline := filepath.Join(home, "a\nb")
	require.NoError(t, os.Mkdir(newline, 0o700))
	t.Chdir(newline)
	_, err = codeFolders(home, "linux", []string{"."})
	require.Error(t, err)
}
