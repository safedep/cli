package toolrelease

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/safedep/dry/release/schema"
	"github.com/safedep/dry/release/verifier"
	"github.com/safedep/dry/usefulerror"

	"github.com/safedep/cli/internal/toolowner"
)

// CodeSuiteNotAllowed is the issue code of a suite whose tool versions the
// current manifest does not allow.
const CodeSuiteNotAllowed = "SUITE_NOT_ALLOWED"

// ErrInvalidSuite is returned for a suite name that is not <yy>.<mm>.<n>.
var ErrInvalidSuite = errors.New("a suite has the form <yy>.<mm>.<n>")

// The last part of a suite is the serial of the first manifest that named its tool versions.
var suitePattern = regexp.MustCompile(`^[0-9]{2}\.[0-9]{1,2}\.([1-9][0-9]{0,18})$`)

// SuiteManifest returns the manifest of suite. The current manifest m names
// the newest suite. The manifest of an older suite comes from the history of
// the channel, and only its signature and its suite are checked: it installs
// nothing by itself, because SuiteVersions checks each version against m.
func (c *Client) SuiteManifest(ctx context.Context, m schema.Manifest, suite string) (schema.Manifest, error) {
	if suite == "" || suite == m.Suite {
		return m, nil
	}
	match := suitePattern.FindStringSubmatch(suite)
	if match == nil {
		return schema.Manifest{}, fmt.Errorf("suite %q: %w", suite, ErrInvalidSuite)
	}
	serial, err := strconv.ParseUint(match[1], 10, 64)
	if err != nil {
		return schema.Manifest{}, fmt.Errorf("suite %q: %w", suite, ErrInvalidSuite)
	}
	if serial > m.Serial {
		return schema.Manifest{}, &SuiteNotAllowedError{Suite: suite, Reasons: []string{fmt.Sprintf("the newest suite of the channel is %s", m.Suite)}}
	}
	manifestURL := fmt.Sprintf("%s/manifest/%s/history/%d.json", c.baseURL, channel, serial)
	data, err := c.fetcher.Fetch(ctx, manifestURL)
	if err != nil {
		return schema.Manifest{}, fmt.Errorf("suite %s: %w", suite, err)
	}
	bundle, err := c.fetcher.Fetch(ctx, manifestURL+".sigstore.json")
	if err != nil {
		return schema.Manifest{}, fmt.Errorf("suite %s: %w", suite, err)
	}
	old, err := c.verifier.VerifyManifest(data, bundle, verifier.ManifestPolicy{Channel: channel, AllowExpired: true})
	if err != nil {
		return schema.Manifest{}, fmt.Errorf("%w: suite %s: %w", ErrManifestRejected, suite, err)
	}
	if old.Serial != serial || old.Suite != suite {
		return schema.Manifest{}, fmt.Errorf("%w: the history record %d names suite %s with serial %d", ErrManifestRejected, serial, old.Suite, old.Serial)
	}
	return old, nil
}

// SuiteVersions returns the version of each tool in the suite manifest s.
// Each version must be one that the current manifest m allows and does not
// revoke. Otherwise it returns a *SuiteNotAllowedError.
func SuiteVersions(m, s schema.Manifest, tools []string) (map[string]string, error) {
	out := make(map[string]string, len(tools))
	var reasons []string
	for _, tool := range tools {
		t, ok := s.Tools[tool]
		if !ok {
			reasons = append(reasons, fmt.Sprintf("the suite names no version of %s", tool))
			continue
		}
		state, ok := StateOf(m, tool, t.Version)
		switch {
		case !ok:
			reasons = append(reasons, fmt.Sprintf("the tool manifest names no %s", tool))
		case state != VersionCurrent && state != VersionAllowed:
			reasons = append(reasons, fmt.Sprintf("%s %s is %s", tool, t.Version, strings.ReplaceAll(string(state), "_", " ")))
		default:
			out[tool] = t.Version
		}
	}
	if len(reasons) > 0 {
		return nil, &SuiteNotAllowedError{Suite: s.Suite, Reasons: reasons}
	}
	return out, nil
}

// SuiteNotAllowedError is the refusal of a suite that the current manifest
// does not allow. The command changed nothing.
type SuiteNotAllowedError struct {
	Suite   string
	Reasons []string
}

var _ usefulerror.UsefulError = (*SuiteNotAllowedError)(nil)

func (e *SuiteNotAllowedError) Error() string { return e.HumanError() }

func (e *SuiteNotAllowedError) HumanError() string {
	return fmt.Sprintf("The tool manifest does not allow suite %s: %s. safedep changed nothing.", e.Suite, strings.Join(e.Reasons, ", "))
}

func (e *SuiteNotAllowedError) Help() string {
	return "Run safedep tool suite show to see the newest suite, then name a suite that the manifest allows, or leave out --suite."
}

func (e *SuiteNotAllowedError) AdditionalHelp() string { return "" }

func (e *SuiteNotAllowedError) ReferenceURL() string { return "" }

func (e *SuiteNotAllowedError) Code() string { return CodeSuiteNotAllowed }

// ExitCode is the exit code that the command returns for this refusal.
func (e *SuiteNotAllowedError) ExitCode() int { return toolowner.ExitCodeRefused }

// Refusal marks the error as a refusal of the CLI that changed nothing.
func (e *SuiteNotAllowedError) Refusal() {}
