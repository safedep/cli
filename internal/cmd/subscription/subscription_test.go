package subscription

import (
	"context"
	"errors"
	"testing"
	"time"

	errorv1 "buf.build/gen/go/safedep/api/protocolbuffers/go/safedep/messages/error/v1"
	"github.com/safedep/cli/internal/account"
	"github.com/safedep/cli/internal/app"
	"github.com/safedep/cli/internal/cmd/subscription/mocks"
	"github.com/safedep/cli/internal/config"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// fakeSvc satisfies every subscription interface; tests wire only the funcs
// they exercise.
type fakeSvc struct {
	statusFn     func(context.Context) (*AccountStatus, error)
	getCustFn    func(context.Context) (*account.Customer, bool, error)
	createCustFn func(context.Context, account.BillingDetails) (*account.Customer, []account.ProviderError, error)
	activateFn   func(context.Context) error
	checkoutFn   func(context.Context, CheckoutInput) (*CheckoutResult, error)
	attachFn     func(context.Context, string, string) ([]string, error)
	detachFn     func(context.Context, string) ([]string, error)
	catalogFn    func(context.Context) (*Catalog, error)
}

func (f *fakeSvc) Catalog(ctx context.Context) (*Catalog, error) { return f.catalogFn(ctx) }

func (f *fakeSvc) AttachAddOn(ctx context.Context, addOn, terms string) ([]string, error) {
	return f.attachFn(ctx, addOn, terms)
}
func (f *fakeSvc) DetachAddOn(ctx context.Context, addOn string) ([]string, error) {
	return f.detachFn(ctx, addOn)
}

func (f *fakeSvc) Status(ctx context.Context) (*AccountStatus, error) { return f.statusFn(ctx) }
func (f *fakeSvc) GetCustomer(ctx context.Context) (*account.Customer, bool, error) {
	return f.getCustFn(ctx)
}
func (f *fakeSvc) CreateCustomer(ctx context.Context, in account.BillingDetails) (*account.Customer, []account.ProviderError, error) {
	return f.createCustFn(ctx, in)
}
func (f *fakeSvc) ActivateTrial(ctx context.Context) error { return f.activateFn(ctx) }
func (f *fakeSvc) Checkout(ctx context.Context, in CheckoutInput) (*CheckoutResult, error) {
	return f.checkoutFn(ctx, in)
}

func customerExists(*fakeSvc) func(context.Context) (*account.Customer, bool, error) {
	return func(context.Context) (*account.Customer, bool, error) {
		return &account.Customer{Name: "Acme"}, true, nil
	}
}

func TestRegister_buildsSubscriptionTree(t *testing.T) {
	a := app.New(&config.Config{})
	t.Cleanup(a.Close)
	root := &cobra.Command{Use: "safedep"}
	Register(root, a)

	for _, path := range [][]string{
		{"subscription"}, {"subscription", "status"},
		{"subscription", "trial", "enable"}, {"subscription", "create"},
		{"subscription", "ondemand", "enable"}, {"subscription", "ondemand", "disable"}, {"subscription", "ondemand", "status"},
		{"subscription", "addon", "list"}, {"subscription", "addon", "add"}, {"subscription", "addon", "remove"},
		{"subscription", "customer", "create"}, {"subscription", "customer", "show"},
		{"subscription", "portal"},
	} {
		cmd, _, err := root.Find(path)
		require.NoError(t, err, path)
		require.NotNil(t, cmd, path)
		assert.NotEmpty(t, cmd.Short, path)
		assert.NotEmpty(t, cmd.Long, path)
	}

	create, _, _ := root.Find([]string{"subscription", "create"})
	assert.NotNil(t, create.Flags().Lookup("seats"))
	assert.NotNil(t, create.Flags().Lookup("with-addon"))
	enable, _, _ := root.Find([]string{"subscription", "ondemand", "enable"})
	assert.NotNil(t, enable.Flags().Lookup("accept-terms"))
	addonAdd, _, _ := root.Find([]string{"subscription", "addon", "add"})
	assert.NotNil(t, addonAdd.Flags().Lookup("accept-terms"))
}

func TestEnumTokens(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "active-trial", statusToken(1)) // SUBSCRIPTION_ACCOUNT_STATUS_ACTIVE_TRIAL
	assert.Equal(t, "team", tierToken(2))           // BILLING_TIER_PROFESSIONAL renamed to Team
	assert.Equal(t, "unknown", tierToken(0))        // UNSPECIFIED
	assert.Equal(t, "tool-sync", featureToken(3))   // FEATURE_TOOL_SYNC
	assert.Equal(t, "ok", postureToken(1))          // PAYMENT_POSTURE_OK
}

func TestMapOnDemandEnableError(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		reason errorv1.ErrorReason
		want   string
	}{
		{"entitlement", errorv1.ErrorReason_ERROR_REASON_ENTITLEMENT_NOT_AVAILABLE, "paid plan"},
		{"payment", errorv1.ErrorReason_ERROR_REASON_PAYMENT_METHOD_REQUIRED, "payment method"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			detail := &errorv1.ErrorDetail{}
			detail.SetReason(tt.reason)
			st, err := status.New(codes.FailedPrecondition, "denied").WithDetails(detail)
			require.NoError(t, err)
			assert.Contains(t, mapOnDemandEnableError(st.Err()).Error(), tt.want)
		})
	}
}

func TestMapOnDemandEnableError_UntypedPassthrough(t *testing.T) {
	t.Parallel()
	err := status.Error(codes.Unavailable, "boom")
	assert.Contains(t, mapOnDemandEnableError(err).Error(), "enable on-demand")
}

func TestEnsureCustomer_ExistsIsNoop(t *testing.T) {
	t.Parallel()
	svc := mocks.NewCustomerSvcMock(t)
	svc.EXPECT().GetCustomer(mock.Anything).Return(&account.Customer{Name: "Acme"}, true, nil)
	require.NoError(t, ensureCustomer(context.Background(), svc, customerForm{}))
}

func TestEnsureCustomer_MissingFlagsErrors(t *testing.T) {
	t.Parallel()
	// Non-TTY test env -> not interactive -> missing required flags error.
	svc := mocks.NewCustomerSvcMock(t)
	svc.EXPECT().GetCustomer(mock.Anything).Return(nil, false, nil)
	err := ensureCustomer(context.Background(), svc, customerForm{Name: "Acme"})
	assert.EqualError(t, err,
		"missing billing details: --phone, --country, --city, --postal, --line1 (or run interactively in a terminal)")
}

// A field that the billing provider refuses stops trial enable and create
// before the trial or the checkout, with the message of the provider.
func TestEnsureCustomer_ProviderRejectionErrors(t *testing.T) {
	t.Parallel()
	svc := mocks.NewCustomerSvcMock(t)
	svc.EXPECT().GetCustomer(mock.Anything).Return(nil, false, nil)
	svc.EXPECT().CreateCustomer(mock.Anything, mock.Anything).
		Return(nil, []account.ProviderError{{Param: "postal_code", Message: "invalid postal code"}}, nil)
	form := customerForm{Name: "Acme", Phone: "+1", Country: "US", State: "CA", City: "SF", Postal: "x", Line1: "500 Howard"}
	err := ensureCustomer(context.Background(), svc, form)
	assert.EqualError(t, err, "billing provider rejected the customer: invalid postal code")
}

func TestEnsureCustomer_CreatesFromFlags(t *testing.T) {
	t.Parallel()
	var got account.BillingDetails
	svc := mocks.NewCustomerSvcMock(t)
	svc.EXPECT().GetCustomer(mock.Anything).Return(nil, false, nil)
	svc.EXPECT().CreateCustomer(mock.Anything, mock.Anything).
		RunAndReturn(func(_ context.Context, in account.BillingDetails) (*account.Customer, []account.ProviderError, error) {
			got = in
			return &account.Customer{Name: in.Name}, nil, nil
		})
	form := customerForm{Name: "Acme", Phone: "+1", Country: "US", State: "CA", City: "SF", Postal: "94105", Line1: "500 Howard"}
	require.NoError(t, ensureCustomer(context.Background(), svc, form))
	assert.Equal(t, "Acme", got.Name)
	assert.Equal(t, "US", got.Country)
}

// Some countries, such as Gibraltar, have no states. A customer there must be
// able to create a billing profile without --state, and the address output
// must not show an empty slot for the state.
func TestEnsureCustomer_CreatesForACountryWithoutStates(t *testing.T) {
	t.Parallel()
	var got account.BillingDetails
	svc := mocks.NewCustomerSvcMock(t)
	svc.EXPECT().GetCustomer(mock.Anything).Return(nil, false, nil)
	svc.EXPECT().CreateCustomer(mock.Anything, mock.Anything).
		RunAndReturn(func(_ context.Context, in account.BillingDetails) (*account.Customer, []account.ProviderError, error) {
			got = in
			return &account.Customer{Name: in.Name}, nil, nil
		})
	form := customerForm{Name: "Acme", Phone: "+350", Country: "GI", City: "Gibraltar", Postal: "GX11 1AA", Line1: "1 Main St"}
	require.NoError(t, ensureCustomer(context.Background(), svc, form))
	assert.Equal(t, "GI", got.Country)
	assert.Empty(t, got.State)

	r := &customerResult{cust: &account.Customer{
		Name: "Acme", Line1: "1 Main St", City: "Gibraltar", Postal: "GX11 1AA", Country: "GI",
	}}
	assert.Contains(t, r.RenderPlain(), "Gibraltar, GX11 1AA, GI")
	assert.Contains(t, r.RenderTable(), "1 Main St, Gibraltar, GX11 1AA, GI")
}

func TestRunTrialEnable_NoWaitDoesNotReadStatus(t *testing.T) {
	t.Parallel()
	activated := false
	svc := &fakeSvc{
		getCustFn:  customerExists(nil),
		activateFn: func(context.Context) error { activated = true; return nil },
		statusFn: func(context.Context) (*AccountStatus, error) {
			t.Fatal("no-wait must not depend on a post-activation status read")
			return nil, nil
		},
	}
	acct, confirmed, err := runTrialEnable(context.Background(), svc, customerForm{}, false, time.Minute)
	require.NoError(t, err)
	assert.True(t, activated)
	assert.False(t, confirmed, "no-wait reports pending, not confirmed")
	assert.Nil(t, acct)
}

func TestRunTrialEnable_TrialAlreadyUsedIsFriendly(t *testing.T) {
	t.Parallel()
	svc := &fakeSvc{
		getCustFn: customerExists(nil),
		activateFn: func(context.Context) error {
			return status.Error(codes.AlreadyExists, "trial already consumed")
		},
	}
	_, _, err := runTrialEnable(context.Background(), svc, customerForm{}, false, time.Minute)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "already used its free trial")
	assert.Contains(t, err.Error(), "safedep subscription create")
	assert.NotContains(t, err.Error(), "trial already consumed")
}

func TestRunTrialEnable_WaitConfirmsOnTrialStatus(t *testing.T) {
	t.Parallel()
	svc := &fakeSvc{
		getCustFn:  customerExists(nil),
		activateFn: func(context.Context) error { return nil },
		statusFn:   func(context.Context) (*AccountStatus, error) { return &AccountStatus{Status: statusActiveTrial}, nil },
	}
	acct, confirmed, err := runTrialEnable(context.Background(), svc, customerForm{}, true, time.Minute)
	require.NoError(t, err)
	assert.True(t, confirmed)
	assert.Equal(t, statusActiveTrial, acct.Status)
}

func TestRunCreate_AlreadyActive(t *testing.T) {
	t.Parallel()
	svc := &fakeSvc{
		getCustFn: customerExists(nil),
		checkoutFn: func(context.Context, CheckoutInput) (*CheckoutResult, error) {
			return &CheckoutResult{Outcome: checkoutSuccess}, nil
		},
		statusFn: func(context.Context) (*AccountStatus, error) { return &AccountStatus{Status: statusActive}, nil },
	}
	res, err := runCreate(context.Background(), svc, customerForm{}, 5, nil, true, time.Minute)
	require.NoError(t, err)
	assert.True(t, res.alreadyActive)
	assert.Equal(t, statusActive, res.acct.Status)
}

func TestRunCreate_CheckoutError(t *testing.T) {
	t.Parallel()
	svc := &fakeSvc{
		getCustFn: customerExists(nil),
		checkoutFn: func(context.Context, CheckoutInput) (*CheckoutResult, error) {
			return &CheckoutResult{Outcome: checkoutError, ErrorCode: "card_declined", ErrorMessage: "declined"}, nil
		},
	}
	_, err := runCreate(context.Background(), svc, customerForm{}, 5, nil, true, time.Minute)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "declined")
}

func TestRunTrialEnable_WaitTimeoutErrors(t *testing.T) {
	t.Parallel()
	svc := &fakeSvc{
		getCustFn:  customerExists(nil),
		activateFn: func(context.Context) error { return nil },
		statusFn:   func(context.Context) (*AccountStatus, error) { return &AccountStatus{Status: statusFree}, nil },
	}
	_, _, err := runTrialEnable(context.Background(), svc, customerForm{}, true, time.Nanosecond)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "timed out")
}

func TestRunCreate_WaitTimeoutErrors(t *testing.T) {
	t.Parallel()
	svc := &fakeSvc{
		getCustFn: customerExists(nil),
		checkoutFn: func(context.Context, CheckoutInput) (*CheckoutResult, error) {
			return &CheckoutResult{Outcome: checkoutNeeded, URL: "u"}, nil
		},
		statusFn: func(context.Context) (*AccountStatus, error) { return &AccountStatus{Status: statusFree}, nil },
	}
	_, err := runCreate(context.Background(), svc, customerForm{}, 5, nil, true, time.Nanosecond)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "timed out")
}

func activeWaiter() statusWaiter {
	return statusWaiter{Done: map[string]bool{statusActive: true}}
}

func TestPollUntilStatus_BoundsRPCWithDeadline(t *testing.T) {
	t.Parallel()
	var sawDeadline bool
	svc := &fakeSvc{statusFn: func(ctx context.Context) (*AccountStatus, error) {
		_, sawDeadline = ctx.Deadline()
		return &AccountStatus{Status: statusActive}, nil
	}}
	_, err := pollUntilStatus(context.Background(), svc, activeWaiter(), time.Minute)
	require.NoError(t, err)
	assert.True(t, sawDeadline, "each status RPC must receive the timeout-bounded context")
}

func TestPollUntilStatus_RetriesTransientThenSucceeds(t *testing.T) {
	t.Parallel()
	calls := 0
	svc := &fakeSvc{statusFn: func(context.Context) (*AccountStatus, error) {
		calls++
		if calls == 1 {
			return nil, status.Error(codes.Unavailable, "temporary")
		}
		return &AccountStatus{Status: statusActive}, nil
	}}
	acct, err := pollUntilStatus(context.Background(), svc, activeWaiter(), time.Minute)
	require.NoError(t, err)
	assert.Equal(t, statusActive, acct.Status)
	assert.Equal(t, 2, calls, "a transient Unavailable is retried, not returned")
}

func TestPollUntilStatus_NonTransientErrorReturned(t *testing.T) {
	t.Parallel()
	svc := &fakeSvc{statusFn: func(context.Context) (*AccountStatus, error) {
		return nil, status.Error(codes.PermissionDenied, "nope")
	}}
	_, err := pollUntilStatus(context.Background(), svc, activeWaiter(), time.Minute)
	require.Error(t, err)
	assert.Equal(t, codes.PermissionDenied, status.Code(err), "non-transient errors surface as-is")
}

func TestPollUntilStatus_GRPCDeadlineMapsToTimeout(t *testing.T) {
	t.Parallel()
	svc := &fakeSvc{statusFn: func(context.Context) (*AccountStatus, error) {
		return nil, status.Error(codes.DeadlineExceeded, "deadline")
	}}
	_, err := pollUntilStatus(context.Background(), svc, activeWaiter(), time.Minute)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "timed out")
}

func TestPollUntilStatus_TerminalFailureState(t *testing.T) {
	t.Parallel()
	svc := &fakeSvc{statusFn: func(context.Context) (*AccountStatus, error) {
		return &AccountStatus{Status: statusPastDue}, nil
	}}
	_, err := pollUntilStatus(context.Background(), svc, statusWaiter{
		Done: map[string]bool{statusActive: true},
		Fail: map[string]error{statusPastDue: errors.New("past due: add a payment method")},
	}, time.Minute)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "past due")
}

func TestRunCreate_NeedsCheckoutNoWait(t *testing.T) {
	t.Parallel()
	svc := &fakeSvc{
		getCustFn: customerExists(nil),
		checkoutFn: func(_ context.Context, in CheckoutInput) (*CheckoutResult, error) {
			assert.Equal(t, uint32(10), in.Seats)
			return &CheckoutResult{Outcome: checkoutNeeded, URL: "https://checkout.example/x"}, nil
		},
	}
	res, err := runCreate(context.Background(), svc, customerForm{}, 10, nil, false, time.Minute)
	require.NoError(t, err)
	assert.Equal(t, "https://checkout.example/x", res.checkoutURL)
	assert.Nil(t, res.acct)
}

func TestCreateCmd_SeatsMinValidation(t *testing.T) {
	t.Parallel()
	a := app.New(&config.Config{})
	t.Cleanup(a.Close)
	cmd := createCmd(a)
	cmd.SetArgs([]string{"--seats", "0"})
	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "at least 1")
}

func TestStatusResult_Render(t *testing.T) {
	t.Parallel()
	acct := &AccountStatus{
		Status: statusActiveTrial, Tier: "team", Seats: 5,
		Trial:        &TrialInfo{DaysRemaining: 14, ExpiresAt: time.Date(2026, 8, 6, 0, 0, 0, 0, time.UTC)},
		Entitlements: []string{"tool-sync", "sql-query"},
		OnDemand:     &OnDemandState{Enabled: false},
	}
	// Default: entitlements are hidden.
	def := &statusResult{acct: acct}
	tbl := def.RenderTable()
	assert.Contains(t, tbl, "ACTIVE-TRIAL")
	assert.Contains(t, tbl, "Team", "professional tier renders as Team")
	assert.Contains(t, tbl, "Subscribe anytime")
	assert.Contains(t, tbl, "Seats")
	assert.NotContains(t, tbl, "tool-sync", "entitlements are opt-in")
	js, err := def.RenderJSON()
	require.NoError(t, err)
	assert.Contains(t, string(js), "\"days_remaining\": 14")
	assert.Contains(t, string(js), "\"seats\": 5")
	assert.Contains(t, def.RenderPlain(), "seats\t5")
	assert.NotContains(t, string(js), "entitlements")

	// A zero seat count means no seat-based subscription and is omitted.
	free := &statusResult{acct: &AccountStatus{Status: statusFree, Tier: "free"}}
	assert.NotContains(t, free.RenderTable(), "Seats")
	freeJS, err := free.RenderJSON()
	require.NoError(t, err)
	assert.NotContains(t, string(freeJS), "seats")

	// Opt-in: --entitlements surfaces them in table and json.
	on := &statusResult{acct: acct, showEntitlements: true}
	assert.Contains(t, on.RenderTable(), "tool-sync")
	js2, err := on.RenderJSON()
	require.NoError(t, err)
	assert.Contains(t, string(js2), "tool-sync")
}

func TestOndemandResult_Render(t *testing.T) {
	t.Parallel()
	r := &ondemandResult{state: &OnDemandState{Enabled: true, PaymentMethodOnFile: true, Posture: "ok"}}
	assert.Contains(t, r.RenderTable(), "enabled")
	js, err := r.RenderJSON()
	require.NoError(t, err)
	assert.Contains(t, string(js), "\"payment_posture\": \"ok\"")
}
