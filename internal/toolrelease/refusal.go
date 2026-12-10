package toolrelease

import "github.com/safedep/cli/internal/toolowner"

// RefusalError is a refusal that installs nothing. It exits with the refusal
// code of the CLI, so a script tells it from a failed check.
type RefusalError struct {
	err error
}

func refusal(err error) error {
	return &RefusalError{err: err}
}

func (e *RefusalError) Error() string { return e.err.Error() }

func (e *RefusalError) Unwrap() error { return e.err }

// ExitCode is the exit code that the command returns for this refusal.
func (e *RefusalError) ExitCode() int { return toolowner.ExitCodeRefused }

// Refusal marks the error as a refusal of the CLI that changed nothing.
func (e *RefusalError) Refusal() {}
