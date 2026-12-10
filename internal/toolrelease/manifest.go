package toolrelease

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"

	"github.com/safedep/dry/log"
	"github.com/safedep/dry/release/schema"
	"github.com/safedep/dry/release/verifier"
	"github.com/safedep/dry/safefile"
)

// DefaultBaseURL serves the tool manifest and the tool releases.
const DefaultBaseURL = "https://pkg.safedep.io"

// channel is the only channel that pkg.safedep.io serves today.
const channel = schema.ChannelStable

// ErrManifestRejected is returned when the tool manifest fails a check: the
// signature, the channel, the serial or the expiry.
var ErrManifestRejected = errors.New("the tool manifest failed verification")

// Client reads the tool manifest and the tool releases of one host.
type Client struct {
	baseURL  string
	fetcher  verifier.Fetcher
	verifier *verifier.Verifier
	cacheDir string
}

// NewClient returns a client for baseURL. v holds the Sigstore trusted root.
// cacheDir keeps the last verified manifest.
func NewClient(baseURL string, f verifier.Fetcher, v *verifier.Verifier, cacheDir string) *Client {
	return &Client{baseURL: baseURL, fetcher: f, verifier: v, cacheDir: cacheDir}
}

// NewVerifier fetches the Sigstore trusted root through TUF, with the TUF
// cache in a folder of the CLI cache.
func NewVerifier(cacheDir string) (*verifier.Verifier, error) {
	tr, err := verifier.FetchTrustedRootWithCacheDir(filepath.Join(cacheDir, "sigstore"))
	if err != nil {
		return nil, err
	}
	return verifier.New(tr), nil
}

// cachedManifest holds the manifest and its bundle in one file, so one write
// replaces both and a crash never leaves a bundle of another manifest.
type cachedManifest struct {
	Manifest []byte `json:"manifest"`
	Bundle   []byte `json:"bundle"`
}

func (c *Client) cachePath() string {
	return filepath.Join(c.cacheDir, "manifest", channel+".json")
}

// SyncManifest fetches the manifest of the channel and its bundle, verifies
// both, and stores them in the cache. The serial of the cached manifest is
// the floor: a server that sends an older manifest, such as one that does
// not revoke a version yet, fails the check.
func (c *Client) SyncManifest(ctx context.Context) (schema.Manifest, error) {
	manifestURL := c.baseURL + "/manifest/" + channel + "/manifest.json"
	data, err := c.fetcher.Fetch(ctx, manifestURL)
	if err != nil {
		return schema.Manifest{}, err
	}
	bundleURL, err := verifier.BundleURL(manifestURL, data)
	if err != nil {
		return schema.Manifest{}, fmt.Errorf("%w: %w", ErrManifestRejected, err)
	}
	bundle, err := c.fetcher.Fetch(ctx, bundleURL)
	if err != nil {
		return schema.Manifest{}, err
	}
	m, err := c.verifier.VerifyManifest(data, bundle, verifier.ManifestPolicy{Channel: channel, Stored: c.stored()})
	if err != nil {
		return schema.Manifest{}, fmt.Errorf("%w: %w", ErrManifestRejected, err)
	}
	record, err := json.Marshal(cachedManifest{Manifest: data, Bundle: bundle})
	if err != nil {
		return schema.Manifest{}, err
	}
	if _, err := safefile.MkdirPrivate(filepath.Dir(c.cachePath())); err != nil {
		return schema.Manifest{}, fmt.Errorf("toolrelease: cache folder: %w", err)
	}
	if err := safefile.WriteFile(c.cachePath(), record, 0o600); err != nil {
		return schema.Manifest{}, fmt.Errorf("toolrelease: store the manifest: %w", err)
	}
	return m, nil
}

// stored returns the serial and the digest of the cached manifest, or nil
// when the cache holds none that verifies. The cache is a file of the user,
// so its signature is checked again. The expiry is not checked: an expired
// manifest still proves that its serial was published, and the floor must
// hold after a long time offline.
func (c *Client) stored() *verifier.Stored {
	data, err := safefile.ReadRegular(c.cachePath())
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		log.Warnf("toolrelease: read the cached manifest: %v", err)
		return nil
	}
	var cached cachedManifest
	if err := json.Unmarshal(data, &cached); err != nil {
		log.Warnf("toolrelease: parse the cached manifest: %v", err)
		return nil
	}
	m, err := c.verifier.VerifyManifest(cached.Manifest, cached.Bundle,
		verifier.ManifestPolicy{Channel: channel, AllowExpired: true})
	if err != nil {
		log.Warnf("toolrelease: the cached manifest fails verification: %v", err)
		return nil
	}
	return &verifier.Stored{Serial: m.Serial, Digest: verifier.SHA256Hex(cached.Manifest)}
}
