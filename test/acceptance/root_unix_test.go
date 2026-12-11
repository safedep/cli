//go:build acceptance && !windows

package acceptance

import "os"

func isRoot() bool { return os.Geteuid() == 0 }
