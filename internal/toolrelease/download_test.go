package toolrelease

import (
	"context"
	"crypto/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/safedep/dry/release/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/safedep/cli/internal/testutil/pkghost"
	"github.com/safedep/cli/internal/toolcache"
)

func vetSource(workflow, ref string) pkghost.Source {
	return pkghost.Source{Repository: "safedep/vet", RepositoryID: "583528771", Workflow: workflow, Ref: ref}
}

// The catalog decides who may sign each tool. vet ships from its edge
// workflow on the branch v2 today and from a tag later, and the CLI must
// take both, while each archive lands with its binary linked.
func TestDownloadVerifiesAndUnpacksTheArchiveOfTheCatalogPin(t *testing.T) {
	tests := []struct {
		name     string
		tool     string
		version  string
		platform string
		src      pkghost.Source
		files    map[string]string
		link     string
	}{
		{"pmg on linux", "pmg", "0.38.0", "linux/amd64", pkghost.PMG("0.38.0"),
			map[string]string{"pmg": "pmg-bin", "LICENSE": "license"}, "pmg"},
		{"pmg on windows", "pmg", "0.38.0", "windows/amd64", pkghost.PMG("0.38.0"),
			map[string]string{"pmg.exe": "pmg-exe", "LICENSE": "license"}, "pmg.exe"},
		{"vet from the edge workflow", "vet", "2.0.0-alpha.20261208050905", "darwin/all",
			vetSource(".github/workflows/release-edge.yml", "refs/heads/v2"), map[string]string{"vet": "vet-edge"}, "vet"},
		{"vet from the stable workflow", "vet", "2.1.0", "linux/arm64",
			vetSource(".github/workflows/release.yml", "refs/tags/v2.1.0"), map[string]string{"vet": "vet-stable"}, "vet"},
		{"the CLI itself", "safedep", "0.13.0", "linux/amd64",
			pkghost.Source{Repository: "safedep/cli", RepositoryID: "1156040193", Workflow: ".github/workflows/goreleaser.yml", Ref: "refs/tags/v0.13.0"},
			map[string]string{"safedep": "cli-bin"}, "safedep"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := pkghost.New(t)
			a := h.Release(tc.tool, tc.version, tc.platform, tc.src, tc.files)
			m := h.Manifest(3, map[string]schema.ManifestTool{
				tc.tool: pkghost.Tool(tc.version, tc.version, map[string]schema.ManifestArtifact{tc.platform: a}),
			})
			dest := t.TempDir()

			rel, err := newTestClient(t, h).Download(context.Background(), m, tc.tool, "", tc.platform, dest)

			require.NoError(t, err)
			assert.Equal(t, tc.tool, rel.Tool)
			assert.Equal(t, tc.version, rel.Version)
			require.Len(t, rel.Files, len(tc.files))
			for _, f := range rel.Files {
				assert.Equal(t, f.Name == tc.link, f.Link, f.Name)
				assert.Equal(t, filepath.Join(dest, f.Name), f.Source)
				got, err := os.ReadFile(f.Source)
				require.NoError(t, err)
				assert.Equal(t, tc.files[f.Name], string(got))
			}
		})
	}
}

// min_version, allowed and revoked are how the channel withdraws a bad
// release. A refused version must stop before its archive is fetched, with
// the exit code of a refusal.
func TestDownloadResolvesOnlyAVersionThatTheManifestAllows(t *testing.T) {
	h := pkghost.New(t)
	release := func(v string) map[string]schema.ManifestArtifact {
		return map[string]schema.ManifestArtifact{
			"linux/amd64": h.Release("pmg", v, "linux/amd64", pkghost.PMG(v), map[string]string{"pmg": "pmg " + v}),
		}
	}
	tool := pkghost.Tool("0.39.0", "0.38.0", release("0.39.0"),
		h.Older("pmg", "0.38.0", release("0.38.0")),
		h.Older("pmg", "0.37.0", release("0.37.0")))
	m := h.Manifest(3, map[string]schema.ManifestTool{"pmg": tool})
	m.Revoked = map[string][]string{"pmg": {"0.39.0"}}

	tests := []struct {
		name      string
		requested string
		want      string
		wantErr   error
		errText   string
	}{
		{name: "the newest allowed version when the current version is revoked", want: "0.38.0"},
		{name: "a version with a leading v", requested: "v0.38.0", want: "0.38.0"},
		{name: "a revoked version", requested: "0.39.0", wantErr: ErrRevoked, errText: "pmg 0.39.0: the tool manifest revokes this version"},
		{name: "a version below min_version", requested: "0.37.0", wantErr: ErrBelowMinVersion,
			errText: "pmg 0.37.0: the version is below the minimum version of the tool manifest 0.38.0"},
		{name: "a version that allowed does not name", requested: "0.40.0", wantErr: ErrNotAllowed},
		{name: "not a version", requested: "latest", errText: "pmg latest: not a semantic version"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			before := len(h.Requests())

			rel, err := newTestClient(t, h).Download(context.Background(), m, "pmg", tc.requested, "linux/amd64", t.TempDir())

			if tc.want != "" {
				require.NoError(t, err)
				assert.Equal(t, tc.want, rel.Version)
				return
			}
			var refused *RefusalError
			require.ErrorAs(t, err, &refused)
			assert.Equal(t, 3, refused.ExitCode())
			if tc.wantErr != nil {
				assert.ErrorIs(t, err, tc.wantErr)
			}
			if tc.errText != "" {
				assert.EqualError(t, err, tc.errText)
			}
			assert.Empty(t, h.Requests()[before:], "a refused version fetches nothing")
		})
	}

	m.Revoked["pmg"] = []string{"0.39.0", "0.38.0"}
	_, err := newTestClient(t, h).Download(context.Background(), m, "pmg", "", "linux/amd64", t.TempDir())
	assert.ErrorIs(t, err, ErrNoVersion)
	var refused *RefusalError
	assert.ErrorAs(t, err, &refused)
}

// SafeDep moves the suite back to an older release when a new one is bad,
// and keeps the new one allowed for users who ask for it. The install with
// no version must follow the suite, not take the highest allowed version.
func TestDownloadTakesTheCurrentVersionOfTheManifestByDefault(t *testing.T) {
	h := pkghost.New(t)
	release := func(v string) map[string]schema.ManifestArtifact {
		return map[string]schema.ManifestArtifact{
			"linux/amd64": h.Release("pmg", v, "linux/amd64", pkghost.PMG(v), map[string]string{"pmg": "pmg " + v}),
		}
	}
	m := h.Manifest(3, map[string]schema.ManifestTool{
		"pmg": pkghost.Tool("0.38.0", "0.38.0", release("0.38.0"), h.Older("pmg", "0.39.0", release("0.39.0"))),
	})

	rel, err := newTestClient(t, h).Download(context.Background(), m, "pmg", "", "linux/amd64", t.TempDir())

	require.NoError(t, err)
	assert.Equal(t, "0.38.0", rel.Version)
}

// A release record may name some platforms only. With no version named,
// the install takes the newest allowed version that has an archive for the
// machine. A version that the user names stays exact, and a record that
// fails its digest stops the choice.
func TestDownloadByDefaultSkipsAVersionWithNoReleaseForThePlatform(t *testing.T) {
	newHost := func(t *testing.T) (*pkghost.Host, schema.Manifest) {
		h := pkghost.New(t)
		release := func(v, platform string) map[string]schema.ManifestArtifact {
			return map[string]schema.ManifestArtifact{
				platform: h.Release("pmg", v, platform, pkghost.PMG(v), map[string]string{"pmg": "pmg " + v}),
			}
		}
		m := h.Manifest(3, map[string]schema.ManifestTool{
			"pmg": pkghost.Tool("0.39.0", "0.37.0", release("0.39.0", "linux/amd64"),
				h.Older("pmg", "0.38.0", release("0.38.0", "linux/arm64")),
				h.Older("pmg", "0.37.0", release("0.37.0", "linux/amd64"))),
		})
		m.Revoked = map[string][]string{"pmg": {"0.39.0"}}
		return h, m
	}

	t.Run("no version named", func(t *testing.T) {
		h, m := newHost(t)

		rel, err := newTestClient(t, h).Download(context.Background(), m, "pmg", "", "linux/amd64", t.TempDir())

		require.NoError(t, err)
		assert.Equal(t, "0.37.0", rel.Version)
	})

	t.Run("a named version with no release for the platform", func(t *testing.T) {
		h, m := newHost(t)

		_, err := newTestClient(t, h).Download(context.Background(), m, "pmg", "0.38.0", "linux/amd64", t.TempDir())

		assert.EqualError(t, err, "pmg 0.38.0 has no release for linux/amd64")
	})

	t.Run("no allowed version with a release for the platform", func(t *testing.T) {
		h, m := newHost(t)

		_, err := newTestClient(t, h).Download(context.Background(), m, "pmg", "", "windows/amd64", t.TempDir())

		assert.EqualError(t, err, "pmg: no version that the manifest allows has a release for windows/amd64")
	})

	t.Run("a release record that fails its digest", func(t *testing.T) {
		h, m := newHost(t)
		h.Serve("/pmg/0.38.0/release.json", []byte(`{}`))

		_, err := newTestClient(t, h).Download(context.Background(), m, "pmg", "", "linux/amd64", t.TempDir())

		require.Error(t, err)
		assert.Contains(t, err.Error(), "pmg 0.38.0: the release record has digest")
		assert.NotContains(t, h.Requests(), "/pmg/0.37.0/release.json", "a failed record stops the choice")
	})
}

// Each step after the manifest check binds the archive to the release
// workflow of the tool: the pin, the signature of checksums.txt, the
// archive digest and the file digests. A failure leaves no file to install.
func TestDownloadRefusesAnArchiveThatFailsVerification(t *testing.T) {
	files := map[string]string{"pmg": "pmg-bin", "LICENSE": "license"}
	tests := []struct {
		name   string
		change func(h *pkghost.Host, a *schema.ManifestArtifact)
		want   string
	}{
		{
			name: "checksums.txt signed by another workflow of the repository",
			change: func(h *pkghost.Host, a *schema.ManifestArtifact) {
				src := pkghost.PMG("0.38.0")
				src.Workflow = ".github/workflows/ci.yml"
				other := h.Release("pmg", "0.38.0", "linux/amd64", src, files)
				h.Serve("/pmg/0.38.0/checksums.txt.sigstore.json", h.Body(strings.TrimPrefix(other.Bundle, h.URL())))
			},
			want: "checksums.txt: verify bundle",
		},
		{
			name: "a workflow that the catalog does not pin",
			change: func(_ *pkghost.Host, a *schema.ManifestArtifact) {
				a.SourceWorkflow = ".github/workflows/ci.yml"
			},
			want: "no catalog pin for workflow .github/workflows/ci.yml",
		},
		{
			name: "a repository that the catalog does not pin",
			change: func(_ *pkghost.Host, a *schema.ManifestArtifact) {
				a.SourceRepositoryID = "1"
			},
			want: "no catalog pin",
		},
		{
			name: "archive bytes changed on the host",
			change: func(h *pkghost.Host, a *schema.ManifestArtifact) {
				h.Serve(strings.TrimPrefix(a.URL, h.URL()), pkghost.TarGz(t, map[string]string{"pmg": "evil"}))
			},
			want: "digest",
		},
		{
			name: "a file digest that the archive does not match",
			change: func(_ *pkghost.Host, a *schema.ManifestArtifact) {
				a.Files["pmg"] = strings.Repeat("0", 64)
			},
			want: "file pmg: digest",
		},
		{
			name: "no binary of the tool in the manifest",
			change: func(_ *pkghost.Host, a *schema.ManifestArtifact) {
				delete(a.Files, "pmg")
			},
			want: "the manifest names no file pmg",
		},
		{
			name: "a Windows device name in the files of the manifest",
			change: func(_ *pkghost.Host, a *schema.ManifestArtifact) {
				a.Files["aux.txt"] = strings.Repeat("a", 64)
			},
			want: `the manifest names the file "aux.txt"`,
		},
		{
			name: "a file name that the tool cache does not take",
			change: func(h *pkghost.Host, a *schema.ManifestArtifact) {
				*a = h.Release("pmg", "0.38.0", "linux/amd64", pkghost.PMG("0.38.0"),
					map[string]string{"pmg": "pmg-bin", ".license": "license"})
			},
			want: `the manifest names the file ".license"`,
		},
		{
			name: "a file of the manifest that the archive lacks",
			change: func(_ *pkghost.Host, a *schema.ManifestArtifact) {
				a.Files["README.md"] = strings.Repeat("a", 64)
			},
			want: "file README.md of the manifest",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := pkghost.New(t)
			a := h.Release("pmg", "0.38.0", "linux/amd64", pkghost.PMG("0.38.0"), files)
			tc.change(h, &a)
			m := h.Manifest(3, map[string]schema.ManifestTool{
				"pmg": pkghost.Tool("0.38.0", "0.38.0", map[string]schema.ManifestArtifact{"linux/amd64": a}),
			})

			rel, err := newTestClient(t, h).Download(context.Background(), m, "pmg", "", "linux/amd64", t.TempDir())

			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
			assert.Equal(t, toolcache.Release{}, rel)
		})
	}
}

// The pin of the catalog names the workflow and the refs that may sign a
// tool. A release from a pinned workflow at a ref that the pin does not
// allow, or a manifest that names another commit than the signature, must
// fail, also when the signature itself is valid.
func TestDownloadRefusesASourceThatTheCatalogPinDoesNotAllow(t *testing.T) {
	tests := []struct {
		name    string
		tool    string
		version string
		src     pkghost.Source
		change  func(a *schema.ManifestArtifact)
		want    string
	}{
		{
			name: "a source commit other than the commit of the signature", tool: "vet", version: "2.0.0-alpha.20261208050905",
			src:    vetSource(".github/workflows/release-edge.yml", "refs/heads/v2"),
			change: func(a *schema.ManifestArtifact) { a.SourceCommit = strings.Repeat("b", 40) },
			want:   "expected SourceRepositoryDigest to be \"" + strings.Repeat("b", 40) + "\"",
		},
		{
			name: "the stable workflow of vet on the branch v2", tool: "vet", version: "2.1.0",
			src:  vetSource(".github/workflows/release.yml", "refs/heads/v2"),
			want: "source_ref refs/heads/v2, want refs/tags/v2.1.0",
		},
		{
			name: "the stable workflow of vet at a tag of vet v1", tool: "vet", version: "1.12.0",
			src:  vetSource(".github/workflows/release.yml", "refs/tags/v1.12.0"),
			want: "tag \"v1.12.0\" does not start with \"v2.\"",
		},
		{
			name: "the edge workflow of vet at a tag", tool: "vet", version: "2.1.0",
			src:  vetSource(".github/workflows/release-edge.yml", "refs/tags/v2.1.0"),
			want: "source_ref refs/tags/v2.1.0, want refs/heads/v2",
		},
		{
			name: "a tag of another version", tool: "pmg", version: "0.38.0",
			src:  pkghost.PMG("0.37.0"),
			want: "source_ref refs/tags/v0.37.0, want refs/tags/v0.38.0",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := pkghost.New(t)
			a := h.Release(tc.tool, tc.version, "linux/amd64", tc.src, map[string]string{tc.tool: "bin"})
			if tc.change != nil {
				tc.change(&a)
			}
			m := h.Manifest(3, map[string]schema.ManifestTool{
				tc.tool: pkghost.Tool(tc.version, tc.version, map[string]schema.ManifestArtifact{"linux/amd64": a}),
			})

			rel, err := newTestClient(t, h).Download(context.Background(), m, tc.tool, "", "linux/amd64", t.TempDir())

			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
			assert.Equal(t, toolcache.Release{}, rel)
		})
	}
}

// A host can send a body of any size. Only the archive may be large. A
// document above 4 MiB, such as checksums.txt, fails before a check reads
// it. The release record of an older version comes from the host once, so
// the download unpacks the artifact that the verifier checked.
func TestDownloadGivesTheLargeLimitOnlyToTheArchive(t *testing.T) {
	big := make([]byte, 5<<20)
	_, err := rand.Read(big)
	require.NoError(t, err)
	files := map[string]string{"pmg": string(big)}
	newHost := func(t *testing.T) (*pkghost.Host, schema.Manifest, schema.ManifestArtifact, string) {
		h := pkghost.New(t)
		current := h.Release("pmg", "0.39.0", "linux/amd64", pkghost.PMG("0.39.0"), map[string]string{"pmg": "pmg"})
		older := h.Release("pmg", "0.38.0", "linux/amd64", pkghost.PMG("0.38.0"), files)
		entry := h.Older("pmg", "0.38.0", map[string]schema.ManifestArtifact{"linux/amd64": older})
		m := h.Manifest(3, map[string]schema.ManifestTool{
			"pmg": pkghost.Tool("0.39.0", "0.38.0", map[string]schema.ManifestArtifact{"linux/amd64": current}, entry),
		})
		return h, m, older, strings.TrimPrefix(entry.Record, h.URL())
	}

	t.Run("an archive above the limit of a document", func(t *testing.T) {
		h, m, _, record := newHost(t)

		rel, err := newTestClient(t, h).Download(context.Background(), m, "pmg", "0.38.0", "linux/amd64", t.TempDir())

		require.NoError(t, err)
		require.Len(t, rel.Files, 1)
		assert.Equal(t, 1, countOf(h.Requests(), record), "the record is fetched once")
	})

	t.Run("a checksums.txt above the limit of a document", func(t *testing.T) {
		h, m, older, _ := newHost(t)
		h.Serve(strings.TrimPrefix(older.Checksums, h.URL()), []byte(strings.Repeat("a", 4<<20+1)))

		_, err := newTestClient(t, h).Download(context.Background(), m, "pmg", "0.38.0", "linux/amd64", t.TempDir())

		require.Error(t, err)
		assert.Contains(t, err.Error(), "checksums.txt: the response is larger than the limit")
	})
}

func countOf(list []string, s string) int {
	n := 0
	for _, v := range list {
		if v == s {
			n++
		}
	}
	return n
}

func TestDownloadRefusesAToolOutsideTheCatalog(t *testing.T) {
	h := pkghost.New(t)
	m := pmgManifest(h, 3)
	_, err := newTestClient(t, h).Download(context.Background(), m, "gryph", "", "linux/amd64", t.TempDir())
	assert.ErrorIs(t, err, ErrUnknownTool)
	assert.Empty(t, h.Requests())
}

// The platform key decides which archive a machine gets. Windows on Arm
// runs the x64 build, and a platform with no build fails before a download.
func TestPlatformMapsTheOSToTheArchiveOfTheManifest(t *testing.T) {
	tests := []struct {
		goos, goarch, want string
	}{
		{"darwin", "arm64", "darwin/all"},
		{"darwin", "amd64", "darwin/all"},
		{"linux", "amd64", "linux/amd64"},
		{"linux", "arm64", "linux/arm64"},
		{"windows", "amd64", "windows/amd64"},
		{"windows", "arm64", "windows/amd64"},
		{"linux", "386", ""},
		{"freebsd", "amd64", ""},
	}
	for _, tc := range tests {
		got, err := Platform(tc.goos, tc.goarch)
		if tc.want == "" {
			assert.Error(t, err, tc.goos+"/"+tc.goarch)
			continue
		}
		require.NoError(t, err)
		assert.Equal(t, tc.want, got)
	}
}
