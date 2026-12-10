package account

import (
	"context"
	"fmt"
	"time"

	cliauth "github.com/safedep/cli/internal/auth"
	"github.com/safedep/dry/cloud"
	"github.com/safedep/dry/tui"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// session is the signed-in person and the tenant that the flow works on.
type session struct {
	token  string
	tenant string
	owner  bool
	// fresh is true when this run did the device code sign-in.
	fresh bool
}

// signIn uses the stored sign-in when it is complete. Otherwise it runs the
// device code sign-in, creates a tenant when the account has none, and saves
// the tokens and an API key. pmg and vet read that key from the keychain.
func signIn(ctx context.Context, in Input, deps Deps) (*session, error) {
	sess, hint, err := storedSession(ctx, deps)
	if err != nil {
		return nil, err
	}
	if sess != nil {
		return sess, nil
	}
	if !in.Interactive {
		return nil, signInRefusal("No complete SafeDep sign-in is stored for this profile, and the device code sign-in needs a terminal")
	}

	tokens, err := deps.DeviceFlow(ctx)
	if err != nil {
		return nil, err
	}

	boot, err := cliauth.PostOAuthBootstrap(ctx, cliauth.BootstrapInput{
		AccessToken:          tokens.AccessToken,
		PreferredTenant:      hint,
		CreateAPIKey:         true,
		APIKeyExpiryDays:     cliauth.DefaultAPIKeyExpiryDays,
		APIKeyName:           cliauth.APIKeyName(cliauth.Hostname(), time.Now()),
		DecideAPIKey:         decideAPIKey(deps),
		Picker:               tenantPicker(in, deps),
		RegistrationPrompter: signUp(in, deps, tokens.AccessToken),
		ConnFor:              deps.ConnFor,
	})
	if err != nil {
		return nil, err
	}

	if err := cliauth.SaveBootstrapResult(deps.Store, tokens.AccessToken, tokens.RefreshToken, boot); err != nil {
		return nil, err
	}
	if boot.APIKeyError != nil {
		return nil, fmt.Errorf("account: signed in to %s, but no API key could be created: %w", boot.Tenant, boot.APIKeyError)
	}
	if boot.APIKeyDecision.Warning != "" {
		tui.Warning("%s", boot.APIKeyDecision.Warning)
	}

	tui.Success("Signed in to %s.", boot.Tenant)
	return &session{token: tokens.AccessToken, tenant: boot.Tenant, owner: boot.Owner, fresh: true}, nil
}

// storedSession returns the stored sign-in when it is complete: a token, a
// tenant that the person can still reach, and an API key of that tenant
// that has not expired and that SafeDep Cloud accepts. Without a usable key,
// pmg and vet cannot reach SafeDep Cloud, so the flow signs in again. hint is
// the stored tenant, so that a new sign-in picks it again.
func storedSession(ctx context.Context, deps Deps) (sess *session, hint string, err error) {
	stored, err := deps.Stored()
	if err != nil || stored == nil {
		return nil, "", err
	}

	key, err := deps.StoredAPIKey()
	if err != nil {
		return nil, "", err
	}
	if !usableAPIKey(key, stored.Tenant, time.Now()) {
		return nil, stored.Tenant, nil
	}
	apiKey, err := key.GetAPIKey()
	if err != nil {
		return nil, stored.Tenant, nil
	}
	if err := deps.VerifyAPIKey(ctx, cliauth.APIKeyInput{APIKey: apiKey, Tenant: stored.Tenant}); err != nil {
		if cliauth.APIKeyRejected(err) {
			return nil, stored.Tenant, nil
		}
		tui.Warning("Could not verify the stored API key: %v", err)
	}

	tenants, err := cliauth.ListTenants(ctx, deps.ConnFor, stored.AccessToken)
	if status.Code(err) == codes.Unauthenticated {
		// A valid API key says nothing about the stored sign-in token, which
		// can expire or be revoked. The flow signs in again.
		return nil, stored.Tenant, nil
	}
	if err != nil {
		return nil, "", err
	}
	for _, t := range tenants {
		if t.Domain != stored.Tenant {
			continue
		}
		if sess == nil {
			sess = &session{token: stored.AccessToken, tenant: stored.Tenant}
		}
		sess.owner = sess.owner || t.Owner
	}
	return sess, stored.Tenant, nil
}

func usableAPIKey(key *cloud.Credentials, tenant string, now time.Time) bool {
	if key == nil {
		return false
	}
	if keyTenant, err := key.GetTenantDomain(); err != nil || keyTenant != tenant {
		return false
	}
	expiresAt, _ := key.APIKeyExpiresAt()
	return cliauth.APIKeyStateAt(true, expiresAt, now) != cliauth.APIKeyExpired
}

// decideAPIKey keeps a valid stored key of the picked tenant, as auth login
// does, so that a second sign-in does not add a key on each run.
func decideAPIKey(deps Deps) func(context.Context, string) cliauth.APIKeyDecision {
	return func(ctx context.Context, tenant string) cliauth.APIKeyDecision {
		stored, err := deps.StoredAPIKey()
		if err != nil {
			return cliauth.APIKeyDecision{Reason: fmt.Sprintf("the stored API key cannot be read: %v", err)}
		}
		return cliauth.DecideStoredAPIKey(ctx, stored, tenant, time.Now(), deps.VerifyAPIKey)
	}
}

func tenantPicker(in Input, deps Deps) cliauth.TenantPicker {
	if prompting(in) {
		return deps.Prompts.Tenant
	}
	return func([]string) (string, error) {
		return "", signInRefusal("The account has more than one tenant, and the choice of the tenant needs a prompt")
	}
}

// signUp creates no tenant without a prompt: a tenant gets its name and its
// domain from the person.
func signUp(in Input, deps Deps, accessToken string) func() (*cliauth.RegistrationInput, error) {
	if !prompting(in) {
		return func() (*cliauth.RegistrationInput, error) {
			return nil, signInRefusal("The account has no tenant, and a new tenant needs a prompt")
		}
	}
	return func() (*cliauth.RegistrationInput, error) {
		return deps.Prompts.SignUp(accessToken)
	}
}

func signInRefusal(message string) *Refusal {
	return &Refusal{
		Issue:   IssueSignInRequired,
		Message: message,
		Fix:     "Run `safedep auth login` in a terminal, then run the command again",
	}
}
