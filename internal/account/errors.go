package account

import (
	"errors"
	"fmt"

	"github.com/safedep/cli/internal/toolowner"

	errorv1 "buf.build/gen/go/safedep/api/protocolbuffers/go/safedep/messages/error/v1"
	"github.com/safedep/dry/usefulerror"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
)

// Refusal is an error after which nothing changed. Issue is the code for
// JSON output, and Fix names the command or the flags to use. setup install
// and setup uninstall exit 3 on a refusal.
type Refusal struct {
	Issue   string
	Message string
	Fix     string
}

var _ usefulerror.UsefulError = (*Refusal)(nil)

func (r *Refusal) Error() string          { return r.Message + ": " + r.Fix }
func (r *Refusal) HumanError() string     { return r.Message }
func (r *Refusal) Help() string           { return r.Fix }
func (r *Refusal) AdditionalHelp() string { return "" }
func (r *Refusal) ReferenceURL() string   { return "" }
func (r *Refusal) Code() string           { return r.Issue }

// ExitCode is the exit code that the command returns for this refusal.
func (r *Refusal) ExitCode() int { return toolowner.ExitCodeRefused }

// Refusal marks the error as a refusal of the CLI that changed nothing.
func (r *Refusal) Refusal() {}

// PlanIssue reads the refusal of SafeDep Cloud for a feature that the plan of
// the tenant does not include: PERMISSION_DENIED with the reason
// ENTITLEMENT_NOT_AVAILABLE. A caller shows the issue in place of an error,
// because the tools keep their baseline protection. ok is false for every
// other error, a PERMISSION_DENIED for a role included.
func PlanIssue(err error) (Issue, bool) {
	if code, ok := usefulerror.GRPCCode(err); !ok || code != codes.PermissionDenied {
		return Issue{}, false
	}
	if reason, ok := usefulerror.ReasonOf(err); !ok || reason != errorv1.ErrorReason_ERROR_REASON_ENTITLEMENT_NOT_AVAILABLE {
		return Issue{}, false
	}
	feature := ""
	if info, ok := usefulerror.DetailAs[*errdetails.ErrorInfo](err); ok {
		if name := info.GetMetadata()["feature"]; name != "" {
			feature = featureTokenOf(name)
		}
	}
	return PlanFeatureIssue(feature), true
}

// IssueSignInKept is the code of an error after a new sign-in that the
// flow keeps.
const IssueSignInKept = "SIGN_IN_KEPT"

// signInKeptError is not a Refusal: the new sign-in, and a new tenant, stay.
type signInKeptError struct {
	tenant  string
	code    string
	message string
	help    string
	cause   error
}

func signInKept(tenant string, err error) error {
	e := &signInKeptError{tenant: tenant, code: IssueSignInKept, message: err.Error(),
		help: "Fix the cause, then run the command again. It uses the stored sign-in"}
	var r *Refusal
	switch {
	case errors.As(err, &r):
		e.code, e.message, e.help = r.Issue, r.Message, r.Fix
	case errors.Is(err, ErrDeclined):
		e.message = "The plan was not accepted"
		e.help = "Run the command again and accept the plan, or run safedep auth logout to remove the sign-in"
	default:
		e.cause = err
	}
	return e
}

func (e *signInKeptError) Error() string { return "account: " + e.HumanError() }
func (e *signInKeptError) HumanError() string {
	return fmt.Sprintf("The sign-in to %s stays stored, but the command stopped. %s", e.tenant, e.message)
}
func (e *signInKeptError) Help() string           { return e.help }
func (e *signInKeptError) AdditionalHelp() string { return "" }
func (e *signInKeptError) ReferenceURL() string   { return "" }
func (e *signInKeptError) Code() string           { return e.code }
func (e *signInKeptError) Unwrap() error          { return e.cause }
