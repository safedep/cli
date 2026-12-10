package toolrelease

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/safedep/dry/release/schema"
	"github.com/safedep/dry/release/verifier"
	"github.com/safedep/dry/safefile"

	"github.com/safedep/cli/internal/toolcache"
)

// ErrNoCachedManifest is returned when the cache holds no verified tool
// manifest that matches the floor record.
var ErrNoCachedManifest = errors.New("the CLI cache holds no verified tool manifest")

// CachedManifest returns the manifest that the last sync verified and stored.
// It makes no network call. It does not check the signature again: the sync
// checked it before it stored the bytes, and the floor record holds their
// digest. Use the result only to report. An install syncs a new manifest.
func CachedManifest(ctx context.Context, dirs Dirs) (schema.Manifest, error) {
	if _, err := os.Lstat(dirs.floorPath()); errors.Is(err, fs.ErrNotExist) {
		return schema.Manifest{}, ErrNoCachedManifest
	}
	// A sync writes the floor record and then the cache while it holds this lock.
	unlock, err := toolcache.LockFile(ctx, filepath.Join(filepath.Dir(dirs.floorPath()), channel+".lock"), nil)
	if err != nil {
		return schema.Manifest{}, fmt.Errorf("toolrelease: floor lock: %w", err)
	}
	defer unlock()
	floor, err := readFloor(dirs.floorPath())
	if err != nil {
		return schema.Manifest{}, err
	}
	if floor == nil {
		return schema.Manifest{}, ErrNoCachedManifest
	}
	data, err := safefile.ReadRegular(dirs.cachePath())
	if errors.Is(err, fs.ErrNotExist) {
		return schema.Manifest{}, ErrNoCachedManifest
	}
	if err != nil {
		return schema.Manifest{}, fmt.Errorf("toolrelease: read the cached manifest: %w", err)
	}
	var cached cachedManifest
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cached); err != nil {
		return schema.Manifest{}, fmt.Errorf("%w: %s: %w", ErrNoCachedManifest, dirs.cachePath(), err)
	}
	if verifier.SHA256Hex(cached.Manifest) != floor.Digest {
		return schema.Manifest{}, fmt.Errorf("%w: %s is not the manifest of the floor record", ErrNoCachedManifest, dirs.cachePath())
	}
	m, err := schema.ParseManifest(cached.Manifest)
	if err != nil {
		return schema.Manifest{}, fmt.Errorf("%w: %s: %w", ErrNoCachedManifest, dirs.cachePath(), err)
	}
	return m, nil
}
