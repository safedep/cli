package account

import (
	"context"
	"errors"
	"io"

	"github.com/safedep/cli/internal/app"
	cliauth "github.com/safedep/cli/internal/auth"
	"github.com/safedep/cli/internal/cloudmode"
	"github.com/safedep/dry/cloud"
	"github.com/safedep/dry/log"
)

// NewDeps builds the production Deps from App. stdin answers the email
// verification retry of the device code sign-in. The caller sets
// Prompts.Confirm, because the plan belongs to the caller.
func NewDeps(a *app.App, stdin io.Reader) (Deps, error) {
	// Open the keychain first. A machine with no usable keychain then fails
	// before SafeDep Cloud creates a key that the flow could not store.
	store, err := a.CredentialStore()
	if err != nil {
		return Deps{}, err
	}
	// The store chose its storage when it opened. The user cloud file must
	// name the same storage, so that pmg and vet find the key there.
	storage, err := cloudmode.KeyStorageInUse(a.InsecureKeychainFallback())
	if err != nil {
		return Deps{}, err
	}
	return Deps{
		Store:        store,
		Stored:       func() (*Session, error) { return storedSignIn(a) },
		StoredAPIKey: a.StoredAPIKey,
		VerifyAPIKey: cliauth.VerifyAPIKey,
		DeviceFlow: func(ctx context.Context) (*cliauth.DeviceFlowResult, error) {
			return cliauth.RunDeviceFlow(ctx, cliauth.PrintVerification, cliauth.EmailVerificationRetry(stdin))
		},
		ConnFor:        cliauth.DialControlPlane,
		CheckUserScope: cloudmode.CheckUserScope,
		WriteUserCloudFile: func(tenant string) error {
			return cloudmode.WriteUserCloudFile(tenant, storage)
		},
		Prompts: Prompts{
			SignUp: func(accessToken string) (*cliauth.RegistrationInput, error) {
				return cliauth.NewRegistrationPrompter(accessToken)()
			},
			Tenant:  cliauth.PromptTenantPicker,
			Billing: PromptBillingDetails,
		},
	}, nil
}

// storedSignIn returns the stored OAuth sign-in, refreshed when it expired.
// A missing or expired sign-in is no session: the flow then runs the device
// code sign-in, or refuses without a terminal.
func storedSignIn(a *app.App) (*Session, error) {
	token, err := a.ControlPlaneToken()
	if errors.Is(err, cloud.ErrMissingCredentials) {
		return nil, nil
	}
	if err != nil {
		log.Warnf("account: the stored sign-in cannot be used: %v", err)
		return nil, nil
	}
	resolver, err := a.TokenResolver()
	if err != nil {
		return nil, err
	}
	creds, err := resolver.Resolve()
	if err != nil {
		return nil, err
	}
	tenant, err := creds.GetTenantDomain()
	if err != nil {
		log.Debugf("account: stored sign-in has no tenant: %v", err)
		return nil, nil
	}
	return &Session{AccessToken: token, Tenant: tenant}, nil
}
