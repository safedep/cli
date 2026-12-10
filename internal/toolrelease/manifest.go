package toolrelease

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"regexp"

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

// Dirs names the folders of a client.
type Dirs struct {
	// Cache keeps the last verified manifest. A user can purge it.
	Cache string
	// State keeps the floor record: the serial and the digest of the newest
	// manifest that the CLI verified. It is the data folder of the tool
	// cache, next to the receipts, so a purge of the cache keeps the floor.
	State string
}

// Client reads the tool manifest and the tool releases of one host.
type Client struct {
	baseURL  string
	fetcher  *HTTPFetcher
	verifier *verifier.Verifier
	dirs     Dirs
}

// NewClient returns a client for baseURL. v holds the Sigstore trusted root.
func NewClient(baseURL string, f *HTTPFetcher, v *verifier.Verifier, dirs Dirs) *Client {
	return &Client{baseURL: baseURL, fetcher: f, verifier: v, dirs: dirs}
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

// ErrInvalidFloor is returned when the floor record exists but the CLI
// cannot read it. The sync stops: a record that an attacker or a fault
// damaged must not reset the floor to the first sync.
var ErrInvalidFloor = errors.New("the floor record of the tool manifest is not valid")

// floorRecord is the serial and the digest of the newest verified manifest
// of a channel.
type floorRecord struct {
	Channel string `json:"channel"`
	Serial  uint64 `json:"serial"`
	Digest  string `json:"digest"`
}

var digestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (c *Client) cachePath() string {
	return filepath.Join(c.dirs.Cache, "manifest", channel+".json")
}

func (c *Client) floorPath() string {
	return filepath.Join(c.dirs.State, "manifest", channel+".json")
}

// SyncManifest fetches the manifest of the channel and its bundle, verifies
// both, and stores them. The floor record is the floor of the serial: a
// server that sends an older manifest, such as one that does not revoke a
// version yet, fails the check.
func (c *Client) SyncManifest(ctx context.Context) (schema.Manifest, error) {
	stored, err := c.floor()
	if err != nil {
		return schema.Manifest{}, err
	}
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
	m, err := c.verifier.VerifyManifest(data, bundle, verifier.ManifestPolicy{Channel: channel, Stored: stored})
	if err != nil {
		return schema.Manifest{}, fmt.Errorf("%w: %w", ErrManifestRejected, err)
	}
	floor, err := json.Marshal(floorRecord{Channel: channel, Serial: m.Serial, Digest: verifier.SHA256Hex(data)})
	if err != nil {
		return schema.Manifest{}, err
	}
	if err := writePrivate(c.floorPath(), floor); err != nil {
		return schema.Manifest{}, fmt.Errorf("toolrelease: store the floor record: %w", err)
	}
	cached, err := json.Marshal(cachedManifest{Manifest: data, Bundle: bundle})
	if err != nil {
		return schema.Manifest{}, err
	}
	if err := writePrivate(c.cachePath(), cached); err != nil {
		return schema.Manifest{}, fmt.Errorf("toolrelease: store the manifest: %w", err)
	}
	return m, nil
}

// floor returns the floor record, or nil when the CLI has not verified a
// manifest of the channel yet. Any other problem is an error.
func (c *Client) floor() (*verifier.Stored, error) {
	data, err := safefile.ReadRegular(c.floorPath())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidFloor, err)
	}
	var r floorRecord
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrInvalidFloor, c.floorPath(), err)
	}
	if r.Channel != channel || r.Serial == 0 || !digestPattern.MatchString(r.Digest) {
		return nil, fmt.Errorf("%w: %s", ErrInvalidFloor, c.floorPath())
	}
	return &verifier.Stored{Serial: r.Serial, Digest: r.Digest}, nil
}

func writePrivate(name string, data []byte) error {
	if _, err := safefile.MkdirPrivate(filepath.Dir(name)); err != nil {
		return err
	}
	return safefile.WriteFile(name, data, 0o600)
}
