// Package pkghost is a fake pkg.safedep.io for tests. It serves a tool
// manifest and tool releases over TLS, and signs them with a private
// Sigstore, so a test runs the full release verifier with no network.
//
// Only test code may import this package. Its verifier trusts a CA whose key
// is in the test process.
package pkghost

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/safedep/dry/release/schema"
	"github.com/safedep/dry/release/sigtest"
	"github.com/safedep/dry/release/verifier"
	"github.com/stretchr/testify/require"
)

// Commit is the source commit of every release that the host signs.
const Commit = "2551523c3d610db677ecf176688c01c9c59e0300"

// PublishCert is the certificate of publish.yml on main in safedep/packages,
// the only identity that signs the tool manifest.
var PublishCert = sigtest.Cert{
	SAN:          "https://github.com/safedep/packages/.github/workflows/publish.yml@refs/heads/main",
	Issuer:       verifier.GitHubActionsIssuer,
	RepositoryID: "1486700082",
	Ref:          "refs/heads/main",
	Commit:       "3333333333333333333333333333333333333333",
}

// Source is the release workflow that signs the checksums.txt of a release.
type Source struct {
	Repository   string
	RepositoryID string
	Workflow     string
	Ref          string
}

// PMG returns the source of a pmg release: goreleaser.yml at its tag.
func PMG(version string) Source {
	return Source{"safedep/pmg", "951643407", ".github/workflows/goreleaser.yml", "refs/tags/v" + version}
}

// Host is one fake pkg.safedep.io.
type Host struct {
	t        testing.TB
	sigstore *sigtest.Sigstore
	server   *httptest.Server

	mu       sync.Mutex
	files    map[string][]byte
	requests []string
}

// New starts a host. The test stops it at cleanup.
func New(t testing.TB) *Host {
	t.Helper()
	s, err := sigtest.New()
	require.NoError(t, err)
	h := &Host{t: t, sigstore: s, files: map[string][]byte{}}
	h.server = httptest.NewTLSServer(http.HandlerFunc(h.serve))
	t.Cleanup(h.server.Close)
	return h
}

func (h *Host) serve(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	h.requests = append(h.requests, r.URL.Path)
	body, ok := h.files[r.URL.Path]
	h.mu.Unlock()
	if !ok {
		http.NotFound(w, r)
		return
	}
	_, err := w.Write(body)
	if err != nil {
		h.t.Errorf("pkghost: write %s: %v", r.URL.Path, err)
	}
}

// URL is the base URL of the host, the stand-in for https://pkg.safedep.io.
func (h *Host) URL() string { return h.server.URL }

// Client is an HTTP client that trusts the TLS certificate of the host.
func (h *Host) Client() *http.Client { return h.server.Client() }

// Verifier trusts the private Sigstore of the host.
func (h *Host) Verifier() *verifier.Verifier { return verifier.New(h.sigstore.TrustedMaterial()) }

// Serve sets the body of a path. It replaces an earlier body.
func (h *Host) Serve(path string, body []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.files[path] = body
}

// Body returns the body that the host serves at path.
func (h *Host) Body(path string) []byte {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.files[path]
}

// Requests returns the paths that clients requested, in order.
func (h *Host) Requests() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.requests...)
}

// Sign returns a bundle that signs blob with the certificate c.
func (h *Host) Sign(blob []byte, c sigtest.Cert) []byte {
	h.t.Helper()
	b, err := h.sigstore.Sign(blob, c, true)
	require.NoError(h.t, err)
	return b
}

// Release publishes the archive of one tool version for one platform, with
// its checksums.txt and the bundle that src signs. A windows platform gets a
// zip, any other a tar.gz. It returns the artifact entry of the manifest.
func (h *Host) Release(tool, version, platform string, src Source, files map[string]string) schema.ManifestArtifact {
	h.t.Helper()
	name := tool + "_" + strings.ReplaceAll(platform, "/", "_") + ".tar.gz"
	archive := TarGz(h.t, files)
	if strings.HasPrefix(platform, "windows/") {
		name = strings.TrimSuffix(name, ".tar.gz") + ".zip"
		archive = Zip(h.t, files)
	}
	return h.ReleaseArchive(tool, version, src, name, archive, files)
}

// ReleaseArchive publishes archive bytes under name, signed as a release of
// src. files are the digests of the manifest entry. A test that needs a
// hostile archive builds it itself.
func (h *Host) ReleaseArchive(tool, version string, src Source, name string, archive []byte, files map[string]string) schema.ManifestArtifact {
	h.t.Helper()
	dir := "/" + tool + "/" + version + "/"
	h.Serve(dir+name, archive)

	checksums := []byte(verifier.SHA256Hex(archive) + "  " + name + "\n")
	h.Serve(dir+"checksums.txt", checksums)
	h.Serve(dir+"checksums.txt.sigstore.json", h.Sign(checksums, sigtest.Cert{
		SAN:          "https://github.com/" + src.Repository + "/" + src.Workflow + "@" + src.Ref,
		Issuer:       verifier.GitHubActionsIssuer,
		RepositoryID: src.RepositoryID,
		Ref:          src.Ref,
		Commit:       Commit,
	}))

	digests := map[string]string{}
	for n, content := range files {
		digests[n] = verifier.SHA256Hex([]byte(content))
	}
	return schema.ManifestArtifact{
		URL:                h.URL() + dir + name,
		SHA256:             verifier.SHA256Hex(archive),
		Files:              digests,
		Checksums:          h.URL() + dir + "checksums.txt",
		Bundle:             h.URL() + dir + "checksums.txt.sigstore.json",
		SourceRepositoryID: src.RepositoryID,
		SourceWorkflow:     src.Workflow,
		SourceRef:          src.Ref,
		SourceCommit:       Commit,
	}
}

// Tool returns the manifest entry of a tool whose current version has the
// artifacts. older are the allowed entries of older versions.
func Tool(version, minVersion string, artifacts map[string]schema.ManifestArtifact, older ...schema.AllowedVersion) schema.ManifestTool {
	return schema.ManifestTool{Version: version, MinVersion: minVersion, Artifacts: artifacts, Allowed: older}
}

// Older publishes the release record of an older version and returns its
// allowed entry.
func (h *Host) Older(tool, version string, artifacts map[string]schema.ManifestArtifact) schema.AllowedVersion {
	h.t.Helper()
	record, err := schema.ReleaseRecord{Schema: 1, Tool: tool, Version: version, Artifacts: artifacts}.Marshal()
	require.NoError(h.t, err)
	path := "/" + tool + "/" + version + "/" + schema.ReleaseRecordName
	h.Serve(path, record)
	return schema.AllowedVersion{Version: version, Record: h.URL() + path, RecordSHA256: verifier.SHA256Hex(record)}
}

// Manifest returns a fresh stable manifest with the tools. Each tool gets
// the allowed entry of its current version first.
func (h *Host) Manifest(serial uint64, tools map[string]schema.ManifestTool) schema.Manifest {
	h.t.Helper()
	issued := time.Now().UTC().Truncate(time.Second)
	m := schema.Manifest{
		Schema:    1,
		Channel:   schema.ChannelStable,
		Serial:    serial,
		Suite:     "26.12.1",
		IssuedAt:  issued,
		ExpiresAt: issued.Add(14 * 24 * time.Hour),
		UseCases:  map[string]string{},
		Revoked:   map[string][]string{},
		Tools:     map[string]schema.ManifestTool{},
	}
	for name, t := range tools {
		record, err := t.Record(name).Marshal()
		require.NoError(h.t, err)
		current := schema.AllowedVersion{
			Version:      t.Version,
			Record:       h.URL() + "/" + name + "/" + t.Version + "/" + schema.ReleaseRecordName,
			RecordSHA256: verifier.SHA256Hex(record),
		}
		t.Allowed = append([]schema.AllowedVersion{current}, t.Allowed...)
		m.Tools[name] = t
	}
	return m
}

// Publish signs m with PublishCert and serves it as the stable manifest,
// with its bundle at the history key of its serial. It returns the bytes.
func (h *Host) Publish(m schema.Manifest) []byte {
	h.t.Helper()
	data, err := m.Marshal()
	require.NoError(h.t, err)
	h.PublishBytes(m.Serial, data, h.Sign(data, PublishCert))
	return data
}

// PublishBytes serves manifest bytes and a bundle as they are, so a test can
// serve a manifest that the bundle does not sign.
func (h *Host) PublishBytes(serial uint64, data, bundle []byte) {
	h.Serve("/manifest/stable/manifest.json", data)
	h.Serve(fmt.Sprintf("/manifest/stable/history/%d.json.sigstore.json", serial), bundle)
}

// TarGz returns a tar.gz with one regular file for each entry, in name
// order.
func TarGz(t testing.TB, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, name := range sortedNames(files) {
		require.NoError(t, tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(files[name])), Typeflag: tar.TypeReg}))
		_, err := tw.Write([]byte(files[name]))
		require.NoError(t, err)
	}
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())
	return buf.Bytes()
}

// Zip returns a zip with one regular file for each entry, in name order.
func Zip(t testing.TB, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, name := range sortedNames(files) {
		w, err := zw.Create(name)
		require.NoError(t, err)
		_, err = w.Write([]byte(files[name]))
		require.NoError(t, err)
	}
	require.NoError(t, zw.Close())
	return buf.Bytes()
}

func sortedNames(files map[string]string) []string {
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}
