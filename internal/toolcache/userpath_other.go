//go:build !windows

package toolcache

func newUserEnv() userEnv {
	return nil
}
