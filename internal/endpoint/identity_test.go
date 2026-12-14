package endpoint

import (
	"encoding/base64"
	"errors"
	"testing"

	controltowerv1 "buf.build/gen/go/safedep/api/protocolbuffers/go/safedep/messages/controltower/v1"
	"github.com/safedep/cli/internal/agent"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

type fakeResolver struct {
	identity *controltowerv1.EndpointIdentity
	err      error
}

func (f *fakeResolver) Resolve() (*controltowerv1.EndpointIdentity, error) {
	return f.identity, f.err
}

func TestBuildMCPConfig(t *testing.T) {
	identity := &controltowerv1.EndpointIdentity{
		Identifier: "my-machine",
		MachineId:  "abc123",
	}

	t.Run("populates all three headers", func(t *testing.T) {
		resolver := &fakeResolver{identity: identity}

		cfg, err := BuildMCPConfig("https://mcp.safedep.io/", "key123", "tenant-1", resolver)
		require.NoError(t, err)

		assert.Equal(t, "https://mcp.safedep.io/", cfg.URL)
		assert.Equal(t, "Bearer key123", cfg.Headers["Authorization"])
		assert.Equal(t, "tenant-1", cfg.Headers["X-Tenant-ID"])
		assert.NotEmpty(t, cfg.Headers["X-Endpoint-ID"])
	})

	t.Run("X-Endpoint-ID is valid base64 that decodes to the identity", func(t *testing.T) {
		resolver := &fakeResolver{identity: identity}

		cfg, err := BuildMCPConfig("https://mcp.safedep.io/", "k", "t", resolver)
		require.NoError(t, err)

		raw, err := base64.StdEncoding.DecodeString(cfg.Headers["X-Endpoint-ID"])
		require.NoError(t, err)

		var decoded controltowerv1.EndpointIdentity
		require.NoError(t, proto.Unmarshal(raw, &decoded))
		assert.Equal(t, identity.Identifier, decoded.Identifier)
		assert.Equal(t, identity.MachineId, decoded.MachineId)
	})

	t.Run("returns error when resolver fails", func(t *testing.T) {
		resolver := &fakeResolver{err: errors.New("no machine id")}
		_, err := BuildMCPConfig("https://mcp.safedep.io/", "k", "t", resolver)
		require.Error(t, err)
	})
}

func TestIdentityHeaderValue(t *testing.T) {
	t.Run("returns base64-encoded proto-marshaled identity", func(t *testing.T) {
		identity := &controltowerv1.EndpointIdentity{
			Identifier: "my-machine",
			MachineId:  "abc123",
		}
		resolver := &fakeResolver{identity: identity}

		got, err := IdentityHeaderValue(resolver)
		require.NoError(t, err)

		// Decode and verify round-trip.
		raw, err := base64.StdEncoding.DecodeString(got)
		require.NoError(t, err)

		var decoded controltowerv1.EndpointIdentity
		require.NoError(t, proto.Unmarshal(raw, &decoded))
		assert.Equal(t, identity.Identifier, decoded.Identifier)
		assert.Equal(t, identity.MachineId, decoded.MachineId)
	})

	t.Run("returns error when resolver fails", func(t *testing.T) {
		resolver := &fakeResolver{err: errors.New("no machine id")}
		_, err := IdentityHeaderValue(resolver)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "resolve identity")
	})

	t.Run("produces stable output for same identity", func(t *testing.T) {
		identity := &controltowerv1.EndpointIdentity{
			Identifier: "stable-host",
			MachineId:  "xyz789",
		}
		resolver := &fakeResolver{identity: identity}

		a, err := IdentityHeaderValue(resolver)
		require.NoError(t, err)
		b, err := IdentityHeaderValue(resolver)
		require.NoError(t, err)

		assert.Equal(t, a, b)
	})
}

// The MCP header must name the same endpoint as the other SafeDep tools. In a
// container with no machine id, SAFEDEP_ENDPOINT_ID is the fix that the error
// names, so the CLI must read it.
func TestMCPConfigNamesTheEndpointFromSafeDepEndpointID(t *testing.T) {
	t.Setenv("SAFEDEP_ENDPOINT_ID", "runner-7")

	cfg, err := BuildMCPConfig(DefaultMCPServerURL, "k", "t", IdentityResolver())
	require.NoError(t, err)

	raw, err := base64.StdEncoding.DecodeString(cfg.Headers["X-Endpoint-ID"])
	require.NoError(t, err)
	var decoded controltowerv1.EndpointIdentity
	require.NoError(t, proto.Unmarshal(raw, &decoded))
	assert.Equal(t, "runner-7", decoded.GetIdentifier())
}

// Login replaces the key only in an entry that carries a SafeDep API key, so
// an entry that a person wrote with other headers stays as it is.
func TestMCPAPIKeyReadsOnlyAnEntryWithABearerKeyAndATenant(t *testing.T) {
	tests := []struct {
		name       string
		headers    map[string]string
		wantKey    string
		wantTenant string
		wantOK     bool
	}{
		{name: "an entry that SafeDep wrote", headers: map[string]string{"Authorization": "Bearer sk-1", "X-Tenant-ID": "acme"},
			wantKey: "sk-1", wantTenant: "acme", wantOK: true},
		{name: "no headers"},
		{name: "another scheme", headers: map[string]string{"Authorization": "Token sk-1", "X-Tenant-ID": "acme"}},
		{name: "an empty key", headers: map[string]string{"Authorization": "Bearer ", "X-Tenant-ID": "acme"}},
		{name: "no tenant", headers: map[string]string{"Authorization": "Bearer sk-1"}},
		// A variable keeps the key out of the file, so the entry holds no key.
		{name: "a variable reference", headers: map[string]string{"Authorization": "Bearer ${env:SAFEDEP_API_KEY}", "X-Tenant-ID": "acme"}},
		{name: "a shell variable", headers: map[string]string{"Authorization": "Bearer $SAFEDEP_API_KEY", "X-Tenant-ID": "acme"}},
		{name: "a Windows variable", headers: map[string]string{"Authorization": "Bearer %SAFEDEP_API_KEY%", "X-Tenant-ID": "acme"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			key, tenant, ok := MCPAPIKey(agent.MCPConfig{URL: "https://mcp.example.test", Headers: tc.headers})
			assert.Equal(t, tc.wantKey, key)
			assert.Equal(t, tc.wantTenant, tenant)
			assert.Equal(t, tc.wantOK, ok)
		})
	}
}

// The headers come from a config file that a person can edit. A key that
// login writes must read back as the same key, and the other headers and the
// map of the caller must stay.
func FuzzMCPAPIKey(f *testing.F) {
	f.Add("Bearer sk-1", "acme", "sk-2", "beta")
	f.Add("", "", "sk-2", "beta")
	f.Add("Token x", "acme", "", "")
	f.Add("Bearer ", "acme", "Bearer x", "t")
	f.Fuzz(func(t *testing.T, auth, tenant, newKey, newTenant string) {
		headers := map[string]string{"Authorization": auth, "X-Tenant-ID": tenant, "X-Endpoint-ID": "ep-1"}
		cfg := agent.MCPConfig{URL: "https://mcp.example.test", Headers: headers}

		if key, gotTenant, ok := MCPAPIKey(cfg); ok {
			assert.Equal(t, auth, "Bearer "+key)
			assert.Equal(t, tenant, gotTenant)
			assert.NotEmpty(t, key)
			assert.NotEmpty(t, gotTenant)
		}

		updated := WithMCPAPIKey(cfg, newKey, newTenant)
		key, gotTenant, ok := MCPAPIKey(updated)
		// A real API key never holds a variable reference.
		assert.Equal(t, newKey != "" && newTenant != "" && !isVariableReference(newKey), ok)
		if ok {
			assert.Equal(t, newKey, key)
			assert.Equal(t, newTenant, gotTenant)
		}
		assert.Equal(t, cfg.URL, updated.URL)
		assert.Equal(t, "ep-1", updated.Headers["X-Endpoint-ID"])
		assert.Equal(t, auth, headers["Authorization"], "the map of the caller must not change")
	})
}
