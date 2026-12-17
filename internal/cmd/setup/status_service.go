package setup

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/safedep/dry/cloud"

	"github.com/safedep/cli/internal/app"
	"github.com/safedep/dry/cloud/managed"
	"github.com/safedep/dry/toolcontract"

	"github.com/safedep/cli/internal/account"
	"github.com/safedep/cli/internal/agent"
	cliauth "github.com/safedep/cli/internal/auth"
	"github.com/safedep/cli/internal/config"
	"github.com/safedep/cli/internal/endpoint"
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
	issueMCPKeyStale       = "MCP_KEY_STALE"
)

//nolint:gosec // G101: issue codes that name the state of the API key, not credentials.
const (
	issueAPIKeyMissing       = "API_KEY_MISSING"
	issueAPIKeyExpiring      = "API_KEY_EXPIRING"
	issueAPIKeyExpired       = "API_KEY_EXPIRED"
	issueAPIKeyExpiryUnknown = "API_KEY_EXPIRY_UNKNOWN"
	issueAPIKeyUnreadable    = "API_KEY_UNREADABLE"
)

type statusService struct {
	insp       *toolstate.Inspector
	setup      *toolsetup.Service
	mode       func() (managed.Status, error)
	keyStorage func() (cloud.KeyStorage, error)
	// apiKey returns the API key of the profile from the keychain, or nil
	// when the keychain holds none. An empty profile is the active profile.
	apiKey     func(profile string) (*cloud.Credentials, error)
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
	Schema     string            `json:"schema"`
	Mode       string            `json:"mode"`
	Compliance string            `json:"compliance"`
	Config     statusConfig      `json:"config"`
	Suite      statusSuite       `json:"suite"`
	Cloud      statusCloud       `json:"cloud"`
	Endpoint   *endpointIdentity `json:"endpoint,omitempty"`
	UseCases   []statusUseCase   `json:"use_cases"`
	// CodeFolders are the folders whose repositories the daily audit scans.
	CodeFolders []string `json:"code_folders"`
	// home shows the code folders as ~/...
	home         string
	CLIUpdate    *toolupdate.State `json:"cli_update,omitempty"`
	Tools        []statusTool      `json:"tools"`
	ShadowCopies []string          `json:"shadow_copies"`
	Issues       []statusIssue     `json:"issues"`
}

// It reads the API key from the keychain and makes no network call.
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
		CodeFolders:  []string{},
		Tools:        []statusTool{},
		ShadowCopies: []string{},
		Issues:       []statusIssue{},
		home:         s.insp.Layout.Home,
	}
	if !setupRan {
		rep.Issues = append(rep.Issues, statusIssue{
			Code: issueSetupNotRun, Detail: "SafeDep is not set up for this user",
			Fix: repairCommand, compliance: complianceNotConfigured,
		})
	}
	var key *cliauth.APIKeyInput
	if st.Mode == managed.ModeUser && setupRan && rec.Cloud != "" {
		s.cloud(rep, rec)
		key = s.apiKeyState(rep, rec.Profile)
	}
	if err := s.endpointState(rep); err != nil {
		return nil, err
	}
	if err := s.useCases(ctx, rep, rec, key); err != nil {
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

const (
	repairCommand = "safedep setup install"
	loginCommand  = "safedep auth login"
	mcpCommand    = "safedep protect mcp install"
)

// apiKeyState reports the API key of the keychain that pmg, vet and the MCP
// entries send. They stop at its expiry, so an expired key breaks the setup.
// It reads the profile of the setup record, which the daily audit job and the
// MCP entries use, and not the profile of this command.
// It returns the key, or nil when there is none to compare the MCP entries
// with.
func (s *statusService) apiKeyState(rep *statusReport, profile string) *cliauth.APIKeyInput {
	add := func(code, compliance, detail, fix string) {
		rep.Issues = append(rep.Issues, statusIssue{Code: code, Detail: detail, Fix: fix, compliance: compliance})
	}
	login := app.CommandForProfile(loginCommand, profile)
	creds, err := s.apiKey(profile)
	if err != nil {
		add(issueAPIKeyUnreadable, "", "Can't read the API key from the keychain: "+err.Error(), "")
		return nil
	}
	var expiresAt time.Time
	if creds != nil {
		expiresAt, _ = creds.APIKeyExpiresAt()
	}
	day := expiresAt.UTC().Format(time.DateOnly)
	switch cliauth.APIKeyStateAt(creds != nil, expiresAt, time.Now()) {
	case cliauth.APIKeyMissing:
		add(issueAPIKeyMissing, complianceDegraded, "No API key is stored, so pmg and vet can't reach SafeDep Cloud", login)
		return nil
	case cliauth.APIKeyExpired:
		add(issueAPIKeyExpired, complianceNoncompliant,
			"Your API key expired on "+day+". pmg, vet and the MCP server can't reach SafeDep Cloud", login)
	case cliauth.APIKeyExpiring:
		add(issueAPIKeyExpiring, complianceDegraded, "Your API key expires on "+day, login)
	case cliauth.APIKeyExpiryUnknown:
		add(issueAPIKeyExpiryUnknown, "", "The expiry of your API key is not recorded, so status can't warn before it expires", login)
	}
	apiKey, err := creds.GetAPIKey()
	if err != nil {
		return nil
	}
	tenant, err := creds.GetTenantDomain()
	if err != nil {
		return nil
	}
	return &cliauth.APIKeyInput{APIKey: apiKey, Tenant: tenant}
}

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

func (s *statusService) useCases(ctx context.Context, rep *statusReport, rec setuprecord.Record, key *cliauth.APIKeyInput) error {
	if rec.InventoryProjects != nil {
		rep.CodeFolders = *rec.InventoryProjects
	}
	setup := s.setup.WithProfile(rec.Profile).WithCodeFolders(rep.CodeFolders)
	for _, uc := range append(toolsetup.UseCases(), toolsetup.UseCase{ID: toolcontract.UseCaseMCP}) {
		row := statusUseCase{ID: uc.ID, Tool: uc.Tool, State: stateOff}
		switch {
		case !slices.Contains(rec.UseCases, uc.ID):
		case uc.Tool == "":
			row.State, row.Issues = s.mcpState(rec, key)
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
				Detail: "the last setup install failed for this use case", Fix: repairCommand})
		}
		rep.UseCases = append(rep.UseCases, row)
	}
	return nil
}

// An entry holds a copy of the API key. An entry of the tenant of key that
// holds another key stops working when that key expires.
func (s *statusService) mcpState(rec setuprecord.Record, key *cliauth.APIKeyInput) (string, []toolsetup.Issue) {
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
		entry, err := inj.GlobalEntry()
		switch {
		case err != nil:
			issues = append(issues, toolsetup.Issue{Code: issueMCPEntryMissing, Detail: fmt.Sprintf("read %s: %v", rec.MCPEntries[name], err), Fix: repairCommand})
		case entry == nil:
			issues = append(issues, toolsetup.Issue{Code: issueMCPEntryMissing,
				Detail: fmt.Sprintf("%s has no SafeDep MCP server entry for %s", rec.MCPEntries[name], name), Fix: repairCommand})
		case key != nil && staleMCPKey(*entry, *key):
			issues = append(issues, toolsetup.Issue{Code: issueMCPKeyStale,
				Detail: fmt.Sprintf("The SafeDep MCP server entry in %s for %s has an older API key", rec.MCPEntries[name], name), Fix: app.CommandForProfile(mcpCommand, rec.Profile)})
		}
	}
	if len(issues) > 0 {
		return string(toolsetup.StateDegraded), issues
	}
	return string(toolsetup.StateReady), nil
}

func staleMCPKey(entry agent.MCPConfig, key cliauth.APIKeyInput) bool {
	apiKey, tenant, ok := endpoint.MCPAPIKey(entry)
	return ok && tenant == key.Tenant && apiKey != key.APIKey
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
			Detail: "No tool manifest is cached, so the latest versions are unknown",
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
			add(toolsetup.IssueToolTampered, complianceNoncompliant, t.Path+" was changed after install", repairCommand)
		}
	case toolstate.IntegrityMissing:
		if !useCaseReports(rep, t.Name, toolsetup.IssueToolMissing) {
			add(toolsetup.IssueToolMissing, complianceDegraded, "the installed copy is missing", repairCommand)
		}
	}
	switch toolrelease.VersionState(t.VersionState()) {
	case toolrelease.VersionRevoked:
		add(issueToolRevoked, complianceDegraded, "version "+t.Version+" was revoked", toolupdate.Command)
	case toolrelease.VersionBelowMin:
		add(issueBelowMinVersion, complianceDegraded, "version "+t.Version+" is no longer supported", toolupdate.Command)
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
