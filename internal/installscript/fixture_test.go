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
	"time"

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

	mu       sync.Mutex
	files    map[string][]byte
	requests []string
}

func newFakePkg(t *testing.T) *fakePkg {
	t.Helper()
	f := &fakePkg{files: map[string][]byte{}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.requests = append(f.requests, r.URL.Path)
		data, ok := f.files[r.URL.Path]
		f.mu.Unlock()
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

const manifestPath = "/manifest/stable/manifest.json"

// manifest has the fields of the tool manifest that publish.yml of safedep/packages writes
// (schema.Manifest in schema/manifest.go there). Its JSON keys match that schema.
type manifest struct {
	Schema    int                     `json:"schema"`
	Channel   string                  `json:"channel"`
	Serial    uint64                  `json:"serial"`
	Suite     string                  `json:"suite"`
	IssuedAt  time.Time               `json:"issued_at"`
	ExpiresAt time.Time               `json:"expires_at"`
	UseCases  map[string]string       `json:"use_cases"`
	Revoked   map[string][]string     `json:"revoked"`
	Tools     map[string]manifestTool `json:"tools"`
}

type manifestTool struct {
	Version    string                      `json:"version"`
	MinVersion string                      `json:"min_version"`
	Allowed    []allowedVersion            `json:"allowed"`
	Artifacts  map[string]manifestArtifact `json:"artifacts"`
}

type allowedVersion struct {
	Version      string `json:"version"`
	Record       string `json:"record"`
	RecordSHA256 string `json:"record_sha256"`
}

type manifestArtifact struct {
	URL                string            `json:"url"`
	SHA256             string            `json:"sha256"`
	Files              map[string]string `json:"files"`
	Checksums          string            `json:"checksums"`
	Bundle             string            `json:"bundle"`
	SourceRepositoryID string            `json:"source_repository_id"`
	SourceWorkflow     string            `json:"source_workflow"`
	SourceRef          string            `json:"source_ref"`
	SourceCommit       string            `json:"source_commit"`
}

// cliArchiveNames are the archive names of the CLI for each platform key, as products.yaml of
// safedep/packages gives them.
var cliArchiveNames = map[string]string{
	"darwin/all":    "cli_Darwin_all.tar.gz",
	"linux/amd64":   "cli_Linux_x86_64.tar.gz",
	"linux/arm64":   "cli_Linux_arm64.tar.gz",
	"windows/amd64": "cli_Windows_x86_64.zip",
}

const cliVersion = "0.13.0"

// cliArtifacts returns the artifacts of the CLI release cliVersion for each platform key, each
// with the digest of archive, under baseURL.
func cliArtifacts(baseURL string, archive []byte) map[string]manifestArtifact {
	out := map[string]manifestArtifact{}
	for platform, name := range cliArchiveNames {
		out[platform] = artifact(baseURL, "safedep", cliVersion, name, archive)
	}
	return out
}

func artifact(baseURL, tool, version, name string, archive []byte) manifestArtifact {
	dir := baseURL + "/" + tool + "/" + version + "/"
	return manifestArtifact{
		URL:                dir + name,
		SHA256:             sha256Hex(archive),
		Files:              map[string]string{tool: sha256Hex([]byte(tool))},
		Checksums:          dir + "checksums.txt",
		Bundle:             dir + "checksums.txt.sigstore.json",
		SourceRepositoryID: "1156040193",
		SourceWorkflow:     ".github/workflows/goreleaser.yml",
		SourceRef:          "refs/tags/v" + version,
		SourceCommit:       "3f9a1c2b4d5e6f708192a3b4c5d6e7f809a1b2c3",
	}
}

// stableManifest returns a manifest of the stable channel with the CLI artifacts that the test
// gives. pmg sorts before safedep and has the same platform keys, so a reader that takes the first
// match of a platform key gets the pmg archive.
func stableManifest(baseURL string, cli map[string]manifestArtifact) manifest {
	tool := func(name, version string, artifacts map[string]manifestArtifact) manifestTool {
		return manifestTool{
			Version:    version,
			MinVersion: version,
			Allowed: []allowedVersion{{
				Version:      version,
				Record:       baseURL + "/" + name + "/" + version + "/release.json",
				RecordSHA256: sha256Hex([]byte(name + version)),
			}},
			Artifacts: artifacts,
		}
	}
	pmgArtifacts := map[string]manifestArtifact{
		"darwin/all":    artifact(baseURL, "pmg", "0.38.1", "pmg_Darwin_all.tar.gz", []byte("pmg")),
		"linux/amd64":   artifact(baseURL, "pmg", "0.38.1", "pmg_Linux_x86_64.tar.gz", []byte("pmg")),
		"linux/arm64":   artifact(baseURL, "pmg", "0.38.1", "pmg_Linux_arm64.tar.gz", []byte("pmg")),
		"windows/amd64": artifact(baseURL, "pmg", "0.38.1", "pmg_Windows_x86_64.zip", []byte("pmg")),
	}
	issued := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	return manifest{
		Schema:    1,
		Channel:   "stable",
		Serial:    412,
		Suite:     "26.12.412",
		IssuedAt:  issued,
		ExpiresAt: issued.Add(14 * 24 * time.Hour),
		UseCases:  map[string]string{"packages": "pmg"},
		Revoked:   map[string][]string{},
		Tools: map[string]manifestTool{
			"pmg":     tool("pmg", "0.38.1", pmgArtifacts),
			"safedep": tool("safedep", cliVersion, cli),
		},
	}
}

// indentedJSON encodes the manifest as publish.yml writes it: indented, with a final newline.
func indentedJSON(t *testing.T, m manifest) []byte {
	t.Helper()
	data, err := json.MarshalIndent(m, "", "  ")
	require.NoError(t, err)
	return append(data, '\n')
}
