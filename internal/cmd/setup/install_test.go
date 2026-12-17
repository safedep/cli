package setup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	msgv1 "buf.build/gen/go/safedep/api/protocolbuffers/go/safedep/messages/controltower/v1"
	"github.com/safedep/dry/cloud"
	"github.com/safedep/dry/cloud/endpointsync"
	"github.com/safedep/dry/environment"
	"github.com/safedep/dry/release/schema"
	"github.com/safedep/dry/tui/output"
	"github.com/safedep/dry/usefulerror"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/safedep/cli/internal/account"
	"github.com/safedep/cli/internal/agent"
	cliauth "github.com/safedep/cli/internal/auth"
	"github.com/safedep/cli/internal/cloudmode"
	"github.com/safedep/cli/internal/endpoint"
	"github.com/safedep/cli/internal/orchestrator"
	"github.com/safedep/cli/internal/schedule"
	"github.com/safedep/cli/internal/setuprecord"
	"github.com/safedep/cli/internal/testutil/controlplane"
	"github.com/safedep/cli/internal/testutil/pkghost"
	"github.com/safedep/cli/internal/toolcache"
	"github.com/safedep/cli/internal/toolinstall"
	"github.com/safedep/cli/internal/toolowner"
	"github.com/safedep/cli/internal/toolrelease"
	"github.com/safedep/cli/internal/toolsetup"
	"github.com/safedep/cli/internal/toolsetup/mocks"
)

const acme = "acme.safedep.io"

// fakeRunner stands for pmg and vet. It keeps the cloud.enabled setting of
// pmg, so a second run sees the change of the first.
type fakeRunner struct {
	calls        [][]string
	cloudEnabled bool
	onRun        func(call []string)
}

func (f *fakeRunner) Run(_ context.Context, c orchestrator.Command) (orchestrator.Result, error) {
	call := append([]string{filepath.Base(c.Path)}, c.Args...)
	f.calls = append(f.calls, call)
	if f.onRun != nil {
		f.onRun(call)
	}
	switch {
	case slices.Equal(c.Args, []string{"config", "get", "cloud.enabled"}):
		if f.cloudEnabled {
			return orchestrator.Result{Stdout: []byte("true\n")}, nil
		}
		return orchestrator.Result{Stdout: []byte("false\n")}, nil
	case slices.Equal(c.Args, []string{"config", "set", "cloud.enabled", "true"}):
		f.cloudEnabled = true
	}
	return orchestrator.Result{}, nil
}

// fakeResolver stands in for the identity of an endpoint id. The identity of
// an empty id would read the machine id of the host.
type fakeResolver struct {
	id  string
	err error
}

func (r fakeResolver) Resolve() (*msgv1.EndpointIdentity, error) {
	switch {
	case r.err != nil:
		return nil, r.err
	case r.id == "":
		return &msgv1.EndpointIdentity{Identifier: "laptop", MachineId: "machine-1"}, nil
	}
	return &msgv1.EndpointIdentity{Identifier: r.id, MachineId: "machine-" + r.id}, nil
}

func fakeIdentity(id string) endpointsync.EndpointIdentityResolver { return fakeResolver{id: id} }

type fixedHost struct {
	kind environment.HostKind
	id   string
}

func (h fixedHost) Kind() environment.HostKind { return h.kind }
func (h fixedHost) EndpointID() string         { return h.id }

// release publishes tool at version for linux/amd64 and returns its entry in
// a manifest whose oldest allowed version is that version.
func release(h *pkghost.Host, tool, version string) schema.ManifestTool {
	src := pkghost.PMG(version)
	if tool == "vet" {
		src = pkghost.Vet(version)
	}
	a := h.Release(tool, version, "linux/amd64", src, map[string]string{tool: tool + " " + version})
	return pkghost.Tool(version, version, map[string]schema.ManifestArtifact{"linux/amd64": a})
}

type harness struct {
	svc   *installService
	host  *pkghost.Host
	cloud *controlplane.Cloud
	run   *fakeRunner
	home  string
}

// newHarness builds the service for the profile work over a temporary home
// folder with Claude Code in it, a fake package host with pmg 0.38.0 and vet 2.1.0 in suite
// 26.12.1, and a fake control plane where acme has a subscription. The
// keychain holds a complete sign-in of acme. The run has no terminal.
func newHarness(t *testing.T, jobs toolsetup.JobScheduler) *harness {
	t.Helper()
	output.SetWriters(io.Discard, &bytes.Buffer{})
	t.Cleanup(func() { output.SetWriters(os.Stdout, os.Stderr) })
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv(endpointsync.EndpointIDEnvVar, "")
	require.NoError(t, os.Mkdir(filepath.Join(home, ".claude"), 0o700))

	h := pkghost.New(t)
	h.Publish(h.Manifest(4, map[string]schema.ManifestTool{"pmg": release(h, "pmg", "0.38.0"), "vet": release(h, "vet", "2.1.0")}))

	fc := &controlplane.Cloud{Tenants: map[string]*controlplane.Tenant{acme: {
		Owner:    true,
		Status:   msgv1.SubscriptionAccountStatus_SUBSCRIPTION_ACCOUNT_STATUS_ACTIVE,
		Features: []msgv1.Feature{msgv1.Feature_FEATURE_ENDPOINT_SYNC, msgv1.Feature_FEATURE_POLICY_MANAGEMENT},
	}}}
	opts := []cloud.KeychainOption{
		cloud.WithAppName("safedep-cli-test-" + t.Name()),
		cloud.WithInsecureFileFallbackPath(filepath.Join(t.TempDir(), "creds.json")),
	}
	creds, err := cloud.NewKeychainCredentialStore(opts...)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, creds.Close()) })
	require.NoError(t, creds.SaveTokenCredential("access", "refresh", acme))
	require.NoError(t, creds.SaveAPIKeyCredentialWithMetadata("sk-acme", acme, cloud.APIKeyMetadata{
		KeyID: "key-acme", ExpiresAt: time.Now().Add(60 * 24 * time.Hour),
	}))

	layout := toolcache.Layout{
		Tools: filepath.Join(home, ".local", "share", "safedep", "tools"),
		Links: filepath.Join(home, ".local", "bin"),
		Home:  home,
		GOOS:  "linux",
		Shell: "bash",
	}
	client := toolrelease.NewClient(h.URL(), toolrelease.NewHTTPFetcher(h.Client()), h.Verifier(),
		toolrelease.Dirs{Cache: t.TempDir(), State: filepath.Dir(layout.Tools)})
	store := toolcache.New(layout)
	run := &fakeRunner{}
	svc := &installService{
		inst: &toolinstall.Installer{
			UserScope: func() error { return nil },
			NewClient: func(context.Context) (*toolrelease.Client, error) { return client, nil },
			Store:     store,
			Layout:    layout,
			Env:       toolowner.Env{GOOS: "linux", Home: home},
			Setup:     toolsetup.New(store, layout, run, jobs),
			Platform:  "linux/amd64",
			TempDir:   t.TempDir(),
		},
		keyStorage: func() (cloud.KeyStorage, error) { return cloud.KeyStorageKeychain, nil },
		accountDeps: func() (account.Deps, error) {
			return account.Deps{
				Store:        creds,
				Stored:       func() (*account.Session, error) { return &account.Session{AccessToken: "access", Tenant: acme}, nil },
				StoredAPIKey: func() (*cloud.Credentials, error) { return cliauth.StoredAPIKey(opts) },
				VerifyAPIKey: func(context.Context, cliauth.APIKeyInput) error { return nil },
				DeviceFlow: func(context.Context) (*cliauth.DeviceFlowResult, error) {
					return nil, errors.New("the stored sign-in must be used")
				},
				ConnFor:        controlplane.Serve(t, fc),
				CheckUserScope: func() error { return nil },
			}, nil
		},
		agents:     agent.NewRegistry(),
		endpoint:   endpointResolver{identity: fakeIdentity},
		mcpURL:     "https://mcp.example.test/v1",
		confirm:    func(*installReport) (bool, error) { return false, errors.New("no person can answer") },
		ask:        func(string) (bool, error) { return false, errors.New("no person can answer") },
		askText:    func(string) (string, error) { return "", errors.New("no person can answer") },
		recordPath: setuprecord.Path(layout),
		command:    "safedep setup install",
		profile:    "work",
	}
	return &harness{svc: svc, host: h, cloud: fc, run: run, home: home}
}

func (h *harness) cloudFile(t *testing.T) string {
	t.Helper()
	path, err := cloud.UserCloudFilePath()
	require.NoError(t, err)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}
	require.NoError(t, err)
	return string(data)
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(data)
}

// expectDailyJob holds the daily audit job of the profile work.
func expectDailyJob(t *testing.T) *mocks.JobSchedulerMock {
	jobs := mocks.NewJobSchedulerMock(t)
	jobs.EXPECT().Install(mock.Anything, mock.MatchedBy(func(j schedule.Job) bool {
		return j.ID == "user-inventory" && slices.Equal(j.Command[1:], []string{"endpoint", "audit", "--profile", "work"})
	})).Return(schedule.State{}, nil)
	return jobs
}

// One command takes a person from nothing to protected, and the same command
// repairs the setup later. A second run must change no file, so a person can
// run it any time.
func TestSetupInstallSetsUpEachUseCaseAndASecondRunChangesNothing(t *testing.T) {
	h := newHarness(t, expectDailyJob(t))
	claudeJSON := filepath.Join(h.home, ".claude.json")

	rep, err := h.svc.run(context.Background(), installInput{Yes: true})

	require.NoError(t, err)
	assert.True(t, rep.Applied)
	assert.Equal(t, "26.12.1", rep.Suite)
	assert.Equal(t, []useCaseRow{
		{ID: "packages", Tool: "pmg", Version: "0.38.0", Action: "install", Outcome: "done", Agents: []string{},
			Steps: []string{"connect pmg to SafeDep Cloud", "install pmg shims for your package managers"}},
		{ID: "inventory", Tool: "vet", Version: "2.1.0", Action: "install", Outcome: "done", Agents: []string{},
			Steps: []string{"run an audit now", "schedule a daily audit"}, CodeFolders: []string{}},
		{ID: "mcp", Action: "configure", Outcome: "done", Agents: []string{"claude-code"},
			Steps: []string{"add the SafeDep MCP server to each AI agent"}},
	}, rep.UseCases)
	assert.Equal(t, account.CloudLinked, rep.Account.Cloud)
	assert.Equal(t, []string{filepath.Join(h.home, ".bashrc")}, rep.PathChanged)
	assert.Equal(t, []string{"Open a new terminal, or run: exec $SHELL -l", "Restart claude-code to load the SafeDep MCP server"}, rep.Next)
	assert.Equal(t, [][]string{
		{"pmg", "config", "get", "cloud.enabled"},
		{"pmg", "config", "set", "cloud.enabled", "true"},
		{"pmg", "setup", "install"},
		{"vet", "endpoint", "audit", "--profile", "work"},
	}, h.run.calls, "the first audit uses the profile that setup signed in with")
	for _, tool := range []string{"pmg", "vet"} {
		r, err := h.svc.inst.Store.Receipt(tool)
		require.NoError(t, err)
		assert.Equal(t, "26.12.1", r.Suite)
	}
	assert.Contains(t, h.cloudFile(t), "tenant: "+acme)
	assert.Contains(t, readFile(t, claudeJSON), "Bearer sk-acme")
	rec, err := setuprecord.Read(h.svc.recordPath)
	require.NoError(t, err)
	assert.Equal(t, setuprecord.Record{
		Format:          1,
		UseCases:        []string{"packages", "inventory", "mcp"},
		FailedUseCases:  []string{},
		MCPEntries:      map[string]string{"claude-code": claudeJSON},
		Cloud:           account.CloudLinked,
		MissingFeatures: []string{},
		KeyStorage:      "keychain",
		Profile:         "work",
	}, rec)

	before := map[string]string{}
	files := []string{claudeJSON, h.svc.recordPath, filepath.Join(h.home, ".bashrc"),
		filepath.Join(h.svc.inst.Layout.Tools, "pmg", "receipt.json"), filepath.Join(h.svc.inst.Layout.Tools, "vet", "receipt.json")}
	for _, f := range files {
		before[f] = readFile(t, f)
	}
	cloudFile := h.cloudFile(t)
	h.run.calls = nil

	rep, err = h.svc.run(context.Background(), installInput{Yes: true})

	require.NoError(t, err)
	for _, row := range rep.UseCases[:2] {
		assert.Equal(t, toolinstall.ChangeNone, row.Action, row.ID)
		assert.Equal(t, outcomeDone, row.Outcome, row.ID)
	}
	assert.Empty(t, rep.PathChanged)
	assert.Equal(t, []string{"Restart claude-code to load the SafeDep MCP server"}, rep.Next)
	assert.NotContains(t, h.run.calls, []string{"pmg", "config", "set", "cloud.enabled", "true"},
		"the second run keeps the setting of the first")
	for _, f := range files {
		assert.Equal(t, before[f], readFile(t, f), f)
	}
	assert.Equal(t, cloudFile, h.cloudFile(t))
	assert.Equal(t, 0, h.cloud.APIKeysCreated)
}

// A refusal must leave the machine as it was: no tool, no setup, no sign-in
// file and no setup record. A refusal that the machine decides alone sends
// no request at all.
func TestSetupInstallRefusesAndChangesNothing(t *testing.T) {
	tests := []struct {
		name        string
		in          installInput
		prepare     func(t *testing.T, h *harness)
		wantCode    string
		wantHelp    string
		noRequest   bool
		wantPlan    bool
		wantNoError bool
	}{
		{
			name: "a managed endpoint",
			prepare: func(_ *testing.T, h *harness) {
				h.svc.inst.UserScope = func() error { return &cloudmode.ManagedEndpointError{Source: "/etc/safedep/cloud.yml"} }
			},
			in:        installInput{Yes: true},
			wantCode:  cloudmode.CodeManagedEndpoint,
			noRequest: true,
		},
		{
			name: "no OS keychain and no fallback",
			prepare: func(_ *testing.T, h *harness) {
				h.svc.keyStorage = func() (cloud.KeyStorage, error) { return "", &cloudmode.NoKeychainError{} }
			},
			in:        installInput{Yes: true},
			wantCode:  cloudmode.CodeNoKeychain,
			wantHelp:  "--insecure-keychain-fallback",
			noRequest: true,
		},
		{
			name:     "agent mode without --yes prints the plan",
			wantCode: issueConfirmationRequired,
			wantHelp: "--yes",
			wantPlan: true,
		},
		{
			name:        "--check prints the plan",
			in:          installInput{Check: true},
			wantPlan:    true,
			wantNoError: true,
		},
		{
			name: "a suite whose versions the manifest does not allow",
			prepare: func(_ *testing.T, h *harness) {
				// pmg 0.37.0 of suite 26.12.3 is below the minimum version of
				// the current manifest.
				old := h.host.Manifest(3, map[string]schema.ManifestTool{"pmg": release(h.host, "pmg", "0.37.0"), "vet": release(h.host, "vet", "2.1.0")})
				old.Suite = "26.12.3"
				h.host.Publish(old)
				current := h.host.Manifest(5, map[string]schema.ManifestTool{"pmg": release(h.host, "pmg", "0.38.0"), "vet": release(h.host, "vet", "2.1.0")})
				current.Suite = "26.12.5"
				h.host.Publish(current)
			},
			in:       installInput{Yes: true, Suite: "26.12.3"},
			wantCode: toolrelease.CodeSuiteNotAllowed,
		},
		{
			name: "a pmg of another owner on PATH",
			prepare: func(t *testing.T, h *harness) {
				dir := filepath.Join(h.home, "brew", "bin")
				require.NoError(t, os.MkdirAll(dir, 0o700))
				require.NoError(t, os.WriteFile(filepath.Join(dir, "pmg"), []byte("brew pmg"), 0o700)) //nolint:gosec // a tool on PATH must be executable
				h.svc.inst.Env.PATH = dir
			},
			in:       installInput{Yes: true},
			wantCode: toolowner.CodeExistingInstall,
		},
		{
			// --yes and --check promise a run with no prompt, also at a
			// terminal.
			name:     "a pmg of another owner on PATH, with --yes at a terminal",
			prepare:  foreignPMGAtATerminal,
			in:       installInput{Yes: true},
			wantCode: toolowner.CodeExistingInstall,
		},
		{
			name:     "a pmg of another owner on PATH, with --check at a terminal",
			prepare:  foreignPMGAtATerminal,
			in:       installInput{Check: true},
			wantCode: toolowner.CodeExistingInstall,
		},
		{
			name: "an endpoint id that is not valid",
			prepare: func(t *testing.T, _ *harness) {
				t.Setenv(endpointsync.EndpointIDEnvVar, "runner 7")
			},
			in:        installInput{Yes: true},
			wantCode:  issueInvalidEndpointID,
			wantHelp:  endpointsync.EndpointIDEnvVar,
			noRequest: true,
		},
		{
			name:      "an --endpoint-id that is not valid",
			in:        installInput{Yes: true, EndpointID: "box 1"},
			wantCode:  issueInvalidEndpointID,
			wantHelp:  "--endpoint-id",
			noRequest: true,
		},
		{
			// pmg and vet cannot sync with no endpoint, so the run must not
			// install them and fail later.
			name: "a machine with no machine ID and no endpoint ID",
			prepare: func(_ *testing.T, h *harness) {
				h.svc.endpoint.identity = func(string) endpointsync.EndpointIdentityResolver {
					return fakeResolver{err: fmt.Errorf("%w: open /etc/machine-id: no such file or directory", endpointsync.ErrNoMachineID)}
				}
			},
			in:        installInput{Yes: true},
			wantCode:  issueEndpointIDRequired,
			wantHelp:  "--endpoint-id",
			noRequest: true,
		},
		{
			name: "a stored API key that SafeDep Cloud rejects",
			prepare: func(_ *testing.T, h *harness) {
				deps := h.svc.accountDeps
				h.svc.accountDeps = func() (account.Deps, error) {
					d, err := deps()
					d.VerifyAPIKey = func(context.Context, cliauth.APIKeyInput) error {
						return status.Error(codes.Unauthenticated, "invalid API key")
					}
					return d, err
				}
			},
			in:       installInput{Yes: true},
			wantCode: account.IssueAPIKeyRejected,
			wantHelp: "auth login --api-key",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, mocks.NewJobSchedulerMock(t))
			if tc.prepare != nil {
				tc.prepare(t, h)
			}

			rep, err := h.svc.run(context.Background(), tc.in)

			if tc.wantNoError {
				require.NoError(t, err)
			} else {
				uerr, ok := usefulerror.AsUsefulError(err)
				require.True(t, ok, "error %v", err)
				assert.Equal(t, tc.wantCode, uerr.Code())
				assert.Contains(t, uerr.Help(), tc.wantHelp)
				var refusal interface{ Refusal() }
				assert.ErrorAs(t, err, &refusal, "the command exits with code 3")
			}
			if tc.wantPlan {
				require.NotNil(t, rep)
				assert.False(t, rep.Applied)
				assert.Equal(t, []string{"install", "install", "configure"},
					[]string{rep.UseCases[0].Action, rep.UseCases[1].Action, rep.UseCases[2].Action})
				assert.Equal(t, []string{"claude-code"}, rep.UseCases[2].Agents)
			} else {
				assert.Nil(t, rep)
			}
			if tc.noRequest {
				assert.Empty(t, h.host.Requests(), "requests to the package host")
			}
			assert.Equal(t, 0, h.cloud.Calls, "requests to SafeDep Cloud")
			assert.Empty(t, h.run.calls, "setup commands")
			assert.NoDirExists(t, h.svc.inst.Layout.Tools)
			assert.NoDirExists(t, h.svc.inst.Layout.Links)
			assert.NoFileExists(t, filepath.Join(h.home, ".bashrc"))
			assert.NoFileExists(t, filepath.Join(h.home, ".claude.json"))
			assert.NoFileExists(t, h.svc.recordPath)
			assert.Empty(t, h.cloudFile(t))
			d, err := h.svc.accountDeps()
			require.NoError(t, err)
			stored, err := d.StoredAPIKey()
			require.NoError(t, err)
			key, err := stored.GetAPIKey()
			require.NoError(t, err)
			assert.Equal(t, "sk-acme", key, "the stored key")
		})
	}
}

// A CI job or a provisioning script has no person to sign in. It stores an
// API key with auth login --api-key, and setup links the tenant of that key.
// A complete stored sign-in wins, because it can read the plan and start a
// trial. A terminal signs the person in. An expired key links nothing. The
// flow stores no credential of its own.
func TestSetupInstallLinksTheTenantOfTheStoredAPIKeyOnlyWithoutASignIn(t *testing.T) {
	acmeKey := cliauth.APIKeyInput{APIKey: "sk-acme", Tenant: acme}
	tests := []struct {
		name         string
		interactive  bool
		signedIn     bool
		expired      bool
		wantErr      string
		wantCode     string
		wantAccount  *account.Result
		wantVerified []cliauth.APIKeyInput
		wantCPCalls  bool
	}{
		{
			name:         "without a terminal and a sign-in",
			wantAccount:  &account.Result{Tenant: acme, Cloud: account.CloudPlanUnchecked, Issues: []account.Issue{}},
			wantVerified: []cliauth.APIKeyInput{acmeKey},
		},
		{
			name:     "without a terminal, with a complete stored sign-in",
			signedIn: true,
			wantAccount: &account.Result{Tenant: acme, Owner: true, Subscription: "active",
				Cloud: account.CloudLinked, Issues: []account.Issue{}},
			wantVerified: []cliauth.APIKeyInput{acmeKey},
			wantCPCalls:  true,
		},
		{
			name:        "at a terminal, without a sign-in",
			interactive: true,
			wantErr:     "the device code sign-in ran",
		},
		{
			name:     "without a terminal, with an expired stored key",
			expired:  true,
			wantCode: account.IssueSignInRequired,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			jobs := mocks.NewJobSchedulerMock(t)
			if tc.wantErr == "" && tc.wantCode == "" {
				jobs = expectDailyJob(t)
			}
			h := newHarness(t, jobs)
			h.svc.interactive = tc.interactive
			var verified []cliauth.APIKeyInput
			deps := h.svc.accountDeps
			d, err := deps()
			require.NoError(t, err)
			if tc.expired {
				require.NoError(t, d.Store.SaveAPIKeyCredentialWithMetadata("sk-acme", acme, cloud.APIKeyMetadata{
					KeyID: "key-acme", ExpiresAt: time.Now().Add(-time.Hour),
				}))
			}
			h.svc.accountDeps = func() (account.Deps, error) {
				d, err := deps()
				if !tc.signedIn {
					d.Stored = func() (*account.Session, error) { return nil, nil }
				}
				d.DeviceFlow = func(context.Context) (*cliauth.DeviceFlowResult, error) {
					return nil, errors.New("the device code sign-in ran")
				}
				d.VerifyAPIKey = func(_ context.Context, in cliauth.APIKeyInput) error {
					verified = append(verified, in)
					return nil
				}
				return d, err
			}

			rep, err := h.svc.run(context.Background(), installInput{Yes: true})

			assert.Equal(t, tc.wantVerified, verified)
			if tc.wantErr != "" || tc.wantCode != "" {
				if tc.wantErr != "" {
					require.ErrorContains(t, err, tc.wantErr)
				} else {
					uerr, ok := usefulerror.AsUsefulError(err)
					require.True(t, ok, "error %v", err)
					assert.Equal(t, tc.wantCode, uerr.Code())
				}
				assert.Empty(t, h.cloudFile(t))
				assert.NoFileExists(t, h.svc.recordPath)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.wantAccount, rep.Account)
			assert.Equal(t, []string{"Use the SafeDep Cloud tenant " + acme}, rep.AccountPlan, "no sign-in in the plan")
			assert.Contains(t, h.cloudFile(t), "tenant: "+acme)
			assert.Contains(t, readFile(t, filepath.Join(h.home, ".claude.json")), "Bearer sk-acme")
			rec, err := setuprecord.Read(h.svc.recordPath)
			require.NoError(t, err)
			assert.Equal(t, tc.wantAccount.Cloud, rec.Cloud)
			assert.Equal(t, tc.wantCPCalls, h.cloud.Calls > 0, "requests to the control plane")
			assert.Empty(t, h.cloud.TrialsStarted)
		})
	}
}

func foreignPMGAtATerminal(t *testing.T, h *harness) {
	dir := filepath.Join(h.home, "brew", "bin")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "pmg"), []byte("brew pmg"), 0o700)) //nolint:gosec // a tool on PATH must be executable
	h.svc.inst.Env.PATH = dir
	h.svc.interactive = true
	h.svc.inst.Confirm = func(string) (bool, error) {
		t.Error("the run asked a question")
		return false, nil
	}
}

// A person who does not want the inventory gets no vet and no daily job, and
// a vet of another owner does not stop the run. The person who chose a
// plaintext key file gets a user cloud file that sends pmg to that file. The
// daily job of an earlier run keeps its profile, so setup status checks that
// job with the profile that it names.
func TestSetupInstallWithoutInventoryRunsNoVetAndRecordsTheKeyStorage(t *testing.T) {
	h := newHarness(t, mocks.NewJobSchedulerMock(t))
	require.NoError(t, setuprecord.Write(h.svc.recordPath, setuprecord.Record{UseCases: []string{"inventory"}, Profile: "home"}))
	h.svc.keyStorage = func() (cloud.KeyStorage, error) { return cloud.KeyStorageFile, nil }
	brew := filepath.Join(h.home, "brew", "bin")
	require.NoError(t, os.MkdirAll(brew, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(brew, "vet"), []byte("brew vet"), 0o700)) //nolint:gosec // a tool on PATH must be executable
	h.svc.inst.Env.PATH = brew

	rep, err := h.svc.run(context.Background(), installInput{Yes: true, Without: []string{"inventory"}})

	require.NoError(t, err)
	assert.Equal(t, actionSkip, rep.UseCases[1].Action)
	assert.Equal(t, outcomeSkipped, rep.UseCases[1].Outcome)
	for _, call := range h.run.calls {
		assert.NotEqual(t, "vet", call[0], "vet ran: %v", call)
	}
	_, err = h.svc.inst.Store.Receipt("vet")
	require.ErrorIs(t, err, toolcache.ErrNoReceipt)
	assert.Equal(t, "brew vet", readFile(t, filepath.Join(brew, "vet")))
	assert.Contains(t, h.cloudFile(t), "key_storage: file")
	rec, err := setuprecord.Read(h.svc.recordPath)
	require.NoError(t, err)
	assert.Equal(t, []string{"packages", "inventory", "mcp"}, rec.UseCases)
	assert.Equal(t, "file", rec.KeyStorage)
	assert.Equal(t, "home", rec.Profile)
}

// An unknown use case is a typing error, and the run must stop before it
// sets up the use cases that the person did name.
func TestSetupInstallRefusesAnUnknownUseCase(t *testing.T) {
	h := newHarness(t, mocks.NewJobSchedulerMock(t))

	_, err := h.svc.run(context.Background(), installInput{Yes: true, Without: []string{"inventroy"}})

	uerr, ok := usefulerror.AsUsefulError(err)
	require.True(t, ok, "error %v", err)
	assert.Equal(t, usefulerror.ErrBadRequest, uerr.Code())
	assert.Contains(t, uerr.Help(), "packages, inventory, mcp")
	assert.Empty(t, h.host.Requests())
}

// Without a terminal, a trial starts only when the person asked for it with
// --start-trial. A trial binds the tenant to a billing profile.
func TestSetupInstallStartsATrialWithoutATerminalOnlyWithStartTrial(t *testing.T) {
	billing := account.BillingDetails{Name: "Acme", Phone: "+1 555 0100", Country: "US", State: "CA",
		City: "San Jose", Postal: "95113", Line1: "1 Main St"}
	tests := []struct {
		name       string
		in         installInput
		wantTrials []string
		wantNext   string
		wantCloud  string
	}{
		{
			name:      "--yes alone",
			in:        installInput{Yes: true, Billing: billing},
			wantNext:  "safedep setup install --start-trial",
			wantCloud: account.CloudNotInPlan,
		},
		{
			name:       "--yes and --start-trial",
			in:         installInput{Yes: true, StartTrial: true, Billing: billing},
			wantTrials: []string{acme},
			wantCloud:  account.CloudLinked,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, expectDailyJob(t))
			h.cloud.Tenants[acme] = &controlplane.Tenant{Owner: true,
				Status: msgv1.SubscriptionAccountStatus_SUBSCRIPTION_ACCOUNT_STATUS_FREE}

			rep, err := h.svc.run(context.Background(), tc.in)

			require.NoError(t, err)
			assert.Equal(t, tc.wantTrials, h.cloud.TrialsStarted)
			assert.Equal(t, tc.wantCloud, rep.Account.Cloud)
			if tc.wantNext != "" {
				assert.Contains(t, rep.Next, tc.wantNext)
			}
			rec, err := setuprecord.Read(h.svc.recordPath)
			require.NoError(t, err)
			assert.Equal(t, tc.wantCloud, rec.Cloud)
		})
	}
}

// A use case that fails must not show as off in setup status, which would
// call the machine compliant. A later run that sets it up clears the failure.
func TestSetupInstallRecordsAUseCaseThatFailedUntilARunSetsItUp(t *testing.T) {
	jobs := mocks.NewJobSchedulerMock(t)
	jobs.EXPECT().Install(mock.Anything, mock.Anything).Return(schedule.State{}, errors.New("write the timer: permission denied")).Once()
	h := newHarness(t, jobs)

	rep, err := h.svc.run(context.Background(), installInput{Yes: true})

	require.ErrorContains(t, err, "use cases failed: inventory")
	assert.Equal(t, outcomeFailed, rep.UseCases[1].Outcome)
	rec, err := setuprecord.Read(h.svc.recordPath)
	require.NoError(t, err)
	assert.Equal(t, []string{"packages", "inventory", "mcp"}, rec.UseCases)
	assert.Equal(t, []string{"inventory"}, rec.FailedUseCases)

	jobs.EXPECT().Install(mock.Anything, mock.Anything).Return(schedule.State{}, nil).Once()
	_, err = h.svc.run(context.Background(), installInput{Yes: true})

	require.NoError(t, err)
	rec, err = setuprecord.Read(h.svc.recordPath)
	require.NoError(t, err)
	assert.Equal(t, []string{"packages", "inventory", "mcp"}, rec.UseCases)
	assert.Empty(t, rec.FailedUseCases)
}

// setup uninstall removes each MCP entry that the record names. An entry
// that a person or setup mcp install wrote is not one that setup install
// may remove.
func TestSetupInstallRecordsOnlyTheMCPEntriesThatItWrote(t *testing.T) {
	h := newHarness(t, expectDailyJob(t))
	claudeJSON := filepath.Join(h.home, ".claude.json")
	own := `{"mcpServers":{"safedep":{"url":"https://mcp.example.test/v1"}}}`
	require.NoError(t, os.WriteFile(claudeJSON, []byte(own), 0o600))

	_, err := h.svc.run(context.Background(), installInput{Yes: true, Without: []string{"mcp"}})

	require.NoError(t, err)
	rec, err := setuprecord.Read(h.svc.recordPath)
	require.NoError(t, err)
	assert.Empty(t, rec.MCPEntries)
	assert.Equal(t, own, readFile(t, claudeJSON))
}

// With no AI agent there is nothing to configure. A use case recorded as done
// would show as ready in setup status. An earlier failure must clear, because
// setup status names setup install as its fix.
func TestSetupInstallSkipsTheMCPServerWithNoAIAgent(t *testing.T) {
	h := newHarness(t, expectDailyJob(t))
	h.svc.agents = []agent.Agent{&fakeAgent{name: "claude-code", undetected: true}}
	require.NoError(t, setuprecord.Write(h.svc.recordPath, setuprecord.Record{
		UseCases: []string{"mcp"}, FailedUseCases: []string{"mcp"}}))

	rep, err := h.svc.run(context.Background(), installInput{Yes: true})

	require.NoError(t, err)
	assert.Equal(t, useCaseRow{ID: "mcp", Action: actionSkip, Reason: "no AI agent found", Outcome: outcomeSkipped,
		Steps: []string{}, Agents: []string{}}, rep.UseCases[2])
	assert.NoFileExists(t, filepath.Join(h.home, ".claude.json"))
	rec, err := setuprecord.Read(h.svc.recordPath)
	require.NoError(t, err)
	assert.Equal(t, []string{"packages", "inventory"}, rec.UseCases)
	assert.Empty(t, rec.FailedUseCases)
	assert.Empty(t, rec.MCPEntries)
}

// Every tool of the user, and the daily job that a scheduler starts with no
// SAFEDEP_ENDPOINT_ID, must name the same endpoint as the MCP entries. The
// run stores the id that the person chose. A CI job names the endpoint again
// on each run, so the run does not store its id.
func TestSetupInstallStoresTheEndpointIDThatThePersonChose(t *testing.T) {
	ciHost := fixedHost{kind: environment.HostKindCI, id: "gh:safedep/cli"}
	tests := []struct {
		name       string
		stored     string
		variable   string
		endpointID string
		hosts      []environment.Host
		want       endpointPlan
		wantStored string
	}{
		{
			name: "--endpoint-id replaces the stored id", stored: "box-1", variable: "box-3", endpointID: "box-2",
			want:       endpointPlan{endpointIdentity: endpointIdentity{ID: "box-2", Source: "tool"}, StoredID: "box-1", Store: true},
			wantStored: "box-2",
		},
		{
			name: "SAFEDEP_ENDPOINT_ID is stored", variable: "box-3",
			want:       endpointPlan{endpointIdentity: endpointIdentity{ID: "box-3", Source: "variable"}, Store: true},
			wantStored: "box-3",
		},
		{
			name: "the stored id wins over a CI job and stays", stored: "box-1", hosts: []environment.Host{ciHost},
			want:       endpointPlan{endpointIdentity: endpointIdentity{ID: "box-1", Source: "user-cloud-file"}, StoredID: "box-1"},
			wantStored: "box-1",
		},
		{
			name: "the id of a CI job is not stored", hosts: []environment.Host{ciHost},
			want: endpointPlan{endpointIdentity: endpointIdentity{ID: "gh:safedep/cli", Source: "ci"}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, expectDailyJob(t))
			if tc.stored != "" {
				require.NoError(t, cloud.WriteUserCloudEndpointID(tc.stored))
			}
			t.Setenv(endpointsync.EndpointIDEnvVar, tc.variable)
			if tc.hosts != nil {
				h.svc.endpoint.env = environment.New(tc.hosts...)
			}

			rep, err := h.svc.run(context.Background(), installInput{Yes: true, EndpointID: tc.endpointID})

			require.NoError(t, err)
			assert.Equal(t, &tc.want, rep.Endpoint)
			f, err := cloud.ReadUserCloudFile()
			require.NoError(t, err)
			assert.Equal(t, tc.wantStored, f.EndpointID)
			assert.Equal(t, acme, f.Tenant)
			header, err := endpoint.IdentityHeaderValue(fakeResolver{id: tc.want.ID})
			require.NoError(t, err)
			assert.Contains(t, readFile(t, filepath.Join(h.home, ".claude.json")), header, "the MCP entry names the endpoint")
		})
	}
}

// At a terminal the person sees the plan one time before anything changes,
// with the sign-in first and a credential in a plaintext file called out.
// After the sign-in, the flow asks only for what the tenant adds.
func TestSetupInstallAtATerminalShowsThePlanOnce(t *testing.T) {
	tests := []struct {
		name          string
		acceptPlan    bool
		wantCode      string
		wantQuestions []string
	}{
		{
			name:     "a plan that the person does not accept",
			wantCode: issuePlanDeclined,
		},
		{
			name:          "a trial after the sign-in",
			acceptPlan:    true,
			wantCode:      account.IssueSignInKept,
			wantQuestions: []string{"Start a 30-day trial for " + acme + " and continue?"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, mocks.NewJobSchedulerMock(t))
			h.svc.interactive = true
			h.svc.keyStorage = func() (cloud.KeyStorage, error) { return cloud.KeyStorageFile, nil }
			h.cloud.Tenants[acme] = &controlplane.Tenant{Owner: true,
				Status: msgv1.SubscriptionAccountStatus_SUBSCRIPTION_ACCOUNT_STATUS_FREE}
			deps := h.svc.accountDeps
			h.svc.accountDeps = func() (account.Deps, error) {
				d, err := deps()
				d.Stored = func() (*account.Session, error) { return nil, nil }
				d.DeviceFlow = func(context.Context) (*cliauth.DeviceFlowResult, error) {
					return &cliauth.DeviceFlowResult{AccessToken: "access-new", RefreshToken: "refresh-new"}, nil
				}
				d.Prompts.Tenant = func(tenants []string) (string, error) { return tenants[0], nil }
				return d, err
			}
			var plans, questions []string
			h.svc.confirm = func(r *installReport) (bool, error) {
				plans = append(plans, r.RenderTable())
				return tc.acceptPlan, nil
			}
			h.svc.ask = func(question string) (bool, error) {
				questions = append(questions, question)
				return false, nil
			}
			h.svc.askText = func(string) (string, error) { return "", nil }

			_, err := h.svc.run(context.Background(), installInput{})

			uerr, ok := usefulerror.AsUsefulError(err)
			require.True(t, ok, "error %v", err)
			assert.Equal(t, tc.wantCode, uerr.Code())
			require.Len(t, plans, 1)
			signIn := strings.Index(plans[0], account.SignInPlanLine)
			assert.True(t, signIn >= 0 && signIn < strings.Index(plans[0], "packages: install pmg 0.38.0"), plans[0])
			assert.Contains(t, plans[0], "plaintext file")
			assert.Equal(t, tc.wantQuestions, questions)
			assert.Empty(t, h.run.calls, "setup commands")
			assert.NoFileExists(t, h.svc.recordPath)
		})
	}
}

// A setup uninstall that runs in parallel must not remove the receipt of a
// tool between its install and its setup, or read the setup record before
// it names an MCP entry. Each change would then stay with no record of it.
func TestSetupInstallHoldsTheToolCacheLockWhileItSetsUpEachUseCase(t *testing.T) {
	h := newHarness(t, expectDailyJob(t))
	var busy []string
	probe := func(name string) {
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		_, unlock, err := toolcache.New(h.svc.inst.Layout).Lock(ctx, nil)
		if err != nil {
			busy = append(busy, name)
			return
		}
		unlock()
	}
	h.run.onRun = func(call []string) { probe(strings.Join(call, " ")) }
	h.svc.agents = []agent.Agent{&fakeAgent{name: "claude-code", onInject: func() { probe("inject claude-code") }}}

	_, err := h.svc.run(context.Background(), installInput{Yes: true})

	require.NoError(t, err)
	assert.Equal(t, []string{
		"pmg config get cloud.enabled",
		"pmg config set cloud.enabled true",
		"pmg setup install",
		"vet endpoint audit --profile work",
		"inject claude-code",
	}, busy)
}

// This CLI cannot keep the entries of a record that a newer CLI wrote. The
// refusal comes before the account changes, so nothing changes.
func TestSetupInstallRefusesASetupRecordOfANewerFormat(t *testing.T) {
	h := newHarness(t, mocks.NewJobSchedulerMock(t))
	record := `{"format": 99, "mcp_entries": {"cursor": "/home/me/.cursor/mcp.json"}}`
	require.NoError(t, os.MkdirAll(filepath.Dir(h.svc.recordPath), 0o700))
	require.NoError(t, os.WriteFile(h.svc.recordPath, []byte(record), 0o600))

	rep, err := h.svc.run(context.Background(), installInput{Yes: true})

	assertRefusal(t, err, issueNewerSetupRecord)
	assert.Nil(t, rep)
	assert.Empty(t, h.cloudFile(t))
	assert.Empty(t, h.run.calls)
	assert.NoDirExists(t, h.svc.inst.Layout.Tools)
	assert.Equal(t, record, readFile(t, h.svc.recordPath))
}
