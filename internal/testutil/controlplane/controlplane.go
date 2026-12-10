// Package controlplane is an in-process fake of the SafeDep Cloud control
// plane for tests of the account flow: the user, onboarding, API key,
// subscription and billing services.
package controlplane

import (
	"context"
	"errors"
	"net"
	"slices"
	"sync"
	"testing"
	"time"

	ctv1grpc "buf.build/gen/go/safedep/api/grpc/go/safedep/services/controltower/v1/controltowerv1grpc"
	msgv1 "buf.build/gen/go/safedep/api/protocolbuffers/go/safedep/messages/controltower/v1"
	ctv1 "buf.build/gen/go/safedep/api/protocolbuffers/go/safedep/services/controltower/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	tenantHdr = "x-tenant-id"
	tokenHdr  = "x-test-token"
)

// Tenant is what the fake knows about one tenant.
type Tenant struct {
	Owner          bool
	Status         msgv1.SubscriptionAccountStatus
	TrialUsed      bool
	Features       []msgv1.Feature
	BillingProfile bool
}

// Cloud is the state of the fake. The services read and change it, and a
// test asserts on it after the call under test returns.
type Cloud struct {
	mu      sync.Mutex
	Tenants map[string]*Tenant

	ActivateErr error
	// BillingRefusal is the message of a field that the billing provider
	// refuses. An empty value accepts the billing profile.
	BillingRefusal string
	// LateEntitlements keeps a new trial out of the status reads, as a
	// webhook of the billing provider that does not come.
	LateEntitlements bool
	// RefusedToken is a sign-in token that the user service answers with
	// Unauthenticated, as for an expired or revoked token.
	RefusedToken string

	Onboarded      []*ctv1.OnboardUserRequest
	APIKeysCreated int
	BillingCreated []*ctv1.CreateBillingCustomerRequest
	TrialsStarted  []string
	// Calls counts the requests that reached the fake.
	Calls int
}

func (c *Cloud) tenant(ctx context.Context) *Tenant {
	c.Calls++
	md, _ := metadata.FromIncomingContext(ctx)
	if v := md.Get(tenantHdr); len(v) > 0 {
		return c.Tenants[v[0]]
	}
	return nil
}

type users struct {
	ctv1grpc.UnimplementedUserServiceServer
	*Cloud
}

func (c users) GetUserInfo(ctx context.Context, _ *ctv1.GetUserInfoRequest) (*ctv1.GetUserInfoResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.Calls++
	md, _ := metadata.FromIncomingContext(ctx)
	if c.RefusedToken != "" && slices.Contains(md.Get(tokenHdr), c.RefusedToken) {
		return nil, status.Error(codes.Unauthenticated, "token expired")
	}
	res := &ctv1.GetUserInfoResponse{}
	for domain, t := range c.Tenants {
		level := msgv1.AccessLevel_ACCESS_LEVEL_MEMBER
		if t.Owner {
			level = msgv1.AccessLevel_ACCESS_LEVEL_OWNER
		}
		res.Access = append(res.Access, &msgv1.Access{Level: level, Tenant: &msgv1.Tenant{Domain: domain}})
	}
	return res, nil
}

type onboarding struct {
	ctv1grpc.UnimplementedOnboardingServiceServer
	*Cloud
}

func (c onboarding) OnboardUser(_ context.Context, req *ctv1.OnboardUserRequest) (*ctv1.OnboardUserResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.Calls++
	c.Onboarded = append(c.Onboarded, req)
	c.Tenants[req.GetOrganizationDomain()] = &Tenant{Owner: true}
	return &ctv1.OnboardUserResponse{Tenant: &msgv1.Tenant{Domain: req.GetOrganizationDomain()}}, nil
}

type apiKeys struct {
	ctv1grpc.UnimplementedApiKeyServiceServer
	*Cloud
}

func (c apiKeys) CreateApiKey(context.Context, *ctv1.CreateApiKeyRequest) (*ctv1.CreateApiKeyResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.Calls++
	c.APIKeysCreated++
	return &ctv1.CreateApiKeyResponse{Key: "sk-new", KeyId: "key-new",
		ExpiresAt: timestamppb.New(time.Now().Add(90 * 24 * time.Hour))}, nil
}

type subscriptions struct {
	ctv1grpc.UnimplementedSubscriptionServiceServer
	*Cloud
}

func (c subscriptions) GetSubscriptionAccountStatus(ctx context.Context, _ *ctv1.GetSubscriptionAccountStatusRequest,
) (*ctv1.GetSubscriptionAccountStatusResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := c.tenant(ctx)
	if t == nil {
		return nil, status.Error(codes.PermissionDenied, "no tenant")
	}
	res := &ctv1.GetSubscriptionAccountStatusResponse{Status: t.Status}
	if t.TrialUsed {
		res.HistoricalTrialStatus = &ctv1.GetSubscriptionAccountStatusResponse_TrialStatus{DaysRemaining: 0}
	}
	for _, feat := range t.Features {
		res.Entitlements = append(res.Entitlements, &ctv1.GetSubscriptionAccountStatusResponse_EntitlementWithAttributes{
			Entitlement: &msgv1.Entitlement{Feature: feat},
		})
	}
	return res, nil
}

func (c subscriptions) ActivateTrialSubscription(ctx context.Context, _ *ctv1.ActivateTrialSubscriptionRequest,
) (*ctv1.ActivateTrialSubscriptionResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := c.tenant(ctx)
	if c.ActivateErr != nil {
		return nil, c.ActivateErr
	}
	md, _ := metadata.FromIncomingContext(ctx)
	c.TrialsStarted = append(c.TrialsStarted, md.Get(tenantHdr)...)
	if !c.LateEntitlements {
		t.Status = msgv1.SubscriptionAccountStatus_SUBSCRIPTION_ACCOUNT_STATUS_ACTIVE_TRIAL
		t.TrialUsed = true
		t.Features = []msgv1.Feature{msgv1.Feature_FEATURE_ENDPOINT_SYNC, msgv1.Feature_FEATURE_POLICY_MANAGEMENT}
	}
	return &ctv1.ActivateTrialSubscriptionResponse{}, nil
}

type billing struct {
	ctv1grpc.UnimplementedBillingServiceServer
	*Cloud
}

func (c billing) GetBillingCustomer(ctx context.Context, _ *ctv1.GetBillingCustomerRequest,
) (*ctv1.GetBillingCustomerResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.tenant(ctx).BillingProfile {
		return nil, status.Error(codes.NotFound, "no billing customer")
	}
	return &ctv1.GetBillingCustomerResponse{}, nil
}

func (c billing) CreateBillingCustomer(ctx context.Context, req *ctv1.CreateBillingCustomerRequest,
) (*ctv1.CreateBillingCustomerResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := c.tenant(ctx)
	if c.BillingRefusal != "" {
		res := &ctv1.CreateBillingCustomerResponse{}
		refusal := &msgv1.BillingProviderError{}
		refusal.SetMessage(c.BillingRefusal)
		res.SetErrors([]*msgv1.BillingProviderError{refusal})
		return res, nil
	}
	t.BillingProfile = true
	c.BillingCreated = append(c.BillingCreated, req)
	return &ctv1.CreateBillingCustomerResponse{}, nil
}

// Serve starts the fake and returns a function that opens a connection to
// it. The connection sends the tenant and the token in headers, as the
// connection to SafeDep Cloud does.
func Serve(t testing.TB, c *Cloud) func(token, tenant string) (*grpc.ClientConn, error) {
	t.Helper()
	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer()
	ctv1grpc.RegisterUserServiceServer(srv, users{Cloud: c})
	ctv1grpc.RegisterOnboardingServiceServer(srv, onboarding{Cloud: c})
	ctv1grpc.RegisterApiKeyServiceServer(srv, apiKeys{Cloud: c})
	ctv1grpc.RegisterSubscriptionServiceServer(srv, subscriptions{Cloud: c})
	ctv1grpc.RegisterBillingServiceServer(srv, billing{Cloud: c})
	go func() {
		if err := srv.Serve(lis); err != nil && !errors.Is(err, grpc.ErrServerStopped) {
			t.Errorf("controlplane: serve: %v", err)
		}
	}()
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
