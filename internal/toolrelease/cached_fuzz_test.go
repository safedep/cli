package toolrelease

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/safedep/dry/release/verifier"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/safedep/cli/internal/testutil/pkghost"
)

// tool list, tool show and setup status read the cached manifest with no
// network call, and a person can edit the cache and the floor record. A read
// must give only the manifest whose digest the floor record holds.
func FuzzCachedManifestGivesOnlyTheManifestOfTheFloorRecord(f *testing.F) {
	h := pkghost.New(f)
	manifest := h.Publish(pmgManifest(h, 7))
	digest := verifier.SHA256Hex(manifest)
	floor := func(channel string, serial int, digest string) []byte {
		return mustJSON(f, map[string]any{"channel": channel, "serial": serial, "digest": digest})
	}
	cache := func(manifest []byte) []byte {
		return mustJSON(f, map[string]any{"manifest": manifest, "bundle": []byte("{}")})
	}
	valid := floor(string(channel), 7, digest)
	for _, seed := range [][2][]byte{
		{valid, cache(manifest)},
		{valid, cache(append(manifest, ' '))},
		{valid, mustJSON(f, map[string]any{"manifest": manifest, "bundle": []byte("{}"), "extra": 1})},
		{valid, append(cache(manifest), []byte(`{}`)...)},
		{valid, []byte("{")},
		{valid, []byte("")},
		{valid, cache([]byte("not a manifest"))},
		{floor(string(channel), 7, verifier.SHA256Hex([]byte("not a manifest"))), cache([]byte("not a manifest"))},
		{floor(string(channel), 0, digest), cache(manifest)},
		{floor("edge", 7, digest), cache(manifest)},
		{floor(string(channel), 7, strings.ToUpper(digest)), cache(manifest)},
		{append(valid, []byte(`{}`)...), cache(manifest)},
		{[]byte(`{"channel": "stable", "serial": 7, "digest": "` + digest + `", "extra": 1}`), cache(manifest)},
		{[]byte("null"), cache(manifest)},
	} {
		f.Add(seed[0], seed[1])
	}
	f.Fuzz(func(t *testing.T, floorData, cacheData []byte) {
		dirs := Dirs{Cache: t.TempDir(), State: t.TempDir()}
		for path, data := range map[string][]byte{dirs.floorPath(): floorData, dirs.cachePath(): cacheData} {
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
			require.NoError(t, os.WriteFile(path, data, 0o600))
		}

		m, err := CachedManifest(context.Background(), dirs)

		if err != nil {
			assert.True(t, errors.Is(err, ErrNoCachedManifest) || errors.Is(err, ErrInvalidFloor), "unexpected error: %v", err)
			return
		}
		var record struct{ Digest string }
		require.NoError(t, json.Unmarshal(floorData, &record))
		var envelope struct{ Manifest []byte }
		require.NoError(t, json.Unmarshal(cacheData, &envelope))
		assert.Equal(t, record.Digest, verifier.SHA256Hex(envelope.Manifest))
		assert.NotZero(t, m.Serial)
	})
}

func mustJSON(tb testing.TB, v any) []byte {
	tb.Helper()
	data, err := json.Marshal(v)
	require.NoError(tb, err)
	return data
}
