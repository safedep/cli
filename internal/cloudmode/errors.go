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

// Refusal marks the error as a refusal of the CLI that changed nothing.
func (e *ManagedEndpointError) Refusal() {}

// CodeUntrustedManagedSource is the issue code of a user-scope command that
// refused because an account other than the system account can change a
// managed source.
const CodeUntrustedManagedSource = "UNTRUSTED_MANAGED_SOURCE"

// UntrustedManagedSourceError is the refusal of a user-scope command when a
// managed source is present but a user can change it. Such a file does not
// make a managed endpoint, and it does not make user mode either, because IT
// may have put it there. The command changed nothing.
type UntrustedManagedSourceError struct {
	// Err is the error of dry. It names the source and the fix.
	Err error
}

var _ usefulerror.UsefulError = (*UntrustedManagedSourceError)(nil)

func (e *UntrustedManagedSourceError) Error() string { return e.Err.Error() }

func (e *UntrustedManagedSourceError) Unwrap() error { return e.Err }

func (e *UntrustedManagedSourceError) HumanError() string {
	return fmt.Sprintf("safedep changed nothing: %v", e.Err)
}

func (e *UntrustedManagedSourceError) Help() string {
	return "Fix the owner or the access rules of the managed source as the message says, or ask the IT team that manages this machine"
}

func (e *UntrustedManagedSourceError) AdditionalHelp() string { return "" }

func (e *UntrustedManagedSourceError) ReferenceURL() string { return "" }

func (e *UntrustedManagedSourceError) Code() string { return CodeUntrustedManagedSource }

// ExitCode is the exit code that the command returns for this refusal.
func (e *UntrustedManagedSourceError) ExitCode() int { return toolowner.ExitCodeRefused }

// Refusal marks the error as a refusal of the CLI that changed nothing.
func (e *UntrustedManagedSourceError) Refusal() {}

// CodeNoKeychain is the issue code of a sign-in on a machine with no OS
// keychain, where the person did not allow the plaintext file.
const CodeNoKeychain = "NO_KEYCHAIN"

// NoKeychainError is the refusal of a sign-in on a machine with no OS
// keychain, such as a headless Linux host with no Secret Service. The
// command changed nothing.
type NoKeychainError struct{}

var _ usefulerror.UsefulError = (*NoKeychainError)(nil)

func (e *NoKeychainError) Error() string { return e.HumanError() }

func (e *NoKeychainError) HumanError() string {
	return "This machine has no OS keychain to keep the SafeDep credential. safedep changed nothing"
}

func (e *NoKeychainError) Help() string {
	return "Run the command again with --insecure-keychain-fallback to keep the credential in a file that only your user can read"
}

func (e *NoKeychainError) AdditionalHelp() string { return "" }

func (e *NoKeychainError) ReferenceURL() string { return "" }

func (e *NoKeychainError) Code() string { return CodeNoKeychain }

// ExitCode is the exit code that the command returns for this refusal.
func (e *NoKeychainError) ExitCode() int { return toolowner.ExitCodeRefused }

// Refusal marks the error as a refusal of the CLI that changed nothing.
func (e *NoKeychainError) Refusal() {}
