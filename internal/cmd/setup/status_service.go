package setup

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/safedep/dry/cloud"
	"github.com/safedep/dry/cloud/managed"

	"github.com/safedep/cli/internal/account"
	"github.com/safedep/cli/internal/agent"
	"github.com/safedep/cli/internal/config"
	"github.com/safedep/cli/internal/setuprecord"
	"github.com/safedep/cli/internal/toolrelease"
	"github.com/safedep/cli/internal/toolsetup"
	"github.com/safedep/cli/internal/toolstate"
	"github.com/safedep/cli/internal/toolupdate"
)

const statusSchema = "safedep.endpoint.status.v1"

const (
	complianceCompliant     = "compliant"
	complianceDegraded      = "degraded"
	complianceNoncompliant  = "noncompliant"
	complianceNotConfigured = "not_configured"
)

var complianceExit = map[string]int{
	complianceCompliant:     0,
	complianceDegraded:      10,
	complianceNoncompliant:  1,
	complianceNotConfigured: 1,
}

const (
	stateOff = "off"

	cloudOff = "off"

	issueSetupNotRun       = "SETUP_NOT_RUN"
	issueSetupFailed       = "SETUP_FAILED"
	issueShadowCopy        = "SHADOW_COPY"
	issueToolRevoked       = "TOOL_REVOKED"
	issueBelowMinVersion   = "BELOW_MIN_VERSION"
	issueMCPEntryMissing   = "MCP_ENTRY_MISSING"
	issueLinkDirNotOnPath  = "LINK_DIR_NOT_ON_PATH"
	issueManifestNotCached = "MANIFEST_NOT_CACHED"
)

type statusService struct {
	insp       *toolstate.Inspector
	setup      *toolsetup.Service
	mode       func() (managed.Status, error)
	keyStorage func() (cloud.KeyStorage, error)
	endpoint   endpointResolver
	agents     []agent.Agent
	recordPath string
}

type statusIssue struct {
	Code    string `json:"code"`
	Tool    string `json:"tool,omitempty"`
	Feature string `json:"feature,omitempty"`
	Detail  string `json:"detail"`
	Fix     string `json:"fix,omitempty"`

	compliance string
}

type statusUseCase struct {
	ID     string            `json:"id"`
	Tool   string            `json:"tool,omitempty"`
	State  string            `json:"state"`
	Issues []toolsetup.Issue `json:"issues,omitempty"`
}

type statusTool struct {
	Name      string            `json:"name"`
	Version   string            `json:"version,omitempty"`
	Owner     string            `json:"owner"`
	Integrity string            `json:"integrity,omitempty"`
	Path      string            `json:"path,omitempty"`
	Update    *toolupdate.State `json:"update,omitempty"`
}

type statusConfig struct {
	Source string `json:"source,omitempty"`
	Tenant string `json:"tenant,omitempty"`
}

type statusSuite struct {
	Installed string `json:"installed"`
}

type statusCloud struct {
	State      string `json:"state"`
	KeyStorage string `json:"key_storage"`
}

type statusReport struct {
	Schema       string            `json:"schema"`
	Mode         string            `json:"mode"`
	Compliance   string            `json:"compliance"`
	Config       statusConfig      `json:"config"`
	Suite        statusSuite       `json:"suite"`
	Cloud        statusCloud       `json:"cloud"`
	Endpoint     *endpointIdentity `json:"endpoint,omitempty"`
	UseCases     []statusUseCase   `json:"use_cases"`
	CLIUpdate    *toolupdate.State `json:"cli_update,omitempty"`
	Tools        []statusTool      `json:"tools"`
	ShadowCopies []string          `json:"shadow_copies"`
	Issues       []statusIssue     `json:"issues"`
}

// No credential store and no network call, so any account can run it.
func (s *statusService) run(ctx context.Context) (*statusReport, error) {
	st, err := s.mode()
	if err != nil {
		return nil, err
	}
	storage, err := s.keyStorage()
	if err != nil {
		return nil, err
	}
	rec, err := setuprecord.Read(s.recordPath)
	setupRan := err == nil
	if err != nil && !errors.Is(err, setuprecord.ErrNoRecord) {
		return nil, err
	}

	rep := &statusReport{
		Schema:       statusSchema,
		Mode:         string(st.Mode),
		Config:       statusConfig{Source: st.Source, Tenant: st.Tenant},
		Cloud:        statusCloud{State: cloudOff, KeyStorage: string(storage)},
		UseCases:     []statusUseCase{},
		Tools:        []statusTool{},
		ShadowCopies: []string{},
		Issues:       []statusIssue{},
	}
	if !setupRan {
		rep.Issues = append(rep.Issues, statusIssue{
			Code: issueSetupNotRun, Detail: "SafeDep is not set up for this user",
			Fix: repairCommand, compliance: complianceNotConfigured,
		})
	}
	if st.Mode == managed.ModeUser && setupRan && rec.Cloud != "" {
		s.cloud(rep, rec)
	}
	if err := s.endpointState(rep); err != nil {
		return nil, err
	}
	if err := s.useCases(ctx, rep, rec); err != nil {
		return nil, err
	}
	if err := s.tools(ctx, rep); err != nil {
		return nil, err
	}
	if setupRan {
		s.linkDir(rep)
	}
	rep.Compliance = compliance(rep)
	return rep, nil
}

const repairCommand = "safedep setup install"

// pmg and vet cannot sync, and the MCP entries cannot name the endpoint, when
// the endpoint does not resolve. The setup is then degraded.
func (s *statusService) endpointState(rep *statusReport) error {
	id, err := s.endpoint.resolve("")
	var refusal *account.Refusal
	if errors.As(err, &refusal) {
		rep.Issues = append(rep.Issues, statusIssue{Code: refusal.Issue, Detail: refusal.Message,
			Fix: repairCommand + " --endpoint-id <name>", compliance: complianceDegraded})
		return nil
	}
	if err != nil {
		return err
	}
	rep.Endpoint = &id
	return nil
}

func (s *statusService) cloud(rep *statusReport, rec setuprecord.Record) {
	rep.Cloud.State = rec.Cloud
	for _, f := range rec.MissingFeatures {
		issue := account.PlanFeatureIssue(f)
		rep.Issues = append(rep.Issues, statusIssue{Code: issue.Code, Feature: issue.Feature, Detail: issue.Message, Fix: issue.Fix})
	}
}

func (s *statusService) useCases(ctx context.Context, rep *statusReport, rec setuprecord.Record) error {
	setup := s.setup.WithProfile(rec.Profile)
	for _, uc := range append(toolsetup.UseCases(), toolsetup.UseCase{ID: useCaseMCP}) {
		row := statusUseCase{ID: uc.ID, Tool: uc.Tool, State: stateOff}
		switch {
		case !slices.Contains(rec.UseCases, uc.ID):
		case uc.Tool == "":
			row.State, row.Issues = s.mcpState(rec)
		default:
			got, err := setup.Status(ctx, uc.Tool)
			if err != nil {
				return err
			}
			row.State, row.Issues = string(got.State), got.Issues
		}
		if slices.Contains(rec.UseCases, uc.ID) && slices.Contains(rec.FailedUseCases, uc.ID) {
			row.State = string(toolsetup.StateBroken)
			row.Issues = append(row.Issues, toolsetup.Issue{Code: issueSetupFailed,
				Detail: "the last setup install of this use case failed", Fix: repairCommand})
		}
		rep.UseCases = append(rep.UseCases, row)
	}
	return nil
}

func (s *statusService) mcpState(rec setuprecord.Record) (string, []toolsetup.Issue) {
	var issues []toolsetup.Issue
	names := make([]string, 0, len(rec.MCPEntries))
	for name := range rec.MCPEntries {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		i := slices.IndexFunc(s.agents, func(a agent.Agent) bool { return a.Name() == name })
		if i < 0 {
			continue
		}
		inj, ok := s.agents[i].AsGlobalInjector()
		if !ok {
			continue
		}
		configured, err := inj.GlobalConfigured()
		switch {
		case err != nil:
			issues = append(issues, toolsetup.Issue{Code: issueMCPEntryMissing, Detail: fmt.Sprintf("read %s: %v", rec.MCPEntries[name], err), Fix: repairCommand})
		case !configured:
			issues = append(issues, toolsetup.Issue{Code: issueMCPEntryMissing,
				Detail: fmt.Sprintf("%s has no SafeDep MCP server entry for %s", rec.MCPEntries[name], name), Fix: repairCommand})
		}
	}
	if len(issues) > 0 {
		return string(toolsetup.StateDegraded), issues
	}
	return string(toolsetup.StateReady), nil
}

func (s *statusService) tools(ctx context.Context, rep *statusReport) error {
	m, err := s.insp.Manifest(ctx)
	if err != nil {
		return err
	}
	tools, err := s.insp.Tools(m)
	if err != nil {
		return err
	}
	if rep.Suite.Installed, err = toolstate.BaseSuite(tools); err != nil {
		return err
	}
	updates := toolupdate.Updates{}
	if m == nil {
		rep.Issues = append(rep.Issues, statusIssue{Code: issueManifestNotCached,
			Detail: "No verified tool manifest is in the cache, so the latest versions are not known",
			Fix:    "safedep tool manifest sync"})
	} else {
		if updates, err = toolupdate.Find(*m, s.insp.Store); err != nil {
			return err
		}
		rep.CLIUpdate = updates.CLIState(*m)
	}
	for _, t := range tools {
		row := statusTool{Name: t.Name, Version: t.Version, Owner: t.Owner, Integrity: t.Integrity, Path: t.Path}
		if m != nil {
			row.Update = updates.ToolState(*m, t.Name)
		}
		rep.Tools = append(rep.Tools, row)
		s.toolIssues(rep, t)
	}
	return nil
}

func (s *statusService) toolIssues(rep *statusReport, t toolstate.Tool) {
	add := func(code, compliance, detail, fix string) {
		rep.Issues = append(rep.Issues, statusIssue{Code: code, Tool: t.Name, Detail: detail, Fix: fix, compliance: compliance})
	}
	for _, c := range t.Copies {
		if c.Shadow {
			rep.ShadowCopies = append(rep.ShadowCopies, fmt.Sprintf("%s (%s)", c.Path, c.Owner))
			add(issueShadowCopy, complianceDegraded, c.Path+" comes first on PATH", strings.Join(c.Steps, ", then "))
		}
	}
	switch t.Integrity {
	case toolstate.IntegrityTampered:
		if !useCaseReports(rep, t.Name, toolsetup.IssueToolTampered) {
			add(toolsetup.IssueToolTampered, complianceNoncompliant, t.Path+" is not the file that the CLI installed", repairCommand)
		}
	case toolstate.IntegrityMissing:
		if !useCaseReports(rep, t.Name, toolsetup.IssueToolMissing) {
			add(toolsetup.IssueToolMissing, complianceDegraded, "the copy that the CLI installed is gone", repairCommand)
		}
	}
	switch toolrelease.VersionState(t.VersionState()) {
	case toolrelease.VersionRevoked:
		add(issueToolRevoked, complianceDegraded, "the tool manifest revokes version "+t.Version, toolupdate.Command)
	case toolrelease.VersionBelowMin:
		add(issueBelowMinVersion, complianceDegraded, "version "+t.Version+" is below the minimum version of the tool manifest", toolupdate.Command)
	}
}

func useCaseReports(rep *statusReport, tool, code string) bool {
	for _, uc := range rep.UseCases {
		if uc.Tool == tool && slices.ContainsFunc(uc.Issues, func(i toolsetup.Issue) bool { return i.Code == code }) {
			return true
		}
	}
	return false
}

// The warning is about the current shell only, so it does not change compliance.
func (s *statusService) linkDir(rep *statusReport) {
	links := s.insp.Layout.Links
	sep, same := ":", func(a string) bool { return filepath.Clean(a) == filepath.Clean(links) }
	fix := "exec $SHELL -l"
	if s.insp.Layout.GOOS == "windows" {
		sep, fix = ";", "Open a new terminal"
		same = func(a string) bool {
			return strings.EqualFold(strings.TrimRight(a, `\/`), strings.TrimRight(links, `\/`))
		}
	}
	if slices.ContainsFunc(strings.Split(config.EnvVar("PATH"), sep), same) {
		return
	}
	rep.Issues = append(rep.Issues, statusIssue{Code: issueLinkDirNotOnPath,
		Detail: links + " is not on PATH in this shell", Fix: fix})
}

// A missing tool alone is degraded, because a setup install puts it back.
func compliance(rep *statusReport) string {
	results := []string{complianceCompliant}
	for _, uc := range rep.UseCases {
		switch uc.State {
		case string(toolsetup.StateDegraded):
			results = append(results, complianceDegraded)
		case string(toolsetup.StateBroken):
			if onlyToolMissing(uc.Issues) {
				results = append(results, complianceDegraded)
			} else {
				results = append(results, complianceNoncompliant)
			}
		}
	}
	for _, i := range rep.Issues {
		if i.compliance != "" {
			results = append(results, i.compliance)
		}
	}
	order := []string{complianceCompliant, complianceDegraded, complianceNoncompliant, complianceNotConfigured}
	return slices.MaxFunc(results, func(a, b string) int { return slices.Index(order, a) - slices.Index(order, b) })
}

func onlyToolMissing(issues []toolsetup.Issue) bool {
	return len(issues) > 0 && !slices.ContainsFunc(issues, func(i toolsetup.Issue) bool { return i.Code != toolsetup.IssueToolMissing })
}
