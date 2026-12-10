package setup

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/safedep/dry/cloud"
	"github.com/safedep/dry/log"
	"github.com/safedep/dry/safefile"
	"github.com/safedep/dry/tui"
	"github.com/safedep/dry/usefulerror"

	"github.com/safedep/cli/internal/agent"
	"github.com/safedep/cli/internal/toolcache"
	"github.com/safedep/cli/internal/toolowner"
	"github.com/safedep/cli/internal/toolrelease"
	"github.com/safedep/cli/internal/toolsetup"
	clitui "github.com/safedep/cli/internal/tui"
)

type uninstallInput struct {
	Purge bool
	Yes   bool
}

// setupRecord is the local record that setup install writes.
type setupRecord interface {
	// read returns a record with no path when there is none.
	read() (recordInfo, error)
	// remove is not an error when there is no record.
	remove() error
}

type recordInfo struct {
	path string
	// mcpAgents names each agent, by agent.Agent.Name, whose MCP entry
	// setup install wrote.
	mcpAgents []string
}

type noRecord struct{}

func (noRecord) read() (recordInfo, error) { return recordInfo{}, nil }

func (noRecord) remove() error { return nil }

type uninstaller struct {
	userScope func() error
	store     *toolcache.Store
	layout    toolcache.Layout
	env       toolowner.Env
	// newSetup gets the store that holds the lock of the tool cache.
	newSetup      func(store *toolcache.Store) *toolsetup.Service
	record        setupRecord
	agents        []agent.Agent
	credentials   func() (cloud.CredentialStore, error)
	userCloudFile func() (string, error)
	// confirm is nil with no terminal and in agent mode.
	confirm func(question string) (bool, error)
}

const (
	stepTool       = "tool"
	stepPath       = "path"
	stepMCP        = "mcp"
	stepRecord     = "record"
	stepCredential = "credential"
	stepCloudFile  = "cloud_file"

	statePlanned = "planned"
	stateDone    = "done"
	stateFailed  = "failed"
	stateNotRun  = "not_run"
)

type step struct {
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	State   string `json:"state"`
	Tool    string `json:"tool,omitempty"`
	Version string `json:"version,omitempty"`
	// Undo lists the setup actions of a tool, in the order of the undo.
	Undo [][]string `json:"undo,omitempty"`
	// Paths are the paths that the step removes or edits. After the step
	// they are the paths that it changed.
	Paths  []string `json:"paths"`
	Kept   []string `json:"kept,omitempty"`
	Agents []string `json:"agents,omitempty"`
	Error  string   `json:"error,omitempty"`
}

type uninstallResult struct {
	Plan        bool             `json:"plan"`
	Steps       []step           `json:"steps"`
	OtherOwners []toolowner.Copy `json:"other_owners"`
}

func (u *uninstaller) run(ctx context.Context, in uninstallInput) (*uninstallResult, error) {
	if err := u.userScope(); err != nil {
		return nil, err
	}
	res, err := u.plan(u.store, in.Purge)
	if err != nil {
		return nil, err
	}
	if !in.Yes {
		if u.confirm == nil {
			return res, &confirmationRequiredError{}
		}
		ok, err := u.confirm(res.RenderTable() + "\nRun these steps now?")
		if err != nil {
			return nil, err
		}
		if !ok {
			tui.Info("safedep changed nothing.")
			return nil, nil
		}
	}
	return u.apply(ctx, in.Purge, res.OtherOwners)
}

// plan reads the receipts, the setup record and the copies of other owners.
// It changes nothing.
func (u *uninstaller) plan(store *toolcache.Store, purge bool) (*uninstallResult, error) {
	res := &uninstallResult{Plan: true, Steps: []step{}, OtherOwners: []toolowner.Copy{}}
	tools, err := store.Tools()
	if err != nil {
		return nil, err
	}
	for _, tool := range uninstallOrder(tools) {
		r, err := store.Receipt(tool)
		if err != nil {
			return nil, err
		}
		st := step{Name: fmt.Sprintf("uninstall %s %s", tool, r.Version), Kind: stepTool, Tool: tool, Version: r.Version, Undo: toolsetup.SetupActions(r), Paths: []string{}}
		for n := len(r.Actions) - 1; n >= 0; n-- {
			if a := r.Actions[n]; a.Kind != toolcache.ActionSetup {
				st.Paths = append(st.Paths, a.Path)
			}
		}
		res.Steps = append(res.Steps, st)
	}
	// The PATH receipt lives in the tool cache. With no tool cache there is
	// no PATH block of safedep, and the lock would create the folder.
	if _, err := os.Stat(u.layout.Tools); err == nil {
		res.Steps = append(res.Steps, step{Name: "remove the PATH block", Kind: stepPath, Paths: []string{u.layout.Links}})
	}
	rec, err := u.record.read()
	if err != nil {
		return nil, err
	}
	if len(rec.mcpAgents) > 0 {
		res.Steps = append(res.Steps, step{Name: "remove the MCP entries", Kind: stepMCP, Agents: rec.mcpAgents, Paths: []string{}})
	}
	if rec.path != "" {
		res.Steps = append(res.Steps, step{Name: "remove the setup record", Kind: stepRecord, Paths: []string{rec.path}})
	}
	if purge {
		file, err := u.userCloudFile()
		if err != nil {
			return nil, err
		}
		// The user cloud file says where the credential is, so the clear goes first.
		res.Steps = append(res.Steps,
			step{Name: "clear the stored credential", Kind: stepCredential, Paths: []string{}},
			step{Name: "remove the user cloud file", Kind: stepCloudFile, Paths: []string{file}})
	}
	for i := range res.Steps {
		res.Steps[i].State = statePlanned
	}
	copies, err := toolowner.LinkFolderFinder(u.env, u.layout, store).Find(toolrelease.Tools()...)
	if err != nil {
		return nil, err
	}
	for _, c := range copies {
		if c.Owner != toolowner.OwnerSafedep {
			res.OtherOwners = append(res.OtherOwners, c)
		}
	}
	return res, nil
}

// uninstallOrder is the reverse of the setup order of setup install. A tool
// with no setup, such as the CLI itself, goes last, so a run that fails
// before the end leaves the CLI to run again.
func uninstallOrder(tools []string) []string {
	useCases := toolsetup.UseCases()
	rank := func(tool string) int {
		return slices.IndexFunc(useCases, func(c toolsetup.UseCase) bool { return c.Tool == tool })
	}
	out := slices.Clone(tools)
	slices.SortStableFunc(out, func(a, b string) int { return cmp.Compare(rank(b), rank(a)) })
	return out
}

// apply plans again under the lock of the tool cache, so it undoes each
// receipt that is there now, and runs the steps in order. It stops at the
// first step that fails. A tool step keeps the receipt of what it did not
// undo, so a second run continues, and the PATH block stays while a tool is
// installed.
func (u *uninstaller) apply(ctx context.Context, purge bool, others []toolowner.Copy) (*uninstallResult, error) {
	store := u.store
	if _, err := os.Stat(u.layout.Tools); err == nil {
		locked, unlock, err := u.store.Lock(ctx, func() { tui.Info("safedep waits for another safedep run to finish") })
		if err != nil {
			return nil, err
		}
		defer unlock()
		store = locked
	}
	res, err := u.plan(store, purge)
	if err != nil {
		return nil, err
	}
	res.Plan = false
	res.OtherOwners = others
	svc := u.newSetup(store)
	var failure error
	for i := range res.Steps {
		st := &res.Steps[i]
		if failure != nil {
			st.State = stateNotRun
			continue
		}
		if err := u.applyStep(ctx, store, svc, st); err != nil {
			st.State, st.Error = stateFailed, err.Error()
			failure = fmt.Errorf("setup uninstall stopped at the step %q: %w", st.Name, err)
			continue
		}
		st.State = stateDone
	}
	return res, failure
}

func (u *uninstaller) applyStep(ctx context.Context, store *toolcache.Store, svc *toolsetup.Service, st *step) error {
	switch st.Kind {
	case stepTool:
		_, out, err := svc.Uninstall(ctx, st.Tool, nil)
		st.Paths, st.Kept = nonNil(out.Removed), out.Kept
		return err
	case stepPath:
		out, err := store.RemovePath()
		st.Paths, st.Kept = nonNil(out.Changed), out.Kept
		return err
	case stepMCP:
		return u.removeMCP(st.Agents)
	case stepRecord:
		return u.record.remove()
	case stepCredential:
		creds, err := u.credentials()
		if err != nil {
			return err
		}
		return creds.Clear()
	case stepCloudFile:
		file := st.Paths[0]
		removed, err := safefile.RemoveIn(filepath.Dir(file), file)
		if !removed {
			st.Paths = []string{}
		}
		return err
	}
	return fmt.Errorf("setup uninstall: unknown step %q", st.Kind)
}

func (u *uninstaller) removeMCP(names []string) error {
	var selected []agent.Agent
	for _, name := range names {
		i := slices.IndexFunc(u.agents, func(a agent.Agent) bool { return a.Name() == name })
		if i < 0 {
			log.Warnf("setup uninstall: the setup record names the unknown agent %q", name)
			continue
		}
		selected = append(selected, u.agents[i])
	}
	return agent.RemoveAll(selected, "")
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// CodeConfirmationRequired is the issue code of a command that changes the
// machine and got no --yes with no terminal or in agent mode.
const CodeConfirmationRequired = "CONFIRMATION_REQUIRED"

type confirmationRequiredError struct{}

var _ usefulerror.UsefulError = (*confirmationRequiredError)(nil)

func (e *confirmationRequiredError) Error() string { return e.HumanError() }

func (e *confirmationRequiredError) HumanError() string {
	return "setup uninstall needs --yes with no terminal or in agent mode. safedep changed nothing"
}

func (e *confirmationRequiredError) Help() string {
	return "Read the plan, then run: safedep setup uninstall --yes"
}

func (e *confirmationRequiredError) AdditionalHelp() string { return "" }

func (e *confirmationRequiredError) ReferenceURL() string { return "" }

func (e *confirmationRequiredError) Code() string { return CodeConfirmationRequired }

func (e *confirmationRequiredError) ExitCode() int { return toolowner.ExitCodeRefused }

func (e *confirmationRequiredError) Refusal() {}

func (r *uninstallResult) RenderJSON() ([]byte, error) {
	return json.MarshalIndent(r, "", "  ")
}

func (r *uninstallResult) RenderTable() string {
	var b strings.Builder
	if r.Plan {
		b.WriteString("Plan only. safedep changed nothing.")
	} else {
		b.WriteString("safedep setup uninstall:")
	}
	if len(r.Steps) == 0 {
		b.WriteString("\nsafedep has nothing to remove for this user.")
	}
	for _, st := range r.Steps {
		fmt.Fprintf(&b, "\n%-8s %s", stateLabel(st.State), st.Name)
		for _, args := range st.Undo {
			fmt.Fprintf(&b, "\n         undo: %s %s", st.Tool, strings.Join(args, " "))
		}
		for _, p := range st.Paths {
			fmt.Fprintf(&b, "\n         %s", p)
		}
		if len(st.Agents) > 0 {
			fmt.Fprintf(&b, "\n         agents: %s", strings.Join(st.Agents, ", "))
		}
		if len(st.Kept) > 0 {
			fmt.Fprintf(&b, "\n         kept, because safedep did not place what they hold now: %s", strings.Join(st.Kept, ", "))
		}
		if st.Error != "" {
			fmt.Fprintf(&b, "\n         error: %s", st.Error)
		}
	}
	for _, c := range r.OtherOwners {
		fmt.Fprintf(&b, "\nsafedep does not change %s at %s. Its owner is %s.", c.Tool, c.Path, c.Owner)
		if len(c.Steps) > 0 {
			fmt.Fprintf(&b, " To remove it, run: %s", strings.Join(c.Steps, ", then "))
		}
	}
	return clitui.EscapeText(b.String())
}

func stateLabel(state string) string {
	if state == stateNotRun {
		return "not run"
	}
	return state
}

func (r *uninstallResult) RenderPlain() string {
	rows := []string{clitui.PlainRow("plan", fmt.Sprint(r.Plan))}
	for _, st := range r.Steps {
		rows = append(rows, clitui.PlainRow("step", st.State, st.Name, strings.Join(st.Paths, ","), st.Error))
	}
	for _, c := range r.OtherOwners {
		rows = append(rows, clitui.PlainRow("other_owner", c.Tool, c.Path, string(c.Owner), strings.Join(c.Steps, ",")))
	}
	return strings.Join(rows, "\n")
}
