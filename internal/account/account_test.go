package account

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"testing"
	"time"

	msgv1 "buf.build/gen/go/safedep/api/protocolbuffers/go/safedep/messages/controltower/v1"
	ctv1 "buf.build/gen/go/safedep/api/protocolbuffers/go/safedep/services/controltower/v1"
	cliauth "github.com/safedep/cli/internal/auth"
	"github.com/safedep/cli/internal/cloudmode"
	"github.com/safedep/cli/internal/testutil/controlplane"
	"github.com/safedep/dry/cloud"
	"github.com/safedep/dry/tui/output"
	"github.com/safedep/dry/usefulerror"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const acme = "acme.safedep.io"

var fullBilling = BillingDetails{
	Name: "Acme", Phone: "+1 555 0100", Country: "US", State: "CA", City: "San Jose", Postal: "95113", Line1: "1 Main St",
}

func free() msgv1.SubscriptionAccountStatus {
	return msgv1.SubscriptionAccountStatus_SUBSCRIPTION_ACCOUNT_STATUS_FREE
}

// TestEnsure runs the account flow against a file keychain and an in-process
// control plane. Each case checks what the flow returns, and what it changed
// in SafeDep Cloud and in the keychain.
func TestEnsure(t *testing.T) {
	trialLine := []string{"Start the 30-day SafeDep trial for " + acme}
	signInLine := []string{SignInPlanLine}
	tenantLine := []string{"Use the SafeDep Cloud tenant " + acme}
	tenantAndTrialLines := []string{tenantLine[0], trialLine[0]}
	freeFeatures := []msgv1.Feature{msgv1.Feature_FEATURE_STANDARD_DASHBOARD, msgv1.Feature_FEATURE_TOOL_SYNC}
	allFeatures := []msgv1.Feature{msgv1.Feature_FEATURE_ENDPOINT_SYNC, msgv1.Feature_FEATURE_POLICY_MANAGEMENT}
	notInPlan := []string{"PLAN_FEATURE_MISSING endpoint-sync safedep subscription create",
		"PLAN_FEATURE_MISSING policy-management safedep subscription create"}

	tests := []struct {
		name        string
		in          Input
		stored      bool // a complete sign-in of acme is in the keychain
		keyOnly     bool // only an API key of acme is in the keychain
		verifyErr   error
		tenant      *controlplane.Tenant
		activateErr error
		refusal     string
		billing     *BillingDetails // what the billing prompt returns, when not fullBilling
		late        bool
		declineAt   int  // the confirmation that the person does not accept, from 1
		noCloudFile bool // the flow stops after the person accepts the plan
		writeErr    error
		managed     bool

		wantRefusal    string
		wantFix        string
		wantErr        error
		wantCode       string
		wantErrText    string
		wantKept       string // the code of an error after a new sign-in that stays
		wantResult     *Result
		wantIssues     []string
		wantConfirms   [][]string
		wantTrials     []string
		wantBilling    []BillingDetails
		wantDeviceFlow int
		wantOnboarded  int
		wantNewAPIKey  bool
	}{
		{
			name:   "a tenant with a subscription gets no trial",
			in:     Input{Interactive: true},
			stored: true,
			tenant: &controlplane.Tenant{Owner: true, Status: msgv1.SubscriptionAccountStatus_SUBSCRIPTION_ACCOUNT_STATUS_ACTIVE,
				Features: allFeatures},
			wantResult:   &Result{Tenant: acme, Owner: true, Subscription: "active", Cloud: CloudLinked},
			wantConfirms: [][]string{tenantLine},
		},
		{
			name:         "an Owner of a tenant with no subscription starts the trial in the plan",
			in:           Input{Interactive: true},
			stored:       true,
			tenant:       &controlplane.Tenant{Owner: true, Status: free(), Features: freeFeatures},
			wantResult:   &Result{Tenant: acme, Owner: true, Subscription: "active-trial", TrialStarted: true, Cloud: CloudLinked},
			wantConfirms: [][]string{tenantAndTrialLines},
			wantTrials:   []string{acme},
			wantBilling:  []BillingDetails{fullBilling},
		},
		{
			name: "a new account signs up, owns the new tenant and starts the trial",
			in:   Input{Interactive: true},
			wantResult: &Result{Tenant: acme, Owner: true, SignedIn: true, Subscription: "active-trial",
				TrialStarted: true, Cloud: CloudLinked},
			wantConfirms:   [][]string{signInLine, trialLine},
			wantTrials:     []string{acme},
			wantBilling:    []BillingDetails{fullBilling},
			wantDeviceFlow: 1,
			wantOnboarded:  1,
			wantNewAPIKey:  true,
		},
		{
			name:         "a trial that SafeDep Cloud refuses is an issue, not an error",
			in:           Input{Interactive: true},
			stored:       true,
			tenant:       &controlplane.Tenant{Owner: true, Status: free(), Features: freeFeatures, BillingProfile: true},
			activateErr:  status.Error(codes.AlreadyExists, "trial already used"),
			wantResult:   &Result{Tenant: acme, Owner: true, Subscription: "free", Cloud: CloudNotInPlan},
			wantIssues:   append([]string{"TRIAL_USED  safedep subscription create"}, notInPlan...),
			wantConfirms: [][]string{tenantAndTrialLines},
		},
		{
			name:         "a trial that SafeDep Cloud refuses for the role names the Owner command",
			in:           Input{Interactive: true},
			stored:       true,
			tenant:       &controlplane.Tenant{Owner: true, Status: free(), Features: freeFeatures, BillingProfile: true},
			activateErr:  status.Error(codes.PermissionDenied, "owner role required"),
			wantResult:   &Result{Tenant: acme, Owner: true, Subscription: "free", Cloud: CloudNotInPlan},
			wantIssues:   append([]string{"TRIAL_OWNER_REQUIRED  safedep subscription trial enable"}, notInPlan...),
			wantConfirms: [][]string{tenantAndTrialLines},
		},
		{
			name:         "a tenant whose trial ended is not in plan and gets no trial",
			in:           Input{Interactive: true},
			stored:       true,
			tenant:       &controlplane.Tenant{Owner: true, Status: free(), TrialUsed: true, Features: freeFeatures},
			wantResult:   &Result{Tenant: acme, Owner: true, Subscription: "free", Cloud: CloudNotInPlan},
			wantIssues:   append([]string{"TRIAL_USED  safedep subscription create"}, notInPlan...),
			wantConfirms: [][]string{tenantLine},
		},
		{
			name:         "a person who is not an Owner gets the Owner command and no trial",
			in:           Input{Interactive: true},
			stored:       true,
			tenant:       &controlplane.Tenant{Status: free(), Features: freeFeatures},
			wantResult:   &Result{Tenant: acme, Subscription: "free", Cloud: CloudNotInPlan},
			wantIssues:   append([]string{"TRIAL_OWNER_REQUIRED  safedep subscription trial enable"}, notInPlan...),
			wantConfirms: [][]string{tenantLine},
		},
		{
			name:        "with no terminal and no stored sign-in, the flow refuses and changes nothing",
			in:          Input{StartTrial: true, Billing: fullBilling},
			wantRefusal: IssueSignInRequired,
		},
		{
			name:         "with no terminal, the trial does not start without --start-trial",
			in:           Input{Yes: true},
			stored:       true,
			tenant:       &controlplane.Tenant{Owner: true, Status: free(), Features: freeFeatures},
			wantResult:   &Result{Tenant: acme, Owner: true, Subscription: "free", Cloud: CloudNotInPlan},
			wantIssues:   append([]string{"TRIAL_NOT_STARTED  --start-trial"}, notInPlan...),
			wantConfirms: [][]string{tenantLine},
		},
		{
			name:        "--start-trial with no terminal and a missing billing flag refuses before the plan",
			in:          Input{Yes: true, StartTrial: true, Billing: BillingDetails{Name: "Acme"}},
			stored:      true,
			tenant:      &controlplane.Tenant{Owner: true, Status: free(), Features: freeFeatures},
			wantRefusal: IssueBillingDetailsMissing,
			wantFix:     "--phone, --country, --city, --postal, --line1",
		},
		{
			name:         "--start-trial with no terminal takes the billing details from the flags",
			in:           Input{Yes: true, StartTrial: true, Billing: fullBilling},
			stored:       true,
			tenant:       &controlplane.Tenant{Owner: true, Status: free(), Features: freeFeatures},
			wantResult:   &Result{Tenant: acme, Owner: true, Subscription: "active-trial", TrialStarted: true, Cloud: CloudLinked},
			wantConfirms: [][]string{tenantAndTrialLines},
			wantTrials:   []string{acme},
			wantBilling:  []BillingDetails{fullBilling},
		},
		{
			name:           "--yes on a terminal creates no tenant",
			in:             Input{Interactive: true, Yes: true},
			wantRefusal:    IssueSignInRequired,
			wantConfirms:   [][]string{signInLine},
			noCloudFile:    true,
			wantDeviceFlow: 1,
		},
		{
			name:   "a trial whose entitlements do not come in time leaves the cloud link activating",
			in:     Input{Interactive: true},
			stored: true,
			tenant: &controlplane.Tenant{Owner: true, Status: free(), Features: freeFeatures, BillingProfile: true},
			late:   true,
			wantResult: &Result{Tenant: acme, Owner: true, Subscription: "free", TrialStarted: true,
				Cloud: CloudActivating},
			wantConfirms: [][]string{tenantAndTrialLines},
			wantTrials:   []string{acme},
		},
		{
			name:         "a plan that the person does not accept starts no trial",
			in:           Input{Interactive: true},
			stored:       true,
			tenant:       &controlplane.Tenant{Owner: true, Status: free(), Features: freeFeatures},
			declineAt:    1,
			wantErr:      ErrDeclined,
			wantConfirms: [][]string{tenantAndTrialLines},
		},
		{
			// Nothing changed, so the refusal of the plan is true.
			name:         "with no stored sign-in, a plan that the person does not accept signs in nowhere",
			in:           Input{Interactive: true},
			declineAt:    1,
			wantErr:      ErrDeclined,
			wantConfirms: [][]string{signInLine},
		},
		{
			name:         "with no terminal and only a stored API key, --start-trial gives an issue and no trial",
			in:           Input{Yes: true, StartTrial: true, Billing: fullBilling},
			keyOnly:      true,
			wantResult:   &Result{Tenant: acme, Cloud: CloudPlanUnchecked},
			wantIssues:   []string{"TRIAL_NOT_STARTED  safedep auth login"},
			wantConfirms: [][]string{tenantLine},
		},
		{
			name:        "with no terminal and only a stored API key, a check that fails on the network links nothing",
			in:          Input{Yes: true},
			keyOnly:     true,
			verifyErr:   status.Error(codes.Unavailable, "down"),
			wantErrText: "account: verify the stored API key: rpc error: code = Unavailable desc = down",
		},
		{
			name:         "with no terminal and only a stored API key, a plan that the person does not accept links nothing",
			in:           Input{},
			keyOnly:      true,
			declineAt:    1,
			wantErr:      ErrDeclined,
			wantConfirms: [][]string{tenantLine},
		},
		{
			// The sign-up created a tenant and stored a key, so the error
			// must not say that nothing changed.
			name:           "a trial that the person does not accept after a new sign-up keeps the sign-in",
			in:             Input{Interactive: true},
			declineAt:      2,
			wantKept:       IssueSignInKept,
			wantConfirms:   [][]string{signInLine, trialLine},
			wantDeviceFlow: 1,
			wantOnboarded:  1,
			wantNewAPIKey:  true,
		},
		{
			name:           "a missing billing flag after a new sign-in on a terminal with --yes keeps the sign-in",
			in:             Input{Interactive: true, Yes: true, StartTrial: true, Billing: BillingDetails{Name: "Acme"}},
			tenant:         &controlplane.Tenant{Owner: true, Status: free(), Features: freeFeatures},
			wantKept:       IssueBillingDetailsMissing,
			wantConfirms:   [][]string{signInLine},
			noCloudFile:    true,
			wantDeviceFlow: 1,
			wantNewAPIKey:  true,
		},
		{
			name:         "a user cloud file that cannot be written stops the flow before the trial",
			in:           Input{Interactive: true},
			stored:       true,
			tenant:       &controlplane.Tenant{Owner: true, Status: free(), Features: freeFeatures},
			writeErr:     errors.New("cloudmode: write cloud.yml: no space left on device"),
			wantErrText:  "cloudmode: write cloud.yml: no space left on device",
			wantConfirms: [][]string{tenantAndTrialLines},
		},
		{
			// No per-user credential may exist where IT controls the
			// credential, so the refusal comes before the sign-in.
			name:     "a managed endpoint refuses before the sign-in",
			in:       Input{Interactive: true},
			tenant:   &controlplane.Tenant{Owner: true, Status: free(), Features: freeFeatures},
			managed:  true,
			wantCode: cloudmode.CodeManagedEndpoint,
		},
		{
			name:         "a billing prompt that leaves a required field empty starts no trial",
			in:           Input{Interactive: true},
			stored:       true,
			tenant:       &controlplane.Tenant{Owner: true, Status: free(), Features: freeFeatures},
			billing:      &BillingDetails{Name: "Acme"},
			wantErrText:  "account: missing billing details: --phone, --country, --city, --postal, --line1",
			wantConfirms: [][]string{tenantAndTrialLines},
		},
		{
			name:         "a billing profile that the billing provider refuses starts no trial",
			in:           Input{Interactive: true},
			stored:       true,
			tenant:       &controlplane.Tenant{Owner: true, Status: free(), Features: freeFeatures},
			refusal:      "invalid postal code",
			wantErrText:  "account: the billing provider refused the billing profile: invalid postal code",
			wantConfirms: [][]string{tenantAndTrialLines},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			output.SetWriters(io.Discard, &bytes.Buffer{})
			t.Cleanup(func() { output.SetWriters(os.Stdout, os.Stderr) })

			fc := &controlplane.Cloud{Tenants: map[string]*controlplane.Tenant{}, ActivateErr: tc.activateErr, LateEntitlements: tc.late,
				BillingRefusal: tc.refusal}
			if tc.tenant != nil {
				fc.Tenants[acme] = tc.tenant
			}

			opts := []cloud.KeychainOption{
				cloud.WithAppName("safedep-cli-test-" + t.Name()),
				cloud.WithInsecureFileFallbackPath(t.TempDir() + "/creds.json"),
			}
			store, err := cloud.NewKeychainCredentialStore(opts...)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, store.Close()) })

			var stored *Session
			if tc.stored {
				require.NoError(t, store.SaveTokenCredential("access-old", "refresh-old", acme))
				require.NoError(t, store.SaveAPIKeyCredentialWithMetadata("sk-old", acme, cloud.APIKeyMetadata{
					KeyID: "key-old", ExpiresAt: time.Now().Add(60 * 24 * time.Hour),
				}))
				stored = &Session{AccessToken: "access-old", Tenant: acme}
			}
			if tc.keyOnly {
				require.NoError(t, store.SaveAPIKeyCredentialWithMetadata("sk-old", acme, cloud.APIKeyMetadata{
					KeyID: "key-old", ExpiresAt: time.Now().Add(60 * 24 * time.Hour),
				}))
			}

			var (
				deviceFlows int
				confirms    [][]string
				cloudFile   []string
			)
			deps := Deps{
				Store:        store,
				Stored:       func() (*Session, error) { return stored, nil },
				StoredAPIKey: func() (*cloud.Credentials, error) { return cliauth.StoredAPIKey(opts) },
				VerifyAPIKey: func(context.Context, cliauth.APIKeyInput) error { return tc.verifyErr },
				DeviceFlow: func(context.Context) (*cliauth.DeviceFlowResult, error) {
					deviceFlows++
					return &cliauth.DeviceFlowResult{AccessToken: "access-new", RefreshToken: "refresh-new"}, nil
				},
				ConnFor: controlplane.Serve(t, fc),
				CheckUserScope: func() error {
					if tc.managed {
						return &cloudmode.ManagedEndpointError{Source: "/etc/safedep/cloud.yml"}
					}
					return nil
				},
				WriteUserCloudFile: func(tenant string) error {
					cloudFile = append(cloudFile, tenant)
					return tc.writeErr
				},
				Prompts: Prompts{
					SignUp: func(string) (*cliauth.RegistrationInput, error) {
						return &cliauth.RegistrationInput{Email: "priya@acme.dev", Name: "Priya",
							OrganizationName: "Acme", OrganizationDomain: acme}, nil
					},
					Tenant: func(tenants []string) (string, error) { return tenants[0], nil },
					Billing: func(BillingDetails) (BillingDetails, error) {
						if tc.billing != nil {
							return *tc.billing, nil
						}
						return fullBilling, nil
					},
					Confirm: func(lines []string) (bool, error) {
						confirms = append(confirms, lines)
						return len(confirms) != tc.declineAt, nil
					},
				},
				TrialWait: 200 * time.Millisecond,
				PollEvery: 5 * time.Millisecond,
			}

			res, err := Ensure(context.Background(), tc.in, deps)

			switch {
			case tc.wantRefusal != "":
				var refusal *Refusal
				require.ErrorAs(t, err, &refusal)
				assert.Equal(t, tc.wantRefusal, refusal.Issue)
				assert.Contains(t, refusal.Fix, tc.wantFix)
			case tc.wantErr != nil:
				require.ErrorIs(t, err, tc.wantErr)
			case tc.wantKept != "":
				require.Error(t, err)
				assert.NotErrorAs(t, err, new(*Refusal), "a refusal says that nothing changed")
				assert.NotErrorIs(t, err, ErrDeclined, "a declined plan says that nothing changed")
				assert.ErrorContains(t, err, "The sign-in to "+acme+" stays stored")
				uerr, ok := usefulerror.AsUsefulError(err)
				require.True(t, ok, "error %v", err)
				assert.Equal(t, tc.wantKept, uerr.Code())
			case tc.wantCode != "":
				uerr, ok := usefulerror.AsUsefulError(err)
				require.True(t, ok, "error %v", err)
				assert.Equal(t, tc.wantCode, uerr.Code())
			case tc.wantErrText != "":
				require.EqualError(t, err, tc.wantErrText)
			default:
				require.NoError(t, err)
				issues := res.Issues
				res.Issues = nil
				assert.Equal(t, tc.wantResult, res)
				assert.Equal(t, tc.wantIssues, issueKeys(issues))
			}

			assert.Equal(t, tc.wantConfirms, confirms, "account lines of each plan confirmation")
			assert.Equal(t, tc.wantTrials, fc.TrialsStarted, "trials started")
			assert.Equal(t, tc.wantBilling, billingOf(fc.BillingCreated), "billing profiles created")
			assert.Equal(t, tc.wantDeviceFlow, deviceFlows, "device code sign-ins")
			assert.Len(t, fc.Onboarded, tc.wantOnboarded, "tenants created")
			// The tenant goes to the user cloud file once the person
			// accepts the plan, and never without that.
			var wantCloudFile []string
			if len(tc.wantConfirms) > 0 && tc.declineAt == 0 && !tc.noCloudFile {
				wantCloudFile = []string{acme}
			}
			assert.Equal(t, wantCloudFile, cloudFile, "tenants written to the user cloud file")

			key, err := cliauth.StoredAPIKey(opts)
			require.NoError(t, err)
			if !tc.wantNewAPIKey {
				assert.Equal(t, 0, fc.APIKeysCreated, "API keys created")
				if !tc.stored && !tc.keyOnly {
					assert.Nil(t, key, "the flow saved an API key")
				}
				return
			}
			assert.Equal(t, 1, fc.APIKeysCreated, "API keys created")
			require.NotNil(t, key)
			value, err := key.GetAPIKey()
			require.NoError(t, err)
			keyTenant, err := key.GetTenantDomain()
			require.NoError(t, err)
			assert.Equal(t, "sk-new", value)
			assert.Equal(t, acme, keyTenant)
			if tc.wantOnboarded > 0 {
				assert.Equal(t, "priya@acme.dev", fc.Onboarded[0].GetEmail())
			}
		})
	}
}

// TestEnsureSignsInAgainWhenTheStoredKeyIsNotUsable guards the stored
// sign-in check: pmg and vet cannot reach SafeDep Cloud with an expired or a
// revoked key, so the flow signs in again and keeps the stored tenant. A
// check that fails on the network says nothing about the key, so the flow
// keeps the stored sign-in.
func TestEnsureSignsInAgainWhenTheStoredKeyIsNotUsable(t *testing.T) {
	tests := []struct {
		name           string
		expiresAt      time.Duration
		verifyOldKey   error
		refuseToken    bool
		wantSignIn     bool
		wantKeysCreate int
	}{
		{name: "expired key", expiresAt: -time.Hour, wantSignIn: true, wantKeysCreate: 1},
		{
			name: "revoked key", expiresAt: 60 * 24 * time.Hour,
			verifyOldKey: status.Error(codes.PermissionDenied, "unknown key"),
			wantSignIn:   true, wantKeysCreate: 1,
		},
		{
			// The key is good, so the new sign-in keeps it.
			name: "sign-in token refused", expiresAt: 60 * 24 * time.Hour,
			refuseToken: true,
			wantSignIn:  true, wantKeysCreate: 0,
		},
		{
			name: "check fails on the network", expiresAt: 60 * 24 * time.Hour,
			verifyOldKey: status.Error(codes.Unavailable, "no route"),
			wantSignIn:   false, wantKeysCreate: 0,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			output.SetWriters(io.Discard, &bytes.Buffer{})
			t.Cleanup(func() { output.SetWriters(os.Stdout, os.Stderr) })

			fc := &controlplane.Cloud{Tenants: map[string]*controlplane.Tenant{
				acme:               {Owner: true, Status: msgv1.SubscriptionAccountStatus_SUBSCRIPTION_ACCOUNT_STATUS_ACTIVE},
				"other.safedep.io": {Owner: true},
			}}
			if tt.refuseToken {
				fc.RefusedToken = "access-old"
			}
			opts := []cloud.KeychainOption{
				cloud.WithAppName("safedep-cli-test-" + t.Name()),
				cloud.WithInsecureFileFallbackPath(t.TempDir() + "/creds.json"),
			}
			store, err := cloud.NewKeychainCredentialStore(opts...)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, store.Close()) })
			require.NoError(t, store.SaveAPIKeyCredentialWithMetadata("sk-old", acme, cloud.APIKeyMetadata{
				KeyID: "key-old", ExpiresAt: time.Now().Add(tt.expiresAt),
			}))

			deviceFlows := 0
			res, err := Ensure(context.Background(), Input{Interactive: true}, Deps{
				Store:        store,
				Stored:       func() (*Session, error) { return &Session{AccessToken: "access-old", Tenant: acme}, nil },
				StoredAPIKey: func() (*cloud.Credentials, error) { return cliauth.StoredAPIKey(opts) },
				VerifyAPIKey: func(_ context.Context, in cliauth.APIKeyInput) error {
					if in.APIKey == "sk-old" {
						return tt.verifyOldKey
					}
					return nil
				},
				DeviceFlow: func(context.Context) (*cliauth.DeviceFlowResult, error) {
					deviceFlows++
					return &cliauth.DeviceFlowResult{AccessToken: "access-new", RefreshToken: "refresh-new"}, nil
				},
				ConnFor:            controlplane.Serve(t, fc),
				CheckUserScope:     func() error { return nil },
				WriteUserCloudFile: func(string) error { return nil },
				Prompts: Prompts{
					Tenant:  func([]string) (string, error) { return "", errors.New("the stored tenant must win") },
					Confirm: func([]string) (bool, error) { return true, nil },
				},
			})
			require.NoError(t, err)
			assert.Equal(t, acme, res.Tenant)
			assert.Equal(t, tt.wantSignIn, res.SignedIn)
			assert.Equal(t, tt.wantSignIn, deviceFlows == 1)
			assert.Equal(t, tt.wantKeysCreate, fc.APIKeysCreated)
		})
	}
}

func issueKeys(issues []Issue) []string {
	var out []string
	for _, i := range issues {
		out = append(out, i.Code+" "+i.Feature+" "+i.Fix)
	}
	return out
}

func billingOf(reqs []*ctv1.CreateBillingCustomerRequest) []BillingDetails {
	var out []BillingDetails
	for _, req := range reqs {
		out = append(out, BillingDetails{
			Name: req.GetCustomerName(), Phone: req.GetCustomerPhone(), Country: req.GetCustomerBillingAddressCountry(),
			State: req.GetCustomerBillingAddressState(), City: req.GetCustomerBillingAddressCity(),
			Postal: req.GetCustomerBillingAddressPostalCode(), Line1: req.GetCustomerBillingAddressLine_1(),
			Line2: req.GetCustomerBillingAddressLine_2(), TaxID: req.GetCustomerTaxId(),
		})
	}
	return out
}
