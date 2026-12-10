package cloudmode

import (
	"fmt"

	"github.com/safedep/dry/usefulerror"

	"github.com/safedep/cli/internal/toolowner"
)

// CodeManagedEndpoint is the issue code of a user-scope command that
// refused on a managed endpoint.
const CodeManagedEndpoint = "MANAGED_ENDPOINT"

// ManagedEndpointError is the refusal of a user-scope command on a managed
// endpoint. The command changed nothing. An agent must stop and must not
// try again with more rights, because IT controls the setup.
type ManagedEndpointError struct {
	// Source is the managed file or profile that makes the endpoint managed.
	Source string
}

var _ usefulerror.UsefulError = (*ManagedEndpointError)(nil)

func (e *ManagedEndpointError) Error() string { return e.HumanError() }

func (e *ManagedEndpointError) HumanError() string {
	return fmt.Sprintf("A managed config controls SafeDep on this machine (%s). safedep changed nothing", e.Source)
}

func (e *ManagedEndpointError) Help() string {
	return "Ask the IT team that manages this machine to change the SafeDep setup"
}

func (e *ManagedEndpointError) AdditionalHelp() string { return "" }

func (e *ManagedEndpointError) ReferenceURL() string { return "" }

func (e *ManagedEndpointError) Code() string { return CodeManagedEndpoint }

// ExitCode is the exit code that the command returns for this refusal.
func (e *ManagedEndpointError) ExitCode() int { return toolowner.ExitCodeRefused }
