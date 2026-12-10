package toolrelease

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/safedep/dry/release/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/safedep/cli/internal/testutil/pkghost"
)

func newTestClient(t *testing.T, h *pkghost.Host) *Client {
	t.Helper()
	return NewClient(h.URL(), NewHTTPFetcher(h.Client()), h.Verifier(), Dirs{Cache: t.TempDir(), State: t.TempDir()})
}

func pmgManifest(h *pkghost.Host, serial uint64) schema.Manifest {
	a := h.Release("pmg", "0.38.0", "linux/amd64", pkghost.PMG("0.38.0"), map[string]string{"pmg": "pmg 0.38.0"})
	return h.Manifest(serial, map[string]schema.ManifestTool{
		"pmg": pkghost.Tool("0.38.0", "0.38.0", map[string]schema.ManifestArtifact{"linux/amd64": a}),
	})
}

// Every install trusts the tool manifest to name the archives and their
// digests. A manifest that the publish workflow of safedep/packages did not
// sign, or that a mirror changed after the signature, must never reach the
// version choice.
func TestSyncManifestRefusesAManifestThatFailsVerification(t *testing.T) {
	tests := []struct {
		name    string
		publish func(h *pkghost.Host)
		want    string
	}{
		{
			name: "bytes changed after the signature",
			publish: func(h *pkghost.Host) {
				m := pmgManifest(h, 7)
				data, err := m.Marshal()
				require.NoError(t, err)
				bundle := h.Sign(data, pkghost.PublishCert)
				m.Revoked = map[string][]string{"pmg": {"0.37.0"}}
				tampered, err := m.Marshal()
				require.NoError(t, err)
				h.PublishBytes(7, tampered, bundle)
			},
			want: "manifest signature",
		},
		{
			name: "signed by a workflow other than publish.yml on main",
			publish: func(h *pkghost.Host) {
				m := pmgManifest(h, 7)
				data, err := m.Marshal()
				require.NoError(t, err)
				other := pkghost.PublishCert
				other.SAN = "https://github.com/safedep/packages/.github/workflows/test.yml@refs/heads/main"
				h.PublishBytes(7, data, h.Sign(data, other))
			},
			want: "manifest signature",
		},
		{
			name: "expired",
			publish: func(h *pkghost.Host) {
				m := pmgManifest(h, 7)
				m.IssuedAt = m.IssuedAt.Add(-30 * 24 * time.Hour)
				m.ExpiresAt = m.IssuedAt.Add(14 * 24 * time.Hour)
				h.Publish(m)
			},
			want: "manifest expired at",
		},
		{
			name: "the manifest of another channel",
			publish: func(h *pkghost.Host) {
				m := pmgManifest(h, 7)
				m.Channel = schema.ChannelEdge
				h.Publish(m)
			},
			want: "manifest channel is edge, want stable",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := pkghost.New(t)
			tc.publish(h)
			c := newTestClient(t, h)

			_, err := c.SyncManifest(context.Background())

			require.ErrorIs(t, err, ErrManifestRejected)
			assert.Contains(t, err.Error(), tc.want)
			assert.NoFileExists(t, c.floorPath(), "a rejected manifest must not become the floor")
			assert.NoFileExists(t, c.cachePath())
		})
	}
}

// A mirror that serves an older signed manifest could hide a revocation.
// The floor record keeps the serial of the last verified manifest, and a
// sync refuses any manifest below it. The record is not in the cache, so a
// purge of the cache keeps the floor.
func TestSyncManifestRefusesAManifestOlderThanTheFloor(t *testing.T) {
	h := pkghost.New(t)
	c := newTestClient(t, h)
	older := pmgManifest(h, 4)
	olderBytes, err := older.Marshal()
	require.NoError(t, err)
	olderBundle := h.Sign(olderBytes, pkghost.PublishCert)

	h.Publish(pmgManifest(h, 5))
	m, err := c.SyncManifest(context.Background())
	require.NoError(t, err)
	assert.Equal(t, uint64(5), m.Serial)
	assert.FileExists(t, c.cachePath())

	m, err = c.SyncManifest(context.Background())
	require.NoError(t, err, "the same manifest passes again")
	assert.Equal(t, uint64(5), m.Serial)

	require.NoError(t, os.RemoveAll(c.dirs.Cache))
	h.PublishBytes(4, olderBytes, olderBundle)
	_, err = c.SyncManifest(context.Background())
	require.ErrorIs(t, err, ErrManifestRejected)
	assert.Contains(t, err.Error(), "manifest serial 4 is below the stored serial 5")
}

// A floor record that the CLI cannot read must not count as a first sync:
// then a damaged record would let an older manifest through. The sync stops
// before it fetches anything.
func TestSyncManifestFailsOnAFloorRecordThatIsNotValid(t *testing.T) {
	digest := strings.Repeat("a", 64)
	tests := []struct {
		name  string
		write func(t *testing.T, path string)
	}{
		{name: "not JSON", write: writeFloor("{")},
		{name: "an unknown field", write: writeFloor(`{"channel":"stable","serial":5,"digest":"` + digest + `","x":1}`)},
		{name: "another channel", write: writeFloor(`{"channel":"edge","serial":5,"digest":"` + digest + `"}`)},
		{name: "serial zero", write: writeFloor(`{"channel":"stable","serial":0,"digest":"` + digest + `"}`)},
		{name: "a digest that is not SHA-256", write: writeFloor(`{"channel":"stable","serial":5,"digest":"abc"}`)},
		{name: "a folder", write: func(t *testing.T, path string) { require.NoError(t, os.MkdirAll(path, 0o700)) }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := pkghost.New(t)
			h.Publish(pmgManifest(h, 5))
			c := newTestClient(t, h)
			require.NoError(t, os.MkdirAll(filepath.Dir(c.floorPath()), 0o700))
			tc.write(t, c.floorPath())

			_, err := c.SyncManifest(context.Background())

			require.ErrorIs(t, err, ErrInvalidFloor)
			assert.Empty(t, h.Requests(), "the sync fetches nothing")
			assert.NoFileExists(t, c.cachePath())
		})
	}
}

func writeFloor(content string) func(t *testing.T, path string) {
	return func(t *testing.T, path string) {
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}
}
