package tool

import (
	"testing"
	"time"

	"github.com/safedep/dry/release/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Scripts and agents read the JSON of `tool manifest sync`. Each tool shows
// the versions the CLI may install and the versions it must not install.
func TestManifestSyncResultListsTheRulesOfEachTool(t *testing.T) {
	issued := time.Date(2026, 12, 10, 2, 48, 29, 0, time.UTC)
	m := schema.Manifest{
		Channel: "stable", Serial: 4, Suite: "26.12.1", IssuedAt: issued, ExpiresAt: issued.Add(14 * 24 * time.Hour),
		Revoked: map[string][]string{"pmg": {"0.37.0"}},
		Tools: map[string]schema.ManifestTool{
			"vet": {Version: "2.0.0", MinVersion: "2.0.0", Allowed: []schema.AllowedVersion{{Version: "2.0.0"}}},
			"pmg": {Version: "0.38.0", MinVersion: "0.38.0", Allowed: []schema.AllowedVersion{{Version: "0.38.0"}, {Version: "0.37.0"}}},
		},
	}

	data, err := newSyncResult(m).RenderJSON()

	require.NoError(t, err)
	assert.JSONEq(t, `{
		"channel": "stable", "serial": 4, "suite": "26.12.1",
		"issued_at": "2026-12-10T02:48:29Z", "expires_at": "2026-12-24T02:48:29Z",
		"tools": [
			{"name": "pmg", "version": "0.38.0", "min_version": "0.38.0", "allowed": ["0.38.0", "0.37.0"], "revoked": ["0.37.0"]},
			{"name": "vet", "version": "2.0.0", "min_version": "2.0.0", "allowed": ["2.0.0"], "revoked": []}
		]
	}`, string(data))
}
