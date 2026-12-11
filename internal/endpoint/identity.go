package endpoint

import (
	"encoding/base64"
	"fmt"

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

	return agent.MCPConfig{
		URL: mcpURL,
		Headers: map[string]string{
			"Authorization": "Bearer " + apiKey,
			"X-Tenant-ID":   tenantID,
			"X-Endpoint-ID": endpointID,
		},
	}, nil
}
