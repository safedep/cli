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

// LockFile takes the OS lock of the file at path and returns its release.
// It orders the runs of one user only. A nil busy is allowed.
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

// Lock returns a Store that holds the lock of the tool cache, for two calls
// with no other run between them. Use the Store only until the release.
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

func (s *Store) lock() (func(), error) {
	_, unlock, err := s.Lock(context.Background(), nil)
	return unlock, err
}
