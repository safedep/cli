package toolcache

import (
	"crypto/rand"
	"os"
	"path/filepath"

	"github.com/safedep/dry/log"
)

var executable = os.Executable

var renameAside = os.Rename

func (s *Store) runs(path string) bool {
	exe, err := executable()
	if err != nil {
		log.Debugf("toolcache: path of the running program: %v", err)
		return false
	}
	return s.samePath(exe, path)
}

// Windows refuses to delete a running program but lets a rename free its path.
func removeRunningCopy(path string) (bool, string, error) {
	aside := oldCopyPrefix(path) + rand.Text()
	if err := renameAside(path, aside); err != nil {
		return false, "", err
	}
	if _, err := removeIn(filepath.Dir(path), aside); err != nil {
		log.Debugf("toolcache: %s stays while it runs: %v", aside, err)
		return true, aside, nil
	}
	return true, "", nil
}
