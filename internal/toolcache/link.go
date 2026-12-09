package toolcache

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"

	"github.com/safedep/dry/log"
)

// linkAction is the entry for file in the user link folder. Windows gets a
// copy, because a standard user cannot make a symbolic link there.
func (s *Store) linkAction(file Action, name string) Action {
	path := filepath.Join(s.layout.Links, name)
	if s.layout.windows() {
		return Action{Kind: ActionCopy, Path: path, Target: file.Path, SHA256: file.SHA256}
	}
	return Action{Kind: ActionLink, Path: path, Target: file.Path}
}

// checkLink refuses a link path that holds something the CLI did not write:
// a pmg from an install script in ~/.local/bin, a link into Homebrew, or a
// copy whose bytes changed.
func (s *Store) checkLink(tool string, a Action, old Receipt) error {
	if _, err := os.Lstat(a.Path); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if s.ownsLinkPath(tool, a) {
		return nil
	}
	for _, o := range old.Actions {
		if o.Kind == a.Kind && o.Path == a.Path && s.ownsLinkPath(tool, o) {
			return nil
		}
	}
	return fmt.Errorf("%w: %s", ErrNotOwned, a.Path)
}

// ownsLinkPath reports whether the path of a link or copy action holds what
// the CLI wrote: a symbolic link into the folder of tool, or a regular file
// with the recorded digest.
func (s *Store) ownsLinkPath(tool string, a Action) bool {
	info, err := os.Lstat(a.Path)
	if err != nil {
		return false
	}
	if a.Kind == ActionCopy {
		if !info.Mode().IsRegular() {
			return false
		}
		digest, err := fileDigest(a.Path)
		return err == nil && digest == a.SHA256
	}
	if info.Mode()&fs.ModeSymlink == 0 {
		return false
	}
	target, err := linkTarget(a.Path)
	if err != nil {
		return false
	}
	return within(s.layout.toolDir(tool), target)
}

// ownsRecordedLink reports whether the path of a link or copy action holds
// that action itself: a copy with the recorded digest, or a link to the
// recorded target. ownsLinkPath accepts any target in the tool folder, so
// that an install can replace the link of an earlier version. Uninstall and
// Owns need the link of the receipt, because a person can point the link at
// another file in the tool folder.
func (s *Store) ownsRecordedLink(tool string, a Action) bool {
	if !s.ownsLinkPath(tool, a) {
		return false
	}
	if a.Kind == ActionCopy {
		return true
	}
	target, err := linkTarget(a.Path)
	return err == nil && target == a.Target
}

// linkTarget returns the clean, absolute path that the symbolic link at path
// points at.
func linkTarget(path string) (string, error) {
	target, err := os.Readlink(path)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(filepath.Dir(path), target)
	}
	return filepath.Clean(target), nil
}

// ensureUserDir creates a folder of the user, such as the link folder, when
// it is missing. Other tools of the user share it, so an existing one keeps
// its mode, and it may be a symbolic link to a folder.
func ensureUserDir(path string) error {
	info, err := os.Stat(path)
	if err == nil {
		if !info.IsDir() {
			return fmt.Errorf("%w: %s is not a folder", ErrNotOwned, path)
		}
		return nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return os.MkdirAll(path, 0o700)
}

// writeLink points the link path at its target. It writes nothing when the
// path already holds the right link or bytes.
func (s *Store) writeLink(a Action, tool string) (bool, error) {
	if a.Kind == ActionCopy {
		return writeCopy(a)
	}
	if current, err := os.Readlink(a.Path); err == nil && current == a.Target {
		return false, nil
	}
	tmp := filepath.Join(filepath.Dir(a.Path), "."+filepath.Base(a.Path)+".tmp-"+rand.Text())
	if err := os.Symlink(a.Target, tmp); err != nil {
		return false, err
	}
	// checkLink ran before any write. Check again: the path can change while
	// the files are placed, and the rename would replace it.
	if err := s.checkLink(tool, a, Receipt{}); err != nil {
		return false, errors.Join(err, os.Remove(tmp))
	}
	if err := renameIntoPlace(tmp, a.Path); err != nil {
		return false, errors.Join(err, os.Remove(tmp))
	}
	return true, nil
}

// writeCopy replaces the copy in the link folder. Windows cannot overwrite a
// running .exe, but it can rename one. So the old copy moves aside to a name
// that only the CLI makes, and the next install deletes it.
func writeCopy(a Action) (bool, error) {
	digest, err := regularDigest(a.Path)
	if err != nil {
		return false, err
	}
	if digest == a.SHA256 {
		return false, nil
	}
	src, err := os.Open(a.Target)
	if err != nil {
		return false, err
	}
	defer func() { _ = src.Close() }()
	tmp, err := os.CreateTemp(filepath.Dir(a.Path), "."+filepath.Base(a.Path)+".tmp-*")
	if err != nil {
		return false, err
	}
	if err := fillTemp(tmp, src, 0o700); err != nil {
		return false, errors.Join(err, os.Remove(tmp.Name()))
	}
	if digest == "" {
		if err := renameIntoPlace(tmp.Name(), a.Path); err != nil {
			return false, errors.Join(err, os.Remove(tmp.Name()))
		}
		return true, nil
	}
	old := oldCopyPrefix(a.Path) + rand.Text()
	if err := os.Rename(a.Path, old); err != nil {
		return false, errors.Join(err, os.Remove(tmp.Name()))
	}
	if err := renameIntoPlace(tmp.Name(), a.Path); err != nil {
		return false, errors.Join(err, os.Rename(old, a.Path), os.Remove(tmp.Name()))
	}
	if err := os.Remove(old); err != nil {
		log.Debugf("toolcache: %s stays until the next install: %v", old, err)
	}
	return true, nil
}

// renameIntoPlace moves a new link or copy into the link folder. A test
// replaces it to fail the move, which Windows does when a scanner holds the
// file open.
var renameIntoPlace = os.Rename

// oldCopyPrefix is the start of the name of a copy that an update moved
// aside: a hidden name with a random end, like the temporary files of the
// CLI. A person does not make such a name, so the CLI can delete a file with
// it and leave a backup such as pmg.exe.old.1 in place.
func oldCopyPrefix(path string) string {
	return filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+".old-")
}

// randomText matches the output of rand.Text.
var randomText = regexp.MustCompile(`^[A-Z2-7]{26}$`)

// removeOldCopies deletes the copies that an earlier update moved aside. A
// copy that still runs stays until a later install.
func (s *Store) removeOldCopies(old Receipt) {
	for _, a := range old.Actions {
		if a.Kind != ActionCopy {
			continue
		}
		prefix := oldCopyPrefix(a.Path)
		matches, err := filepath.Glob(globEscape(prefix) + "*")
		if err != nil {
			log.Debugf("toolcache: list old copies of %s: %v", a.Path, err)
			continue
		}
		for _, m := range matches {
			if !randomText.MatchString(m[len(prefix):]) {
				continue
			}
			if err := os.Remove(m); err != nil {
				log.Debugf("toolcache: %s stays until the next install: %v", m, err)
			}
		}
	}
}

func globEscape(path string) string {
	out := make([]rune, 0, len(path))
	for _, r := range path {
		if r == '*' || r == '?' || r == '[' || (r == '\\' && filepath.Separator != '\\') {
			out = append(out, '\\')
		}
		out = append(out, r)
	}
	return string(out)
}
