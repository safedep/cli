package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/safedep/cli/internal/agent"
	agentmocks "github.com/safedep/cli/internal/agent/mocks"
	"github.com/safedep/cli/internal/app"
	cliauth "github.com/safedep/cli/internal/auth"
	"github.com/safedep/cli/internal/config"
	"github.com/safedep/dry/cloud"
	"github.com/safedep/dry/tui/output"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestAPIKeyPlan(t *testing.T) {
	tests := []struct {
		name        string
		flags       loginFlags
		wantCreate  bool
		wantDecider bool
	}{
		{name: "default checks the stored key", flags: loginFlags{}, wantCreate: true, wantDecider: true},
		{name: "--rotate-api-key always creates", flags: loginFlags{rotateAPIKey: true}, wantCreate: true},
		{name: "--no-api-key creates no key", flags: loginFlags{noAPIKey: true}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			create, decide := apiKeyPlan(tc.flags, nil, nil)
			assert.Equal(t, tc.wantCreate, create)
			assert.Equal(t, tc.wantDecider, decide != nil)
		})
	}
}

func TestValidateAPIKeyExpiryDays(t *testing.T) {
	assert.Error(t, validateAPIKeyExpiryDays(loginFlags{apiKeyExpiryDays: 14}))
	assert.NoError(t, validateAPIKeyExpiryDays(loginFlags{apiKeyExpiryDays: 15}))
	assert.NoError(t, validateAPIKeyExpiryDays(loginFlags{apiKeyExpiryDays: 1, noAPIKey: true}))
	assert.NoError(t, validateAPIKeyExpiryDays(loginFlags{apiKeyExpiryDays: 7, rotateAPIKey: true}))
	assert.Error(t, validateAPIKeyExpiryDays(loginFlags{apiKeyExpiryDays: 0, rotateAPIKey: true}))
}

// agentHome is a home folder with four AI agents. Claude Code holds a
// SafeDep MCP server entry with claudeKey of tenant, Gemini CLI holds an
// entry of another tenant, OpenCode holds an entry with no API key that a
// person wrote, and Cursor holds none. A Cursor config that is not JSON
// stands for a config that login cannot update.
func agentHome(t *testing.T, tenant, claudeKey string, brokenCursor bool) (string, []agent.Agent) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	for _, dir := range []string{".claude", ".cursor", ".gemini", filepath.Join(".config", "opencode")} {
		require.NoError(t, os.MkdirAll(filepath.Join(home, dir), 0o700))
	}
	entry := func(name, key, tenant string) []byte {
		return []byte(`{"mcpServers":{"safedep":{"url":"https://mcp.example.test/v1","disabled":true,"timeout":5000,"headers":{` +
			`"Authorization":"Bearer ` + key + `","X-Tenant-ID":"` + tenant + `","X-Endpoint-ID":"ep-1","X-Agent-Name":"` + name + `"}}}}`)
	}
	claude := entry("claude-code", claudeKey, tenant)
	claude = append([]byte(`{"counter":9007199254740993,`), claude[1:]...)
	require.NoError(t, os.WriteFile(filepath.Join(home, ".claude.json"), claude, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(home, ".gemini", "settings.json"), entry("gemini-cli", "sk-other", "other.safedep.io"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(home, ".config", "opencode", "opencode.json"),
		[]byte(`{"mcp":{"safedep":{"type":"remote","url":"https://mcp.example.test/own"}}}`), 0o600))
	if brokenCursor {
		require.NoError(t, os.WriteFile(filepath.Join(home, ".cursor", "mcp.json"), []byte("{"), 0o600))
	}
	return home, agent.NewRegistry()
}

// projectAgent has a relative global config path, as an agent has when the
// home folder is not known. The path is a file of the current folder, such
// as a project, so login must not read or write it.
func projectAgent(t *testing.T) agent.Agent {
	inj := agentmocks.NewGlobalInjectorMock(t)
	// Maybe: login reads no agent when the key did not change. Any read of
	// the entry fails the test, because the mock does not expect it.
	inj.EXPECT().GlobalConfigPath().Return(filepath.Join(".cursor", "mcp.json")).Maybe()
	a := agentmocks.NewAgentMock(t)
	a.EXPECT().AsGlobalInjector().Return(inj, true).Maybe()
	return a
}

// stuckAgent holds a SafeDep MCP server entry of tenant in a config file
// that login can read and cannot write.
func stuckAgent(t *testing.T, tenant string) agent.Agent {
	inj := agentmocks.NewGlobalInjectorMock(t)
	inj.EXPECT().GlobalEntry().Return(&agent.MCPConfig{URL: "https://mcp.example.test/v1",
		Headers: map[string]string{"Authorization": "Bearer sk-old", "X-Tenant-ID": tenant}}, nil)
	inj.EXPECT().SetGlobalHeaders(mock.Anything).Return(errors.New("config is locked"))
	a := agentmocks.NewAgentMock(t)
	a.EXPECT().Name().Return("stuck-agent")
	a.EXPECT().AsGlobalInjector().Return(inj, true)
	inj.EXPECT().GlobalConfigPath().Return(filepath.Join(t.TempDir(), "mcp.json"))
	return a
}

// mcpEntryOf returns the SafeDep MCP server entry of the agent name, or nil.
func mcpEntryOf(t *testing.T, agents []agent.Agent, name string) *agent.MCPConfig {
	t.Helper()
	i := slices.IndexFunc(agents, func(a agent.Agent) bool { return a.Name() == name })
	require.GreaterOrEqual(t, i, 0)
	inj, ok := agents[i].AsGlobalInjector()
	require.True(t, ok)
	entry, err := inj.GlobalEntry()
	require.NoError(t, err)
	return entry
}

// assertMCPEntries checks that the Claude Code entry holds wantKey and keeps
// its URL and endpoint, that the entry of the other tenant and the entry that
// a person wrote stay, and that Cursor got no entry.
func assertMCPEntries(t *testing.T, home string, agents []agent.Agent, tenant, wantKey string) {
	t.Helper()
	claude := mcpEntryOf(t, agents, "claude-code")
	require.NotNil(t, claude)
	assert.Equal(t, agent.MCPConfig{URL: "https://mcp.example.test/v1", Headers: map[string]string{
		"Authorization": "Bearer " + wantKey, "X-Tenant-ID": tenant, "X-Endpoint-ID": "ep-1",
		agent.AgentNameHeader: "claude-code",
	}}, *claude)
	// A setting that the person changed in the entry stays.
	var claudeFile struct {
		MCPServers map[string]map[string]any `json:"mcpServers"`
	}
	raw, err := os.ReadFile(filepath.Join(home, ".claude.json"))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &claudeFile))
	assert.Equal(t, true, claudeFile.MCPServers["safedep"]["disabled"])
	assert.InDelta(t, 5000, claudeFile.MCPServers["safedep"]["timeout"], 0)
	assert.Regexp(t, `"counter":\s*9007199254740993\b`, string(raw), "a number of another tool keeps each digit")
	gemini := mcpEntryOf(t, agents, "gemini-cli")
	require.NotNil(t, gemini)
	assert.Equal(t, "Bearer sk-other", gemini.Headers["Authorization"])
	assert.Equal(t, &agent.MCPConfig{URL: "https://mcp.example.test/own"}, mcpEntryOf(t, agents, "opencode"))
	cursor, err := os.ReadFile(filepath.Join(home, ".cursor", "mcp.json"))
	if !errors.Is(err, os.ErrNotExist) {
		assert.Equal(t, "{", string(cursor), "login must not add an MCP entry to an agent that has none")
	}
}

// TestDeviceLogin runs device login against a file keychain, a fake data
// plane and a bootstrap that calls the key check of login, so it covers what
// login hands the bootstrap, what it saves and what it tells the user. The
// MCP server entries hold a copy of the key, so a new key must reach them or
// the MCP server stops when the old key expires.
func TestDeviceLogin(t *testing.T) {
	const tenant = "acme.safedep.io"
	now := time.Now().UTC().Truncate(time.Second)
	newExpiry := now.Add(90 * 24 * time.Hour)

	tests := []struct {
		name         string
		storedExpiry time.Time
		verifyErr    error
		createErr    error
		pickedTenant string
		brokenCursor bool
		stuckAgent   bool
		profile      string
		wantAPIKey   string
		wantVerified bool
		// entriesKept: the MCP entries keep the old key and tenant.
		entriesKept bool
		wantOutput  []string
	}{
		{
			name:         "replaces an expired stored key and saves the new one",
			storedExpiry: now.Add(-24 * time.Hour),
			wantAPIKey:   "sk-new",
			wantOutput: []string{"Created a new API key: the stored API key expired on",
				"Updated the API key of the SafeDep MCP server for claude-code. Restart claude-code to load it."},
		},
		{
			// An entry keeps its URL, so the key of another tenant must not
			// go to the server of the old tenant. Login names the fix.
			name:         "replaces the key of another tenant",
			storedExpiry: now.Add(60 * 24 * time.Hour),
			pickedTenant: "beta.safedep.io",
			wantAPIKey:   "sk-new",
			entriesKept:  true,
			wantOutput: []string{"The SafeDep MCP server of claude-code still uses the tenant of the old API key. " +
				"Run 'safedep protect mcp install --profile default' to move it to beta.safedep.io"},
		},
		{
			name:         "stores the new key when an MCP entry cannot be updated",
			storedExpiry: now.Add(-24 * time.Hour),
			brokenCursor: true,
			stuckAgent:   true,
			profile:      "work team",
			wantAPIKey:   "sk-new",
			wantOutput: []string{"Could not update the API key of the SafeDep MCP server for cursor",
				"Could not update the API key of the SafeDep MCP server for stuck-agent: config is locked. " +
					"Run 'safedep protect mcp install --profile 'work team'' to fix it",
				"Updated the API key of the SafeDep MCP server for claude-code. Restart claude-code to load it."},
		},
		{
			name:         "keeps a valid stored key and reports a failed check",
			storedExpiry: now.Add(60 * 24 * time.Hour),
			verifyErr:    status.Error(codes.Unavailable, "no route"),
			wantAPIKey:   "sk-old",
			wantVerified: true,
			wantOutput:   []string{"could not verify the stored API key", "Kept the stored API key"},
		},
		{
			name:         "replaces a key that SafeDep Cloud rejects",
			storedExpiry: now.Add(60 * 24 * time.Hour),
			verifyErr:    status.Error(codes.Unauthenticated, "key expired"),
			wantAPIKey:   "sk-new",
			wantVerified: true,
			wantOutput:   []string{"Created a new API key: SafeDep Cloud rejected the stored API key"},
		},
		{
			name:         "saves the OAuth tokens when no key can be created",
			storedExpiry: now.Add(-24 * time.Hour),
			createErr:    status.Error(codes.PermissionDenied, "member role required"),
			wantAPIKey:   "sk-old",
			wantOutput:   []string{"Could not create an API key", "No usable API key: the stored API key expired on"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			picked := tenant
			if tc.pickedTenant != "" {
				picked = tc.pickedTenant
			}
			opts := []cloud.KeychainOption{
				cloud.WithAppName("safedep-cli-test-" + t.Name()),
				cloud.WithInsecureFileFallbackPath(t.TempDir() + "/creds.json"),
			}
			store, err := cloud.NewKeychainCredentialStore(opts...)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, store.Close()) })
			require.NoError(t, cliauth.SaveBootstrapResult(store, "access-old", "refresh-old", &cliauth.BootstrapResult{
				Tenant: tenant, APIKey: "sk-old", APIKeyID: "key-old", APIKeyExpiresAt: tc.storedExpiry,
			}))

			home, agents := agentHome(t, tenant, "sk-old", tc.brokenCursor)
			if tc.stuckAgent {
				agents = append(agents, stuckAgent(t, tenant))
			}
			var verified cliauth.APIKeyInput
			deps := loginDeps{
				agents:       agents,
				store:        func() (cloud.CredentialStore, error) { return store, nil },
				storedAPIKey: func() (*cloud.Credentials, error) { return cliauth.StoredAPIKey(opts) },
				deviceFlow: func(context.Context) (*cliauth.DeviceFlowResult, error) {
					return &cliauth.DeviceFlowResult{AccessToken: "access-new", RefreshToken: "refresh-new"}, nil
				},
				verify: func(_ context.Context, in cliauth.APIKeyInput) error {
					verified = in
					return tc.verifyErr
				},
				// The bootstrap of login after the tenant pick: it keeps the
				// stored key when the check says so, and creates a key
				// otherwise.
				bootstrap: func(ctx context.Context, in cliauth.BootstrapInput) (*cliauth.BootstrapResult, error) {
					res := &cliauth.BootstrapResult{Tenant: picked}
					if in.DecideAPIKey != nil {
						res.APIKeyDecision = in.DecideAPIKey(ctx, picked)
						if res.APIKeyDecision.Keep {
							return res, nil
						}
					}
					if tc.createErr != nil {
						res.APIKeyError = tc.createErr
						return res, nil
					}
					res.APIKey, res.APIKeyID, res.APIKeyExpiresAt = "sk-new", "key-new", newExpiry
					return res, nil
				},
			}

			var stderr bytes.Buffer
			output.SetWriters(io.Discard, &stderr)
			t.Cleanup(func() { output.SetWriters(os.Stdout, os.Stderr) })

			cmd := &cobra.Command{}
			cmd.SetContext(context.Background())
			a := app.New(&config.Config{})
			a.SetProfile(tc.profile)
			err = deviceLogin(cmd, a, loginFlags{tenant: tenant, apiKeyExpiryDays: 90}, deps)
			require.NoError(t, err)

			stored, err := cliauth.StoredAPIKey(opts)
			require.NoError(t, err)
			key, err := stored.GetAPIKey()
			require.NoError(t, err)
			assert.Equal(t, tc.wantAPIKey, key)
			if tc.wantAPIKey == "sk-new" {
				expiresAt, ok := stored.APIKeyExpiresAt()
				require.True(t, ok)
				assert.True(t, newExpiry.Equal(expiresAt))
			}

			tokens, err := cloud.NewKeychainCredentialResolver(cloud.CredentialTypeToken, opts...)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, tokens.Close()) })
			creds, err := tokens.Resolve()
			require.NoError(t, err)
			token, err := creds.GetToken()
			require.NoError(t, err)
			assert.Equal(t, "access-new", token, "login must save the OAuth tokens")

			if tc.wantVerified {
				assert.Equal(t, cliauth.APIKeyInput{APIKey: "sk-old", Tenant: tenant}, verified)
			}
			for _, want := range tc.wantOutput {
				assert.Contains(t, stderr.String(), want)
			}
			// The entries change only with the stored key.
			wantTenant, wantKey := picked, tc.wantAPIKey
			if tc.entriesKept {
				wantTenant, wantKey = tenant, "sk-old"
			}
			assertMCPEntries(t, home, agents, wantTenant, wantKey)
			assert.Equal(t, wantKey == "sk-new", strings.Contains(stderr.String(), "Updated the API key of the SafeDep MCP server"))
		})
	}
}

// A key that a person brings replaces the copies in the MCP server entries
// too, also when the key is of another tenant. Storing the same key again
// changes no agent config, also when an entry holds an older key.
func TestAPIKeyLoginUpdatesTheMCPEntriesOnlyForANewKey(t *testing.T) {
	const tenant = "acme.safedep.io"
	tests := []struct {
		name             string
		storedKey        string
		apiKey           string
		loginTenant      string
		claudeKey        string
		wantClaudeKey    string
		wantClaudeTenant string
		wantOutput       bool
		wantWarning      string
	}{
		{name: "a new key", storedKey: "sk-old", apiKey: "sk-new", loginTenant: tenant, claudeKey: "sk-old",
			wantClaudeKey: "sk-new", wantClaudeTenant: tenant, wantOutput: true},
		// An entry with another key was set on purpose, such as by another
		// profile. setup status reports it.
		{name: "a new key over an older copy of the tenant", storedKey: "sk-old", apiKey: "sk-new", loginTenant: tenant,
			claudeKey: "sk-older", wantClaudeKey: "sk-older", wantClaudeTenant: tenant},
		// A person keeps the key out of the file with a variable.
		{name: "a new key over a variable reference", storedKey: "sk-old", apiKey: "sk-new", loginTenant: tenant,
			claudeKey: "${env:SAFEDEP_API_KEY}", wantClaudeKey: "${env:SAFEDEP_API_KEY}", wantClaudeTenant: tenant},
		// The entry keeps its URL, so the new key of another tenant must not
		// go to the server of the old tenant.
		{name: "a new key of another tenant", storedKey: "sk-old", apiKey: "sk-new", loginTenant: "beta.safedep.io",
			claudeKey: "sk-old", wantClaudeKey: "sk-old", wantClaudeTenant: tenant,
			wantWarning: "The SafeDep MCP server of claude-code still uses the tenant of the old API key. " +
				"Run 'safedep protect mcp install --profile default' to move it to beta.safedep.io"},
		{name: "a first key", apiKey: "sk-new", loginTenant: tenant, claudeKey: "sk-old",
			wantClaudeKey: "sk-old", wantClaudeTenant: tenant},
		{name: "a new key that an entry already holds", storedKey: "sk-old", apiKey: "sk-new", loginTenant: tenant,
			claudeKey: "sk-new", wantClaudeKey: "sk-new", wantClaudeTenant: tenant},
		{name: "the stored key", storedKey: "sk-old", apiKey: "sk-old", loginTenant: tenant, claudeKey: "sk-older",
			wantClaudeKey: "sk-older", wantClaudeTenant: tenant},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			opts := []cloud.KeychainOption{
				cloud.WithAppName("safedep-cli-test-" + t.Name()),
				cloud.WithInsecureFileFallbackPath(t.TempDir() + "/creds.json"),
			}
			store, err := cloud.NewKeychainCredentialStore(opts...)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, store.Close()) })
			if tc.storedKey != "" {
				require.NoError(t, store.SaveAPIKeyCredential(tc.storedKey, tenant))
			}
			home, agents := agentHome(t, tenant, tc.claudeKey, false)
			agents = append(agents, projectAgent(t))
			deps := loginDeps{
				store:        func() (cloud.CredentialStore, error) { return store, nil },
				storedAPIKey: func() (*cloud.Credentials, error) { return cliauth.StoredAPIKey(opts) },
				verify:       func(context.Context, cliauth.APIKeyInput) error { return nil },
				agents:       agents,
			}
			var stderr bytes.Buffer
			output.SetWriters(io.Discard, &stderr)
			t.Cleanup(func() { output.SetWriters(os.Stdout, os.Stderr) })

			cmd := &cobra.Command{}
			cmd.SetContext(context.Background())
			err = apiKeyLogin(cmd, app.New(&config.Config{}), loginFlags{apiKey: true, apiKeyValue: tc.apiKey, tenant: tc.loginTenant}, deps)
			require.NoError(t, err)

			stored, err := cliauth.StoredAPIKey(opts)
			require.NoError(t, err)
			key, err := stored.GetAPIKey()
			require.NoError(t, err)
			assert.Equal(t, tc.apiKey, key)
			assertMCPEntries(t, home, agents, tc.wantClaudeTenant, tc.wantClaudeKey)
			assert.Equal(t, tc.wantOutput, strings.Contains(stderr.String(), "Updated the API key of the SafeDep MCP server"))
			if tc.wantWarning != "" {
				assert.Contains(t, stderr.String(), tc.wantWarning)
			}
		})
	}
}
