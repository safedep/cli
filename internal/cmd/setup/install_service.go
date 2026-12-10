package setup

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/safedep/dry/cloud"
	"github.com/safedep/dry/cloud/endpointsync"
	"github.com/safedep/dry/log"
	"github.com/safedep/dry/release/schema"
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
)

const (
	useCaseMCP = "mcp"

	actionSkip      = "skip"
	actionConfigure = "configure"

	outcomeDone    = "done"
	outcomeFailed  = "failed"
	outcomeSkipped = "skipped"

	issueConfirmationRequired = "CONFIRMATION_REQUIRED"
	issuePlanDeclined         = "PLAN_DECLINED"
)

// confirmationRequired is the refusal of a setup command that would change
// the machine with no person to accept the plan and no --yes.
func confirmationRequired() error {
	return &account.Refusal{
		Issue:   issueConfirmationRequired,
		Message: "No person can accept the plan without a terminal, so nothing changed",
		Fix:     "Read the plan, then run the command again with --yes",
	}
}

func planDeclined() error {
	return &account.Refusal{Issue: issuePlanDeclined, Message: "The plan was not accepted, so nothing changed",
		Fix: "Run the command again and accept the plan"}
}

type installInput struct {
	Suite      string
	Without    []string
	Yes        bool
	StartTrial bool
	Check      bool
	Billing    account.BillingDetails
}

type installService struct {
	inst        *toolinstall.Installer
	keyStorage  func() (cloud.KeyStorage, error)
	accountDeps func() (account.Deps, error)
	agents      []agent.Agent
	resolver    endpointsync.EndpointIdentityResolver
	mcpURL      string
	// interactive is true when a person can answer a prompt on a terminal.
	interactive bool
	// confirm shows the plan to the person and returns whether the person
	// accepts it.
	confirm    func(*installReport) (bool, error)
	recordPath string
	// command is the command path of setup install, for the next steps.
	command string
}

// useCaseIDs returns the ids of the use cases in setup order.
func useCaseIDs() []string {
	var ids []string
	for _, uc := range toolsetup.UseCases() {
		ids = append(ids, uc.ID)
	}
	return append(ids, useCaseMCP)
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
	for _, uc := range append(toolsetup.UseCases(), toolsetup.UseCase{ID: useCaseMCP}) {
		row := useCaseRow{ID: uc.ID, Tool: uc.Tool, Steps: []string{}, Agents: []string{}}
		if slices.Contains(without, uc.ID) {
			row.Action, row.Outcome = actionSkip, outcomeSkipped
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// run returns the report to print also with an error: the plan of a
// refusal, or the result of a run in which a use case failed.
func (s *installService) run(ctx context.Context, in installInput) (*installReport, error) {
	rows, err := planUseCases(in.Without)
	if err != nil {
		return nil, err
	}
	if err := s.inst.UserScope(); err != nil {
		return nil, err
	}
	storage, err := s.keyStorage()
	if err != nil {
		return nil, err
	}

	rep := &installReport{Check: in.Check, UseCases: rows, PathChanged: []string{}, Next: []string{}}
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
	deps.WriteUserCloudFile = func(tenant string) error { return cloudmode.WriteUserCloudFile(tenant, storage) }
	deps.Prompts.Confirm = func(lines []string) (bool, error) {
		rep.AccountPlan = lines
		if in.Yes {
			return true, nil
		}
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

	var failed []string
	for i := range rep.UseCases {
		row := &rep.UseCases[i]
		if row.Action == actionSkip {
			continue
		}
		if row.Tool != "" {
			s.applyTool(ctx, client, m, suite, row, rep)
		} else {
			row.Agents, row.Error = s.applyMCP(acct.Tenant, deps)
			row.Outcome = outcomeDone
			if row.Error != "" {
				row.Outcome = outcomeFailed
			}
		}
		if row.Outcome == outcomeFailed {
			failed = append(failed, row.ID)
		}
	}

	if err := s.writeRecord(rep, storage); err != nil {
		return rep, err
	}
	s.nextSteps(rep)
	if len(failed) > 0 {
		return rep, fmt.Errorf("setup install: use cases failed: %s", strings.Join(failed, ", "))
	}
	return rep, nil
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

// planTools fills the tool rows from the suite. It returns the suite to
// record in each receipt in place of the suite of m, or "" for the newest.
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

func (s *installService) planMCP(rep *installReport) {
	i := slices.IndexFunc(rep.UseCases, func(r useCaseRow) bool { return r.ID == useCaseMCP })
	if rep.UseCases[i].Action == actionSkip {
		return
	}
	rep.UseCases[i].Action = actionConfigure
	for _, a := range agent.FilterDetected(s.agents) {
		if _, ok := a.AsGlobalInjector(); ok {
			rep.UseCases[i].Agents = append(rep.UseCases[i].Agents, a.Name())
		}
	}
	if len(rep.UseCases[i].Agents) > 0 {
		rep.UseCases[i].Steps = []string{"add the SafeDep MCP server to the config file of each AI agent"}
	}
}

// applyTool installs the tool, also when the version is in place, so a
// second run repairs the links, PATH and the setup of the tool.
func (s *installService) applyTool(ctx context.Context, client *toolrelease.Client, m schema.Manifest, suite string, row *useCaseRow, rep *installReport) {
	row.Outcome = outcomeFailed
	placed, _, err := s.inst.Place(ctx, client, m, row.Tool, row.Version, suite, nil)
	if err != nil {
		row.Error = err.Error()
		return
	}
	rep.PathChanged = appendNew(rep.PathChanged, placed.PathChanged...)
	res, err := s.inst.Setup.Setup(ctx, row.Tool)
	rep.Next = appendNew(rep.Next, res.Next...)
	if err != nil {
		row.Error = err.Error()
		return
	}
	row.Outcome = outcomeDone
}

// applyMCP returns the agents whose config file holds the SafeDep MCP
// server entry after the run, and the error of the step.
func (s *installService) applyMCP(tenant string, deps account.Deps) ([]string, string) {
	key, err := deps.StoredAPIKey()
	if err == nil && key == nil {
		err = errors.New("no API key is stored")
	}
	var apiKey string
	if err == nil {
		apiKey, err = key.GetAPIKey()
	}
	if err != nil {
		return []string{}, fmt.Sprintf("read the API key: %v", err)
	}
	cfg, err := endpoint.BuildMCPConfig(s.mcpURL, apiKey, tenant, s.resolver)
	if err != nil {
		return []string{}, err.Error()
	}
	detected := agent.FilterDetected(s.agents)
	injectErr := agent.InjectAll(detected, cfg, "")
	names := []string{}
	for name := range mcpEntries(detected) {
		names = append(names, name)
	}
	slices.Sort(names)
	if injectErr != nil {
		return names, injectErr.Error()
	}
	return names, ""
}

// mcpEntries maps each agent whose global config file holds the SafeDep MCP
// server entry to the path of that file.
func mcpEntries(agents []agent.Agent) map[string]string {
	out := map[string]string{}
	for _, a := range agents {
		inj, ok := a.AsGlobalInjector()
		if !ok {
			continue
		}
		configured, err := inj.GlobalConfigured()
		if err != nil {
			log.Warnf("setup install: read the MCP config of %s: %v", a.Name(), err)
			continue
		}
		if configured {
			out[a.Name()] = inj.GlobalConfigPath()
		}
	}
	return out
}

// writeRecord adds the use cases and the MCP entries of this run to the
// setup record. A use case that --without skips stays in the record.
func (s *installService) writeRecord(rep *installReport, storage cloud.KeyStorage) error {
	rec, err := setuprecord.Read(s.recordPath)
	if err != nil && !errors.Is(err, setuprecord.ErrNoRecord) {
		return err
	}
	if rec.MCPEntries == nil {
		rec.MCPEntries = map[string]string{}
	}
	for _, row := range rep.UseCases {
		if row.Outcome == outcomeDone {
			rec.UseCases = appendNew(rec.UseCases, row.ID)
		}
	}
	order := useCaseIDs()
	slices.SortStableFunc(rec.UseCases, func(a, b string) int {
		return slices.Index(order, a) - slices.Index(order, b)
	})
	for name, path := range mcpEntries(agent.FilterDetected(s.agents)) {
		rec.MCPEntries[name] = path
	}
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
			next = append(next, "Open a new terminal, so that PATH names the SafeDep tools")
		} else {
			next = append(next, "Open a new terminal, or run: exec $SHELL -l")
		}
	}
	for _, row := range rep.UseCases {
		if row.ID == useCaseMCP && row.Outcome == outcomeDone && len(row.Agents) > 0 {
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
