package installscript

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The test binary stands in for the safedep binary in a CLI archive. When an install script runs
// it with stubRecordEnv set, it writes its arguments and its own path to that file and exits with
// the code in stubExitEnv.
const (
	stubRecordEnv = "INSTALLSCRIPT_STUB_RECORD"
	stubExitEnv   = "INSTALLSCRIPT_STUB_EXIT"
)

type stubRun struct {
	Args       []string `json:"args"`
	Executable string   `json:"executable"`
}

func TestMain(m *testing.M) {
	if path := os.Getenv(stubRecordEnv); path != "" {
		os.Exit(runStub(path))
	}
	os.Exit(m.Run())
}

func runStub(path string) int {
	exe, err := os.Executable()
	if err != nil {
		return 90
	}
	// The install script deletes the binary after the run. Resolve the path while it exists, so the
	// test can compare it with the temporary folder.
	exe, err = filepath.EvalSymlinks(exe)
	if err != nil {
		return 94
	}
	data, err := json.Marshal(stubRun{Args: os.Args[1:], Executable: exe})
	if err != nil {
		return 91
	}
	if err := os.WriteFile(path, data, 0o600); err != nil { //nolint:gosec // G703: the test that runs the stub names the file.
		return 92
	}
	code := os.Getenv(stubExitEnv)
	if code == "" {
		return 0
	}
	n, err := strconv.Atoi(code)
	if err != nil {
		return 93
	}
	return n
}

// readStubRun returns the run that the stub recorded, or nil when the stub did not run.
func readStubRun(t *testing.T, path string) *stubRun {
	t.Helper()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	require.NoError(t, err)
	var run stubRun
	require.NoError(t, json.Unmarshal(data, &run))
	return &run
}

var stubBinary = sync.OnceValues(func() ([]byte, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return os.ReadFile(exe)
})

// repoFile reads a file at the root of the repository.
func repoFile(t *testing.T, name string) []byte {
	t.Helper()
	_, here, _, ok := runtime.Caller(0)
	require.True(t, ok)
	data, err := os.ReadFile(filepath.Join(filepath.Dir(here), "..", "..", name))
	require.NoError(t, err)
	return data
}

// assertRanFrom checks that the stub ran from a folder under dir.
func assertRanFrom(t *testing.T, run *stubRun, dir string) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(dir)
	require.NoError(t, err)
	rel, err := filepath.Rel(dir, run.Executable)
	require.NoError(t, err)
	assert.False(t, rel == "." || strings.HasPrefix(rel, ".."),
		"safedep ran from %s, not from a temporary folder in %s", run.Executable, dir)
}

func assertEmptyDir(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Empty(t, entries, "the script left files in %s", dir)
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// fakePkg serves fixed files as pkg.safedep.io does and records each path that a client asks for.
type fakePkg struct {
	srv *httptest.Server

	mu        sync.Mutex
	files     map[string][]byte
	redirects map[string]string
	requests  []string
}

func newFakePkg(t *testing.T) *fakePkg {
	t.Helper()
	f := &fakePkg{files: map[string][]byte{}, redirects: map[string]string{}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.requests = append(f.requests, r.URL.Path)
		data, ok := f.files[r.URL.Path]
		target, redirect := f.redirects[r.URL.Path]
		f.mu.Unlock()
		if redirect {
			http.Redirect(w, r, target, http.StatusFound)
			return
		}
		if !ok {
			http.NotFound(w, r)
			return
		}
		// R2 serves /cli and /cli.ps1 as text, as install-scripts.sh of safedep/packages sets.
		contentType := "application/octet-stream"
		if r.URL.Path == scriptPath {
			contentType = "text/plain; charset=utf-8"
		}
		w.Header().Set("Content-Type", contentType)
		_, err := w.Write(data)
		if err != nil {
			t.Errorf("fake pkg.safedep.io: write %s: %v", r.URL.Path, err)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakePkg) URL() string {
	return f.srv.URL
}

func (f *fakePkg) put(path string, data []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files[path] = data
}

// redirect answers a request for path with a 302 to target.
func (f *fakePkg) redirect(path, target string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.redirects[path] = target
}

// requested returns the paths that clients asked for, in order. The fetch of the script itself is
// left out, so a test sees only what the script did.
func (f *fakePkg) requested() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, p := range f.requests {
		if p != scriptPath {
			out = append(out, p)
		}
	}
	return out
}

// scriptPath is where a test serves an install script, as /cli and /cli.ps1 are on pkg.safedep.io.
const scriptPath = "/script"

const cliIndexPath = "/manifest/stable/cli.txt"

// cliLine is one line of cli.txt: the CLI archive of one platform.
type cliLine struct {
	platform, sha256, url string
}

// cliIndex returns cli.txt as manifest.sh of safedep/packages writes it: one line for each
// platform, in the order of the lines given, with the fields split by one space and a final
// newline.
func cliIndex(lines []cliLine) []byte {
	var b strings.Builder
	for _, l := range lines {
		b.WriteString(l.platform + " " + l.sha256 + " " + l.url + "\n")
	}
	return []byte(b.String())
}

// cliArchiveNames are the archive names of the CLI for each platform, as products.yaml of
// safedep/packages gives them.
var cliArchiveNames = map[string]string{
	"darwin/all":    "cli_Darwin_all.tar.gz",
	"linux/amd64":   "cli_Linux_x86_64.tar.gz",
	"linux/arm64":   "cli_Linux_arm64.tar.gz",
	"windows/amd64": "cli_Windows_x86_64.zip",
}

const cliVersion = "0.13.0"

// cliLines returns the lines of the CLI release cliVersion under baseURL, sorted by platform as
// manifest.sh sorts them, each with the digest of archive. The line of a platform comes after the
// lines of the platforms that sort before it, so a reader that takes the first line gets another
// archive.
func cliLines(baseURL string, archive []byte) []cliLine {
	var lines []cliLine
	for _, platform := range []string{"darwin/all", "linux/amd64", "linux/arm64", "windows/amd64"} {
		lines = append(lines, cliLine{
			platform: platform,
			sha256:   sha256Hex(archive),
			url:      baseURL + "/safedep/" + cliVersion + "/" + cliArchiveNames[platform],
		})
	}
	return lines
}

// withLine returns the lines with the line of a platform changed by edit.
func withLine(lines []cliLine, platform string, edit func(*cliLine)) []cliLine {
	out := append([]cliLine{}, lines...)
	for i := range out {
		if out[i].platform == platform {
			edit(&out[i])
		}
	}
	return out
}
