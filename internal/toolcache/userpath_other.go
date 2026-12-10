//go:build !windows

package toolcache

// newUserEnv returns nil, because only Windows keeps the user PATH in the
// registry.
func newUserEnv() userEnv {
	return nil
}
