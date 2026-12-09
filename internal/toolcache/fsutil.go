package toolcache

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/safedep/dry/log"
)

// ErrNotOwned is returned when a path that the CLI would write holds a file
// that another owner placed. The CLI never follows or replaces such a path.
var ErrNotOwned = errors.New("toolcache: path is not owned by safedep")

// readRegular reads a file and refuses a symbolic link or any other kind of
// file, so a link planted in the cache cannot point a read elsewhere.
func readRegular(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s is not a regular file", ErrNotOwned, path)
	}
	return os.ReadFile(path)
}

// writeFileAtomic replaces path with data through a temporary file in the
// same folder and a rename, so a reader sees the old or the new bytes and
// never a part. It writes nothing when the file holds the same bytes.
func writeFileAtomic(path string, data []byte, perm os.FileMode) (bool, error) {
	current, err := readRegular(path)
	switch {
	case err == nil && bytes.Equal(current, data):
		return false, nil
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return false, err
	}
	return true, replaceFile(path, bytes.NewReader(data), perm, nil)
}

// replaceFile writes r to a temporary file next to path and renames it over
// path. A rename replaces a symbolic link and never writes through it.
// A non-nil check runs after the copy and before the rename, so a failed
// check leaves path as it was.
func replaceFile(path string, r io.Reader, perm os.FileMode, check func() error) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if err := fillTemp(tmp, r, perm); err != nil {
		return errors.Join(err, os.Remove(name))
	}
	if check != nil {
		if err := check(); err != nil {
			return errors.Join(err, os.Remove(name))
		}
	}
	if err := os.Rename(name, path); err != nil {
		return errors.Join(err, os.Remove(name))
	}
	return nil
}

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

func fileDigest(path string) (string, error) {
	f, err := openFile(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// regularDigest returns the digest of a regular file, or "" when the path
// does not exist. Any other kind of file gives ErrNotOwned.
func regularDigest(path string) (string, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%w: %s is not a regular file", ErrNotOwned, path)
	}
	return fileDigest(path)
}

// ensureDir creates a folder that only the user can read. An existing folder
// keeps its mode. A symbolic link in its place is refused, so the cache never
// writes through a link that someone planted.
func ensureDir(path string) (bool, error) {
	info, err := os.Lstat(path)
	if err == nil {
		if !info.IsDir() {
			return false, fmt.Errorf("%w: %s is not a folder", ErrNotOwned, path)
		}
		return false, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	if err := os.MkdirAll(path, 0o700); err != nil {
		return false, err
	}
	return true, nil
}

// within reports whether path is root or a path below it.
func within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// removeIfExists removes the file or symbolic link at path in dir, never the
// target of the link. A missing path is not an error. The removal goes
// through an os.Root on dir. A folder on the way can turn into a link to
// another folder after the ownership check, and the root then refuses the
// removal and does not delete a file outside dir.
func removeIfExists(dir, path string) (bool, error) {
	rel, err := filepath.Rel(dir, path)
	if err != nil {
		return false, err
	}
	root, err := os.OpenRoot(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() {
		if err := root.Close(); err != nil {
			log.Debugf("toolcache: close %s: %v", dir, err)
		}
	}()
	err = removeEntry(root, rel)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// openFile opens a file to read its digest. A test replaces it to fail a
// read, which a file with no read permission does.
var openFile = os.Open

// removeEntry removes one file or link in root. A test replaces it to fail a
// removal, which Windows does when a program holds the file open.
var removeEntry = (*os.Root).Remove
