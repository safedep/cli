// Package cloudmode decides how this machine links to SafeDep Cloud. The mode
// comes from files only. A shared managed file that IT installs makes a
// managed endpoint. The user cloud file that the CLI writes after sign-in
// makes user mode. With neither file the machine is unconfigured.
//
// On a managed endpoint the files of IT control SafeDep, so a user-scope
// command must change nothing. CheckUserScope is the one check for such a
// command.
package cloudmode

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"

	"github.com/safedep/dry/cloud/endpointsync"
	"github.com/safedep/dry/log"
)

// Mode is how this machine links to SafeDep Cloud.
type Mode string

const (
	// Managed is a machine with a shared managed file or, on macOS, the
	// managed preferences profile of SafeDep.
	Managed Mode = "managed"
	// User is a machine with no managed signal and a user cloud file that
	// names a tenant.
	User Mode = "user"
	// Unconfigured is a machine with no managed signal and no tenant in a
	// user cloud file.
	Unconfigured Mode = "unconfigured"
)

// Status is the mode of this machine and the file that decides it.
type Status struct {
	Mode Mode `json:"mode"`
	// Source is the path of the file that decides the mode. It is empty in
	// unconfigured mode.
	Source string `json:"source,omitempty"`
	// Tenant is the tenant of the user cloud file in user mode.
	Tenant string `json:"tenant,omitempty"`
}

const (
	sharedManagedFileName = "cloud.yml"

	// managedProfilePath is the managed preferences domain io.safedep.cloud
	// that an MDM profile installs at device scope on macOS. A per-user
	// folder under Managed Preferences is not a device signal, so the
	// detection never reads one.
	managedProfilePath = "/Library/Managed Preferences/io.safedep.cloud.plist"

	// unixSharedManagedFile is the shared managed file of Linux. pmg also
	// treats it as managed on macOS, so the CLI does too. Otherwise pmg
	// would follow IT while the CLI writes user setup on the same machine.
	unixSharedManagedFile = "/etc/safedep/cloud.yml"
)

// managedSources is a variable so that tests can use temp files.
var managedSources = defaultManagedSources

// defaultManagedSources returns the paths whose presence makes a managed
// endpoint. The shared managed file is in the folder of the endpoint id file
// of dry, which dry defines next to it on each OS. On macOS the profile
// comes first, because it wins over the file.
func defaultManagedSources() []string {
	shared := filepath.Join(filepath.Dir(endpointsync.ManagedEndpointIDFilePath()), sharedManagedFileName)
	if runtime.GOOS == "darwin" {
		return []string{managedProfilePath, shared, unixSharedManagedFile}
	}
	return []string{shared}
}

// Detect returns the mode of this machine. A managed signal wins, and the
// user cloud file is then not read. A user cloud file that is not valid is
// an error that wraps cloud.ErrInvalidUserCloudFile and names the file.
func Detect() (Status, error) {
	if source, ok := managedSource(); ok {
		return Status{Mode: Managed, Source: source}, nil
	}

	f, path, err := readUserCloudFile()
	if err != nil {
		return Status{}, err
	}
	if f == nil || f.Cloud.Tenant == "" {
		return Status{Mode: Unconfigured}, nil
	}
	return Status{Mode: User, Source: path, Tenant: f.Cloud.Tenant}, nil
}

// CheckUserScope returns a *ManagedEndpointError on a managed endpoint. A
// command that installs or sets up SafeDep for the user calls it before it
// changes anything.
func CheckUserScope() error {
	if source, ok := managedSource(); ok {
		return &ManagedEndpointError{Source: source}
	}
	return nil
}

// managedSource returns the first managed source that is present. A path
// that the user cannot check counts as present: a refused check must not
// let a user-scope command write on a managed endpoint.
func managedSource() (string, bool) {
	for _, path := range managedSources() {
		_, err := os.Lstat(path)
		if err == nil {
			return path, true
		}
		if !errors.Is(err, fs.ErrNotExist) {
			log.Warnf("cloudmode: cannot check the managed source %s, so the machine counts as managed: %v", path, err)
			return path, true
		}
	}
	return "", false
}
