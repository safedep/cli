package account

import (
	"context"
	"fmt"
	"time"

	cliauth "github.com/safedep/cli/internal/auth"
)

// IssueAPIKeyRejected is the code of a Refusal for a stored API key that
// SafeDep Cloud does not accept for its tenant.
const IssueAPIKeyRejected = "API_KEY_REJECTED"

func storedAPIKey(deps Deps) (*cliauth.APIKeyInput, error) {
	key, err := deps.StoredAPIKey()
	if err != nil || key == nil {
		return nil, err
	}
	tenant, err := key.GetTenantDomain()
	if err != nil {
		return nil, err
	}
	if tenant == "" || !usableAPIKey(key, tenant, time.Now()) {
		return nil, nil
	}
	apiKey, err := key.GetAPIKey()
	if err != nil {
		return nil, err
	}
	return &cliauth.APIKeyInput{APIKey: apiKey, Tenant: tenant}, nil
}

func linkAPIKey(ctx context.Context, in Input, deps Deps, key cliauth.APIKeyInput) (*Result, error) {
	if err := deps.VerifyAPIKey(ctx, key); err != nil {
		if cliauth.APIKeyRejected(err) {
			return nil, &Refusal{
				Issue:   IssueAPIKeyRejected,
				Message: fmt.Sprintf("SafeDep Cloud does not accept the stored API key for tenant %s", key.Tenant),
				Fix:     "Run `safedep auth login --api-key` with a valid key, then run the command again",
			}
		}
		return nil, fmt.Errorf("account: verify the stored API key: %w", err)
	}
	accepted, err := deps.Prompts.Confirm([]string{tenantPlanLine(key.Tenant)})
	if err != nil {
		return nil, err
	}
	if !accepted {
		return nil, ErrDeclined
	}
	if err := deps.WriteUserCloudFile(key.Tenant); err != nil {
		return nil, err
	}
	res := &Result{Tenant: key.Tenant, Cloud: CloudPlanUnchecked, Issues: []Issue{}}
	if in.StartTrial {
		res.Issues = append(res.Issues, Issue{
			Code:    IssueTrialNotStarted,
			Message: "An API key cannot start the trial",
			Fix:     "safedep auth login",
		})
	}
	return res, nil
}
