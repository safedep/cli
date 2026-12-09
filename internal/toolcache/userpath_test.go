package toolcache

// fakeUserEnv is the Windows user PATH in memory.
type fakeUserEnv struct {
	path       string
	broadcasts int
}

func (f *fakeUserEnv) Path() (string, error) { return f.path, nil }

func (f *fakeUserEnv) SetPath(value string) error {
	f.path = value
	return nil
}

func (f *fakeUserEnv) Broadcast() error {
	f.broadcasts++
	return nil
}
