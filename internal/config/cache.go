package config

import (
	"fmt"
	"os"
	"path/filepath"
)

const cacheHomeRelative = "safedep/" + configToolName

// CacheDir returns the folder for state that the CLI can fetch again, such
// as the verified tool manifest and the Sigstore trusted root:
// os.UserCacheDir() joined with "safedep/cli". Linux: $XDG_CACHE_HOME or
// ~/.cache. macOS: ~/Library/Caches. Windows: %LocalAppData%.
func CacheDir() (string, error) {
	base, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("config: user cache dir: %w", err)
	}
	return filepath.Join(base, cacheHomeRelative), nil
}
