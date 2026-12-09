package account

import (
	"context"
	"fmt"

	ctv1grpc "buf.build/gen/go/safedep/api/grpc/go/safedep/services/controltower/v1/controltowerv1grpc"
	msgv1 "buf.build/gen/go/safedep/api/protocolbuffers/go/safedep/messages/controltower/v1"
	ctv1 "buf.build/gen/go/safedep/api/protocolbuffers/go/safedep/services/controltower/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// cloudAccount holds the subscription and billing calls of the flow, on a
// connection for one tenant.
type cloudAccount struct {
	sub     ctv1grpc.SubscriptionServiceClient
	billing ctv1grpc.BillingServiceClient
}

func newCloudAccount(conn *grpc.ClientConn) *cloudAccount {
	return &cloudAccount{
		sub:     ctv1grpc.NewSubscriptionServiceClient(conn),
		billing: ctv1grpc.NewBillingServiceClient(conn),
	}
}

// accountState is what the flow reads about the subscription of a tenant.
type accountState struct {
	status    msgv1.SubscriptionAccountStatus
	trialUsed bool
	features  []msgv1.Feature
}

// subscribed is true for a paid subscription or a trial, also when a
// payment is late or a cancellation waits for the end of the period.
func (s *accountState) subscribed() bool {
	switch s.status {
	case msgv1.SubscriptionAccountStatus_SUBSCRIPTION_ACCOUNT_STATUS_ACTIVE,
		msgv1.SubscriptionAccountStatus_SUBSCRIPTION_ACCOUNT_STATUS_ACTIVE_TRIAL,
		msgv1.SubscriptionAccountStatus_SUBSCRIPTION_ACCOUNT_STATUS_PAST_DUE,
		msgv1.SubscriptionAccountStatus_SUBSCRIPTION_ACCOUNT_STATUS_ACTIVE_PENDING_CANCELLATION:
		return true
	default:
		return false
	}
}

func (c *cloudAccount) state(ctx context.Context) (*accountState, error) {
	res, err := c.sub.GetSubscriptionAccountStatus(ctx, &ctv1.GetSubscriptionAccountStatusRequest{})
	if err != nil {
		return nil, fmt.Errorf("account: subscription status: %w", err)
	}
	st := &accountState{
		status:    res.GetStatus(),
		trialUsed: res.GetTrialStatus() != nil || res.GetHistoricalTrialStatus() != nil,
	}
	for _, e := range res.GetEntitlements() {
		st.features = append(st.features, e.GetEntitlement().GetFeature())
	}
	return st, nil
}

func (c *cloudAccount) activateTrial(ctx context.Context) error {
	if _, err := c.sub.ActivateTrialSubscription(ctx, &ctv1.ActivateTrialSubscriptionRequest{}); err != nil {
		return fmt.Errorf("account: start the trial: %w", err)
	}
	return nil
}

func (c *cloudAccount) hasBillingProfile(ctx context.Context) (bool, error) {
	_, err := c.billing.GetBillingCustomer(ctx, &ctv1.GetBillingCustomerRequest{})
	if status.Code(err) == codes.NotFound {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("account: billing profile: %w", err)
	}
	return true, nil
}

func (c *cloudAccount) createBillingProfile(ctx context.Context, d BillingDetails) error {
	req := &ctv1.CreateBillingCustomerRequest{}
	req.SetCustomerName(d.Name)
	req.SetCustomerPhone(d.Phone)
	req.SetCustomerBillingAddressCountry(d.Country)
	req.SetCustomerBillingAddressState(d.State)
	req.SetCustomerBillingAddressCity(d.City)
	req.SetCustomerBillingAddressPostalCode(d.Postal)
	req.SetCustomerBillingAddressLine_1(d.Line1)
	if d.Line2 != "" {
		req.SetCustomerBillingAddressLine_2(d.Line2)
	}
	if d.TaxID != "" {
		req.SetCustomerTaxId(d.TaxID)
	}
	res, err := c.billing.CreateBillingCustomer(ctx, req)
	if err != nil {
		return fmt.Errorf("account: create the billing profile: %w", err)
	}
	if errs := res.GetErrors(); len(errs) > 0 {
		return fmt.Errorf("account: the billing provider refused the billing profile: %s", errs[0].GetMessage())
	}
	return nil
}
