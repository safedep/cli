package account

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	msgv1 "buf.build/gen/go/safedep/api/protocolbuffers/go/safedep/messages/controltower/v1"
	"github.com/safedep/cli/internal/tui"
	"github.com/safedep/dry/log"
	drytui "github.com/safedep/dry/tui"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	fixSubscribe   = "safedep subscription create"
	fixOwnerTrial  = "safedep subscription trial enable"
	fixStartTrial  = "--start-trial"
	trialUsedIntro = "The trial of %s ended, and the tenant has no subscription"
)

// cloudFeatures are the plan features that the cloud link of the tools
// needs. CheckIn and SyncEvents need endpoint sync, and every cloud policy
// call needs policy management.
var cloudFeatures = []msgv1.Feature{
	msgv1.Feature_FEATURE_ENDPOINT_SYNC,
	msgv1.Feature_FEATURE_POLICY_MANAGEMENT,
}

// trialStep decides whether the plan offers the trial. When it does not, and
// the tenant has no subscription, the issue says why and what to run.
func trialStep(in Input, sess *session, st *accountState) (bool, *Issue) {
	switch {
	case st.subscribed():
		return false, nil
	case st.trialUsed:
		return false, trialUsedIssue(sess.tenant, st.features)
	case !sess.owner:
		return false, &Issue{
			Code:    IssueTrialOwnerRequired,
			Message: fmt.Sprintf("%s has no subscription. Only an Owner of the tenant can start the trial", sess.tenant),
			Fix:     fixOwnerTrial,
		}
	case in.StartTrial || prompting(in):
		return true, nil
	default:
		return false, &Issue{
			Code:    IssueTrialNotStarted,
			Message: fmt.Sprintf("%s has no subscription. Without a prompt, the trial starts only with %s", sess.tenant, fixStartTrial),
			Fix:     fixStartTrial,
		}
	}
}

func trialUsedIssue(tenant string, features []msgv1.Feature) *Issue {
	includes := "no feature"
	if len(features) > 0 {
		names := make([]string, 0, len(features))
		for _, f := range features {
			names = append(names, featureToken(f))
		}
		includes = strings.Join(names, ", ")
	}
	return &Issue{
		Code:    IssueTrialUsed,
		Message: fmt.Sprintf(trialUsedIntro+". The plan includes: %s", tenant, includes),
		Fix:     fixSubscribe,
	}
}

// checkBillingProfile reports whether the trial needs a new billing profile.
// Without a prompt, the billing flags must hold every required field before
// the plan shows, so that a missing flag changes nothing.
func checkBillingProfile(ctx context.Context, in Input, acct *Cloud, tenant string) (bool, error) {
	_, exists, err := acct.GetCustomer(ctx)
	if err != nil {
		return false, fmt.Errorf("account: billing profile: %w", err)
	}
	if exists {
		return false, nil
	}
	if prompting(in) {
		return true, nil
	}
	if missing := MissingBillingFlags(in.Billing); len(missing) > 0 {
		return false, &Refusal{
			Issue:   IssueBillingDetailsMissing,
			Message: fmt.Sprintf("%s has no billing profile, and the trial needs one", tenant),
			Fix:     "Give the billing details with " + strings.Join(missing, ", "),
		}
	}
	return true, nil
}

// startTrial creates the billing profile when needed, starts the trial and
// waits for the entitlements. It returns the account state to use for the
// plan scope, and CloudActivating when the entitlements did not come in time.
// A trial that SafeDep Cloud refuses for a known reason becomes an issue.
func startTrial(ctx context.Context, in Input, deps Deps, acct *Cloud, st *accountState,
	needProfile bool, res *Result,
) (*accountState, string, error) {
	if needProfile {
		if err := createBillingProfile(ctx, in, deps, acct); err != nil {
			return nil, "", err
		}
	}

	if err := acct.ActivateTrial(ctx); err != nil {
		switch status.Code(err) {
		case codes.AlreadyExists:
			res.Issues = append(res.Issues, *trialUsedIssue(res.Tenant, st.features))
			return st, "", nil
		case codes.PermissionDenied:
			res.Issues = append(res.Issues, Issue{
				Code:    IssueTrialOwnerRequired,
				Message: fmt.Sprintf("SafeDep Cloud refused the trial for %s. Only an Owner of the tenant can start it", res.Tenant),
				Fix:     fixOwnerTrial,
			})
			return st, "", nil
		}
		return nil, "", fmt.Errorf("account: start the trial: %w", err)
	}
	res.TrialStarted = true

	drytui.Success("Trial started for %s.", res.Tenant)
	wait := durationOr(deps.TrialWait, defaultTrialWait)
	if active, ok := waitForTrial(ctx, acct, wait, durationOr(deps.PollEvery, defaultPollEvery)); ok {
		return active, "", nil
	}
	drytui.Info("SafeDep Cloud did not send the entitlements in %s. The tools get the cloud policy at their next fetch.", wait)
	return st, CloudActivating, nil
}

func createBillingProfile(ctx context.Context, in Input, deps Deps, acct *Cloud) error {
	var prompt func(BillingDetails) (BillingDetails, error)
	if prompting(in) {
		drytui.Info("The trial needs a billing profile of the tenant.")
		prompt = deps.Prompts.Billing
	}
	_, err := CreateBillingProfile(ctx, acct, in.Billing, prompt)
	var missing *MissingBillingError
	var refused *BillingRefusedError
	switch {
	case errors.As(err, &missing), errors.As(err, &refused):
		return fmt.Errorf("account: %w", err)
	case err != nil:
		return fmt.Errorf("account: create the billing profile: %w", err)
	}
	drytui.Success("Billing profile created.")
	return nil
}

// waitForTrial reads the account until it has a subscription. The billing
// provider sends the entitlements through a webhook after the trial starts.
// A failed read is not an error: the trial started, and the tools get the
// policy at their next fetch.
func waitForTrial(ctx context.Context, acct *Cloud, wait, every time.Duration) (*accountState, bool) {
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	for {
		st, err := acct.state(ctx)
		if err == nil && st.subscribed() {
			return st, true
		}
		if err != nil {
			log.Warnf("account: read the account after the trial started: %v", err)
		}
		select {
		case <-ctx.Done():
			return nil, false
		case <-time.After(every):
		}
	}
}

// applyPlanScope sets the cloud link state and an issue for each cloud
// feature that the plan does not include. A missing feature is not an
// error: each tool keeps its baseline protection.
func applyPlanScope(res *Result, st *accountState, cloudState string) {
	if cloudState != "" {
		res.Cloud = cloudState
		return
	}
	res.Cloud = CloudLinked
	for _, f := range cloudFeatures {
		if slices.Contains(st.features, f) {
			continue
		}
		res.Cloud = CloudNotInPlan
		res.Issues = append(res.Issues, PlanFeatureIssue(featureToken(f)))
	}
}

// PlanFeatureIssue is the issue of a SafeDep Cloud feature that the plan of the
// tenant does not include. feature is empty when the reply names none.
func PlanFeatureIssue(feature string) Issue {
	msg := "The plan of the tenant does not include a SafeDep Cloud feature. The tools keep their baseline protection"
	if feature != "" {
		msg = fmt.Sprintf("The plan of the tenant does not include %s. The tools keep their baseline protection", feature)
	}
	return Issue{Code: IssuePlanFeatureMissing, Feature: feature, Message: msg, Fix: fixSubscribe}
}

func statusToken(s msgv1.SubscriptionAccountStatus) string {
	return tui.EnumToken(s.String(), "SUBSCRIPTION_ACCOUNT_STATUS_")
}

func featureToken(f msgv1.Feature) string {
	return featureTokenOf(f.String())
}

// featureTokenOf turns the enum name of a feature, as in
// "FEATURE_ENDPOINT_SYNC", into the token that subscription status shows.
func featureTokenOf(name string) string {
	return tui.EnumToken(name, "FEATURE_")
}

func durationOr(d, fallback time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return fallback
}
