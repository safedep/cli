package schedule

import (
	"context"
	"os/exec"
	"strings"

	"github.com/safedep/cli/internal/orchestrator"
)

// fakeRunner records each command and answers from replies, keyed by the
// command line. A command with no reply succeeds with no output.
type fakeRunner struct {
	calls   []orchestrator.Command
	replies map[string]reply
	// onRun sees each command while it runs, for a file that the command
	// reads and that the caller removes after the run.
	onRun func(orchestrator.Command)
}

type reply struct {
	stdout    string
	exitCode  int
	stderr    string
	missing   bool
	truncated bool
}

func newFakeRunner() *fakeRunner {
	return &fakeRunner{replies: map[string]reply{}}
}

func (f *fakeRunner) Run(_ context.Context, c orchestrator.Command) (orchestrator.Result, error) {
	f.calls = append(f.calls, c)
	if f.onRun != nil {
		f.onRun(c)
	}
	r := f.replies[c.String()]
	res := orchestrator.Result{Stdout: []byte(r.stdout), Stderr: []byte(r.stderr), Truncated: r.truncated}
	switch {
	case r.missing:
		return res, &exec.Error{Name: c.Path, Err: exec.ErrNotFound}
	case r.exitCode != 0:
		return res, &orchestrator.ExitError{Command: c.String(), ExitCode: r.exitCode, Stderr: strings.TrimSpace(r.stderr)}
	}
	return res, nil
}

func (f *fakeRunner) lines() []string {
	out := make([]string, 0, len(f.calls))
	for _, c := range f.calls {
		out = append(out, c.String())
	}
	return out
}

// crontab keeps the crontab that the fake crontab command reads and writes.
func (f *fakeRunner) crontab(initial string) *string {
	table := initial
	prev := f.onRun
	f.onRun = func(c orchestrator.Command) {
		if prev != nil {
			prev(c)
		}
		switch c.String() {
		case "crontab -l":
			if table == "" {
				f.replies["crontab -l"] = reply{exitCode: 1, stderr: "no crontab for user"}
			} else {
				f.replies["crontab -l"] = reply{stdout: table}
			}
		case "crontab -":
			table = string(c.Stdin)
		case "crontab -r":
			table = ""
		}
	}
	return &table
}
