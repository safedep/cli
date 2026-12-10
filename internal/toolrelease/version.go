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

// resolveVersions returns the versions of tool that the install may take,
// in the order to try them. A requested version must pass the checks: not
// revoked, at or above min_version, and in the allowed list. A leading v is
// accepted, as in a tag. It is the only version.
//
// An empty requested version gives the current version of the manifest
// first, so the CLI follows the suite also when SafeDep moves it back to an
// older release. Each other allowed version that passes the checks follows,
// newest first. The caller takes the first one with an archive for its
// platform. Each refusal is a *RefusalError.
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
