package toolrelease

import "github.com/safedep/cli/internal/toolowner"

// RefusalError is a refusal that installs nothing: a tool outside the
// catalog, or a version that the manifest revokes, puts below min_version
// or leaves out of its allowed list. A refusal of a version comes after the
// manifest sync. The newer manifest and floor record that the sync verified
// stay, because a verified floor never goes down. It exits with the code of
// every refusal of the CLI, so a script tells it from a failed check.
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
