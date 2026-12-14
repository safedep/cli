package endpoint

import (
	"encoding/base64"
	"fmt"
	"maps"
	"strings"

	"github.com/safedep/cli/internal/agent"
	"github.com/safedep/dry/cloud/endpointsync"
	"github.com/safedep/dry/environment"
	"google.golang.org/protobuf/proto"
)

// DefaultMCPServerURL is the canonical SafeDep MCP endpoint. Both
// `protect mcp install` and `setup mcp install` default to this value;
// a single constant prevents drift between the two commands.
const DefaultMCPServerURL = "https://mcp.safedep.io/model-context-protocol/threats/v1/mcp"

// IdentityResolver returns the identity of this endpoint, the same one that
// the other SafeDep tools send. SAFEDEP_ENDPOINT_ID, a CI job or a Kubernetes
// Pod names the endpoint before the machine id does, so a container with no
// machine id can still set up MCP.
func IdentityResolver() endpointsync.EndpointIdentityResolver {
	return endpointsync.NewDefaultEndpointIdentityResolver("", environment.Detect())
}

// IdentityHeaderValue returns the X-Endpoint-ID header value for the current
// machine: base64(proto.Marshal(EndpointIdentity)). It does not require
// backend registration.
func IdentityHeaderValue(resolver endpointsync.EndpointIdentityResolver) (string, error) {
	identity, err := resolver.Resolve()
	if err != nil {
		return "", fmt.Errorf("endpoint: resolve identity: %w", err)
	}

	b, err := proto.Marshal(identity)
	if err != nil {
		return "", fmt.Errorf("endpoint: marshal identity: %w", err)
	}

	return base64.StdEncoding.EncodeToString(b), nil
}

// The headers of a SafeDep MCP server entry that carry the API key and the
// tenant. The entry holds a copy of the key, so login updates them when it
// stores a new key.
const (
	authorizationHeader = "Authorization"
	tenantHeader        = "X-Tenant-ID"
	bearerPrefix        = "Bearer "
)

// BuildMCPConfig assembles the MCPConfig that agent.InjectAll expects.
// It populates all three SafeDep MCP headers:
//   - Authorization: Bearer <apiKey>
//   - X-Tenant-ID: <tenantID>
//   - X-Endpoint-ID: base64(proto.Marshal(EndpointIdentity))
func BuildMCPConfig(mcpURL, apiKey, tenantID string, resolver endpointsync.EndpointIdentityResolver) (agent.MCPConfig, error) {
	endpointID, err := IdentityHeaderValue(resolver)
	if err != nil {
		return agent.MCPConfig{}, err
	}

	return WithMCPAPIKey(agent.MCPConfig{
		URL:     mcpURL,
		Headers: map[string]string{"X-Endpoint-ID": endpointID},
	}, apiKey, tenantID), nil
}

// MCPAPIKey returns the API key and the tenant that a SafeDep MCP server
// entry carries. ok is false for an entry that has no bearer key or no
// tenant, such as an entry that a person wrote by hand.
func MCPAPIKey(cfg agent.MCPConfig) (apiKey, tenantID string, ok bool) {
	apiKey, hasKey := strings.CutPrefix(cfg.Headers[authorizationHeader], bearerPrefix)
	tenantID = cfg.Headers[tenantHeader]
	if !hasKey || apiKey == "" || tenantID == "" || isVariableReference(apiKey) {
		return "", "", false
	}
	return apiKey, tenantID, true
}

// isVariableReference reports a value that an agent expands when it reads
// the config, such as ${env:SAFEDEP_API_KEY}, $SAFEDEP_API_KEY or
// %SAFEDEP_API_KEY%. A person writes one to keep the key out of the file, so
// the entry holds no key that the CLI can compare or replace.
func isVariableReference(v string) bool {
	return strings.Contains(v, "$") || (len(v) > 1 && strings.HasPrefix(v, "%") && strings.HasSuffix(v, "%"))
}

// WithMCPAPIKey returns a copy of cfg that carries apiKey and tenantID. It
// keeps the URL and the other headers, such as the endpoint identity.
func WithMCPAPIKey(cfg agent.MCPConfig, apiKey, tenantID string) agent.MCPConfig {
	h := make(map[string]string, len(cfg.Headers)+2)
	maps.Copy(h, cfg.Headers)
	h[authorizationHeader] = bearerPrefix + apiKey
	h[tenantHeader] = tenantID
	cfg.Headers = h
	return cfg
}
