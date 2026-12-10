package toolrelease

import (
	"cmp"
	"context"
	"strings"
	"testing"

	"github.com/safedep/dry/release/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/safedep/cli/internal/testutil/pkghost"
)

func pmgTool(h *pkghost.Host, version, minVersion string) schema.ManifestTool {
	a := h.Release("pmg", version, "linux/amd64", pkghost.PMG(version), map[string]string{"pmg": "pmg " + version})
	return pkghost.Tool(version, minVersion, map[string]schema.ManifestArtifact{"linux/amd64": a})
}

// A person rolls back with an older suite. The suite name points at a manifest
// in the history of the channel, and a record that names another suite must
// not change the versions that the person asked for.
func TestSuiteManifestReadsAnOlderSuiteFromTheHistory(t *testing.T) {
	tests := []struct {
		name    string
		suite   string
		publish func(h *pkghost.Host)
		want    string
		wantErr error
		errText string
	}{
		{name: "the newest suite needs no fetch", suite: "26.12.5", want: "0.38.0"},
		{
			name:  "an older suite comes from its history record",
			suite: "26.12.3",
			publish: func(h *pkghost.Host) {
				old := h.Manifest(3, map[string]schema.ManifestTool{"pmg": pmgTool(h, "0.37.0", "0.37.0")})
				old.Suite = "26.12.3"
				h.Publish(old)
			},
			want: "0.37.0",
		},
		{
			name:  "a history record of another suite is refused",
			suite: "26.12.3",
			publish: func(h *pkghost.Host) {
				old := h.Manifest(3, map[string]schema.ManifestTool{"pmg": pmgTool(h, "0.36.0", "0.36.0")})
				old.Suite = "26.11.2"
				h.Publish(old)
			},
			wantErr: ErrManifestRejected,
		},
		{name: "a suite newer than the manifest is not allowed", suite: "26.12.9", errText: "SUITE_NOT_ALLOWED"},
		{name: "a name that is not a suite", suite: "latest", wantErr: ErrInvalidSuite},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := pkghost.New(t)
			if tc.publish != nil {
				tc.publish(h)
			}
			current := h.Manifest(5, map[string]schema.ManifestTool{"pmg": pmgTool(h, "0.38.0", "0.37.0")})
			current.Suite = "26.12.5"
			h.Publish(current)
			client := newTestClient(t, h)
			m, err := client.SyncManifest(context.Background())
			require.NoError(t, err)

			got, err := client.SuiteManifest(context.Background(), m, tc.suite)

			switch {
			case tc.wantErr != nil:
				require.ErrorIs(t, err, tc.wantErr)
			case tc.errText != "":
				var refusal *SuiteNotAllowedError
				require.ErrorAs(t, err, &refusal)
				assert.Equal(t, tc.errText, refusal.Code())
			default:
				require.NoError(t, err)
				assert.Equal(t, tc.suite, got.Suite)
				assert.Equal(t, tc.want, got.Tools["pmg"].Version)
			}
		})
	}
}

// Each tool version of a suite must be one that the current manifest allows,
// so a revoked release never comes back through an old suite.
func TestSuiteVersionsRefusesAVersionThatTheManifestDoesNotAllow(t *testing.T) {
	m := schema.Manifest{
		Suite:   "26.12.5",
		Revoked: map[string][]string{"pmg": {"0.36.0"}},
		Tools: map[string]schema.ManifestTool{
			"pmg": {Version: "0.38.0", MinVersion: "0.35.0", Allowed: []schema.AllowedVersion{{Version: "0.38.0"}, {Version: "0.37.0"}, {Version: "0.36.0"}}},
			"vet": {Version: "2.1.0", MinVersion: "2.0.0", Allowed: []schema.AllowedVersion{{Version: "2.1.0"}}},
		},
	}
	suite := func(pmg, vet string) schema.Manifest {
		return schema.Manifest{Suite: "26.12.3", Tools: map[string]schema.ManifestTool{"pmg": {Version: pmg}, "vet": {Version: vet}}}
	}
	tests := []struct {
		name    string
		suite   schema.Manifest
		want    map[string]string
		reasons []string
	}{
		{name: "allowed versions", suite: suite("0.37.0", "2.1.0"), want: map[string]string{"pmg": "0.37.0", "vet": "2.1.0"}},
		{name: "a revoked version", suite: suite("0.36.0", "2.1.0"), reasons: []string{"pmg 0.36.0 is revoked"}},
		{name: "a version that is not in allowed", suite: suite("0.37.0", "2.0.5"), reasons: []string{"vet 2.0.5 is not allowed"}},
		{
			name:    "a suite with no version of a tool",
			suite:   schema.Manifest{Suite: "26.12.3", Tools: map[string]schema.ManifestTool{"vet": {Version: "2.1.0"}}},
			reasons: []string{"the suite names no version of pmg"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := SuiteVersions(m, tc.suite, []string{"pmg", "vet"})
			if tc.reasons == nil {
				require.NoError(t, err)
				assert.Equal(t, tc.want, got)
				return
			}
			var refusal *SuiteNotAllowedError
			require.ErrorAs(t, err, &refusal)
			assert.Equal(t, tc.reasons, refusal.Reasons)
			assert.Equal(t, "26.12.3", refusal.Suite)
			assert.Equal(t, 3, refusal.ExitCode())
		})
	}
}

// The base suite stops a replayed old manifest. A month with a leading zero
// is not a semantic version, so the compare must read the numbers.
func TestCompareSuitesReadsTheYearTheMonthAndTheSerialAsNumbers(t *testing.T) {
	tests := []struct {
		name    string
		a, b    string
		want    int
		wantErr bool
	}{
		{name: "a zero-padded month of the next year is newer", a: "27.01.1", b: "26.12.9", want: 1},
		{name: "an older year is older than a zero-padded month", a: "26.12.9", b: "27.01.1", want: -1},
		{name: "a higher serial in the same month is newer", a: "26.12.10", b: "26.12.9", want: 1},
		{name: "the same suite", a: "27.01.1", b: "27.1.1", want: 0},
		{name: "a name that is not a suite", a: "latest", b: "26.12.9", wantErr: true},
		{name: "a semantic version is not a suite", a: "26.12.9", b: "v1.2.3-rc.1", wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := CompareSuites(tc.a, tc.b)

			if tc.wantErr {
				require.ErrorIs(t, err, ErrInvalidSuite)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

// A suite comes from a flag, a receipt or a manifest. Any text must give a
// suite error or an order that holds both ways and matches the numbers.
func FuzzCompareSuites(f *testing.F) {
	for _, seed := range [][2]string{
		{"27.01.1", "26.12.9"},
		{"26.12.10", "26.12.9"},
		{"27.1.1", "27.01.1"},
		{"26.12.0", "26.12.1"},
		{"26.123.1", "26.12.1"},
		{"26.12.9999999999999999999", "26.12.18446744073709551615"},
		{"26.12.1\n", "26.12.1"},
		{"\u0662\u0666.12.1", "26.12.1"},
		{"latest", ""},
	} {
		f.Add(seed[0], seed[1])
	}
	f.Fuzz(func(t *testing.T, a, b string) {
		got, err := CompareSuites(a, b)
		if err != nil {
			require.ErrorIs(t, err, ErrInvalidSuite)
			return
		}
		back, err := CompareSuites(b, a)
		require.NoError(t, err)
		assert.Equal(t, -got, back)
		assert.Equal(t, numericOrder(a, b), got)
	})
}

// numericOrder compares each part of two valid suites by its digits without
// leading zeros, so it needs no integer parse.
func numericOrder(a, b string) int {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := range pa {
		x, y := strings.TrimLeft(pa[i], "0"), strings.TrimLeft(pb[i], "0")
		if c := cmp.Compare(len(x), len(y)); c != 0 {
			return c
		}
		if c := strings.Compare(x, y); c != 0 {
			return c
		}
	}
	return 0
}
