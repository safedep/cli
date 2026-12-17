// Package schedule installs a per-user job that the scheduler of the OS runs
// once a day: a launchd agent on macOS, a systemd user timer on Linux and a
// task of the user in the Task Scheduler on Windows. The job runs as the user and needs no
// root and no admin.
package schedule

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"

	"github.com/safedep/dry/safefile"

	"github.com/safedep/cli/internal/orchestrator"
)

// Job is a command that runs once a day as the user.
type Job struct {
	// ID names the job in each scheduler. The ID "user-inventory" gives the
	// launchd label io.safedep.user.inventory, the systemd timer
	// safedep-user-inventory.timer and the task SafeDep\UserInventory-<SID>,
	// where SID is the security identifier of the user.
	ID string
	// Description is one line for the listing of the scheduler.
	Description string
	// Command is the program by its absolute path, then its arguments.
	Command []string
}

// State is what a scheduler holds for one job.
type State struct {
	// Scheduler is "launchd", "systemd" or "task".
	Scheduler string `json:"scheduler"`
	// Installed is true when the scheduler holds the job as Job describes it.
	Installed bool `json:"installed"`
	// Enabled is true when the scheduler runs the job.
	Enabled bool `json:"enabled"`
	// Changed is true when the call wrote or removed a part of the job.
	Changed bool `json:"changed"`
	// Paths lists the files of the job that the call found, wrote or removed.
	Paths []string `json:"paths,omitempty"`
	// Next is a command that a person runs to finish the change, when the
	// scheduler refused it, or to start a job that Check found and that the
	// scheduler cannot start now.
	Next string `json:"next,omitempty"`
}

// ErrInvalidJob is returned for a job that the scheduler cannot hold safely.
var ErrInvalidJob = errors.New("schedule: invalid job")

// Scheduler installs, checks and removes jobs in the scheduler of the OS.
type Scheduler struct {
	b backend
}

// New returns the Scheduler of the current OS. It runs the scheduler
// commands through run.
func New(run orchestrator.Runner) (*Scheduler, error) {
	b, err := hostBackend(run)
	if err != nil {
		return nil, err
	}
	return &Scheduler{b: b}, nil
}

// Install writes the job and asks the scheduler to run it. A second Install
// of the same job changes nothing. When the scheduler refuses the job, the
// files stay, Enabled is false and Next names the command to run by hand.
func (s *Scheduler) Install(ctx context.Context, job Job) (State, error) {
	if err := s.validate(job); err != nil {
		return State{}, err
	}
	return s.b.install(ctx, job)
}

// Check reports whether the scheduler holds the job as job describes it.
func (s *Scheduler) Check(ctx context.Context, job Job) (State, error) {
	if err := s.validate(job); err != nil {
		return State{}, err
	}
	return s.b.check(ctx, job)
}

// Start asks the scheduler to run the job with id now and returns without
// waiting for the run. When the scheduler refuses, next is the command that a
// person runs by hand.
func (s *Scheduler) Start(ctx context.Context, id string) (next string, err error) {
	if err := checkID(id); err != nil {
		return "", err
	}
	return s.b.start(ctx, id)
}

// Remove stops the job with id and removes each part of it. A job that is
// not there is not an error.
func (s *Scheduler) Remove(ctx context.Context, id string) (State, error) {
	if err := checkID(id); err != nil {
		return State{}, err
	}
	return s.b.remove(ctx, id)
}

type backend interface {
	install(ctx context.Context, job Job) (State, error)
	check(ctx context.Context, job Job) (State, error)
	remove(ctx context.Context, id string) (State, error)
	start(ctx context.Context, id string) (next string, err error)
	absolute(path string) bool
}

var idPattern = regexp.MustCompile(`^[a-z]+(-[a-z]+){0,7}$`)

func checkID(id string) error {
	if !idPattern.MatchString(id) {
		return fmt.Errorf("%w: id %q", ErrInvalidJob, id)
	}
	return nil
}

// The job text goes into unit files, a property list and task XML. A
// control character could end a line or a field there and
// add a command of its own.
func (s *Scheduler) validate(job Job) error {
	if err := checkID(job.ID); err != nil {
		return err
	}
	if len(job.Command) == 0 || !s.b.absolute(job.Command[0]) {
		return fmt.Errorf("%w: the command needs the absolute path of the program", ErrInvalidJob)
	}
	for _, text := range append([]string{job.Description}, job.Command...) {
		if strings.IndexFunc(text, unicode.IsControl) >= 0 {
			return fmt.Errorf("%w: %q holds a control character", ErrInvalidJob, text)
		}
	}
	return nil
}

func launchdLabel(id string) string {
	return "io.safedep." + strings.ReplaceAll(id, "-", ".")
}

func unitName(id string) string {
	return "safedep-" + id
}

// The task folder is shared by every account of the machine, so the name
// holds the SID of the user.
func taskName(id, sid string) string {
	var b strings.Builder
	b.WriteString(`SafeDep\`)
	for word := range strings.SplitSeq(id, "-") {
		b.WriteString(strings.ToUpper(word[:1]) + word[1:])
	}
	b.WriteString("-" + sid)
	return b.String()
}

const jobFileMode = 0o644

// The write replaces a link at path and never writes through it.
func writeJobFile(path string, data []byte) (bool, error) {
	current, err := safefile.ReadRegular(path)
	if err == nil && bytes.Equal(current, data) {
		if info, err := os.Lstat(path); err == nil && info.Mode().Perm() == jobFileMode {
			return false, nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return false, err
	}
	return true, safefile.WriteFile(path, data, jobFileMode)
}

func jobFileMatches(path string, data []byte) (found, matches bool, err error) {
	current, err := safefile.ReadRegular(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, false, nil
	}
	var unsafe *safefile.UnsafeFileError
	if errors.As(err, &unsafe) {
		return true, false, nil
	}
	if err != nil {
		return false, false, err
	}
	return true, bytes.Equal(current, data), nil
}

// It removes a link at path and never its target.
func removeJobFile(path string) (bool, error) {
	return safefile.RemoveIn(filepath.Dir(path), path)
}

func isExitError(err error) bool {
	var exitErr *orchestrator.ExitError
	return errors.As(err, &exitErr)
}

var shellSafe = regexp.MustCompile(`^[A-Za-z0-9_./:=@,+-]+$`)

func shellQuote(s string) string {
	if shellSafe.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
