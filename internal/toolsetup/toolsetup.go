// Package toolsetup is the thin adapter between the CLI and the setup and
// status commands that each SafeDep tool has. Setup runs the commands of a
// tool for its use case and records each change in the receipt of the tool,
// so an uninstall undoes exactly what setup did. Each tool is one entry in
// the adapter list, and a new tool adds one entry and changes no caller.
package toolsetup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/safedep/cli/internal/config"
	"github.com/safedep/cli/internal/orchestrator"
	"github.com/safedep/cli/internal/schedule"
	"github.com/safedep/cli/internal/toolcache"
)

// ErrNoAdapter is returned for a tool that has no setup in the CLI.
var ErrNoAdapter = errors.New("toolsetup: no setup for tool")

// UseCase is a use case and the tool that serves it.
type UseCase struct {
	ID   string `json:"id"`
	Tool string `json:"tool"`
}

// UseCases returns the use cases that a tool serves, in setup order.
func UseCases() []UseCase {
	out := make([]UseCase, 0, len(adapters))
	for _, a := range adapters {
		out = append(out, UseCase{ID: a.useCase, Tool: a.tool})
	}
	return out
}

// UsesProfile reports whether the commands of useCase name the credential
// profile of setup.
func UsesProfile(useCase string) bool {
	return slices.ContainsFunc(adapters, func(a adapter) bool { return a.useCase == useCase && a.profiled })
}

// JobScheduler holds the per-user jobs of the OS. schedule.Scheduler is
// one.
type JobScheduler interface {
	Install(ctx context.Context, job schedule.Job) (schedule.State, error)
	Check(ctx context.Context, job schedule.Job) (schedule.State, error)
	Remove(ctx context.Context, id string) (schedule.State, error)
	Start(ctx context.Context, id string) (next string, err error)
}

// Service runs the setup, undo and status commands of the tools in the user
// tool cache.
type Service struct {
	store   *toolcache.Store
	layout  toolcache.Layout
	run     orchestrator.Runner
	jobs    JobScheduler
	profile string
	// codeFolders are the folders whose repositories the daily audit scans.
	codeFolders []string
}

// New returns a Service for the tools that store holds in layout.
func New(store *toolcache.Store, layout toolcache.Layout, run orchestrator.Runner, jobs JobScheduler) *Service {
	return &Service{store: store, layout: layout, run: run, jobs: jobs}
}

// WithStore returns a copy of s that uses store, such as a store that holds
// the lock of the tool cache.
func (s *Service) WithStore(store *toolcache.Store) *Service {
	c := *s
	c.store = store
	return &c
}

// WithProfile returns a copy of s whose tool commands use the credential
// profile that setup signed in with. An empty profile adds no profile flag.
func (s *Service) WithProfile(profile string) *Service {
	c := *s
	c.profile = profile
	return &c
}

// WithCodeFolders returns a copy of s whose daily audit also scans the
// repositories in dirs. Each dir is an absolute path.
func (s *Service) WithCodeFolders(dirs []string) *Service {
	c := *s
	c.codeFolders = dirs
	return &c
}

// SetupResult lists what Setup did for one tool.
type SetupResult struct {
	Tool string `json:"tool"`
	// Done lists the steps that completed, in order.
	Done []string `json:"done"`
	// Next lists commands that a person runs to finish the setup, such as
	// a scheduler command that the OS refused.
	Next []string `json:"next,omitempty"`
	// Info lists lines for the person, such as a scan that runs in the
	// background.
	Info []string `json:"info,omitempty"`
}

type adapter struct {
	tool     string
	useCase  string
	profiled bool
	steps    []step
	status   func(ctx context.Context, s *Service, r toolcache.Receipt) Status
}

type step struct {
	plan string
	// record is the setup action in the receipt. A step with no record
	// changes nothing that an uninstall undoes.
	record []string
	// recordFirst records the action before the step runs, for a step that
	// can fail half way and whose undo is safe when nothing is there.
	recordFirst bool
	run         func(ctx context.Context, s *Service) (stepResult, error)
	undo        func(ctx context.Context, s *Service) error
}

// stepResult is what one step did. done is true when the step made the
// change, so the receipt records it. next is a command that a person runs to
// finish the step, and info a line for the person.
type stepResult struct {
	done bool
	next string
	info string
}

var adapters = []adapter{pmgAdapter, vetAdapter}

func find(tool string) (adapter, error) {
	i := slices.IndexFunc(adapters, func(a adapter) bool { return a.tool == tool })
	if i < 0 {
		return adapter{}, fmt.Errorf("%w %q", ErrNoAdapter, tool)
	}
	return adapters[i], nil
}

// Plan returns one line for each step that Setup runs for tool.
func Plan(tool string) ([]string, error) {
	a, err := find(tool)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(a.steps))
	for _, st := range a.steps {
		out = append(out, st.plan)
	}
	return out, nil
}

// Setup runs the steps of tool in order and records each change after it
// succeeds. It stops at the first step that fails. The receipt then names
// the changes that completed, and the daily job also when its install
// failed half way. The tool must have a receipt.
func (s *Service) Setup(ctx context.Context, tool string) (SetupResult, error) {
	res := SetupResult{Tool: tool, Done: []string{}}
	a, err := find(tool)
	if err != nil {
		return res, err
	}
	if _, err := s.store.Receipt(tool); err != nil {
		return res, err
	}
	for _, st := range a.steps {
		if st.recordFirst {
			if err := s.store.RecordSetup(tool, st.record); err != nil {
				return res, err
			}
		}
		r, err := st.run(ctx, s)
		if err != nil {
			return res, fmt.Errorf("toolsetup: %s: %w", st.plan, err)
		}
		if r.done && st.record != nil && !st.recordFirst {
			if err := s.store.RecordSetup(tool, st.record); err != nil {
				return res, err
			}
		}
		res.Done = append(res.Done, st.plan)
		if r.next != "" {
			res.Next = append(res.Next, r.next)
		}
		if r.info != "" {
			res.Info = append(res.Info, r.info)
		}
	}
	return res, nil
}

// Undo returns the function that toolcache.Store.Uninstall calls for each
// setup action in the receipt of tool. An action that the adapter does not
// know is an error, so the receipt keeps it.
func (s *Service) Undo(ctx context.Context, tool string) func(toolcache.Action) error {
	return func(action toolcache.Action) error {
		a, err := find(tool)
		if err != nil {
			return err
		}
		for _, st := range a.steps {
			if st.record != nil && slices.Equal(st.record, action.Args) {
				return st.undo(ctx, s)
			}
		}
		return fmt.Errorf("toolsetup: %s has no undo for %q", tool, action.Args)
	}
}

// Uninstall undoes the receipt of tool under the lock of the tool cache. It
// undoes each setup action through Undo first, while the binary of the tool
// is still there, then removes each path. It returns the receipt that it
// undid, and toolcache.ErrNoReceipt when tool has no receipt. When a step
// fails, the receipt keeps the actions that are not undone, so a second run
// continues. busy runs when another run holds the lock.
func (s *Service) Uninstall(ctx context.Context, tool string, busy func()) (toolcache.Receipt, toolcache.UninstallResult, error) {
	store, unlock, err := s.store.Lock(ctx, busy)
	if err != nil {
		return toolcache.Receipt{}, toolcache.UninstallResult{}, err
	}
	defer unlock()
	r, err := store.Receipt(tool)
	if err != nil {
		return toolcache.Receipt{}, toolcache.UninstallResult{}, err
	}
	res, err := store.Uninstall(tool, s.Undo(ctx, tool))
	if err != nil {
		return r, res, fmt.Errorf("uninstall %s: %w", tool, err)
	}
	return r, res, nil
}

// SetupActions returns the arguments of each setup action of r, in the order
// that Uninstall undoes them.
func SetupActions(r toolcache.Receipt) [][]string {
	out := [][]string{}
	for n := len(r.Actions) - 1; n >= 0; n-- {
		if a := r.Actions[n]; a.Kind == toolcache.ActionSetup {
			out = append(out, a.Args)
		}
	}
	return out
}

// State is the state of a use case.
type State string

const (
	StateReady    State = "ready"
	StateDegraded State = "degraded"
	StateBroken   State = "broken"
)

// Status is the state of the use case of one tool, for setup status.
type Status struct {
	Tool    string  `json:"tool"`
	UseCase string  `json:"use_case"`
	State   State   `json:"state"`
	Issues  []Issue `json:"issues,omitempty"`
}

// Issue is one problem. Code is an issue code of the CLI, such as
// PER_USER_JOB_MISSING, or the id of a check of the tool.
type Issue struct {
	Code   string `json:"code"`
	Detail string `json:"detail"`
	Fix    string `json:"fix,omitempty"`
}

const (
	IssueToolMissing       = "TOOL_MISSING"
	IssueToolTampered      = "TOOL_TAMPERED"
	IssueSetupStepMissing  = "SETUP_STEP_MISSING"
	IssuePerUserJobMissing = "PER_USER_JOB_MISSING"
	IssueCloudOff          = "CLOUD_OFF"
	IssueCodeFolderMissing = "CODE_FOLDER_MISSING"
)

const repairCommand = "safedep setup install"

// Status reports the use case of tool from local facts: the link, the
// receipt and the OS scheduler. It runs no tool command, so it reads no
// credential and makes no network call. A tool that is missing, or a link
// that the receipt does not verify, gives StateBroken, not an error.
func (s *Service) Status(ctx context.Context, tool string) (Status, error) {
	a, err := find(tool)
	if err != nil {
		return Status{}, err
	}
	bin := s.binary(tool)
	if _, err := os.Stat(bin); err != nil {
		return a.statusOf(StateBroken, Issue{Code: IssueToolMissing, Detail: err.Error(), Fix: repairCommand}), nil
	}
	if !s.store.Owns(tool, bin) {
		return a.statusOf(StateBroken, Issue{Code: IssueToolTampered, Detail: bin + " was changed after install", Fix: repairCommand}), nil
	}
	r, err := s.store.Receipt(tool)
	if err != nil {
		return Status{}, err
	}
	st := a.status(ctx, s, r)
	st.Tool, st.UseCase = a.tool, a.useCase
	return st, nil
}

func (a adapter) statusOf(state State, issues ...Issue) Status {
	return Status{Tool: a.tool, UseCase: a.useCase, State: state, Issues: issues}
}

func (st *Status) add(state State, issue Issue) {
	st.Issues = append(st.Issues, issue)
	if rank(state) > rank(st.State) {
		st.State = state
	}
}

func rank(s State) int {
	return slices.Index([]State{StateReady, StateDegraded, StateBroken}, s)
}

func hasSetup(r toolcache.Receipt, args []string) bool {
	return slices.ContainsFunc(r.Actions, func(a toolcache.Action) bool {
		return a.Kind == toolcache.ActionSetup && slices.Equal(a.Args, args)
	})
}

func (s *Service) fileName(tool string) string {
	if s.layout.GOOS == "windows" {
		return tool + ".exe"
	}
	return tool
}

func (s *Service) binary(tool string) string {
	return filepath.Join(s.layout.Links, s.fileName(tool))
}

// pmg writes the pmg that PATH finds into its shims, and a version folder goes away at the next update.
func (s *Service) setupCommand(tool string, args ...string) orchestrator.Command {
	return orchestrator.Command{Path: s.binary(tool), Args: args, Env: []string{"PATH=" + s.setupPath()}}
}

func (s *Service) setupPath() string {
	sep, same := ":", func(a, b string) bool { return filepath.Clean(a) == filepath.Clean(b) }
	if s.layout.GOOS == "windows" {
		sep = ";"
		same = func(a, b string) bool {
			return strings.EqualFold(strings.TrimRight(a, `\/`), strings.TrimRight(b, `\/`))
		}
	}
	entries := []string{s.layout.Links}
	for e := range strings.SplitSeq(config.EnvVar("PATH"), sep) {
		if e != "" && !same(e, s.layout.Links) {
			entries = append(entries, e)
		}
	}
	return strings.Join(entries, sep)
}

func (s *Service) runSetup(ctx context.Context, tool string, args ...string) error {
	_, err := s.run.Run(ctx, s.setupCommand(tool, args...))
	return err
}

// A person can delete the link or point it at another copy of the tool. The
// undo runs the file of the receipt, and only while it has its digest.
// Without it the undo is not done, so the receipt keeps the action.
func (s *Service) runUndo(ctx context.Context, tool string, args ...string) error {
	bin, ok := s.store.VerifiedFile(tool, s.fileName(tool))
	if !ok {
		return fmt.Errorf("toolsetup: no copy of %s matches its receipt, so the CLI did not run %s %s: run safedep tool install %s, then uninstall again",
			tool, tool, strings.Join(args, " "), tool)
	}
	cmd := s.setupCommand(tool, args...)
	cmd.Path = bin
	_, err := s.run.Run(ctx, cmd)
	return err
}
