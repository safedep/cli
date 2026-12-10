package toolsetup

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"

	"github.com/safedep/cli/internal/orchestrator"
)

// pmg keeps its cloud connection off in its default config. Without it pmg
// does not apply the cloud policy of the tenant.
var pmgAdapter = adapter{
	tool:    "pmg",
	useCase: "packages",
	steps: []step{
		{
			plan:   "pmg config set cloud.enabled true",
			record: []string{"config", "set", "cloud.enabled", "true"},
			run:    pmgEnableCloud,
			undo: func(ctx context.Context, s *Service) error {
				return s.runUndo(ctx, "pmg", "config", "set", "cloud.enabled", "false")
			},
		},
		{
			plan:   "pmg setup install",
			record: []string{"setup", "install"},
			// pmg setup install can fail after it wrote some shims, and
			// pmg setup remove is safe when no shim is there.
			recordFirst: true,
			run: func(ctx context.Context, s *Service) (bool, string, error) {
				return true, "", s.runSetup(ctx, "pmg", "setup", "install")
			},
			undo: func(ctx context.Context, s *Service) error {
				return s.runUndo(ctx, "pmg", "setup", "remove")
			},
		},
	},
	status: pmgStatus,
}

// An uninstall must never turn off a cloud connection that the user turned on.
func pmgEnableCloud(ctx context.Context, s *Service) (bool, string, error) {
	res, err := s.run.Run(ctx, s.setupCommand("pmg", "config", "get", "cloud.enabled"))
	if err != nil {
		return false, "", err
	}
	var enabled bool
	if err := json.Unmarshal(bytes.TrimSpace(res.Stdout), &enabled); err != nil {
		return false, "", fmt.Errorf("read cloud.enabled: %w", err)
	}
	if enabled {
		return false, "", nil
	}
	return true, "", s.runSetup(ctx, "pmg", "config", "set", "cloud.enabled", "true")
}

type pmgReport struct {
	Health string `json:"health"`
	Cloud  *struct {
		Enabled bool `json:"enabled"`
	} `json:"cloud"`
	Checks []struct {
		Name    string `json:"name"`
		Status  string `json:"status"`
		Message string `json:"message"`
		Fix     string `json:"fix"`
	} `json:"checks"`
}

var pmgHealth = map[string]State{"protected": StateReady, "degraded": StateDegraded, "unprotected": StateBroken}

// The PATH of the current shell shows whether the pmg shims cover it.
func pmgStatus(ctx context.Context, s *Service) Status {
	st := Status{State: StateReady}
	res, err := s.run.Run(ctx, orchestrator.Command{Path: s.binary("pmg"), Args: []string{"setup", "info", "--json"}})
	var report pmgReport
	if err == nil {
		err = json.Unmarshal(res.Stdout, &report)
	}
	if err != nil {
		st.add(StateBroken, Issue{Code: IssueToolStatusFailed, Detail: err.Error(), Fix: "pmg setup doctor"})
		return st
	}
	state, ok := pmgHealth[report.Health]
	if !ok {
		state = StateBroken
	}
	st.State = state
	for _, c := range report.Checks {
		if c.Status == "warn" || c.Status == "fail" {
			st.Issues = append(st.Issues, Issue{Code: c.Name, Detail: c.Message, Fix: c.Fix})
		}
	}
	if report.Cloud == nil || !report.Cloud.Enabled {
		st.add(StateDegraded, Issue{Code: IssueCloudOff, Detail: "pmg does not apply the cloud policy of the tenant", Fix: repairCommand})
	}
	return st
}
