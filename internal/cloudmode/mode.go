// Package cloudmode holds the setup of SafeDep Cloud that the CLI owns on
// this machine: the refusal of a user-scope command on a managed endpoint
// and the record of the tenant in the user cloud file.
//
// The mode of the machine, the managed sources, and the reader and the
// writer of the user cloud file are in github.com/safedep/dry/cloud/managed
// and github.com/safedep/dry/cloud, so that every SafeDep tool reads and
// writes the same files with the same rules. CheckUserScope is the one check for a
// user-scope command.
package cloudmode

import (
	"errors"

	"github.com/safedep/dry/cloud/managed"
)

// detect is a variable so that tests can stand in for a managed endpoint.
// A managed source is a machine file that a test cannot create.
var detect = managed.Detect

// CheckUserScope returns a *ManagedEndpointError on a managed endpoint, and
// an *UntrustedManagedSourceError when a user can change a managed source. A
// command that installs or sets up SafeDep for the user calls it before it
// changes anything.
//
// On a machine that is not managed, a user cloud file that is not valid is
// an error that names the file. A user-scope command writes that file, so
// it must not go on with a file that the tools refuse.
func CheckUserScope() error {
	_, err := UserScopeMode()
	return err
}

// UserScopeMode returns the mode of a machine that is not managed: user or
// unconfigured. It returns the errors of CheckUserScope.
func UserScopeMode() (managed.Status, error) {
	st, err := detect()
	if st.Mode == managed.ModeManaged {
		return managed.Status{}, &ManagedEndpointError{Source: st.Source}
	}
	if errors.Is(err, managed.ErrUntrustedSource) {
		return managed.Status{}, &UntrustedManagedSourceError{Err: err}
	}
	if err != nil {
		return managed.Status{}, UserCloudFileError(err)
	}
	return st, nil
}

// Managed reports whether the machine is a managed endpoint. A managed source
// that a user can change also counts, so the CLI stays quiet where an
// administrator may own the machine.
func Managed() bool {
	st, err := detect()
	return st.Mode == managed.ModeManaged || errors.Is(err, managed.ErrUntrustedSource)
}
