package toolrelease

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/safedep/dry/release/schema"
	"github.com/safedep/dry/release/verifier"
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

// Every install trusts the tool manifest to name the archives and their digests.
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

// A lower floor would let a later sync accept a manifest that lacks a revocation.
func TestSyncManifestNeverLowersTheFloorThatAnotherSyncStored(t *testing.T) {
	tests := []struct {
		name       string
		step       string
		wantSerial uint64
		olderErr   string
		newerErr   error
	}{
		{
			name:       "the newer sync stores its floor after the older sync fetched",
			step:       "fetched",
			wantSerial: 6,
			olderErr:   "manifest serial 5 is below the stored serial 6",
		},
		{
			name:       "the newer sync starts after the older sync checked its manifest",
			step:       "verified",
			wantSerial: 5,
			newerErr:   context.DeadlineExceeded,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := pkghost.New(t)
			dirs := Dirs{Cache: t.TempDir(), State: t.TempDir()}
			older := NewClient(h.URL(), NewHTTPFetcher(h.Client()), h.Verifier(), dirs)
			newer := NewClient(h.URL(), NewHTTPFetcher(h.Client()), h.Verifier(), dirs)
			h.Publish(pmgManifest(h, 5))
			var newerErr error
			older.pauseAt = func(step string) {
				if step != tc.step {
					return
				}
				h.Publish(pmgManifest(h, 6))
				ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
				defer cancel()
				_, newerErr = newer.SyncManifest(ctx)
			}

			_, olderErr := older.SyncManifest(context.Background())

			if tc.olderErr == "" {
				require.NoError(t, olderErr)
			} else {
				require.ErrorIs(t, olderErr, ErrManifestRejected)
				assert.Contains(t, olderErr.Error(), tc.olderErr)
			}
			if tc.newerErr == nil {
				require.NoError(t, newerErr)
			} else {
				require.ErrorIs(t, newerErr, tc.newerErr)
			}
			stored, err := older.floor()
			require.NoError(t, err)
			assert.Equal(t, tc.wantSerial, stored.Serial)
			cached, err := os.ReadFile(older.cachePath())
			require.NoError(t, err)
			var c cachedManifest
			require.NoError(t, json.Unmarshal(cached, &c))
			assert.Equal(t, stored.Digest, verifier.SHA256Hex(c.Manifest), "the cache holds the manifest of the floor")
		})
	}
}

// A damaged floor record must not count as a first sync and let an older manifest through.
func TestSyncManifestFailsOnAFloorRecordThatIsNotValid(t *testing.T) {
	digest := strings.Repeat("a", 64)
	tests := []struct {
		name  string
		write func(t *testing.T, path string)
	}{
		{name: "not JSON", write: writeFloor("{")},
		{name: "trailing data", write: writeFloor(`{"channel":"stable","serial":5,"digest":"` + digest + `"}}`)},
		{name: "a second record", write: writeFloor(`{"channel":"stable","serial":5,"digest":"` + digest + `"}{}`)},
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

// A report from the cache must show the manifest that the floor record names, never an older one.
func TestCachedManifestReturnsOnlyTheManifestOfTheFloorRecord(t *testing.T) {
	tests := []struct {
		name    string
		change  func(t *testing.T, c *Client, h *pkghost.Host)
		wantErr bool
	}{
		{name: "the stored manifest", change: func(*testing.T, *Client, *pkghost.Host) {}},
		{name: "a purged cache", change: func(t *testing.T, c *Client, _ *pkghost.Host) {
			require.NoError(t, os.RemoveAll(c.dirs.Cache))
		}, wantErr: true},
		{name: "a cache that a newer sync did not replace", change: func(t *testing.T, c *Client, h *pkghost.Host) {
			cached, err := os.ReadFile(c.cachePath())
			require.NoError(t, err)
			h.Publish(pmgManifest(h, 8))
			_, err = c.SyncManifest(context.Background())
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(c.cachePath(), cached, 0o600)) //nolint:gosec // the path is in a temporary folder of the test
		}, wantErr: true},
		{name: "a cache that is not JSON", change: func(t *testing.T, c *Client, _ *pkghost.Host) {
			require.NoError(t, os.WriteFile(c.cachePath(), []byte("{"), 0o600))
		}, wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := pkghost.New(t)
			h.Publish(pmgManifest(h, 7))
			c := newTestClient(t, h)
			_, err := c.SyncManifest(context.Background())
			require.NoError(t, err)
			tc.change(t, c, h)

			m, err := CachedManifest(context.Background(), c.dirs)

			if tc.wantErr {
				require.ErrorIs(t, err, ErrNoCachedManifest)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, uint64(7), m.Serial)
			assert.Contains(t, m.Tools, "pmg")
		})
	}
}

func TestCachedManifestWithoutASyncWritesNothing(t *testing.T) {
	dirs := Dirs{Cache: t.TempDir(), State: t.TempDir()}

	_, err := CachedManifest(context.Background(), dirs)

	require.ErrorIs(t, err, ErrNoCachedManifest)
	entries, err := os.ReadDir(dirs.State)
	require.NoError(t, err)
	assert.Empty(t, entries)
}

// tool list and tool show report this state for the installed version.
func TestStateOfFollowsTheChecksOfAnInstall(t *testing.T) {
	m := schema.Manifest{
		Revoked: map[string][]string{"pmg": {"0.38.0", "0.35.0"}},
		Tools: map[string]schema.ManifestTool{"pmg": {
			Version: "0.38.0", MinVersion: "0.36.0",
			Allowed: []schema.AllowedVersion{{Version: "0.38.0"}, {Version: "0.37.0"}, {Version: "0.35.0"}},
		}},
	}
	tests := []struct {
		version string
		want    VersionState
	}{
		{version: "0.38.0", want: VersionRevoked},
		{version: "0.37.0", want: VersionAllowed},
		{version: "v0.37.0", want: VersionAllowed},
		{version: "0.36.5", want: VersionNotAllowed},
		{version: "0.35.0", want: VersionRevoked},
		{version: "0.34.0", want: VersionBelowMin},
	}
	for _, tc := range tests {
		t.Run(tc.version, func(t *testing.T) {
			got, ok := StateOf(m, "pmg", tc.version)
			require.True(t, ok)
			assert.Equal(t, tc.want, got)
		})
	}
	m.Revoked = nil
	got, _ := StateOf(m, "pmg", "0.38.0")
	assert.Equal(t, VersionCurrent, got)
	_, ok := StateOf(m, "vet", "1.0.0")
	assert.False(t, ok)
}

// A sync writes the floor record before the cache, so a read between the two writes would fail.
func TestCachedManifestWaitsForASyncThatHoldsTheFloorLock(t *testing.T) {
	h := pkghost.New(t)
	h.Publish(pmgManifest(h, 7))
	c := newTestClient(t, h)
	_, err := c.SyncManifest(context.Background())
	require.NoError(t, err)
	unlock, err := c.lockFloor(context.Background())
	require.NoError(t, err)
	defer unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	_, err = CachedManifest(ctx, c.dirs)

	require.ErrorIs(t, err, context.DeadlineExceeded)
}
