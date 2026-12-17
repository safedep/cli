package setup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/safedep/dry/cloud"
	"github.com/safedep/dry/cloud/endpointsync"
	"github.com/safedep/dry/cloud/managed"
	"github.com/safedep/dry/release/schema"
	"github.com/safedep/dry/tui/output"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/safedep/cli/internal/account"
	"github.com/safedep/cli/internal/agent"
	"github.com/safedep/cli/internal/app"
	cliauth "github.com/safedep/cli/internal/auth"
	"github.com/safedep/cli/internal/config"
	"github.com/safedep/cli/internal/orchestrator"
	"github.com/safedep/cli/internal/schedule"
	"github.com/safedep/cli/internal/setuprecord"
	"github.com/safedep/cli/internal/testutil/pkghost"
	"github.com/safedep/cli/internal/toolcache"
	"github.com/safedep/cli/internal/toolrelease"
	"github.com/safedep/cli/internal/toolsetup"
	"github.com/safedep/cli/internal/toolstate"
	"github.com/safedep/cli/internal/toolupdate"
	clitui "github.com/safedep/cli/internal/tui"
	"github.com/safedep/cli/internal/version"
)

// statusRunner refuses each command. A tool command can read the keychain or
// call SafeDep Cloud, and setup status must do neither.
type statusRunner struct{}

func (statusRunner) Run(context.Context, orchestrator.Command) (orchestrator.Result, error) {
	return orchestrator.Result{}, errors.New("setup status must run no tool command")
}

// statusJobs is the OS scheduler. It holds the daily audit job when
// installed is true. That job audits with the profile of allUseCases.
type statusJobs struct {
	installed bool
	// command is the job command after vet. nil is the job with no code
	// folders.
	command []string
}

func (j statusJobs) Install(context.Context, schedule.Job) (schedule.State, error) {
	return schedule.State{}, errors.New("setup status must not install a job")
}

func (j statusJobs) Check(_ context.Context, job schedule.Job) (schedule.State, error) {
	want := j.command
	if want == nil {
		want = []string{"endpoint", "audit", "--profile", "work"}
	}
	installed := j.installed && slices.Equal(job.Command[1:], want)
	return schedule.State{Scheduler: "systemd", Installed: installed, Enabled: installed}, nil
}

func (j statusJobs) Remove(context.Context, string) (schedule.State, error) {
	return schedule.State{}, errors.New("setup status must not remove a job")
}

func (j statusJobs) Start(context.Context, string) (string, error) {
	return "", errors.New("setup status must not start a job")
}

type statusHarness struct {
	svc      *statusService
	host     *pkghost.Host
	home     string
	bin      string
	keychain cloud.CredentialStore
}

func binFile(tool string) string {
	if runtime.GOOS == "windows" {
		return tool + ".exe"
	}
	return tool
}

// newStatusHarness points the user folders at a temporary home with the user
// link folder and bin on PATH. It caches a signed manifest with pmg 0.38.0
// (0.36.0 revoked), vet 2.1.0 and the CLI 1.0.0, and writes the user cloud
// file of acme with key storage. The keychain holds the API key sk-1 of acme,
// which expires in 60 days.
func newStatusHarness(t *testing.T, jobs toolsetup.JobScheduler, storage cloud.KeyStorage) *statusHarness {
	t.Helper()
	output.SetWriters(io.Discard, io.Discard)
	t.Cleanup(func() { output.SetWriters(os.Stdout, os.Stderr) })
	home, bin := t.TempDir(), t.TempDir()
	for _, k := range []string{"XDG_CACHE_HOME", "XDG_DATA_HOME", "SAFEDEP_DATA_DIR", "ZDOTDIR"} {
		t.Setenv(k, "")
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("LOCALAPPDATA", filepath.Join(home, "AppData", "Local"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv(endpointsync.EndpointIDEnvVar, "")
	t.Setenv("PATH", bin)
	layout, err := toolcache.UserLayout()
	require.NoError(t, err)
	t.Setenv("PATH", layout.Links+string(os.PathListSeparator)+bin)
	require.NoError(t, cloud.WriteUserCloudFile(acme, storage))

	insp, err := toolstate.NewInspector()
	require.NoError(t, err)
	h := pkghost.New(t)
	art := map[string]schema.ManifestArtifact{
		"linux/amd64": h.Release("pmg", "0.38.0", "linux/amd64", pkghost.PMG("0.38.0"), map[string]string{"pmg": "pmg"}),
	}
	m := h.Manifest(9, map[string]schema.ManifestTool{
		"pmg":     pkghost.Tool("0.38.0", "0.36.0", art, h.Older("pmg", "0.36.0", art)),
		"vet":     pkghost.Tool("2.1.0", "2.1.0", art),
		"safedep": pkghost.Tool("1.0.0", "1.0.0", art),
	})
	m.Revoked = map[string][]string{"pmg": {"0.36.0"}}
	h.Publish(m)
	_, err = toolrelease.NewClient(h.URL(), toolrelease.NewHTTPFetcher(h.Client()), h.Verifier(), insp.Dirs).
		SyncManifest(context.Background())
	require.NoError(t, err)

	cloudFile, err := cloud.UserCloudFilePath()
	require.NoError(t, err)
	keychain := []cloud.KeychainOption{
		cloud.WithAppName("safedep-cli-test-" + t.Name()),
		cloud.WithInsecureFileFallbackPath(filepath.Join(t.TempDir(), "creds.json")),
	}
	// The key is in the profile of the setup record, not in the active
	// profile, so status must read the profile of the record.
	store, err := cloud.NewKeychainCredentialStore(append(keychain, cloud.WithProfile(allUseCases().Profile))...)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	require.NoError(t, store.SaveAPIKeyCredentialWithMetadata("sk-1", acme,
		cloud.APIKeyMetadata{ExpiresAt: time.Now().Add(60 * 24 * time.Hour)}))
	return &statusHarness{
		svc: &statusService{
			insp:  insp,
			setup: toolsetup.New(insp.Store, insp.Layout, statusRunner{}, jobs),
			mode: func() (managed.Status, error) {
				return managed.Status{Mode: managed.ModeUser, Source: cloudFile, Tenant: acme}, nil
			},
			keyStorage: cloud.ReadKeyStorage,
			apiKey: func(profile string) (*cloud.Credentials, error) {
				return cliauth.StoredAPIKey(append(keychain, cloud.WithProfile(profile)))
			},
			endpoint:   endpointResolver{identity: fakeIdentity},
			agents:     agent.NewRegistry(),
			recordPath: setuprecord.Path(insp.Layout),
		},
		host: h, home: home, bin: bin, keychain: store,
	}
}

// install places tool at version in the user tool cache with a link, as
// setup install does, and records the suite.
func (h *statusHarness) install(t *testing.T, tool, version string) {
	t.Helper()
	src := filepath.Join(t.TempDir(), binFile(tool))
	require.NoError(t, os.WriteFile(src, []byte("#!/bin/sh\n"), 0o600))
	_, err := h.svc.insp.Store.Install(toolcache.Release{
		Tool: tool, Version: version, Files: []toolcache.File{{Name: binFile(tool), Source: src, Link: true}},
	})
	require.NoError(t, err)
	require.NoError(t, h.svc.insp.Store.RecordSuite(tool, version, "26.12.1"))
}

// setUp writes what a complete setup install leaves: pmg with its setup
// actions, vet, the MCP entry of Claude Code and a setup record.
func (h *statusHarness) setUp(t *testing.T, pmgVersion string, rec setuprecord.Record) {
	t.Helper()
	h.install(t, "pmg", pmgVersion)
	for _, args := range [][]string{{"config", "set", "cloud.enabled", "true"}, {"setup", "install"}} {
		require.NoError(t, h.svc.insp.Store.RecordSetup("pmg", args))
	}
	h.install(t, "vet", "2.1.0")
	claudeJSON := filepath.Join(h.home, ".claude.json")
	require.NoError(t, os.Mkdir(filepath.Join(h.home, ".claude"), 0o700))
	require.NoError(t, os.WriteFile(claudeJSON, []byte(`{"mcpServers":{"safedep":{"url":"https://mcp.example.test/v1"}}}`), 0o600))
	rec.MCPEntries = map[string]string{"claude-code": claudeJSON}
	require.NoError(t, setuprecord.Write(h.svc.recordPath, rec))
}

func allUseCases() setuprecord.Record {
	return setuprecord.Record{UseCases: []string{"packages", "inventory", "mcp"}, Cloud: account.CloudLinked, KeyStorage: "keychain", Profile: "work"}
}

func exitCodeOf(t *testing.T, err error) int {
	t.Helper()
	if err == nil {
		return 0
	}
	var r interface {
		ExitCode() int
		Refusal()
	}
	require.ErrorAs(t, err, &r)
	return r.ExitCode()
}

func issueCodes(issues []statusIssue) []string {
	out := []string{}
	for _, i := range issues {
		out = append(out, i.Code)
	}
	return out
}

// A person who has not run setup learns the command that sets SafeDep up,
// and a script sees a failure exit and not a compliant machine.
func TestSetupStatusBeforeSetupSaysHowToSetUp(t *testing.T) {
	newStatusHarness(t, statusJobs{}, cloud.KeyStorageKeychain)
	require.NoError(t, os.Remove(mustCloudFile(t)))
	var stdout bytes.Buffer
	output.SetWriters(&stdout, io.Discard)
	a := app.New(&config.Config{})
	t.Cleanup(a.Close)
	a.Output = clitui.NewPrinter(clitui.ModeJSON)
	cmd := statusCmd(a)
	cmd.SetArgs(nil)
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)

	err := cmd.ExecuteContext(context.Background())

	assert.Equal(t, 1, exitCodeOf(t, err))
	var rep statusReport
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &rep))
	assert.Equal(t, "unconfigured", rep.Mode)
	assert.Equal(t, "not_configured", rep.Compliance)
	assert.Equal(t, "off", rep.Cloud.State)
	require.Len(t, rep.Issues, 1)
	assert.Equal(t, statusIssue{Code: "SETUP_NOT_RUN", Detail: "SafeDep is not set up for this user", Fix: "safedep setup install"}, rep.Issues[0])
	for _, uc := range rep.UseCases {
		assert.Equal(t, "off", uc.State, uc.ID)
	}
}

func mustCloudFile(t *testing.T) string {
	t.Helper()
	p, err := cloud.UserCloudFilePath()
	require.NoError(t, err)
	return p
}

// A script reads exit code 0 only when every use case is ready, and the
// check runs offline: it makes no request to the package host and runs no
// tool command. The daily job audits with the profile of the setup record.
func TestSetupStatusOfAReadySetupIsCompliantAndOffline(t *testing.T) {
	h := newStatusHarness(t, statusJobs{installed: true}, cloud.KeyStorageKeychain)
	h.setUp(t, "0.38.0", allUseCases())
	require.NoError(t, cloud.WriteUserCloudEndpointID("box-1"))
	requests := h.host.Requests()

	rep, err := h.svc.run(context.Background())

	require.NoError(t, err)
	assert.NoError(t, rep.exitError())
	assert.Equal(t, requests, h.host.Requests(), "setup status makes no network call")
	assert.Equal(t, "safedep.endpoint.status.v1", rep.Schema)
	assert.Equal(t, "user", rep.Mode)
	assert.Equal(t, statusConfig{Source: mustCloudFile(t), Tenant: acme}, rep.Config)
	assert.Equal(t, "compliant", rep.Compliance)
	assert.Equal(t, statusSuite{Installed: "26.12.1"}, rep.Suite)
	assert.Equal(t, statusCloud{State: "linked", KeyStorage: "keychain"}, rep.Cloud)
	assert.Equal(t, &endpointIdentity{ID: "box-1", Source: "user-cloud-file"}, rep.Endpoint)
	assert.Equal(t, []statusUseCase{
		{ID: "packages", Tool: "pmg", State: "ready"},
		{ID: "inventory", Tool: "vet", State: "ready"},
		{ID: "mcp", State: "ready"},
	}, rep.UseCases)
	links := h.svc.insp.Layout.Links
	assert.Equal(t, []statusTool{
		{Name: "pmg", Version: "0.38.0", Owner: "safedep", Integrity: "verified", Path: filepath.Join(links, binFile("pmg")),
			Update: &toolupdate.State{Latest: "0.38.0"}},
		{Name: "safedep", Update: &toolupdate.State{Latest: "1.0.0"}},
		{Name: "vet", Version: "2.1.0", Owner: "safedep", Integrity: "verified", Path: filepath.Join(links, binFile("vet")),
			Update: &toolupdate.State{Latest: "2.1.0"}},
	}, rep.Tools)
	assert.Empty(t, rep.ShadowCopies)
	assert.Empty(t, rep.Issues)
}

// The daily job scans the code folders of the setup record, so status checks
// the job with them and shows them.
func TestSetupStatusChecksTheJobWithTheCodeFoldersOfTheRecord(t *testing.T) {
	jobs := statusJobs{installed: true}
	h := newStatusHarness(t, &jobs, cloud.KeyStorageKeychain)
	code := filepath.Join(h.home, "code")
	require.NoError(t, os.Mkdir(code, 0o700))
	jobs.command = []string{"endpoint", "audit", "--profile", "work", "--preset", "inventory", "--projects", code}
	rec := allUseCases()
	rec.InventoryProjects = &[]string{code}
	h.setUp(t, "0.38.0", rec)

	rep, err := h.svc.run(context.Background())

	require.NoError(t, err)
	assert.Equal(t, []string{code}, rep.CodeFolders)
	assert.Equal(t, statusUseCase{ID: "inventory", Tool: "vet", State: "ready"}, rep.UseCases[1])
	assert.Contains(t, rep.RenderTable(), filepath.Join("~", "code"))
	assert.Contains(t, rep.RenderPlain(), "code_folder\t"+code)
}

// A degraded machine still protects, so a script must tell it from a failed
// one: exit code 10, with the issue and its fix.
func TestSetupStatusReportsADegradedSetupWithExitCode10(t *testing.T) {
	tests := []struct {
		name         string
		pmg          string
		jobInstalled bool
		noMachineID  bool
		wantUseCase  statusUseCase
		wantIssues   []string
	}{
		{
			name: "the daily job is gone", pmg: "0.38.0",
			wantUseCase: statusUseCase{ID: "inventory", Tool: "vet", State: "degraded", Issues: []toolsetup.Issue{{
				Code: "PER_USER_JOB_MISSING", Detail: "the daily audit job is missing from systemd", Fix: "safedep setup install --profile work",
			}}},
			wantIssues: []string{},
		},
		{
			name: "the manifest revokes the pmg version", pmg: "0.36.0", jobInstalled: true,
			wantUseCase: statusUseCase{ID: "inventory", Tool: "vet", State: "ready"},
			wantIssues:  []string{"TOOL_REVOKED"},
		},
		{
			// pmg and vet cannot sync with no endpoint.
			name: "a machine with no machine ID and no endpoint ID", pmg: "0.38.0", jobInstalled: true, noMachineID: true,
			wantUseCase: statusUseCase{ID: "inventory", Tool: "vet", State: "ready"},
			wantIssues:  []string{"ENDPOINT_ID_REQUIRED"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newStatusHarness(t, statusJobs{installed: tc.jobInstalled}, cloud.KeyStorageKeychain)
			h.setUp(t, tc.pmg, allUseCases())
			if tc.noMachineID {
				h.svc.endpoint.identity = func(string) endpointsync.EndpointIdentityResolver {
					return fakeResolver{err: endpointsync.ErrNoMachineID}
				}
			}

			rep, err := h.svc.run(context.Background())

			require.NoError(t, err)
			assert.Equal(t, "degraded", rep.Compliance)
			assert.Equal(t, 10, exitCodeOf(t, rep.exitError()))
			assert.Equal(t, tc.wantUseCase, rep.UseCases[1])
			assert.Equal(t, tc.wantIssues, issueCodes(rep.Issues))
		})
	}
}

// pmg, vet and the MCP entries send the API key of the keychain and stop at
// its expiry. Status warns before that, fails the machine once it expired,
// and names the command that replaces the key. It never calls SafeDep Cloud.
func TestSetupStatusReportsTheStateOfTheAPIKey(t *testing.T) {
	now := time.Now()
	expiring, expired := now.Add(5*24*time.Hour), now.Add(-24*time.Hour)
	tests := []struct {
		name string
		// key is the API key of the keychain. nil keeps the key of the
		// harness, sk-1, which expires in 60 days.
		key            func(store cloud.CredentialStore) error
		apiKeyErr      error
		noKey          bool
		mcpEntry       string
		wantCompliance string
		wantExit       int
		wantIssues     []statusIssue
		wantMCP        statusUseCase
	}{
		{
			name: "a key that expires within 14 days",
			key: func(store cloud.CredentialStore) error {
				return store.SaveAPIKeyCredentialWithMetadata("sk-1", acme, cloud.APIKeyMetadata{ExpiresAt: expiring})
			},
			wantCompliance: "degraded", wantExit: 10,
			wantIssues: []statusIssue{{Code: "API_KEY_EXPIRING",
				Detail: "Your API key expires on " + expiring.UTC().Format(time.DateOnly), Fix: "safedep auth login --profile work", compliance: "degraded"}},
		},
		{
			name: "an expired key",
			key: func(store cloud.CredentialStore) error {
				return store.SaveAPIKeyCredentialWithMetadata("sk-1", acme, cloud.APIKeyMetadata{ExpiresAt: expired})
			},
			wantCompliance: "noncompliant", wantExit: 1,
			wantIssues: []statusIssue{{Code: "API_KEY_EXPIRED",
				Detail: "Your API key expired on " + expired.UTC().Format(time.DateOnly) +
					". pmg, vet and the MCP server can't reach SafeDep Cloud", Fix: "safedep auth login --profile work", compliance: "noncompliant"}},
		},
		{
			// A key that a person pasted has no recorded expiry. It is not
			// known to be bad, so it does not fail the machine.
			name:           "a key with no recorded expiry",
			key:            func(store cloud.CredentialStore) error { return store.SaveAPIKeyCredential("sk-1", acme) },
			wantCompliance: "compliant",
			wantIssues: []statusIssue{{Code: "API_KEY_EXPIRY_UNKNOWN",
				Detail: "The expiry of your API key is not recorded, so status can't warn before it expires", Fix: "safedep auth login --profile work"}},
		},
		{
			name:           "no key",
			noKey:          true,
			wantCompliance: "degraded", wantExit: 10,
			wantIssues: []statusIssue{{Code: "API_KEY_MISSING",
				Detail: "No API key is stored, so pmg and vet can't reach SafeDep Cloud", Fix: "safedep auth login --profile work", compliance: "degraded"}},
		},
		{
			name:           "a keychain that cannot be read",
			apiKeyErr:      errors.New("keychain is locked"),
			wantCompliance: "compliant",
			wantIssues: []statusIssue{{Code: "API_KEY_UNREADABLE",
				Detail: "Can't read the API key from the keychain: keychain is locked"}},
		},
		{
			name:           "an MCP entry with an older key of the tenant",
			mcpEntry:       `{"url":"https://mcp.example.test/v1","headers":{"Authorization":"Bearer sk-0","X-Tenant-ID":"` + acme + `"}}`,
			wantCompliance: "degraded", wantExit: 10,
			wantIssues: []statusIssue{},
			wantMCP: statusUseCase{ID: "mcp", State: "degraded", Issues: []toolsetup.Issue{{Code: "MCP_KEY_STALE",
				Detail: "The SafeDep MCP server entry in CLAUDE_JSON for claude-code has an older API key",
				Fix:    "safedep protect mcp install --profile work"}}},
		},
		{
			// The entry belongs to another profile, so it is not stale.
			name:           "an MCP entry of another tenant",
			mcpEntry:       `{"url":"https://mcp.example.test/v1","headers":{"Authorization":"Bearer sk-0","X-Tenant-ID":"beta.safedep.io"}}`,
			wantCompliance: "compliant",
			wantIssues:     []statusIssue{},
		},
		{
			name:           "an MCP entry with the key of the keychain",
			mcpEntry:       `{"url":"https://mcp.example.test/v1","headers":{"Authorization":"Bearer sk-1","X-Tenant-ID":"` + acme + `"}}`,
			wantCompliance: "compliant",
			wantIssues:     []statusIssue{},
		},
		{
			// A person keeps the key out of the file with a variable. Its
			// value is not known, and the fix would write the key in.
			name:           "an MCP entry with a variable reference",
			mcpEntry:       `{"url":"https://mcp.example.test/v1","headers":{"Authorization":"Bearer ${env:SAFEDEP_API_KEY}","X-Tenant-ID":"` + acme + `"}}`,
			wantCompliance: "compliant",
			wantIssues:     []statusIssue{},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newStatusHarness(t, statusJobs{installed: true}, cloud.KeyStorageKeychain)
			h.setUp(t, "0.38.0", allUseCases())
			claudeJSON := filepath.Join(h.home, ".claude.json")
			if tc.mcpEntry != "" {
				require.NoError(t, os.WriteFile(claudeJSON, []byte(`{"mcpServers":{"safedep":`+tc.mcpEntry+`}}`), 0o600))
			}
			if tc.key != nil {
				require.NoError(t, tc.key(h.keychain))
			}
			if tc.noKey || tc.apiKeyErr != nil {
				h.svc.apiKey = func(string) (*cloud.Credentials, error) { return nil, tc.apiKeyErr }
			}
			requests := h.host.Requests()

			rep, err := h.svc.run(context.Background())

			require.NoError(t, err)
			assert.Equal(t, requests, h.host.Requests(), "setup status makes no network call")
			assert.Equal(t, tc.wantCompliance, rep.Compliance)
			assert.Equal(t, tc.wantExit, exitCodeOf(t, rep.exitError()))
			assert.Equal(t, tc.wantIssues, rep.Issues)
			wantMCP := tc.wantMCP
			if wantMCP.ID == "" {
				wantMCP = statusUseCase{ID: "mcp", State: "ready"}
			}
			for i := range wantMCP.Issues {
				wantMCP.Issues[i].Detail = strings.ReplaceAll(wantMCP.Issues[i].Detail, "CLAUDE_JSON", claudeJSON)
			}
			assert.Equal(t, wantMCP, rep.UseCases[2])
		})
	}
}

// A tenant whose trial ended keeps the baseline protection. Status names the
// missing feature and the upgrade command, and does not fail the machine.
func TestSetupStatusShowsAPlanWithoutTheCloudFeatureAsCompliant(t *testing.T) {
	h := newStatusHarness(t, statusJobs{installed: true}, cloud.KeyStorageFile)
	rec := allUseCases()
	rec.Cloud, rec.MissingFeatures, rec.KeyStorage = account.CloudNotInPlan, []string{"policy-management"}, "file"
	h.setUp(t, "0.38.0", rec)

	rep, err := h.svc.run(context.Background())

	require.NoError(t, err)
	assert.Equal(t, "compliant", rep.Compliance)
	assert.NoError(t, rep.exitError())
	assert.Equal(t, statusCloud{State: "not-in-plan", KeyStorage: "file"}, rep.Cloud)
	assert.Equal(t, []statusIssue{{
		Code: "PLAN_FEATURE_MISSING", Feature: "policy-management",
		Detail: "Your plan doesn't include policy-management. The tools still provide baseline protection",
		Fix:    "safedep subscription create",
	}}, rep.Issues)
	assert.Contains(t, rep.RenderTable(), "not in plan")
}

// A pmg that a person installed by hand is not the CLI's to update or
// remove, so status names its real owner.
func TestSetupStatusShowsTheOwnerOfAToolThatTheCLIDidNotInstall(t *testing.T) {
	h := newStatusHarness(t, statusJobs{installed: true}, cloud.KeyStorageKeychain)
	h.install(t, "vet", "2.1.0")
	require.NoError(t, setuprecord.Write(h.svc.recordPath, setuprecord.Record{
		UseCases: []string{"inventory"}, Cloud: account.CloudLinked, KeyStorage: "keychain", Profile: "work",
	}))
	byHand := filepath.Join(h.bin, binFile("pmg"))
	require.NoError(t, os.WriteFile(byHand, []byte("#!/bin/sh\n"), 0o600))
	require.NoError(t, os.Chmod(byHand, 0o700)) //nolint:gosec // a tool on PATH must be executable

	rep, err := h.svc.run(context.Background())

	require.NoError(t, err)
	assert.Equal(t, statusTool{Name: "pmg", Owner: "external", Path: byHand, Update: &toolupdate.State{Latest: "0.38.0"}}, rep.Tools[0])
	assert.Equal(t, statusUseCase{ID: "packages", Tool: "pmg", State: "off"}, rep.UseCases[0])
	assert.Equal(t, "compliant", rep.Compliance)
}

// An agent decides from cli_update whether to update the CLI. The field is
// there also when the CLI is current, and it never carries release notes,
// which are text from outside.
func TestSetupStatusJSONCarriesTheCLIUpdateWithNoReleaseNotes(t *testing.T) {
	tests := []struct {
		running string
		want    toolupdate.State
	}{
		{running: "v0.9.0", want: toolupdate.State{Current: "0.9.0", Latest: "1.0.0", Available: true}},
		{running: "v1.0.0", want: toolupdate.State{Current: "1.0.0", Latest: "1.0.0"}},
	}
	for _, tc := range tests {
		t.Run(tc.running, func(t *testing.T) {
			old := version.Version
			version.Version = tc.running
			t.Cleanup(func() { version.Version = old })
			h := newStatusHarness(t, statusJobs{installed: true}, cloud.KeyStorageKeychain)
			h.setUp(t, "0.38.0", allUseCases())

			rep, err := h.svc.run(context.Background())
			require.NoError(t, err)
			data, err := rep.RenderJSON()
			require.NoError(t, err)

			var got struct {
				CLIUpdate map[string]any `json:"cli_update"`
			}
			require.NoError(t, json.Unmarshal(data, &got))
			require.NotNil(t, got.CLIUpdate)
			assert.Equal(t, tc.want.Current, got.CLIUpdate["current"])
			assert.Equal(t, tc.want.Latest, got.CLIUpdate["latest"])
			assert.Equal(t, tc.want.Available, got.CLIUpdate["available"])
			for key := range got.CLIUpdate {
				assert.Contains(t, []string{"current", "latest", "available", "command"}, key)
			}
			assert.NotContains(t, string(data), "notes")
		})
	}
}

// The shell that ran setup does not see the new PATH entry. Status names the
// fix, and the warning does not fail the machine.
func TestSetupStatusWarnsWhenTheLinkFolderIsNotOnPath(t *testing.T) {
	h := newStatusHarness(t, statusJobs{installed: true}, cloud.KeyStorageKeychain)
	h.setUp(t, "0.38.0", allUseCases())
	t.Setenv("PATH", h.bin)

	rep, err := h.svc.run(context.Background())

	require.NoError(t, err)
	assert.Equal(t, "compliant", rep.Compliance)
	fix := "exec $SHELL -l"
	if runtime.GOOS == "windows" {
		fix = "Open a new terminal"
	}
	assert.Equal(t, []statusIssue{{
		Code: "LINK_DIR_NOT_ON_PATH", Detail: h.svc.insp.Layout.Links + " is not on PATH in this shell", Fix: fix,
	}}, rep.Issues)
}

// A use case whose setup failed must not count as set up. An MCP use case
// with no entry would show as ready, and a script would read exit code 0.
func TestSetupStatusReportsAUseCaseWhoseLastSetupFailedAsBroken(t *testing.T) {
	h := newStatusHarness(t, statusJobs{installed: true}, cloud.KeyStorageKeychain)
	rec := allUseCases()
	rec.FailedUseCases = []string{"mcp"}
	h.setUp(t, "0.38.0", rec)

	rep, err := h.svc.run(context.Background())

	require.NoError(t, err)
	assert.Equal(t, statusUseCase{ID: "mcp", State: "broken", Issues: []toolsetup.Issue{{
		Code: "SETUP_FAILED", Detail: "the last setup install failed for this use case", Fix: "safedep setup install",
	}}}, rep.UseCases[2])
	assert.Equal(t, "noncompliant", rep.Compliance)
	assert.Equal(t, 1, exitCodeOf(t, rep.exitError()))
}

// A link that a person replaced runs a program that the CLI did not verify.
// The use case is broken for that reason alone, and status names the issue
// once, on the use case.
func TestSetupStatusReportsAReplacedLinkOnTheUseCase(t *testing.T) {
	h := newStatusHarness(t, statusJobs{installed: true}, cloud.KeyStorageKeychain)
	h.setUp(t, "0.38.0", allUseCases())
	link := filepath.Join(h.svc.insp.Layout.Links, binFile("pmg"))
	require.NoError(t, os.Remove(link))
	require.NoError(t, os.WriteFile(link, []byte("#!/bin/sh\necho other\n"), 0o600))
	require.NoError(t, os.Chmod(link, 0o700)) //nolint:gosec // a tool on PATH must be executable

	rep, err := h.svc.run(context.Background())

	require.NoError(t, err)
	assert.Equal(t, statusUseCase{ID: "packages", Tool: "pmg", State: "broken", Issues: []toolsetup.Issue{{
		Code: "TOOL_TAMPERED", Detail: link + " was changed after install", Fix: "safedep setup install",
	}}}, rep.UseCases[0])
	assert.Empty(t, issueCodes(rep.Issues))
	assert.Equal(t, "noncompliant", rep.Compliance)
	assert.Equal(t, 1, exitCodeOf(t, rep.exitError()))
}
