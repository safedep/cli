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
