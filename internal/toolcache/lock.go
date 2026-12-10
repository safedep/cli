package toolcache

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"time"

	"github.com/safedep/dry/log"
	"github.com/safedep/dry/safefile"
)

// LockFile takes the OS lock of the file at path and returns the function
// that releases it. Every safedep run of the user takes the same lock, so
// the lock puts the changes of those runs in order. It does not keep out
// another user. The caller makes the folder of path with
// safefile.MkdirPrivate first. That call refuses a link or a file at the
// folder path and makes a new folder with mode 0700, but a folder that
// exists keeps its mode and owner. A user who can write in that folder can
// hold the lock or put a file of their own at path. LockFile refuses a path
// that is not a regular file, and on Unix it does not follow a link at
// path. When another process holds the lock, LockFile calls busy once, if
// busy is not nil, and then waits until ctx ends.
func LockFile(ctx context.Context, path string, busy func()) (func(), error) {
	info, err := os.Lstat(path)
	if err == nil && !info.Mode().IsRegular() {
		return nil, fmt.Errorf("toolcache: lock %s: not a regular file", path)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("toolcache: lock %s: %w", path, err)
	}
	lock := newLock(path)
	ok, err := lock.TryLock()
	if err == nil && !ok {
		if busy != nil {
			busy()
		}
		ok, err = lock.TryLockContext(ctx, 25*time.Millisecond)
	}
	if err != nil {
		return nil, fmt.Errorf("toolcache: lock %s: %w", path, err)
	}
	if !ok {
		return nil, fmt.Errorf("toolcache: lock %s: %w", path, ctx.Err())
	}
	return func() {
		if err := lock.Close(); err != nil {
			log.Warnf("toolcache: release the lock %s: %v", path, err)
		}
	}, nil
}

// Lock takes the lock of the tool cache and returns a Store that holds it,
// with the function that releases it. Each Store call that changes a
// receipt, a link or PATH takes the lock for itself. A caller that needs
// two calls with no other process between them, such as Install and then
// EnsurePath, makes them on the returned Store, and uses it only until the
// release. When another process holds the lock, Lock calls busy once, if
// busy is not nil, and then waits until ctx ends.
func (s *Store) Lock(ctx context.Context, busy func()) (*Store, func(), error) {
	if s.locked {
		return s, func() {}, nil
	}
	if _, err := safefile.MkdirPrivate(s.layout.Tools); err != nil {
		return nil, nil, notOwned(err)
	}
	unlock, err := LockFile(ctx, s.layout.lockPath(), busy)
	if err != nil {
		return nil, nil, err
	}
	return &Store{layout: s.layout, env: s.env, locked: true}, unlock, nil
}

// lock takes the lock of the tool cache for one call. The call has no
// context, so the lock waits until the holder releases it. An interrupt
// stops the process, and the OS then releases its lock.
func (s *Store) lock() (func(), error) {
	_, unlock, err := s.Lock(context.Background(), nil)
	return unlock, err
}
