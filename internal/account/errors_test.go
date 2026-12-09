package account

import (
	"errors"
	"fmt"
	"testing"

	errorv1 "buf.build/gen/go/safedep/api/protocolbuffers/go/safedep/messages/error/v1"
	"github.com/safedep/dry/usefulerror"
	"github.com/stretchr/testify/assert"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// TestPlanIssue guards plan scope: a feature that the plan does not include
// is an issue with the upgrade command, and every other refusal stays an
// error, so a role problem does not read as "not in plan".
func TestPlanIssue(t *testing.T) {
	entitlement := func(feature string) error {
		b := usefulerror.NewStatus(codes.PermissionDenied, "required entitlement is not available for tenant").
			WithReason(errorv1.ErrorReason_ERROR_REASON_ENTITLEMENT_NOT_AVAILABLE)
		if feature != "" {
			b = b.WithMetadata("feature", feature)
		}
		return b.Err()
	}

	tests := []struct {
		name        string
		err         error
		wantOK      bool
		wantFeature string
	}{
		{name: "missing feature names the feature", err: entitlement("FEATURE_ENDPOINT_SYNC"), wantOK: true, wantFeature: "endpoint-sync"},
		{name: "wrapped refusal", err: fmt.Errorf("check in: %w", entitlement("FEATURE_POLICY_MANAGEMENT")), wantOK: true, wantFeature: "policy-management"},
		{name: "refusal with no feature", err: entitlement(""), wantOK: true},
		{name: "permission denied for a role", err: status.Error(codes.PermissionDenied, "owner role required")},
		{name: "other code", err: status.Error(codes.Unavailable, "no route")},
		{name: "not a status", err: errors.New("boom")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			issue, ok := PlanIssue(tc.err)
			assert.Equal(t, tc.wantOK, ok)
			if !tc.wantOK {
				return
			}
			assert.Equal(t, IssuePlanFeatureMissing, issue.Code)
			assert.Equal(t, tc.wantFeature, issue.Feature)
			assert.Equal(t, "safedep subscription create", issue.Fix)
		})
	}
}
