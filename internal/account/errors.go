package account

import (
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
	return planFeatureIssue(feature), true
}
