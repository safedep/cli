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
	// ErrBelowMinVersion is returned for a version below the min_version of the tool.
	ErrBelowMinVersion = errors.New("the version is below the minimum version of the tool manifest")
	// ErrNotAllowed is returned for a version that the allowed list does not name.
	ErrNotAllowed = errors.New("the tool manifest does not allow this version")
	// ErrNoVersion is returned when the manifest gives no version to install.
	ErrNoVersion = errors.New("the tool manifest gives no version to install")
)

func resolveVersions(m schema.Manifest, tool, requested string) ([]string, error) {
	t, ok := m.Tools[tool]
	if !ok {
		return nil, refusal(fmt.Errorf("%s: %w", tool, ErrNoVersion))
	}
	if requested != "" {
		v := strings.TrimPrefix(requested, "v")
		if !semver.IsValid("v" + v) {
			return nil, refusal(fmt.Errorf("%s %s: not a semantic version", tool, requested))
		}
		if err := checkVersion(m, t, tool, v); err != nil {
			return nil, refusal(err)
		}
		return []string{v}, nil
	}
	var older []string
	for _, a := range t.Allowed {
		if a.Version != t.Version && !slices.Contains(older, a.Version) && checkVersion(m, t, tool, a.Version) == nil {
			older = append(older, a.Version)
		}
	}
	slices.SortFunc(older, func(a, b string) int { return semver.Compare("v"+b, "v"+a) })
	// The current version comes first, so the CLI follows a move of the suite back to an older release.
	var versions []string
	if checkVersion(m, t, tool, t.Version) == nil {
		versions = append(versions, t.Version)
	}
	versions = append(versions, older...)
	if len(versions) == 0 {
		return nil, refusal(fmt.Errorf("%s: %w", tool, ErrNoVersion))
	}
	return versions, nil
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

// VersionState is how a manifest treats one version of a tool.
type VersionState string

// The states of a version. StateOf checks them in the order of revoked,
// below_min_version and not_allowed, as an install does.
const (
	VersionCurrent    VersionState = "current"
	VersionAllowed    VersionState = "allowed"
	VersionRevoked    VersionState = "revoked"
	VersionBelowMin   VersionState = "below_min_version"
	VersionNotAllowed VersionState = "not_allowed"
)

// StateOf returns the state of a version of tool in m. It returns false when
// m does not name tool. A revoked version is revoked also when it is current.
func StateOf(m schema.Manifest, tool, version string) (VersionState, bool) {
	t, ok := m.Tools[tool]
	if !ok {
		return "", false
	}
	v := strings.TrimPrefix(version, "v")
	switch err := checkVersion(m, t, tool, v); {
	case errors.Is(err, ErrRevoked):
		return VersionRevoked, true
	case errors.Is(err, ErrBelowMinVersion):
		return VersionBelowMin, true
	case errors.Is(err, ErrNotAllowed):
		return VersionNotAllowed, true
	case v == t.Version:
		return VersionCurrent, true
	}
	return VersionAllowed, true
}

// Latest returns the version of tool that an install without a version
// takes from m. It returns false when m gives no such version.
func Latest(m schema.Manifest, tool string) (string, bool) {
	v, err := Resolve(m, tool, "")
	return v, err == nil
}

// Resolve returns the version of tool that an install of requested takes
// from m, before the check of the archives for the platform. An empty
// requested takes the latest version. A version that m refuses gives the
// refusal of an install.
func Resolve(m schema.Manifest, tool, requested string) (string, error) {
	versions, err := resolveVersions(m, tool, requested)
	if err != nil {
		return "", err
	}
	return versions[0], nil
}

// Older reports whether version a is below version b. A version that is not
// a semantic version is never older.
func Older(a, b string) bool {
	a, b = "v"+strings.TrimPrefix(a, "v"), "v"+strings.TrimPrefix(b, "v")
	return semver.IsValid(a) && semver.IsValid(b) && semver.Compare(a, b) < 0
}
