package auth

import (
	"path/filepath"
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
// that holds exactly oldKey for the tenant of next changes. An entry with any
// other value, such as a variable reference or the key of another profile,
// was set on purpose. An entry of oldKey for another tenant would send the
// new key to the URL of that tenant, so login names the fix instead. The key
// is already stored, so a failure only warns.
func updateMCPKeys(agents []agent.Agent, profile, oldKey string, next cliauth.APIKeyInput) {
	install := app.CommandForProfile("safedep protect mcp install", profile)
	var updated []string
	for _, a := range agents {
		result, err := updateMCPKey(a, oldKey, next)
		switch {
		case err != nil:
			tui.Warning("Could not update the API key of the SafeDep MCP server for %s: %v. Run '%s' to fix it",
				a.Name(), err, install)
		case result == mcpOtherTenant:
			tui.Warning("The SafeDep MCP server of %s still uses the tenant of the old API key. Run '%s' to move it to %s",
				a.Name(), install, next.Tenant)
		case result == mcpUpdated:
			updated = append(updated, a.Name())
		}
	}
	if len(updated) > 0 {
		names := strings.Join(updated, ", ")
		tui.Info("Updated the API key of the SafeDep MCP server for %s. Restart %s to load it.", names, names)
	}
}

type mcpResult int

const (
	mcpKept mcpResult = iota
	mcpUpdated
	mcpOtherTenant
)

func updateMCPKey(a agent.Agent, oldKey string, next cliauth.APIKeyInput) (mcpResult, error) {
	inj, ok := a.AsGlobalInjector()
	// A relative path is a file of the current folder, such as a project,
	// when the home folder is not known. Login must not write a key there.
	if !ok || !filepath.IsAbs(inj.GlobalConfigPath()) {
		return mcpKept, nil
	}
	entry, err := inj.GlobalEntry()
	if err != nil || entry == nil {
		return mcpKept, err
	}
	key, tenant, ok := endpoint.MCPAPIKey(*entry)
	if !ok || oldKey == "" || key != oldKey || key == next.APIKey {
		return mcpKept, nil
	}
	if tenant != next.Tenant {
		return mcpOtherTenant, nil
	}
	// Only the two credential headers, so a header that changed since the
	// read is not written back.
	if err := inj.SetGlobalHeaders(endpoint.WithMCPAPIKey(agent.MCPConfig{}, next.APIKey, next.Tenant).Headers); err != nil {
		return mcpKept, err
	}
	return mcpUpdated, nil
}
