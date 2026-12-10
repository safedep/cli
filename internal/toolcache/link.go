package toolcache

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"

	"github.com/safedep/dry/log"
	"github.com/safedep/dry/safefile"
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
// a pmg from an install script in ~/.local/bin, a link into Homebrew, a link
// that a person pointed at another file, or a copy whose bytes changed. The
// path may hold the new link or copy, or one that the old receipt names.
func (s *Store) checkLink(tool string, a Action, old Receipt) error {
	if _, err := os.Lstat(a.Path); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	candidates := []Action{a}
	for _, o := range old.Actions {
		if o.Kind == a.Kind && o.Path == a.Path {
			candidates = append(candidates, o)
		}
	}
	for _, c := range candidates {
		owns, err := s.ownsRecordedLink(tool, c)
		if err != nil {
			return err
		}
		if owns {
			return nil
		}
	}
	return fmt.Errorf("%w: %s", ErrNotOwned, a.Path)
}

// ownsLinkPath reports whether the path of a link or copy action holds what
// the CLI wrote: a symbolic link into the folder of tool, or a regular file
// with the recorded digest. A copy that it cannot read is an error, so
// uninstall keeps the receipt and a later run can remove the copy.
func (s *Store) ownsLinkPath(tool string, a Action) (bool, error) {
	info, err := os.Lstat(a.Path)
	if err != nil {
		return false, nil
	}
	if a.Kind == ActionCopy {
		if !info.Mode().IsRegular() {
			return false, nil
		}
		digest, err := regularDigest(a.Path)
		if errors.Is(err, ErrNotOwned) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		return digest != "" && digest == a.SHA256, nil
	}
	if info.Mode()&fs.ModeSymlink == 0 {
		return false, nil
	}
	target, err := linkTarget(a.Path)
	if err != nil {
		return false, nil
	}
	return safefile.Within(s.layout.toolDir(tool), target), nil
}

// ownsRecordedLink reports whether the path of a link or copy action holds
// that action itself: a copy with the recorded digest, or a link to the
// recorded target. A link into the tool folder is not enough, because a
// person can point the link at another file in that folder.
func (s *Store) ownsRecordedLink(tool string, a Action) (bool, error) {
	owns, err := s.ownsLinkPath(tool, a)
	if err != nil || !owns {
		return false, err
	}
	if a.Kind == ActionCopy {
		return true, nil
	}
	target, err := linkTarget(a.Path)
	return err == nil && target == a.Target, nil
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
// path already holds the right link or bytes. old is the receipt before the
// install, whose link or copy the new one may replace.
func (s *Store) writeLink(a Action, tool string, old Receipt) (bool, error) {
	if a.Kind == ActionCopy {
		return s.writeCopy(a, tool, old)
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
	if err := s.checkLink(tool, a, old); err != nil {
		return false, errors.Join(err, os.Remove(tmp))
	}
	if err := renameIntoPlace(tmp, a.Path); err != nil {
		return false, errors.Join(err, os.Remove(tmp))
	}
	return true, nil
}

// writeCopy replaces the copy in the link folder. Windows cannot overwrite a
// running .exe, but it can rename one. So the old copy moves aside to a name
// that only the CLI makes, and the next install deletes it. The path can
// change after checkLink, so the copy is checked again once it is aside,
// where no other program writes. A copy of another owner goes back.
func (s *Store) writeCopy(a Action, tool string, receipt Receipt) (bool, error) {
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
	h := sha256.New()
	if err := fillTemp(tmp, io.TeeReader(src, h), 0o700); err != nil {
		return false, errors.Join(err, os.Remove(tmp.Name()))
	}
	// The cached file can change after the install verified it. Only the
	// verified bytes may reach PATH, or Owns and Uninstall cannot match them.
	if hex.EncodeToString(h.Sum(nil)) != a.SHA256 {
		return false, errors.Join(fmt.Errorf("toolcache: %s changed while it was copied", a.Target),
			os.Remove(tmp.Name()))
	}
	copyStaged()
	// Another program can write the path during the copy. Read it again, so
	// that a new file goes through the ownership check and not the rename.
	if digest, err = regularDigest(a.Path); err != nil {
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
	if !s.ownsOldCopy(old, a, receipt) {
		return false, errors.Join(fmt.Errorf("%w: %s", ErrNotOwned, a.Path),
			os.Rename(old, a.Path), os.Remove(tmp.Name()))
	}
	if err := renameIntoPlace(tmp.Name(), a.Path); err != nil {
		return false, errors.Join(err, os.Rename(old, a.Path), os.Remove(tmp.Name()))
	}
	if err := os.Remove(old); err != nil {
		log.Debugf("toolcache: %s stays until the next install: %v", old, err)
	}
	return true, nil
}

// ownsOldCopy reports whether the copy that moved aside to path has the
// digest of the new copy a, or of a copy at the same path that receipt names.
func (s *Store) ownsOldCopy(path string, a Action, receipt Receipt) bool {
	digest, err := regularDigest(path)
	if err != nil || digest == "" {
		return false
	}
	if digest == a.SHA256 {
		return true
	}
	return slices.ContainsFunc(receipt.Actions, func(o Action) bool {
		return o.Kind == ActionCopy && o.Path == a.Path && o.SHA256 == digest
	})
}

// copyStaged runs when the new copy is staged. A test replaces it to write
// the path at that moment, as another installer can.
var copyStaged = func() {}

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

// fillTemp writes a staged copy. writeCopy moves the old copy aside before
// the rename, so it cannot use safefile.WriteFileFrom, which renames at once.
func fillTemp(f *os.File, r io.Reader, perm os.FileMode) error {
	_, err := io.Copy(f, r)
	if err == nil {
		err = f.Chmod(perm)
	}
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}
