package account

import (
	"context"
	"fmt"

	cliauth "github.com/safedep/cli/internal/auth"
)

// IssueAPIKeyRejected is the code of a Refusal for an API key that SafeDep
// Cloud does not accept for its tenant.
const IssueAPIKeyRejected = "API_KEY_REJECTED"

func linkAPIKey(ctx context.Context, deps Deps, key cliauth.APIKeyInput) (*Result, error) {
	accepted, err := deps.Prompts.Confirm([]string{"Store the API key of SAFEDEP_API_KEY for tenant " + key.Tenant})
	if err != nil {
		return nil, err
	}
	if !accepted {
		return nil, ErrDeclined
	}
	if err := deps.VerifyAPIKey(ctx, key); err != nil {
		if cliauth.APIKeyRejected(err) {
			return nil, &Refusal{
				Issue:   IssueAPIKeyRejected,
				Message: fmt.Sprintf("SafeDep Cloud does not accept the API key of SAFEDEP_API_KEY for tenant %s", key.Tenant),
				Fix:     "Set SAFEDEP_API_KEY to a valid key of the tenant in SAFEDEP_TENANT_ID",
			}
		}
		return nil, fmt.Errorf("account: verify the API key: %w", err)
	}
	// The writer of the user cloud file refuses a tenant that it cannot
	// write. It runs first, so that such a tenant leaves the stored key as
	// it was.
	if err := deps.WriteUserCloudFile(key.Tenant); err != nil {
		return nil, err
	}
	if err := cliauth.SaveAPIKey(ctx, deps.Store, key); err != nil {
		return nil, err
	}
	return &Result{Tenant: key.Tenant, Cloud: CloudPlanUnchecked, Issues: []Issue{}}, nil
}
