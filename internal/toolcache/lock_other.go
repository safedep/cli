//go:build !unix

package toolcache

import "github.com/gofrs/flock"

func newLock(path string) *flock.Flock { return flock.New(path) }
