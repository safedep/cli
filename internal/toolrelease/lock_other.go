//go:build !unix

package toolrelease

import "github.com/gofrs/flock"

func newFloorLock(path string) *flock.Flock { return flock.New(path) }
