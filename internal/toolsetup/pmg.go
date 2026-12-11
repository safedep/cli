package toolsetup

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"

	"github.com/safedep/cli/internal/toolcache"
)

var (
	pmgCloudAction = []string{"config", "set", "cloud.enabled", "true"}
	pmgShimsAction = []string{"setup", "install"}
)

// pmg keeps its cloud connection off in its default config. Without it pmg
// does not apply the cloud policy of the tenant.
var pmgAdapter = adapter{
	tool:    "pmg",
	useCase: "packages",
	steps: []step{
		{
			plan:   "turn on the SafeDep Cloud connection of pmg",
			record: pmgCloudAction,
			run:    pmgEnableCloud,
			undo: func(ctx context.Context, s *Service) error {
				return s.runUndo(ctx, "pmg", "config", "set", "cloud.enabled", "false")
			},
		},
		{
			plan:   "install the pmg shims of the package managers",
			record: pmgShimsAction,
			// pmg setup install can fail after it wrote some shims, and
			// pmg setup remove is safe when no shim is there.
			recordFirst: true,
			run: func(ctx context.Context, s *Service) (bool, string, error) {
				return true, "", s.runSetup(ctx, "pmg", pmgShimsAction...)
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
	return true, "", s.runSetup(ctx, "pmg", pmgCloudAction...)
}

// pmg setup info reads the keychain and can start a cloud sync, so the
// status reads the receipt and runs no pmg command. Setup records the shims
// only after the cloud step passed, so the receipt shows the cloud
// connection on when it holds either action.
func pmgStatus(_ context.Context, _ *Service, r toolcache.Receipt) Status {
	st := Status{State: StateReady}
	if hasSetup(r, pmgShimsAction) {
		return st
	}
	if !hasSetup(r, pmgCloudAction) {
		st.add(StateDegraded, Issue{Code: IssueCloudOff, Detail: "the receipt does not show that pmg applies the cloud policy of the tenant", Fix: repairCommand})
	}
	st.add(StateBroken, Issue{Code: IssueSetupStepMissing, Detail: "the receipt of pmg does not record pmg setup install, so the pmg shims are not in place", Fix: repairCommand})
	return st
}
