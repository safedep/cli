//go:build unix

package toolcache

import (
	"os"
	"syscall"

	"github.com/gofrs/flock"
)

// O_NONBLOCK keeps a FIFO at the path from blocking the open.
func newLock(path string) *flock.Flock {
	return flock.New(path, flock.SetFlag(os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK))
}
