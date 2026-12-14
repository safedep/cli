package auth

import (
	"strings"

	"github.com/safedep/cli/internal/agent"
	"github.com/safedep/cli/internal/app"
	cliauth "github.com/safedep/cli/internal/auth"
	"github.com/safedep/cli/internal/endpoint"
	"github.com/safedep/dry/tui"
)

// updateMCPKeys writes the new API key into the SafeDep MCP server entries
// that hold a copy of the key that login replaced. An entry keeps a copy, so
// without this the MCP server stops when the old key expires. Only an entry
// that holds oldKey, or a key of the tenant of next, changes: an entry of
// another tenant belongs to another profile, and an agent with no entry gets
// none. The key is already stored, so a failure only warns.
func updateMCPKeys(agents []agent.Agent, profile, oldKey string, next cliauth.APIKeyInput) {
	var updated []string
	for _, a := range agents {
		changed, err := updateMCPKey(a, oldKey, next)
		switch {
		case err != nil:
			tui.Warning("Could not update the API key of the SafeDep MCP server for %s: %v. Run '%s' to fix it",
				a.Name(), err, app.CommandForProfile("safedep protect mcp install", profile))
		case changed:
			updated = append(updated, a.Name())
		}
	}
	if len(updated) > 0 {
		names := strings.Join(updated, ", ")
		tui.Info("Updated the API key of the SafeDep MCP server for %s. Restart %s to load it.", names, names)
	}
}

func updateMCPKey(a agent.Agent, oldKey string, next cliauth.APIKeyInput) (bool, error) {
	inj, ok := a.AsGlobalInjector()
	if !ok {
		return false, nil
	}
	entry, err := inj.GlobalEntry()
	if err != nil || entry == nil {
		return false, err
	}
	key, tenant, ok := endpoint.MCPAPIKey(*entry)
	if !ok || key == next.APIKey || (key != oldKey && tenant != next.Tenant) {
		return false, nil
	}
	// Only the two credential headers, so a header that changed since the
	// read is not written back.
	if err := inj.SetGlobalHeaders(endpoint.WithMCPAPIKey(agent.MCPConfig{}, next.APIKey, next.Tenant).Headers); err != nil {
		return false, err
	}
	return true, nil
}
