package toolrelease

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"path/filepath"
	"regexp"
	"time"

	"github.com/safedep/dry/release/schema"
	"github.com/safedep/dry/release/verifier"
	"github.com/safedep/dry/safefile"

	"github.com/safedep/cli/internal/config"
	"github.com/safedep/cli/internal/toolcache"
)

// DefaultBaseURL serves the tool manifest and the tool releases.
const DefaultBaseURL = "https://pkg.safedep.io"

const channel = schema.ChannelStable

// ErrManifestRejected is returned when the tool manifest fails a check.
var ErrManifestRejected = errors.New("the tool manifest failed verification")

// Dirs names the folders of a client.
type Dirs struct {
	// Cache keeps the last verified manifest. A user can purge it.
	Cache string
	// State keeps the floor record, so a purge of the cache keeps the floor.
	State string
}

// UserDirs returns the folders of the user of layout: the cache folder of the
// CLI, and the folder that holds the user tool cache.
func UserDirs(layout toolcache.Layout) (Dirs, error) {
	cacheDir, err := config.CacheDir()
	if err != nil {
		return Dirs{}, err
	}
	return Dirs{Cache: cacheDir, State: filepath.Dir(layout.Tools)}, nil
}

// Client reads the tool manifest and the tool releases of one host.
type Client struct {
	baseURL  string
	fetcher  *HTTPFetcher
	verifier *verifier.Verifier
	dirs     Dirs
	// Nil outside tests.
	pauseAt func(step string)
}

// NewClient returns a client for baseURL. v holds the Sigstore trusted root.
func NewClient(baseURL string, f *HTTPFetcher, v *verifier.Verifier, dirs Dirs) *Client {
	return &Client{baseURL: baseURL, fetcher: f, verifier: v, dirs: dirs}
}

// A TUF server that stops in the middle of a reply must not block an install forever.
const trustedRootTimeout = 3 * time.Minute

// NewVerifier fetches the Sigstore trusted root through TUF over client.
func NewVerifier(ctx context.Context, cacheDir string, client *http.Client) (*verifier.Verifier, error) {
	ctx, cancel := context.WithTimeout(ctx, trustedRootTimeout)
	defer cancel()
	tr, err := verifier.FetchTrustedRootContext(ctx, filepath.Join(cacheDir, "sigstore"), client)
	if errors.Is(err, context.DeadlineExceeded) {
		return nil, fmt.Errorf("the Sigstore TUF server did not reply in time, try again later: %w", err)
	}
	if err != nil {
		return nil, err
	}
	return verifier.New(tr), nil
}

// One write replaces both, so a crash never leaves a bundle of another manifest.
type cachedManifest struct {
	Manifest []byte `json:"manifest"`
	Bundle   []byte `json:"bundle"`
}

// ErrInvalidFloor is returned for a floor record that the CLI cannot read.
// A damaged record must not reset the floor to the first sync.
var ErrInvalidFloor = errors.New("the floor record of the tool manifest is not valid")

type floorRecord struct {
	Channel string `json:"channel"`
	Serial  uint64 `json:"serial"`
	Digest  string `json:"digest"`
}

var digestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (d Dirs) cachePath() string {
	return filepath.Join(d.Cache, "manifest", channel+".json")
}

func (d Dirs) floorPath() string {
	return filepath.Join(d.State, "manifest", channel+".json")
}

func (c *Client) cachePath() string {
	return c.dirs.cachePath()
}

func (c *Client) floorPath() string {
	return c.dirs.floorPath()
}

// SyncManifest fetches, verifies and stores the manifest of the channel. A
// manifest with a serial below the floor record fails the check.
func (c *Client) SyncManifest(ctx context.Context) (schema.Manifest, error) {
	if _, err := c.floor(); err != nil {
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
	c.pause("fetched")
	// store reads the floor again, because another sync can store a newer one meanwhile.
	unlock, err := c.lockFloor(ctx)
	if err != nil {
		return schema.Manifest{}, err
	}
	defer unlock()
	return c.store(data, bundle)
}

// The caller holds the floor lock.
func (c *Client) store(data, bundle []byte) (schema.Manifest, error) {
	stored, err := c.floor()
	if err != nil {
		return schema.Manifest{}, err
	}
	m, err := c.verifier.VerifyManifest(data, bundle, verifier.ManifestPolicy{Channel: channel, Stored: stored})
	if err != nil {
		return schema.Manifest{}, fmt.Errorf("%w: %w", ErrManifestRejected, err)
	}
	c.pause("verified")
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

func (c *Client) pause(step string) {
	if c.pauseAt != nil {
		c.pauseAt(step)
	}
}

func (c *Client) lockFloor(ctx context.Context) (func(), error) {
	dir := filepath.Dir(c.floorPath())
	if _, err := safefile.MkdirPrivate(dir); err != nil {
		return nil, fmt.Errorf("toolrelease: floor lock: %w", err)
	}
	unlock, err := toolcache.LockFile(ctx, filepath.Join(dir, channel+".lock"), nil)
	if err != nil {
		return nil, fmt.Errorf("toolrelease: floor lock: %w", err)
	}
	return unlock, nil
}

func (c *Client) floor() (*verifier.Stored, error) {
	return readFloor(c.floorPath())
}

// A nil record means that the CLI has not verified a manifest of the channel yet.
func readFloor(path string) (*verifier.Stored, error) {
	data, err := safefile.ReadRegular(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidFloor, err)
	}
	var r floorRecord
	if err := decodeStrict(data, &r); err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrInvalidFloor, path, err)
	}
	if r.Channel != channel || r.Serial == 0 || !digestPattern.MatchString(r.Digest) {
		return nil, fmt.Errorf("%w: %s", ErrInvalidFloor, path)
	}
	return &verifier.Stored{Serial: r.Serial, Digest: r.Digest}, nil
}

// The CLI writes the floor record and the cache, so a field it does not
// know or data after the value means that someone else changed the file.
func decodeStrict(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("data after the value")
	}
	return nil
}

func writePrivate(name string, data []byte) error {
	if _, err := safefile.MkdirPrivate(filepath.Dir(name)); err != nil {
		return err
	}
	return safefile.WriteFile(name, data, 0o600)
}
