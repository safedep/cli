// Package account brings a person to a signed-in tenant of SafeDep Cloud:
// the device code sign-in, the sign-up with a new tenant, the trial of a
// tenant with no subscription, and the plan scope of the tenant. setup
// install calls Ensure. The package lives outside internal/cmd because
// sibling command packages must not import each other.
package account

import (
	"context"
	"errors"
	"fmt"
	"time"

	cliauth "github.com/safedep/cli/internal/auth"
	"github.com/safedep/dry/cloud"
	"github.com/safedep/dry/log"
	"google.golang.org/grpc"
)

// Issue codes in Result.Issues and in a Refusal.
const (
	IssueSignInRequired        = "SIGN_IN_REQUIRED"
	IssueBillingDetailsMissing = "BILLING_DETAILS_MISSING"
	IssueTrialNotStarted       = "TRIAL_NOT_STARTED"
	IssueTrialOwnerRequired    = "TRIAL_OWNER_REQUIRED"
	IssueTrialUsed             = "TRIAL_USED"
	IssuePlanFeatureMissing    = "PLAN_FEATURE_MISSING"
)

// States of the cloud link in Result.Cloud.
const (
	CloudLinked     = "linked"
	CloudActivating = "activating"
	CloudNotInPlan  = "not-in-plan"
	// CloudPlanUnchecked is the state of a tenant that the flow linked with
	// the stored API key and no sign-in. An API key cannot read the plan of
	// the tenant, so the flow does not read the plan and starts no trial.
	CloudPlanUnchecked = "plan-unchecked"
)

const (
	defaultTrialWait = 60 * time.Second
	defaultPollEvery = 2 * time.Second
)

// ErrDeclined is the result of a plan that the person did not accept.
var ErrDeclined = errors.New("account: the plan was not accepted")

// SignInPlanLine is the plan line of a new sign-in. The person accepts it
// before the sign-in, because a sign-in stores a credential and a sign-up
// creates a tenant.
const SignInPlanLine = "Sign in to SafeDep Cloud. A new account also creates a tenant"

// tenantPlanLine names the tenant of a stored sign-in or API key, so the
// person sees where the tools report before accepting the plan.
func tenantPlanLine(tenant string) string {
	return "Use the SafeDep Cloud tenant " + tenant
}

// Input holds the choices of the person who runs the flow.
type Input struct {
	// Interactive is true when stdin and stderr are a terminal and dry/tui
	// is not in agent mode. Without it the flow does not prompt and does
	// not start the device code sign-in.
	Interactive bool
	// Yes accepts the plan without a prompt. It starts no trial.
	Yes bool
	// StartTrial lets a run with no prompt start the trial.
	StartTrial bool
	// Billing holds the billing details from flags. A prompt asks for the
	// missing ones.
	Billing BillingDetails
}

// Deps holds what the flow reaches outside the process. NewDeps fills it
// from App. Tests fill it with fakes.
type Deps struct {
	// Store receives the credentials of a new sign-in.
	Store cloud.CredentialStore
	// Stored returns the stored sign-in of the profile, or nil when there
	// is none.
	Stored func() (*Session, error)
	// StoredAPIKey returns the API key that the keychain holds, or nil.
	StoredAPIKey func() (*cloud.Credentials, error)
	// VerifyAPIKey checks a key before the flow uses it.
	VerifyAPIKey cliauth.APIKeyVerifier
	// DeviceFlow runs the device code sign-in. A person with no account
	// signs up on the same page.
	DeviceFlow func(context.Context) (*cliauth.DeviceFlowResult, error)
	// ConnFor opens a connection to the control plane.
	ConnFor cliauth.ControlPlaneConnFunc
	// CheckUserScope refuses on a managed endpoint, before the flow creates
	// a credential of the person there.
	CheckUserScope func() error
	// WriteUserCloudFile records the tenant in the user cloud file, so that
	// the machine is in user mode and each tool finds the tenant.
	WriteUserCloudFile func(tenant string) error
	Prompts            Prompts
	// TrialWait is how long the flow waits for the entitlements of a new
	// trial. Zero means 60 seconds.
	TrialWait time.Duration
	// PollEvery is the time between two reads of the account while the flow
	// waits. Zero means 2 seconds.
	PollEvery time.Duration
}

// Session is a stored sign-in: an OAuth access token and its tenant.
type Session struct {
	AccessToken string
	Tenant      string
}

// Prompts are the questions of the flow. The flow calls them only when
// Input.Interactive is true and Input.Yes is false, except Confirm.
type Prompts struct {
	// SignUp asks for the details of a new tenant.
	SignUp func(accessToken string) (*cliauth.RegistrationInput, error)
	// Tenant picks one tenant when the account has more than one.
	Tenant cliauth.TenantPicker
	// Billing asks for the billing details that are missing.
	Billing func(BillingDetails) (BillingDetails, error)
	// Confirm shows the plan and returns whether the person accepts it. The
	// caller adds the lines of its own plan. With a stored sign-in or API
	// key, the flow calls it one time, with the line of its tenant first.
	// Before a new sign-in, the flow calls it with SignInPlanLine, and after
	// the sign-in again only when the tenant adds lines, such as the trial.
	// With no prompt, Confirm accepts the plan with --yes and refuses it
	// otherwise.
	Confirm func(lines []string) (bool, error)
}

// Result is what the flow did and what the tenant has.
type Result struct {
	Tenant string `json:"tenant"`
	// Owner is true when the person is an Owner of Tenant.
	Owner bool `json:"owner"`
	// SignedIn is true when this run did the device code sign-in.
	SignedIn bool `json:"signed_in"`
	// Subscription is the status of the account, as in "active-trial".
	Subscription string `json:"subscription"`
	TrialStarted bool   `json:"trial_started"`
	// Cloud is the state of the cloud link: CloudLinked, CloudActivating,
	// CloudNotInPlan or CloudPlanUnchecked.
	Cloud  string  `json:"cloud"`
	Issues []Issue `json:"issues"`
}

// Issue is a fact about the account that the caller shows. It is not an
// error: the tools still work with their baseline protection.
type Issue struct {
	Code string `json:"code"`
	// Feature is the plan feature that is missing, for
	// IssuePlanFeatureMissing.
	Feature string `json:"feature,omitempty"`
	Message string `json:"message"`
	// Fix is the command or the flag that the person uses next.
	Fix string `json:"fix,omitempty"`
}

// Ensure signs the person in, or up, and makes sure that the tenant has a
// subscription or a trial when the person accepts the plan. A tenant that
// cannot get a trial is not an error: Result.Issues says why and what to
// run. A *Refusal means that the flow changed nothing and needs a terminal
// or a flag. A step that fails after a new sign-in gives an error that is
// not a *Refusal and that says the sign-in stays stored.
//
// Ensure refuses on a managed endpoint before it signs in, so that no
// per-user credential exists where IT controls the credential. When the
// person accepts the plan, Ensure writes the tenant to the user cloud file.
func Ensure(ctx context.Context, in Input, deps Deps) (*Result, error) {
	if deps.Prompts.Confirm == nil {
		return nil, errors.New("account: no plan confirmation")
	}
	if deps.WriteUserCloudFile == nil {
		return nil, errors.New("account: no writer of the user cloud file")
	}

	if err := deps.CheckUserScope(); err != nil {
		return nil, err
	}

	sess, hint, err := storedSession(ctx, deps)
	if err != nil {
		return nil, err
	}
	if sess != nil {
		return linkTenant(ctx, in, deps, sess)
	}
	if !in.Interactive {
		key, err := storedAPIKey(deps)
		if err != nil {
			return nil, err
		}
		if key != nil {
			return linkAPIKey(ctx, in, deps, *key)
		}
		return nil, &Refusal{
			Issue:   IssueSignInRequired,
			Message: "No complete SafeDep sign-in or usable API key is stored for this profile, and the device code sign-in needs a terminal",
			Fix:     "Run `safedep auth login` in a terminal, or `safedep auth login --api-key`, then run the command again",
		}
	}
	accepted, err := deps.Prompts.Confirm([]string{SignInPlanLine})
	if err != nil {
		return nil, err
	}
	if !accepted {
		return nil, ErrDeclined
	}
	if sess, err = signIn(ctx, in, deps, hint); err != nil {
		return nil, err
	}
	res, err := linkTenant(ctx, in, deps, sess)
	if err != nil {
		return nil, signInKept(sess.tenant, err)
	}
	return res, nil
}

func linkTenant(ctx context.Context, in Input, deps Deps, sess *session) (*Result, error) {
	conn, err := deps.ConnFor(sess.token, sess.tenant)
	if err != nil {
		return nil, err
	}
	defer closeConn(conn)
	acct := NewCloud(conn)

	st, err := acct.state(ctx)
	if err != nil {
		return nil, err
	}

	res := &Result{Tenant: sess.tenant, Owner: sess.owner, SignedIn: sess.fresh, Issues: []Issue{}}
	offer, issue := trialStep(in, sess, st)
	if issue != nil {
		res.Issues = append(res.Issues, *issue)
	}

	var lines []string
	if !sess.fresh {
		lines = append(lines, tenantPlanLine(sess.tenant))
	}
	needProfile := false
	if offer {
		lines = append(lines, fmt.Sprintf("Start the 30-day SafeDep trial for %s", sess.tenant))
		if needProfile, err = checkBillingProfile(ctx, in, acct, sess.tenant); err != nil {
			return nil, err
		}
	}

	if len(lines) > 0 {
		accepted, err := deps.Prompts.Confirm(lines)
		if err != nil {
			return nil, err
		}
		if !accepted {
			return nil, ErrDeclined
		}
	}
	if err := deps.WriteUserCloudFile(sess.tenant); err != nil {
		return nil, err
	}

	cloudState := ""
	if offer {
		st, cloudState, err = startTrial(ctx, in, deps, acct, st, needProfile, res)
		if err != nil {
			return nil, err
		}
	}

	res.Subscription = statusToken(st.status)
	applyPlanScope(res, st, cloudState)
	return res, nil
}

// prompting is true when the flow may ask the person a question.
func prompting(in Input) bool {
	return in.Interactive && !in.Yes
}

func closeConn(conn *grpc.ClientConn) {
	if err := conn.Close(); err != nil {
		log.Warnf("account: close control plane connection: %v", err)
	}
}
