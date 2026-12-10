package account

import (
	"context"
	"fmt"
	"strings"

	ctv1grpc "buf.build/gen/go/safedep/api/grpc/go/safedep/services/controltower/v1/controltowerv1grpc"
	msgv1 "buf.build/gen/go/safedep/api/protocolbuffers/go/safedep/messages/controltower/v1"
	ctv1 "buf.build/gen/go/safedep/api/protocolbuffers/go/safedep/services/controltower/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Cloud holds the subscription and billing calls of one tenant. It is the
// only builder of the billing profile and trial requests, for this flow and
// for the subscription commands. Its methods return the gRPC error without a
// prefix, so that each caller keeps its own error text.
type Cloud struct {
	sub     ctv1grpc.SubscriptionServiceClient
	billing ctv1grpc.BillingServiceClient
}

func NewCloud(conn grpc.ClientConnInterface) *Cloud {
	return &Cloud{
		sub:     ctv1grpc.NewSubscriptionServiceClient(conn),
		billing: ctv1grpc.NewBillingServiceClient(conn),
	}
}

// Customer is the billing profile of a tenant.
type Customer struct {
	ID      string
	Name    string
	Email   string
	Phone   string
	Country string
	State   string
	City    string
	Postal  string
	Line1   string
	Line2   string
	TaxID   string
}

// ProviderError is a field that the billing provider refused.
type ProviderError struct {
	Type    string
	Param   string
	Message string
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

func (c *Cloud) state(ctx context.Context) (*accountState, error) {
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

func (c *Cloud) ActivateTrial(ctx context.Context) error {
	_, err := c.sub.ActivateTrialSubscription(ctx, &ctv1.ActivateTrialSubscriptionRequest{})
	return err
}

// GetCustomer returns false and no error when the tenant has no billing
// profile.
func (c *Cloud) GetCustomer(ctx context.Context) (*Customer, bool, error) {
	res, err := c.billing.GetBillingCustomer(ctx, &ctv1.GetBillingCustomerRequest{})
	if status.Code(err) == codes.NotFound {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return customerFromProto(res.GetBillingCustomer()), true, nil
}

// CreateCustomer returns the fields that the billing provider refused
// separately from the error of the call.
func (c *Cloud) CreateCustomer(ctx context.Context, d BillingDetails) (*Customer, []ProviderError, error) {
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
		return nil, nil, err
	}
	var perr []ProviderError
	for _, e := range res.GetErrors() {
		perr = append(perr, ProviderError{Type: e.GetType(), Param: e.GetParam(), Message: e.GetMessage()})
	}
	return customerFromProto(res.GetBillingCustomer()), perr, nil
}

// CustomerCreator is the call that CreateBillingProfile needs. The
// subscription commands give their own service, which adds its error text.
type CustomerCreator interface {
	CreateCustomer(ctx context.Context, d BillingDetails) (*Customer, []ProviderError, error)
}

// MissingBillingError lists the flags of the required billing fields that
// have no value. Each caller writes its own text, because only a run without
// a terminal can give the fields in a prompt instead.
type MissingBillingError struct {
	Flags []string
}

func (e *MissingBillingError) Error() string {
	return "missing billing details: " + strings.Join(e.Flags, ", ")
}

// BillingRefusedError is the first field that the billing provider refused.
type BillingRefusedError struct {
	Refused ProviderError
}

func (e *BillingRefusedError) Error() string {
	return "the billing provider refused the billing profile: " + e.Refused.Message
}

// CreateBillingProfile asks for the missing billing fields with prompt, when
// prompt is not nil, and creates the billing profile. A missing required
// field is a MissingBillingError, and a field that the billing provider
// refuses is a BillingRefusedError.
func CreateBillingProfile(ctx context.Context, c CustomerCreator, d BillingDetails,
	prompt func(BillingDetails) (BillingDetails, error),
) (*Customer, error) {
	if prompt != nil {
		var err error
		if d, err = prompt(d); err != nil {
			return nil, err
		}
	}
	if missing := MissingBillingFlags(d); len(missing) > 0 {
		return nil, &MissingBillingError{Flags: missing}
	}
	cust, perr, err := c.CreateCustomer(ctx, d)
	if err != nil {
		return nil, err
	}
	if len(perr) > 0 {
		return nil, &BillingRefusedError{Refused: perr[0]}
	}
	return cust, nil
}

func customerFromProto(c *msgv1.BillingCustomer) *Customer {
	return &Customer{
		ID:      c.GetId(),
		Name:    c.GetCustomerName(),
		Email:   c.GetCustomerEmail(),
		Phone:   c.GetCustomerPhone(),
		Country: c.GetCustomerBillingAddressCountry(),
		State:   c.GetCustomerBillingAddressState(),
		City:    c.GetCustomerBillingAddressCity(),
		Postal:  c.GetCustomerBillingAddressPostalCode(),
		Line1:   c.GetCustomerBillingAddressLine_1(),
		Line2:   c.GetCustomerBillingAddressLine_2(),
		TaxID:   c.GetCustomerTaxId(),
	}
}
