package setup

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/safedep/dry/cloud"
	"github.com/safedep/dry/cloud/endpointsync"
	"github.com/safedep/dry/release/schema"
	"github.com/safedep/dry/toolcontract"
	"github.com/safedep/dry/tui"
	"github.com/safedep/dry/tui/steps"
	"github.com/safedep/dry/usefulerror"

	"github.com/safedep/cli/internal/account"
	"github.com/safedep/cli/internal/agent"
	"github.com/safedep/cli/internal/cloudmode"
	"github.com/safedep/cli/internal/endpoint"
	"github.com/safedep/cli/internal/setuprecord"
	"github.com/safedep/cli/internal/toolcache"
	"github.com/safedep/cli/internal/toolinstall"
	"github.com/safedep/cli/internal/toolowner"
	"github.com/safedep/cli/internal/toolrelease"
	"github.com/safedep/cli/internal/toolsetup"
	clitui "github.com/safedep/cli/internal/tui"
)

const (
	actionSkip      = "skip"
	actionConfigure = "configure"

	outcomeDone    = "done"
	outcomeFailed  = "failed"
	outcomeSkipped = "skipped"

	reasonWithout = "--without"
	reasonNoAgent = "no AI agent found"

	issueConfirmationRequired = "CONFIRMATION_REQUIRED"
	issuePlanDeclined         = "PLAN_DECLINED"
)

func confirmationRequired() error {
	return &account.Refusal{
		Issue:   issueConfirmationRequired,
		Message: "Can't ask for confirmation without a terminal. Nothing was changed",
		Fix:     "Review the plan, then run the command again with --yes",
	}
}

func planDeclined() error {
	return &account.Refusal{Issue: issuePlanDeclined, Message: "Setup cancelled. Nothing was changed",
		Fix: "Run the command again to set up SafeDep"}
}

type installInput struct {
	Suite      string
	Without    []string
	Yes        bool
	StartTrial bool
	Check      bool
	// EndpointID names the endpoint and goes to the user cloud file.
	EndpointID string
	// InventoryProjects are the code folders of --inventory-projects. nil
	// means that the flag was not given, and [""] clears the folders.
	InventoryProjects []string
	Billing           account.BillingDetails
}

type installService struct {
	inst        *toolinstall.Installer
	keyStorage  func() (cloud.KeyStorage, error)
	accountDeps func() (account.Deps, error)
	agents      []agent.Agent
	endpoint    endpointResolver
	mcpURL      string
	interactive bool
	// confirm shows the plan and asks the person to accept it.
	confirm func(*installReport) (bool, error)
	// ask asks one question after the person accepted the plan.
	ask func(question string) (bool, error)
	// askText asks for a line of text, such as the code folders.
	askText    func(label string) (string, error)
	recordPath string
	command    string
	profile    string
}

func useCaseIDs() []string {
	var ids []string
	for _, uc := range toolsetup.UseCases() {
		ids = append(ids, uc.ID)
	}
	return append(ids, toolcontract.UseCaseMCP)
}

func planUseCases(without []string) ([]useCaseRow, error) {
	ids := useCaseIDs()
	for _, id := range without {
		if !slices.Contains(ids, id) {
			return nil, usefulerror.NewUsefulError().
				WithCode(usefulerror.ErrBadRequest).
				WithHumanError(fmt.Sprintf("Unknown use case %q in --without", id)).
				WithHelp("Use one or more of: " + strings.Join(ids, ", ")).
				Wrap(fmt.Errorf("setup install: unknown use case %q", id))
		}
	}
	rows := make([]useCaseRow, 0, len(ids))
	for _, uc := range append(toolsetup.UseCases(), toolsetup.UseCase{ID: toolcontract.UseCaseMCP}) {
		row := useCaseRow{ID: uc.ID, Tool: uc.Tool, Steps: []string{}, Agents: []string{}}
		if slices.Contains(without, uc.ID) {
			row.Action, row.Outcome, row.Reason = actionSkip, outcomeSkipped, reasonWithout
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func (s *installService) run(ctx context.Context, in installInput) (*installReport, error) {
	rows, err := planUseCases(in.Without)
	if err != nil {
		return nil, err
	}
	if in.Yes || in.Check || !s.interactive {
		s.inst.Confirm = nil
	}
	if err := s.inst.UserScope(); err != nil {
		return nil, err
	}
	storage, err := s.keyStorage()
	if err != nil {
		return nil, err
	}
	rec, err := readRecord(s.recordPath, "setup install")
	if err != nil && !errors.Is(err, setuprecord.ErrNoRecord) {
		return nil, err
	}
	ep, err := s.planEndpoint(in.EndpointID)
	if err != nil {
		return nil, err
	}

	rep := &installReport{Check: in.Check, KeyStorage: string(storage), Endpoint: ep, UseCases: rows, PathChanged: []string{}, Next: []string{},
		home: s.inst.Layout.Home}
	tools := toolsOf(rep.UseCases)
	var (
		client *toolrelease.Client
		m      schema.Manifest
		suite  string
	)
	if len(tools) > 0 {
		if client, m, err = s.inst.Prepare(ctx, tools...); err != nil {
			return nil, err
		}
		if suite, err = s.planTools(ctx, client, m, in.Suite, rep); err != nil {
			return nil, err
		}
	}
	answer, err := s.planCodeFolders(in, rep, rec)
	if err != nil {
		return nil, err
	}
	var folders []string
	if answer != nil {
		folders = *answer
	}
	s.planCodeFolderRow(rep, answer)
	s.planMCP(rep)

	if in.Check {
		return rep, nil
	}
	if !s.interactive && !in.Yes {
		return rep, confirmationRequired()
	}

	deps, err := s.accountDeps()
	if err != nil {
		return nil, err
	}
	// The endpoint id goes in with the tenant, after the person accepts the
	// plan and before the tools run.
	deps.WriteUserCloudFile = func(tenant string) error {
		if err := cloudmode.WriteUserCloudFile(tenant, storage); err != nil {
			return err
		}
		if !ep.Store {
			return nil
		}
		return cloudmode.WriteUserCloudEndpointID(ep.ID)
	}
	shown := false
	deps.Prompts.Confirm = func(lines []string) (bool, error) {
		rep.AccountPlan = append(rep.AccountPlan, lines...)
		if in.Yes {
			return true, nil
		}
		// The flow asks again only after the person accepted the plan, and
		// only for the lines that the tenant adds, such as the trial. A no
		// stops the setup, so the question says so.
		if shown {
			return s.ask(clitui.EscapeLine(strings.Join(lines, ". ")) + " and continue?")
		}
		shown = true
		return s.confirm(rep)
	}
	acct, err := account.Ensure(ctx, account.Input{
		Interactive: s.interactive, Yes: in.Yes, StartTrial: in.StartTrial, Billing: in.Billing,
	}, deps)
	if errors.Is(err, account.ErrDeclined) {
		return nil, planDeclined()
	}
	if err != nil {
		return nil, err
	}
	rep.Applied, rep.Account = true, acct
	if !acct.SignedIn {
		tui.Info("Using tenant %s", acct.Tenant)
	}

	// setup uninstall reads the receipts and the record under this lock. It must not run
	// between the install and the setup of a tool, or between an MCP entry and the record.
	inst, unlock, err := s.inst.Locked(ctx)
	if err != nil {
		return rep, err
	}
	defer unlock()
	inst.Setup = inst.Setup.WithProfile(s.profile).WithCodeFolders(folders)
	var failed []string
	mcp := map[string]string{}
	flow := steps.New(len(rep.UseCases) - countSkipped(rep.UseCases))
	for i := range rep.UseCases {
		row := &rep.UseCases[i]
		if row.Action == actionSkip {
			continue
		}
		flow.Step("%s: %s", row.ID, row.summary())
		if row.Tool != "" {
			applyTool(ctx, inst, client, m, suite, row, rep)
		} else {
			var err error
			mcp, err = s.applyMCP(acct.Tenant, ep.ID, deps)
			row.Agents, row.Outcome = slices.Sorted(maps.Keys(mcp)), outcomeDone
			if err != nil {
				row.Outcome, row.Error = outcomeFailed, err.Error()
			}
		}
		if row.Outcome == outcomeFailed {
			failed = append(failed, row.ID)
		}
	}

	if err := s.writeRecord(rep, storage, mcp, answer); err != nil {
		return rep, err
	}
	s.nextSteps(rep)
	if len(failed) > 0 {
		return rep, fmt.Errorf("setup install: use cases failed: %s", strings.Join(failed, ", "))
	}
	if len(acct.Issues) > 0 {
		tui.Warning("SafeDep is set up, with warnings (see below)")
	} else {
		flow.Done("SafeDep is set up")
	}
	return rep, nil
}

func countSkipped(rows []useCaseRow) int {
	n := 0
	for _, r := range rows {
		if r.Action == actionSkip {
			n++
		}
	}
	return n
}

func toolsOf(rows []useCaseRow) []string {
	var tools []string
	for _, r := range rows {
		if r.Tool != "" && r.Action != actionSkip {
			tools = append(tools, r.Tool)
		}
	}
	return tools
}

func (s *installService) planTools(ctx context.Context, client *toolrelease.Client, m schema.Manifest, suite string, rep *installReport) (string, error) {
	sm, err := client.SuiteManifest(ctx, m, suite)
	if err != nil {
		return "", err
	}
	versions, err := toolrelease.SuiteVersions(m, sm, toolsOf(rep.UseCases))
	if err != nil {
		return "", err
	}
	rep.Suite = sm.Suite
	for i := range rep.UseCases {
		row := &rep.UseCases[i]
		if row.Tool == "" || row.Action == actionSkip {
			continue
		}
		row.Version = versions[row.Tool]
		owner := ""
		r, err := s.inst.Store.Receipt(row.Tool)
		switch {
		case err == nil:
			owner, row.From = string(toolowner.OwnerSafedep), r.Version
		case !errors.Is(err, toolcache.ErrNoReceipt):
			return "", err
		}
		row.Action = toolinstall.PlanChange(owner, row.From, row.Version)
		if row.Steps, err = toolsetup.Plan(row.Tool); err != nil {
			return "", err
		}
	}
	if sm.Suite == m.Suite {
		return "", nil
	}
	return sm.Suite, nil
}

// planEndpoint resolves the endpoint of the run. The run stores an id that
// the person chose, with --endpoint-id or SAFEDEP_ENDPOINT_ID, so that every
// tool and every scheduled job of the user names the same endpoint. A CI job,
// a Kubernetes Pod and the machine name the endpoint again on each run, so
// the run does not store their id.
func (s *installService) planEndpoint(endpointID string) (*endpointPlan, error) {
	id, err := s.endpoint.resolve(endpointID)
	if err != nil {
		return nil, err
	}
	// A stored id that is not valid fails resolve, unless --endpoint-id or
	// the variable comes first. The run then replaces it.
	stored, err := cloud.ReadUserEndpointID()
	if err != nil && !errors.Is(err, endpointsync.ErrInvalidEndpointID) {
		return nil, cloudmode.UserCloudFileError(err)
	}
	chosen := id.Source == string(endpointsync.EndpointIDSourceTool) || id.Source == string(endpointsync.EndpointIDSourceVariable)
	return &endpointPlan{endpointIdentity: id, StoredID: stored, Store: chosen && id.ID != stored}, nil
}

// planCodeFolderRow puts the code folders of the run on the inventory row, so
// the plan shows them, and warns about the folders that macOS guards.
func (s *installService) planCodeFolderRow(rep *installReport, answer *[]string) {
	i := slices.IndexFunc(rep.UseCases, func(r useCaseRow) bool { return r.ID == toolcontract.UseCaseInventory })
	// With a vet that can't scan code folders, the plan does not point at a
	// flag that this suite refuses.
	if i < 0 || rep.UseCases[i].Action == actionSkip || !vetScansCodeFolders(rep) {
		return
	}
	row := &rep.UseCases[i]
	row.CodeFolders = []string{}
	if answer != nil {
		row.CodeFolders = *answer
	}
	warnProtectedFolders(s.inst.Layout.Home, s.inst.Layout.GOOS, row.CodeFolders)
}

func (s *installService) planMCP(rep *installReport) {
	row := &rep.UseCases[slices.IndexFunc(rep.UseCases, func(r useCaseRow) bool { return r.ID == toolcontract.UseCaseMCP })]
	if row.Action == actionSkip {
		return
	}
	for _, a := range agent.FilterDetected(s.agents) {
		if _, ok := a.AsGlobalInjector(); ok {
			row.Agents = append(row.Agents, a.Name())
		}
	}
	if len(row.Agents) == 0 {
		row.Action, row.Outcome, row.Reason = actionSkip, outcomeSkipped, reasonNoAgent
		return
	}
	row.Action = actionConfigure
	row.Steps = []string{"add the SafeDep MCP server to each AI agent"}
}

func applyTool(ctx context.Context, inst *toolinstall.Installer, client *toolrelease.Client, m schema.Manifest, suite string, row *useCaseRow, rep *installReport) {
	row.Outcome = outcomeFailed
	placed, _, err := inst.Place(ctx, client, m, row.Tool, row.Version, suite, nil)
	if err != nil {
		row.Error = err.Error()
		return
	}
	rep.PathChanged = appendNew(rep.PathChanged, placed.PathChanged...)
	res, err := inst.Setup.Setup(ctx, row.Tool)
	rep.Next = appendNew(rep.Next, res.Next...)
	rep.Next = appendNew(rep.Next, res.Info...)
	if err != nil {
		row.Error = err.Error()
		return
	}
	row.Outcome = outcomeDone
}

func (s *installService) applyMCP(tenant, endpointID string, deps account.Deps) (map[string]string, error) {
	written := map[string]string{}
	key, err := deps.StoredAPIKey()
	if err == nil && key == nil {
		err = errors.New("no API key is stored")
	}
	var apiKey string
	if err == nil {
		apiKey, err = key.GetAPIKey()
	}
	if err != nil {
		return written, fmt.Errorf("read the API key: %w", err)
	}
	cfg, err := endpoint.BuildMCPConfig(s.mcpURL, apiKey, tenant, s.endpoint.identity(endpointID))
	if err != nil {
		return written, err
	}
	var errs []error
	for _, a := range agent.FilterDetected(s.agents) {
		inj, ok := a.AsGlobalInjector()
		if !ok {
			continue
		}
		if err := agent.InjectAll([]agent.Agent{a}, cfg, ""); err != nil {
			errs = append(errs, err)
			continue
		}
		written[a.Name()] = inj.GlobalConfigPath()
	}
	return written, errors.Join(errs...)
}

func (s *installService) writeRecord(rep *installReport, storage cloud.KeyStorage, mcp map[string]string, folders *[]string) error {
	rec, err := readRecord(s.recordPath, "setup install")
	if err != nil && !errors.Is(err, setuprecord.ErrNoRecord) {
		return err
	}
	if rec.MCPEntries == nil {
		rec.MCPEntries = map[string]string{}
	}
	for _, row := range rep.UseCases {
		switch row.Outcome {
		case outcomeDone:
			rec.UseCases = appendNew(rec.UseCases, row.ID)
			rec.FailedUseCases = slices.DeleteFunc(rec.FailedUseCases, func(id string) bool { return id == row.ID })
		case outcomeFailed:
			rec.UseCases = appendNew(rec.UseCases, row.ID)
			rec.FailedUseCases = appendNew(rec.FailedUseCases, row.ID)
		case outcomeSkipped:
			// With no AI agent, a run has nothing to repair. An earlier failure
			// must not stay, or setup status names a fix that skips the use case.
			if row.Reason == reasonNoAgent {
				isRow := func(id string) bool { return id == row.ID }
				rec.FailedUseCases = slices.DeleteFunc(rec.FailedUseCases, isRow)
				if len(rec.MCPEntries) == 0 {
					rec.UseCases = slices.DeleteFunc(rec.UseCases, isRow)
				}
			}
		}
		// A use case that this run skipped keeps the profile of the run that set it up.
		if (row.Outcome == outcomeDone || row.Outcome == outcomeFailed) && toolsetup.UsesProfile(row.ID) {
			rec.Profile = s.profile
		}
		// The job holds the folders only after the inventory setup ran to the end.
		if row.ID == toolcontract.UseCaseInventory && row.Outcome == outcomeDone && folders != nil {
			rec.InventoryProjects = folders
		}
	}
	order := useCaseIDs()
	for _, ids := range [][]string{rec.UseCases, rec.FailedUseCases} {
		slices.SortStableFunc(ids, func(a, b string) int {
			return slices.Index(order, a) - slices.Index(order, b)
		})
	}
	maps.Copy(rec.MCPEntries, mcp)
	rec.Cloud = rep.Account.Cloud
	rec.MissingFeatures = []string{}
	for _, issue := range rep.Account.Issues {
		if issue.Code == account.IssuePlanFeatureMissing {
			rec.MissingFeatures = append(rec.MissingFeatures, issue.Feature)
		}
	}
	rec.KeyStorage = string(storage)
	return setuprecord.Write(s.recordPath, rec)
}

func (s *installService) nextSteps(rep *installReport) {
	var next []string
	if len(rep.PathChanged) > 0 {
		if s.inst.Layout.GOOS == "windows" {
			next = append(next, "Open a new terminal to use the SafeDep tools")
		} else {
			next = append(next, "Open a new terminal, or run: exec $SHELL -l")
		}
	}
	for _, row := range rep.UseCases {
		if row.ID == toolcontract.UseCaseMCP && row.Outcome == outcomeDone && len(row.Agents) > 0 {
			next = append(next, "Restart "+strings.Join(row.Agents, ", ")+" to load the SafeDep MCP server")
		}
	}
	next = append(next, rep.Next...)
	for _, issue := range rep.Account.Issues {
		fix := issue.Fix
		if strings.HasPrefix(fix, "--") {
			fix = s.command + " " + fix
		}
		next = appendNew(next, fix)
	}
	rep.Next = next
}

func appendNew(list []string, items ...string) []string {
	for _, item := range items {
		if item != "" && !slices.Contains(list, item) {
			list = append(list, item)
		}
	}
	return list
}
