package setup

import (
	"errors"

	"github.com/safedep/dry/cloud/endpointsync"
	"github.com/safedep/dry/environment"

	"github.com/safedep/cli/internal/account"
)

const (
	issueInvalidEndpointID  = "INVALID_ENDPOINT_ID"
	issueEndpointIDRequired = "ENDPOINT_ID_REQUIRED"
)

// endpointIdentity is the endpoint id that the tools of this user send, and
// where it comes from.
type endpointIdentity struct {
	// ID is empty when the host name and the machine id name the endpoint.
	ID     string `json:"id,omitempty"`
	Source string `json:"source"`
}

var endpointSourceLabels = map[endpointsync.EndpointIDSource]string{
	endpointsync.EndpointIDSourceTool:          "--endpoint-id",
	endpointsync.EndpointIDSourceVariable:      endpointsync.EndpointIDEnvVar,
	endpointsync.EndpointIDSourceUserCloudFile: "user cloud file",
	endpointsync.EndpointIDSourceCI:            "CI job",
	endpointsync.EndpointIDSourceKubernetes:    "Kubernetes Pod",
}

func (e endpointIdentity) label() string {
	if e.ID == "" {
		return "host name and machine id"
	}
	source, ok := endpointSourceLabels[endpointsync.EndpointIDSource(e.Source)]
	if !ok {
		source = e.Source
	}
	return e.ID + " (" + source + ")"
}

// endpointResolver resolves the endpoint id as every SafeDep tool does, and
// checks that the identity of the endpoint can be built from it.
type endpointResolver struct {
	env *environment.Environment
	// identity builds the identity of an endpoint id. Tests replace it,
	// because the identity of an empty id reads the machine id of the host.
	identity func(id string) endpointsync.EndpointIdentityResolver
}

func newEndpointResolver() endpointResolver {
	return endpointResolver{
		env: environment.Detect(),
		identity: func(id string) endpointsync.EndpointIdentityResolver {
			return endpointsync.NewEndpointIdentityResolver(endpointsync.WithEndpointID(id))
		},
	}
}

// resolve returns the endpoint of toolID, the value of --endpoint-id, or of
// the sources that every tool reads when it is empty. dry uses a tool id as
// given, so resolve checks it. Without an endpoint, pmg and vet cannot sync
// and the MCP entries cannot name the endpoint, so a missing or invalid id is
// a *account.Refusal.
func (r endpointResolver) resolve(toolID string) (endpointIdentity, error) {
	if toolID != "" {
		if err := endpointsync.ValidateEndpointID(toolID); err != nil {
			return endpointIdentity{}, &account.Refusal{Issue: issueInvalidEndpointID,
				Message: "--endpoint-id: " + err.Error(), Fix: "Pass a valid name of this endpoint to --endpoint-id"}
		}
	}
	resolved, err := endpointsync.ResolveEndpointID(toolID, r.env)
	if err != nil {
		return endpointIdentity{}, &account.Refusal{Issue: issueInvalidEndpointID,
			Message: "The endpoint id is not valid: " + err.Error(),
			Fix:     "Pass a valid name of this endpoint to --endpoint-id, or set " + endpointsync.EndpointIDEnvVar}
	}
	if _, err := r.identity(resolved.ID).Resolve(); err != nil {
		if errors.Is(err, endpointsync.ErrNoMachineID) {
			return endpointIdentity{}, &account.Refusal{Issue: issueEndpointIDRequired,
				Message: "Nothing names this endpoint, and the host has no machine id, as in a container",
				Fix:     "Name the endpoint with --endpoint-id <name> or " + endpointsync.EndpointIDEnvVar + ", then run the command again"}
		}
		return endpointIdentity{}, err
	}
	return endpointIdentity{ID: resolved.ID, Source: string(resolved.Source)}, nil
}
