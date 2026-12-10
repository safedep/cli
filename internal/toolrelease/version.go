package toolrelease

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/safedep/dry/release/schema"
	"golang.org/x/mod/semver"
)

var (
	// ErrRevoked is returned for a version that the manifest revokes.
	ErrRevoked = errors.New("the tool manifest revokes this version")
	// ErrBelowMinVersion is returned for a version below the min_version of
	// the tool in the manifest.
	ErrBelowMinVersion = errors.New("the version is below the minimum version of the tool manifest")
	// ErrNotAllowed is returned for a version that the allowed list of the
	// manifest does not name.
	ErrNotAllowed = errors.New("the tool manifest does not allow this version")
	// ErrNoVersion is returned when the manifest gives no version of a tool
	// that the CLI may install.
	ErrNoVersion = errors.New("the tool manifest gives no version to install")
)

// resolveVersion returns the version of tool to install. An empty requested
// version takes the newest allowed version that the manifest does not
// revoke and that is at or above min_version. A requested version must
// pass the same three checks. A leading v is accepted, as in a tag.
func resolveVersion(m schema.Manifest, tool, requested string) (string, error) {
	t, ok := m.Tools[tool]
	if !ok {
		return "", fmt.Errorf("%s: %w", tool, ErrNoVersion)
	}
	if requested != "" {
		v := strings.TrimPrefix(requested, "v")
		if !semver.IsValid("v" + v) {
			return "", fmt.Errorf("%s %s: not a semantic version", tool, requested)
		}
		return v, checkVersion(m, t, tool, v)
	}
	var newest string
	for _, a := range t.Allowed {
		if checkVersion(m, t, tool, a.Version) != nil {
			continue
		}
		if newest == "" || semver.Compare("v"+a.Version, "v"+newest) > 0 {
			newest = a.Version
		}
	}
	if newest == "" {
		return "", fmt.Errorf("%s: %w", tool, ErrNoVersion)
	}
	return newest, nil
}

func checkVersion(m schema.Manifest, t schema.ManifestTool, tool, v string) error {
	if slices.Contains(m.Revoked[tool], v) {
		return fmt.Errorf("%s %s: %w", tool, v, ErrRevoked)
	}
	if semver.Compare("v"+v, "v"+t.MinVersion) < 0 {
		return fmt.Errorf("%s %s: %w %s", tool, v, ErrBelowMinVersion, t.MinVersion)
	}
	if _, ok := t.AllowedEntry(v); !ok {
		return fmt.Errorf("%s %s: %w", tool, v, ErrNotAllowed)
	}
	return nil
}
