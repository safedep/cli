package toolrelease

import (
	"context"
	"testing"
	"time"

	"github.com/safedep/dry/release/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/safedep/cli/internal/testutil/pkghost"
)

func newTestClient(t *testing.T, h *pkghost.Host) *Client {
	t.Helper()
	return NewClient(h.URL(), NewHTTPFetcher(h.Client()), h.Verifier(), t.TempDir())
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
			assert.NoFileExists(t, c.cachePath(), "a rejected manifest must not become the floor")
		})
	}
}

// A mirror that serves an older signed manifest could hide a revocation.
// The cache keeps the serial of the last verified manifest, and a sync
// refuses any manifest below it.
func TestSyncManifestRefusesAManifestOlderThanTheCachedOne(t *testing.T) {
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

	m, err = c.SyncManifest(context.Background())
	require.NoError(t, err, "the same manifest passes again")
	assert.Equal(t, uint64(5), m.Serial)

	h.PublishBytes(4, olderBytes, olderBundle)
	_, err = c.SyncManifest(context.Background())
	require.ErrorIs(t, err, ErrManifestRejected)
	assert.Contains(t, err.Error(), "manifest serial 4 is below the stored serial 5")
}

// The cache is a file of the user. A cached manifest that no longer
// verifies gives no floor, and the sync goes on with the fetched manifest.
func TestSyncManifestIgnoresACachedManifestThatFailsVerification(t *testing.T) {
	h := pkghost.New(t)
	c := newTestClient(t, h)
	h.Publish(pmgManifest(h, 9))
	_, err := c.SyncManifest(context.Background())
	require.NoError(t, err)

	other := pkghost.New(t)
	forged := pmgManifest(other, 9)
	// A higher serial from another Sigstore would block every later sync if
	// the cache were trusted without a check.
	forged.Serial = 99
	data, err := forged.Marshal()
	require.NoError(t, err)
	other.PublishBytes(99, data, other.Sign(data, pkghost.PublishCert))
	forger := NewClient(other.URL(), NewHTTPFetcher(other.Client()), other.Verifier(), c.cacheDir)
	_, err = forger.SyncManifest(context.Background())
	require.NoError(t, err)

	m, err := c.SyncManifest(context.Background())
	require.NoError(t, err)
	assert.Equal(t, uint64(9), m.Serial)
}
