package toolcache

import (
	"crypto/rand"
	"os"
	"path/filepath"

	"github.com/safedep/dry/log"
)

// executable returns the path of the program that runs now. A test replaces
// it to stand for the CLI that runs from its own copy.
var executable = os.Executable

// renameAside moves a copy to another name in its folder. A test replaces it
// to fail the move.
var renameAside = os.Rename

// runs reports whether path is the program that runs now.
func (s *Store) runs(path string) bool {
	exe, err := executable()
	if err != nil {
		log.Debugf("toolcache: path of the running program: %v", err)
		return false
	}
	return s.samePath(exe, path)
}

// removeRunningCopy removes the copy of the running CLI on Windows. Windows
// refuses to delete the file of a running program, but it lets a rename go
// through. The rename frees the path of the copy, so the PATH entry can go.
// When the delete then fails, the copy stays under the name of an old copy,
// and the result names it.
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
