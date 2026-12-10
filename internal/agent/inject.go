package agent

import (
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
)

// AgentNameHeader carries the agent slug (e.g. "claude-code") to the MCP
// server, which uses it to attribute requests to a specific agent.
const AgentNameHeader = "X-Agent-Name"

// InjectAll injects the SafeDep MCP config into every detected agent.
// workspaceDir="" skips workspace injection. Best-effort: all agents
// are attempted; errors are accumulated.
func InjectAll(agents []Agent, cfg MCPConfig, workspaceDir string) error {
	var errs []error

	for _, a := range agents {
		if !a.Detected() {
			continue
		}

		// Clone the headers so each agent gets its own name without mutating
		// the caller's shared map.
		ac := withAgentName(cfg, a.Name())

		if inj, ok := a.AsGlobalInjector(); ok {
			if err := inj.InjectGlobal(ac); err != nil {
				errs = append(errs, err)
			}
		}

		if workspaceDir != "" {
			if inj, ok := a.AsWorkspaceInjector(); ok {
				if err := inj.InjectWorkspace(workspaceDir, ac); err != nil {
					errs = append(errs, err)
				}
			}
		}
	}

	return errors.Join(errs...)
}

// withAgentName returns a copy of cfg with AgentNameHeader set to name,
// cloning Headers so the caller's map is never mutated.
func withAgentName(cfg MCPConfig, name string) MCPConfig {
	h := make(map[string]string, len(cfg.Headers)+1)
	maps.Copy(h, cfg.Headers)
	h[AgentNameHeader] = name
	cfg.Headers = h
	return cfg
}

// RemoveAll removes the SafeDep MCP config from every detected agent.
// Same error semantics as InjectAll.
func RemoveAll(agents []Agent, workspaceDir string) error {
	var errs []error

	for _, a := range agents {
		if !a.Detected() {
			continue
		}

		if inj, ok := a.AsGlobalInjector(); ok {
			if err := inj.RemoveGlobal(); err != nil {
				errs = append(errs, err)
			}
		}

		if workspaceDir != "" {
			if inj, ok := a.AsWorkspaceInjector(); ok {
				if err := inj.RemoveWorkspace(workspaceDir); err != nil {
					errs = append(errs, err)
				}
			}
		}
	}

	return errors.Join(errs...)
}

// RemoveGlobalAt removes the SafeDep MCP server entry of the agent name from
// the global config file at path, also when the agent is no longer detected.
// It fails when no agent has that name, when the agent keeps its global
// config in another file, or when the entry is still there after the remove.
func RemoveGlobalAt(agents []Agent, name, path string) error {
	i := slices.IndexFunc(agents, func(a Agent) bool { return a.Name() == name })
	if i < 0 {
		return fmt.Errorf("agent: no agent is named %q, so the SafeDep MCP server entry in %s stays", name, path)
	}
	inj, ok := agents[i].AsGlobalInjector()
	if !ok {
		return fmt.Errorf("agent: %s has no global config, so the SafeDep MCP server entry in %s stays", name, path)
	}
	if current := inj.GlobalConfigPath(); filepath.Clean(current) != filepath.Clean(path) {
		return fmt.Errorf("agent: the global config of %s is now %s, so the SafeDep MCP server entry in %s stays", name, current, path)
	}
	if err := inj.RemoveGlobal(); err != nil {
		return err
	}
	configured, err := inj.GlobalConfigured()
	if err != nil {
		return err
	}
	if configured {
		return fmt.Errorf("agent: the SafeDep MCP server entry of %s is still in %s", name, path)
	}
	return nil
}
