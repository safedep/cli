package endpoint

import (
	"context"
	"testing"
	"time"

	controltowerv1grpc "buf.build/gen/go/safedep/api/grpc/go/safedep/services/controltower/v1/controltowerv1grpc"
	messagescontroltowerv1 "buf.build/gen/go/safedep/api/protocolbuffers/go/safedep/messages/controltower/v1"
	controltowerv1 "buf.build/gen/go/safedep/api/protocolbuffers/go/safedep/services/controltower/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func TestPrettyEnum(t *testing.T) {
	cases := []struct {
		name, in, prefix, want string
	}{
		{"strips prefix and lowercases", "ENDPOINT_OS_LINUX", "ENDPOINT_OS_", "linux"},
		{"unspecified maps to unknown", "ENDPOINT_OS_UNSPECIFIED", "ENDPOINT_OS_", "unknown"},
		{"empty value maps to unknown", "", "ENDPOINT_OS_", "unknown"},
		{"different prefix family", "ECOSYSTEM_NPM", "ECOSYSTEM_", "npm"},
		{"non-matching prefix returned lowercased", "WEIRD_VALUE", "ENDPOINT_OS_", "weird_value"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, prettyEnum(tc.in, tc.prefix))
		})
	}
}

func TestMapPmgActions(t *testing.T) {
	t.Run("all known actions translate", func(t *testing.T) {
		got, err := mapPmgActions([]GuardAction{"blocked", "confirmed", "trusted", "cooldown-blocked"})
		require.NoError(t, err)
		assert.Equal(t, []messagescontroltowerv1.PmgPackageAction{
			messagescontroltowerv1.PmgPackageAction_PMG_PACKAGE_ACTION_BLOCKED,
			messagescontroltowerv1.PmgPackageAction_PMG_PACKAGE_ACTION_CONFIRMED,
			messagescontroltowerv1.PmgPackageAction_PMG_PACKAGE_ACTION_TRUSTED,
			messagescontroltowerv1.PmgPackageAction_PMG_PACKAGE_ACTION_COOLDOWN_BLOCKED,
		}, got)
	})

	t.Run("empty input is empty output", func(t *testing.T) {
		got, err := mapPmgActions(nil)
		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("unknown action returns error", func(t *testing.T) {
		_, err := mapPmgActions([]GuardAction{"allowed"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "unknown action")
	})
}

func TestPmgActionToCLI(t *testing.T) {
	cases := []struct {
		in   messagescontroltowerv1.PmgPackageAction
		want GuardAction
	}{
		{messagescontroltowerv1.PmgPackageAction_PMG_PACKAGE_ACTION_BLOCKED, "blocked"},
		{messagescontroltowerv1.PmgPackageAction_PMG_PACKAGE_ACTION_CONFIRMED, "confirmed"},
		{messagescontroltowerv1.PmgPackageAction_PMG_PACKAGE_ACTION_TRUSTED, "trusted"},
		{messagescontroltowerv1.PmgPackageAction_PMG_PACKAGE_ACTION_COOLDOWN_BLOCKED, "cooldown-blocked"},
	}
	for _, tc := range cases {
		t.Run(string(tc.want)+"-roundtrips", func(t *testing.T) {
			assert.Equal(t, tc.want, pmgActionToCLI(tc.in))
		})
	}

	t.Run("unspecified falls through to enum String", func(t *testing.T) {
		got := pmgActionToCLI(messagescontroltowerv1.PmgPackageAction_PMG_PACKAGE_ACTION_UNSPECIFIED)
		assert.NotEmpty(t, string(got))
	})
}

func TestVerdictFor(t *testing.T) {
	cases := []struct {
		name       string
		action     messagescontroltowerv1.PmgPackageAction
		isMalware  bool
		isVerified bool
		want       string
	}{
		{"verified malware is malicious", messagescontroltowerv1.PmgPackageAction_PMG_PACKAGE_ACTION_BLOCKED, true, true, "malicious"},
		{"unverified malware is suspicious", messagescontroltowerv1.PmgPackageAction_PMG_PACKAGE_ACTION_BLOCKED, true, false, "suspicious"},
		{"plain blocked falls back", messagescontroltowerv1.PmgPackageAction_PMG_PACKAGE_ACTION_BLOCKED, false, false, "blocked"},
		{"cooldown is cooldown", messagescontroltowerv1.PmgPackageAction_PMG_PACKAGE_ACTION_COOLDOWN_BLOCKED, false, false, "cooldown"},
		{"cooldown ignores malware flag", messagescontroltowerv1.PmgPackageAction_PMG_PACKAGE_ACTION_COOLDOWN_BLOCKED, true, true, "cooldown"},
		{"confirmed has no verdict", messagescontroltowerv1.PmgPackageAction_PMG_PACKAGE_ACTION_CONFIRMED, false, false, ""},
		{"trusted has no verdict", messagescontroltowerv1.PmgPackageAction_PMG_PACKAGE_ACTION_TRUSTED, false, false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, verdictFor(tc.action, tc.isMalware, tc.isVerified))
		})
	}
}

func TestWindowFromDuration(t *testing.T) {
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	t.Run("positive duration produces trailing window", func(t *testing.T) {
		w := WindowFromDuration(now, 24*time.Hour)
		assert.Equal(t, now.Add(-24*time.Hour), w.Start)
		assert.Equal(t, now, w.End)
	})
	t.Run("zero duration produces zero window", func(t *testing.T) {
		assert.Equal(t, TimeWindow{}, WindowFromDuration(now, 0))
	})
	t.Run("negative duration produces zero window", func(t *testing.T) {
		assert.Equal(t, TimeWindow{}, WindowFromDuration(now, -1*time.Hour))
	})
}

type fakeEventClient struct {
	controltowerv1grpc.EndpointManagementServiceClient
	heldFrom  time.Time
	guardReqs []*controltowerv1.ListPackageGuardEventsRequest
}

func (f *fakeEventClient) ListPackageGuardEvents(_ context.Context, req *controltowerv1.ListPackageGuardEventsRequest, _ ...grpc.CallOption) (*controltowerv1.ListPackageGuardEventsResponse, error) {
	f.guardReqs = append(f.guardReqs, req)
	if !f.heldFrom.IsZero() && req.GetTimeRange().GetStart().AsTime().Before(f.heldFrom) {
		st, err := status.New(codes.OutOfRange, "the time range starts before the events that SafeDep Cloud holds").
			WithDetails(controltowerv1.HeldEventRange_builder{EventsHeldFrom: timestamppb.New(f.heldFrom)}.Build())
		if err != nil {
			return nil, err
		}
		return nil, st.Err()
	}
	e := controltowerv1.EndpointToolEvent_builder{
		EndpointId: "ep-1",
		Timestamp:  timestamppb.New(f.heldFrom.Add(time.Hour)),
	}.Build()
	return controltowerv1.ListPackageGuardEventsResponse_builder{
		Events: []*controltowerv1.EndpointToolEvent{e},
	}.Build(), nil
}

// The default --since window can start before the retention of the tenant.
// The server fails such a window with OUT_OF_RANGE, and the command lists the
// events from the held start instead of failing.
func TestListGuardEventsReadsFromTheHeldStartWhenTheWindowStartsBeforeIt(t *testing.T) {
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	heldFrom := now.Add(-3 * 24 * time.Hour)
	client := &fakeEventClient{heldFrom: heldFrom}
	svc := &Service{client: client}

	res, err := svc.ListGuardEvents(context.Background(), GuardEventsInput{
		Window: WindowFromDuration(now, 7*24*time.Hour),
	})

	require.NoError(t, err)
	require.Len(t, res.Events, 1)
	assert.Equal(t, "ep-1", res.Events[0].EndpointID)
	require.Len(t, client.guardReqs, 2)
	assert.Equal(t, heldFrom, client.guardReqs[1].GetTimeRange().GetStart().AsTime())
	assert.Equal(t, now, client.guardReqs[1].GetTimeRange().GetEnd().AsTime())
}

// The endpoint, the run and the actions narrow the events on the server, so a
// page holds only the events the command shows.
func TestListGuardEventsSendsTheFiltersToTheServer(t *testing.T) {
	client := &fakeEventClient{}
	svc := &Service{client: client}

	_, err := svc.ListGuardEvents(context.Background(), GuardEventsInput{
		EndpointIDs:  []string{"ep-1"},
		InvocationID: "inv-1",
		Actions:      []GuardAction{ActionBlocked},
	})

	require.NoError(t, err)
	require.Len(t, client.guardReqs, 1)
	f := client.guardReqs[0].GetFilters()
	assert.Equal(t, []string{"ep-1"}, f.GetContext().GetEndpointIds())
	assert.Equal(t, "inv-1", f.GetContext().GetInvocationId())
	assert.Equal(t, []messagescontroltowerv1.PmgPackageAction{
		messagescontroltowerv1.PmgPackageAction_PMG_PACKAGE_ACTION_BLOCKED,
	}, f.GetPackageActions())
}
