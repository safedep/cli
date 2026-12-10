//go:build unix

package toolrelease

import (
	"os"
	"syscall"

	"github.com/gofrs/flock"
)

// newFloorLock opens the lock file without a follow of a link. O_NONBLOCK
// keeps a FIFO at the path from blocking the open before the lock waits
// on its context.
func newFloorLock(path string) *flock.Flock {
	return flock.New(path, flock.SetFlag(os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK))
}
