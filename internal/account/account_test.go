package account

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	ctv1grpc "buf.build/gen/go/safedep/api/grpc/go/safedep/services/controltower/v1/controltowerv1grpc"
	msgv1 "buf.build/gen/go/safedep/api/protocolbuffers/go/safedep/messages/controltower/v1"
	ctv1 "buf.build/gen/go/safedep/api/protocolbuffers/go/safedep/services/controltower/v1"
	cliauth "github.com/safedep/cli/internal/auth"
	"github.com/safedep/cli/internal/cloudmode"
	"github.com/safedep/dry/cloud"
	"github.com/safedep/dry/tui/output"
	"github.com/safedep/dry/usefulerror"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	acme      = "acme.safedep.io"
	tenantHdr = "x-tenant-id"
	tokenHdr  = "x-test-token"
)

// fakeTenant is what the fake control plane knows about one tenant.
type fakeTenant struct {
	owner          bool
	status         msgv1.SubscriptionAccountStatus
	trialUsed      bool
	features       []msgv1.Feature
	billingProfile bool
}

// fakeCloud is the state of an in-process control plane. The fake services
// read and change it, and the tests assert on it.
type fakeCloud struct {
	mu      sync.Mutex
	tenants map[string]*fakeTenant

	activateErr error
	// billingRefusal is the message of a field that the billing provider
	// refuses. An empty value accepts the billing profile.
	billingRefusal string
	// lateEntitlements keeps a new trial out of the status reads, as a
	// webhook of the billing provider that does not come.
	lateEntitlements bool

	// refusedToken is a sign-in token that the user service answers with
	// Unauthenticated, as for an expired or revoked token.
	refusedToken string

	onboarded      []*ctv1.OnboardUserRequest
	apiKeysCreated int
	billingCreated []BillingDetails
	trialsStarted  []string
}

func (f *fakeCloud) tenant(ctx context.Context) *fakeTenant {
	md, _ := metadata.FromIncomingContext(ctx)
	if v := md.Get(tenantHdr); len(v) > 0 {
		return f.tenants[v[0]]
	}
	return nil
}

type fakeUsers struct {
	ctv1grpc.UnimplementedUserServiceServer
	*fakeCloud
}

func (f fakeUsers) GetUserInfo(ctx context.Context, _ *ctv1.GetUserInfoRequest) (*ctv1.GetUserInfoResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	md, _ := metadata.FromIncomingContext(ctx)
	if f.refusedToken != "" && slices.Contains(md.Get(tokenHdr), f.refusedToken) {
		return nil, status.Error(codes.Unauthenticated, "token expired")
	}
	res := &ctv1.GetUserInfoResponse{}
	for domain, t := range f.tenants {
		level := msgv1.AccessLevel_ACCESS_LEVEL_MEMBER
		if t.owner {
			level = msgv1.AccessLevel_ACCESS_LEVEL_OWNER
		}
		res.Access = append(res.Access, &msgv1.Access{Level: level, Tenant: &msgv1.Tenant{Domain: domain}})
	}
	return res, nil
}

type fakeOnboarding struct {
	ctv1grpc.UnimplementedOnboardingServiceServer
	*fakeCloud
}

func (f fakeOnboarding) OnboardUser(_ context.Context, req *ctv1.OnboardUserRequest) (*ctv1.OnboardUserResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.onboarded = append(f.onboarded, req)
	f.tenants[req.GetOrganizationDomain()] = &fakeTenant{owner: true}
	return &ctv1.OnboardUserResponse{Tenant: &msgv1.Tenant{Domain: req.GetOrganizationDomain()}}, nil
}

type fakeAPIKeys struct {
	ctv1grpc.UnimplementedApiKeyServiceServer
	*fakeCloud
}

func (f fakeAPIKeys) CreateApiKey(context.Context, *ctv1.CreateApiKeyRequest) (*ctv1.CreateApiKeyResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.apiKeysCreated++
	return &ctv1.CreateApiKeyResponse{Key: "sk-new", KeyId: "key-new",
		ExpiresAt: timestamppb.New(time.Now().Add(90 * 24 * time.Hour))}, nil
}

type fakeSubscriptions struct {
	ctv1grpc.UnimplementedSubscriptionServiceServer
	*fakeCloud
}

func (f fakeSubscriptions) GetSubscriptionAccountStatus(ctx context.Context, _ *ctv1.GetSubscriptionAccountStatusRequest,
) (*ctv1.GetSubscriptionAccountStatusResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t := f.tenant(ctx)
	if t == nil {
		return nil, status.Error(codes.PermissionDenied, "no tenant")
	}
	res := &ctv1.GetSubscriptionAccountStatusResponse{Status: t.status}
	if t.trialUsed {
		res.HistoricalTrialStatus = &ctv1.GetSubscriptionAccountStatusResponse_TrialStatus{DaysRemaining: 0}
	}
	for _, feat := range t.features {
		res.Entitlements = append(res.Entitlements, &ctv1.GetSubscriptionAccountStatusResponse_EntitlementWithAttributes{
			Entitlement: &msgv1.Entitlement{Feature: feat},
		})
	}
	return res, nil
}

func (f fakeSubscriptions) ActivateTrialSubscription(ctx context.Context, _ *ctv1.ActivateTrialSubscriptionRequest,
) (*ctv1.ActivateTrialSubscriptionResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.activateErr != nil {
		return nil, f.activateErr
	}
	md, _ := metadata.FromIncomingContext(ctx)
	f.trialsStarted = append(f.trialsStarted, md.Get(tenantHdr)...)
	if !f.lateEntitlements {
		t := f.tenant(ctx)
		t.status = msgv1.SubscriptionAccountStatus_SUBSCRIPTION_ACCOUNT_STATUS_ACTIVE_TRIAL
		t.trialUsed = true
		t.features = []msgv1.Feature{msgv1.Feature_FEATURE_ENDPOINT_SYNC, msgv1.Feature_FEATURE_POLICY_MANAGEMENT}
	}
	return &ctv1.ActivateTrialSubscriptionResponse{}, nil
}

type fakeBilling struct {
	ctv1grpc.UnimplementedBillingServiceServer
	*fakeCloud
}

func (f fakeBilling) GetBillingCustomer(ctx context.Context, _ *ctv1.GetBillingCustomerRequest,
) (*ctv1.GetBillingCustomerResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.tenant(ctx).billingProfile {
		return nil, status.Error(codes.NotFound, "no billing customer")
	}
	return &ctv1.GetBillingCustomerResponse{}, nil
}

func (f fakeBilling) CreateBillingCustomer(ctx context.Context, req *ctv1.CreateBillingCustomerRequest,
) (*ctv1.CreateBillingCustomerResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.billingRefusal != "" {
		res := &ctv1.CreateBillingCustomerResponse{}
		refusal := &msgv1.BillingProviderError{}
		refusal.SetMessage(f.billingRefusal)
		res.SetErrors([]*msgv1.BillingProviderError{refusal})
		return res, nil
	}
	f.tenant(ctx).billingProfile = true
	f.billingCreated = append(f.billingCreated, BillingDetails{
		Name: req.GetCustomerName(), Phone: req.GetCustomerPhone(), Country: req.GetCustomerBillingAddressCountry(),
		State: req.GetCustomerBillingAddressState(), City: req.GetCustomerBillingAddressCity(),
		Postal: req.GetCustomerBillingAddressPostalCode(), Line1: req.GetCustomerBillingAddressLine_1(),
		Line2: req.GetCustomerBillingAddressLine_2(), TaxID: req.GetCustomerTaxId(),
	})
	return &ctv1.CreateBillingCustomerResponse{}, nil
}

// serve starts the fake control plane and returns a ConnFor that sends the
// tenant in the header, as the real connection does.
func serve(t *testing.T, fc *fakeCloud) cliauth.ControlPlaneConnFunc {
	t.Helper()
	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer()
	ctv1grpc.RegisterUserServiceServer(srv, fakeUsers{fakeCloud: fc})
	ctv1grpc.RegisterOnboardingServiceServer(srv, fakeOnboarding{fakeCloud: fc})
	ctv1grpc.RegisterApiKeyServiceServer(srv, fakeAPIKeys{fakeCloud: fc})
	ctv1grpc.RegisterSubscriptionServiceServer(srv, fakeSubscriptions{fakeCloud: fc})
	ctv1grpc.RegisterBillingServiceServer(srv, fakeBilling{fakeCloud: fc})
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	return func(token, tenant string) (*grpc.ClientConn, error) {
		return grpc.NewClient("passthrough://bufnet",
			grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
			grpc.WithTransportCredentials(insecure.NewCredentials()),
			grpc.WithUnaryInterceptor(func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn,
				invoker grpc.UnaryInvoker, opts ...grpc.CallOption,
			) error {
				if tenant != "" {
					ctx = metadata.AppendToOutgoingContext(ctx, tenantHdr, tenant)
				}
				ctx = metadata.AppendToOutgoingContext(ctx, tokenHdr, token)
				return invoker(ctx, method, req, reply, cc, opts...)
			}),
		)
	}
}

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
	freeFeatures := []msgv1.Feature{msgv1.Feature_FEATURE_STANDARD_DASHBOARD, msgv1.Feature_FEATURE_TOOL_SYNC}
	allFeatures := []msgv1.Feature{msgv1.Feature_FEATURE_ENDPOINT_SYNC, msgv1.Feature_FEATURE_POLICY_MANAGEMENT}
	notInPlan := []string{"PLAN_FEATURE_MISSING endpoint-sync safedep subscription create",
		"PLAN_FEATURE_MISSING policy-management safedep subscription create"}

	tests := []struct {
		name        string
		in          Input
		stored      bool // a complete sign-in of acme is in the keychain
		tenant      *fakeTenant
		activateErr error
		refusal     string
		billing     *BillingDetails // what the billing prompt returns, when not fullBilling
		late        bool
		decline     bool
		writeErr    error
		managed     bool

		wantRefusal    string
		wantFix        string
		wantErr        error
		wantCode       string
		wantErrText    string
		wantResult     *Result
		wantIssues     []string
		wantLines      []string
		wantConfirm    bool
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
			tenant: &fakeTenant{owner: true, status: msgv1.SubscriptionAccountStatus_SUBSCRIPTION_ACCOUNT_STATUS_ACTIVE,
				features: allFeatures},
			wantResult:  &Result{Tenant: acme, Owner: true, Subscription: "active", Cloud: CloudLinked},
			wantConfirm: true,
		},
		{
			name:        "an Owner of a tenant with no subscription starts the trial in the plan",
			in:          Input{Interactive: true},
			stored:      true,
			tenant:      &fakeTenant{owner: true, status: free(), features: freeFeatures},
			wantResult:  &Result{Tenant: acme, Owner: true, Subscription: "active-trial", TrialStarted: true, Cloud: CloudLinked},
			wantLines:   trialLine,
			wantConfirm: true,
			wantTrials:  []string{acme},
			wantBilling: []BillingDetails{fullBilling},
		},
		{
			name: "a new account signs up, owns the new tenant and starts the trial",
			in:   Input{Interactive: true},
			wantResult: &Result{Tenant: acme, Owner: true, SignedIn: true, Subscription: "active-trial",
				TrialStarted: true, Cloud: CloudLinked},
			wantLines:      trialLine,
			wantConfirm:    true,
			wantTrials:     []string{acme},
			wantBilling:    []BillingDetails{fullBilling},
			wantDeviceFlow: 1,
			wantOnboarded:  1,
			wantNewAPIKey:  true,
		},
		{
			name:        "a trial that SafeDep Cloud refuses is an issue, not an error",
			in:          Input{Interactive: true},
			stored:      true,
			tenant:      &fakeTenant{owner: true, status: free(), features: freeFeatures, billingProfile: true},
			activateErr: status.Error(codes.AlreadyExists, "trial already used"),
			wantResult:  &Result{Tenant: acme, Owner: true, Subscription: "free", Cloud: CloudNotInPlan},
			wantIssues:  append([]string{"TRIAL_USED  safedep subscription create"}, notInPlan...),
			wantLines:   trialLine,
			wantConfirm: true,
		},
		{
			name:        "a trial that SafeDep Cloud refuses for the role names the Owner command",
			in:          Input{Interactive: true},
			stored:      true,
			tenant:      &fakeTenant{owner: true, status: free(), features: freeFeatures, billingProfile: true},
			activateErr: status.Error(codes.PermissionDenied, "owner role required"),
			wantResult:  &Result{Tenant: acme, Owner: true, Subscription: "free", Cloud: CloudNotInPlan},
			wantIssues:  append([]string{"TRIAL_OWNER_REQUIRED  safedep subscription trial enable"}, notInPlan...),
			wantLines:   trialLine,
			wantConfirm: true,
		},
		{
			name:        "a tenant whose trial ended is not in plan and gets no trial",
			in:          Input{Interactive: true},
			stored:      true,
			tenant:      &fakeTenant{owner: true, status: free(), trialUsed: true, features: freeFeatures},
			wantResult:  &Result{Tenant: acme, Owner: true, Subscription: "free", Cloud: CloudNotInPlan},
			wantIssues:  append([]string{"TRIAL_USED  safedep subscription create"}, notInPlan...),
			wantConfirm: true,
		},
		{
			name:        "a person who is not an Owner gets the Owner command and no trial",
			in:          Input{Interactive: true},
			stored:      true,
			tenant:      &fakeTenant{status: free(), features: freeFeatures},
			wantResult:  &Result{Tenant: acme, Subscription: "free", Cloud: CloudNotInPlan},
			wantIssues:  append([]string{"TRIAL_OWNER_REQUIRED  safedep subscription trial enable"}, notInPlan...),
			wantConfirm: true,
		},
		{
			name:        "with no terminal and no stored sign-in, the flow refuses and changes nothing",
			in:          Input{StartTrial: true, Billing: fullBilling},
			wantRefusal: IssueSignInRequired,
		},
		{
			name:        "with no terminal, the trial does not start without --start-trial",
			in:          Input{Yes: true},
			stored:      true,
			tenant:      &fakeTenant{owner: true, status: free(), features: freeFeatures},
			wantResult:  &Result{Tenant: acme, Owner: true, Subscription: "free", Cloud: CloudNotInPlan},
			wantIssues:  append([]string{"TRIAL_NOT_STARTED  --start-trial"}, notInPlan...),
			wantConfirm: true,
		},
		{
			name:        "--start-trial with no terminal and a missing billing flag refuses before the plan",
			in:          Input{Yes: true, StartTrial: true, Billing: BillingDetails{Name: "Acme"}},
			stored:      true,
			tenant:      &fakeTenant{owner: true, status: free(), features: freeFeatures},
			wantRefusal: IssueBillingDetailsMissing,
			wantFix:     "--phone, --country, --city, --postal, --line1",
		},
		{
			name:        "--start-trial with no terminal takes the billing details from the flags",
			in:          Input{Yes: true, StartTrial: true, Billing: fullBilling},
			stored:      true,
			tenant:      &fakeTenant{owner: true, status: free(), features: freeFeatures},
			wantResult:  &Result{Tenant: acme, Owner: true, Subscription: "active-trial", TrialStarted: true, Cloud: CloudLinked},
			wantLines:   trialLine,
			wantConfirm: true,
			wantTrials:  []string{acme},
			wantBilling: []BillingDetails{fullBilling},
		},
		{
			name:           "--yes on a terminal creates no tenant",
			in:             Input{Interactive: true, Yes: true},
			wantRefusal:    IssueSignInRequired,
			wantDeviceFlow: 1,
		},
		{
			name:   "a trial whose entitlements do not come in time leaves the cloud link activating",
			in:     Input{Interactive: true},
			stored: true,
			tenant: &fakeTenant{owner: true, status: free(), features: freeFeatures, billingProfile: true},
			late:   true,
			wantResult: &Result{Tenant: acme, Owner: true, Subscription: "free", TrialStarted: true,
				Cloud: CloudActivating},
			wantLines:   trialLine,
			wantConfirm: true,
			wantTrials:  []string{acme},
		},
		{
			name:        "a plan that the person does not accept starts no trial",
			in:          Input{Interactive: true},
			stored:      true,
			tenant:      &fakeTenant{owner: true, status: free(), features: freeFeatures},
			decline:     true,
			wantErr:     ErrDeclined,
			wantLines:   trialLine,
			wantConfirm: true,
		},
		{
			name:        "a user cloud file that cannot be written stops the flow before the trial",
			in:          Input{Interactive: true},
			stored:      true,
			tenant:      &fakeTenant{owner: true, status: free(), features: freeFeatures},
			writeErr:    errors.New("cloudmode: write cloud.yml: no space left on device"),
			wantErrText: "cloudmode: write cloud.yml: no space left on device",
			wantLines:   trialLine,
			wantConfirm: true,
		},
		{
			// No per-user credential may exist where IT controls the
			// credential, so the refusal comes before the sign-in.
			name:     "a managed endpoint refuses before the sign-in",
			in:       Input{Interactive: true},
			tenant:   &fakeTenant{owner: true, status: free(), features: freeFeatures},
			managed:  true,
			wantCode: cloudmode.CodeManagedEndpoint,
		},
		{
			name:        "a billing prompt that leaves a required field empty starts no trial",
			in:          Input{Interactive: true},
			stored:      true,
			tenant:      &fakeTenant{owner: true, status: free(), features: freeFeatures},
			billing:     &BillingDetails{Name: "Acme"},
			wantErrText: "account: missing billing details: --phone, --country, --city, --postal, --line1",
			wantLines:   trialLine,
			wantConfirm: true,
		},
		{
			name:        "a billing profile that the billing provider refuses starts no trial",
			in:          Input{Interactive: true},
			stored:      true,
			tenant:      &fakeTenant{owner: true, status: free(), features: freeFeatures},
			refusal:     "invalid postal code",
			wantErrText: "account: the billing provider refused the billing profile: invalid postal code",
			wantLines:   trialLine,
			wantConfirm: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			output.SetWriters(io.Discard, &bytes.Buffer{})
			t.Cleanup(func() { output.SetWriters(os.Stdout, os.Stderr) })

			fc := &fakeCloud{tenants: map[string]*fakeTenant{}, activateErr: tc.activateErr, lateEntitlements: tc.late,
				billingRefusal: tc.refusal}
			if tc.tenant != nil {
				fc.tenants[acme] = tc.tenant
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

			var (
				deviceFlows   int
				confirmCalled bool
				confirmLines  []string
				cloudFile     []string
			)
			deps := Deps{
				Store:        store,
				Stored:       func() (*Session, error) { return stored, nil },
				StoredAPIKey: func() (*cloud.Credentials, error) { return cliauth.StoredAPIKey(opts) },
				VerifyAPIKey: func(context.Context, cliauth.APIKeyInput) error { return nil },
				DeviceFlow: func(context.Context) (*cliauth.DeviceFlowResult, error) {
					deviceFlows++
					return &cliauth.DeviceFlowResult{AccessToken: "access-new", RefreshToken: "refresh-new"}, nil
				},
				ConnFor: serve(t, fc),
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
						confirmCalled, confirmLines = true, lines
						return !tc.decline, nil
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

			assert.Equal(t, tc.wantConfirm, confirmCalled, "plan confirmation")
			assert.Equal(t, tc.wantLines, confirmLines, "account lines of the plan")
			assert.Equal(t, tc.wantTrials, fc.trialsStarted, "trials started")
			assert.Equal(t, tc.wantBilling, fc.billingCreated, "billing profiles created")
			assert.Equal(t, tc.wantDeviceFlow, deviceFlows, "device code sign-ins")
			assert.Len(t, fc.onboarded, tc.wantOnboarded, "tenants created")
			// The tenant goes to the user cloud file once the person
			// accepts the plan, and never without that.
			var wantCloudFile []string
			if tc.wantConfirm && !tc.decline {
				wantCloudFile = []string{acme}
			}
			assert.Equal(t, wantCloudFile, cloudFile, "tenants written to the user cloud file")

			key, err := cliauth.StoredAPIKey(opts)
			require.NoError(t, err)
			if !tc.wantNewAPIKey {
				assert.Equal(t, 0, fc.apiKeysCreated, "API keys created")
				if !tc.stored {
					assert.Nil(t, key, "the flow saved an API key")
				}
				return
			}
			assert.Equal(t, 1, fc.apiKeysCreated, "API keys created")
			require.NotNil(t, key)
			value, err := key.GetAPIKey()
			require.NoError(t, err)
			keyTenant, err := key.GetTenantDomain()
			require.NoError(t, err)
			assert.Equal(t, "sk-new", value)
			assert.Equal(t, acme, keyTenant)
			assert.Equal(t, "priya@acme.dev", fc.onboarded[0].GetEmail())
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

			fc := &fakeCloud{tenants: map[string]*fakeTenant{
				acme:               {owner: true, status: msgv1.SubscriptionAccountStatus_SUBSCRIPTION_ACCOUNT_STATUS_ACTIVE},
				"other.safedep.io": {owner: true},
			}}
			if tt.refuseToken {
				fc.refusedToken = "access-old"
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
				ConnFor:            serve(t, fc),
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
			assert.Equal(t, tt.wantKeysCreate, fc.apiKeysCreated)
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
