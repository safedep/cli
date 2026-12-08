//go:build !windows

package installscript

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// baseTools are the tools that install.sh needs besides a downloader and a hasher. The script runs
// with a PATH that holds only these tools and the ones that a test names, so a new dependency of
// the script fails the tests.
var baseTools = []string{"awk", "tar", "gzip", "mktemp", "mkdir", "rm"}

type shInstall struct {
	// tools are host tools to link into the PATH of the script, besides baseTools.
	tools []string
	// uname is the output of `uname -s` and `uname -m`. Empty links the uname of the host.
	uname []string
	// env is added to the environment of the script, after the base URL of the fake server.
	env []string
	// script replaces install.sh.
	script []byte
	// tmpDir and record replace the folders of one run, so a test can run the script many times.
	tmpDir, record string
}

type shResult struct {
	code   int
	stderr string
	// stub is the run of the safedep binary from the archive, or nil when it did not run.
	stub *stubRun
	// tmpDir is TMPDIR of the script.
	tmpDir string
}

// runInstallSh pipes the script into sh, as `curl -fsSL https://pkg.safedep.io/cli | sh` does.
func runInstallSh(t *testing.T, pkg *fakePkg, in shInstall) shResult {
	t.Helper()
	sh, err := exec.LookPath("sh")
	require.NoError(t, err)

	tools := append(append([]string{}, baseTools...), in.tools...)
	var fakeUname string
	if len(in.uname) == 0 {
		tools = append(tools, "uname")
	} else {
		require.Len(t, in.uname, 2)
		fakeUname = "#!/bin/sh\ncase \"$1\" in\n-s) echo '" + in.uname[0] + "' ;;\n-m) echo '" + in.uname[1] + "' ;;\n*) exit 1 ;;\nesac\n"
	}
	dirs := toolDirs(t, tools)
	if fakeUname != "" {
		//nolint:gosec // G306: the fake uname runs as a program, so it needs the execute bit.
		require.NoError(t, os.WriteFile(filepath.Join(dirs[0], "uname"), []byte(fakeUname), 0o755))
	}

	script := in.script
	if script == nil {
		script = repoFile(t, "install.sh")
	}
	tmpDir := in.tmpDir
	if tmpDir == "" {
		tmpDir = t.TempDir()
	}
	record := in.record
	if record == "" {
		record = filepath.Join(t.TempDir(), "stub.json")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, sh) //nolint:gosec // G204: sh comes from the PATH of the test.
	cmd.Stdin = bytes.NewReader(script)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	cmd.Env = append([]string{
		"PATH=" + strings.Join(dirs, string(os.PathListSeparator)),
		"HOME=" + t.TempDir(),
		"TMPDIR=" + tmpDir,
		stubRecordEnv + "=" + record,
		"SAFEDEP_INSTALL_BASE_URL=" + pkg.URL(),
	}, in.env...)

	code := 0
	err = cmd.Run()
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		code = exitErr.ExitCode()
	} else {
		require.NoError(t, err)
	}
	return shResult{code: code, stderr: stderr.String(), stub: readStubRun(t, record), tmpDir: tmpDir}
}

// toolDirs links each named tool of the host PATH into folders for the PATH of the script. The
// folders keep the host order of each name: a host tool can be a wrapper that runs the next tool of
// the same name on PATH. CI has each tool that the tests name. A developer machine can miss one,
// such as wget on macOS.
func toolDirs(t *testing.T, names []string) []string {
	t.Helper()
	dirs := []string{t.TempDir()}
	for _, name := range names {
		var found []string
		for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
			path := filepath.Join(dir, name)
			//nolint:gosec // G703: the path is a folder of the PATH of the test and a tool name of the test.
			if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
				found = append(found, path)
			}
		}
		if len(found) == 0 && os.Getenv("CI") == "" {
			t.Skipf("%s is not on PATH: install it to run this test", name)
		}
		require.NotEmpty(t, found, "%s is not on PATH", name)
		for i, path := range found {
			if i == len(dirs) {
				dirs = append(dirs, t.TempDir())
			}
			require.NoError(t, os.Symlink(path, filepath.Join(dirs[i], name)))
		}
	}
	return dirs
}

// errorLine returns the last line of stderr, where install.sh writes its error.
func errorLine(stderr string) string {
	lines := strings.Split(strings.TrimRight(stderr, "\n"), "\n")
	return lines[len(lines)-1]
}

var cliTarGzOnce = sync.OnceValues(func() ([]byte, error) {
	bin, err := stubBinary()
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	// goreleaser puts the binary, the license and the readme at the top of the archive.
	for _, f := range []struct {
		name string
		mode int64
		data []byte
	}{
		{"LICENSE", 0o644, []byte("license\n")},
		{"README.md", 0o644, []byte("readme\n")},
		{"safedep", 0o755, bin},
	} {
		if err := tw.WriteHeader(&tar.Header{Name: f.name, Mode: f.mode, Size: int64(len(f.data)), Typeflag: tar.TypeReg}); err != nil {
			return nil, err
		}
		if _, err := tw.Write(f.data); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
})

// cliTarGz returns a CLI archive whose safedep binary is the stub.
func cliTarGz(t *testing.T) []byte {
	t.Helper()
	data, err := cliTarGzOnce()
	require.NoError(t, err)
	return data
}

// publishCLI serves a manifest that names the archive for each platform, and the archive under
// each name.
func publishCLI(t *testing.T, pkg *fakePkg, archive []byte) manifest {
	t.Helper()
	m := stableManifest(pkg.URL(), cliArtifacts(pkg.URL(), archive))
	pkg.put(manifestPath, indentedJSON(t, m))
	for _, name := range cliArchiveNames {
		pkg.put("/safedep/"+cliVersion+"/"+name, archive)
	}
	return m
}

// The paved path of the CLI on macOS and Linux: the script picks the archive of the platform from
// the manifest, checks it and hands over to `safedep tool install safedep`. Without it a user gets
// no CLI, or the CLI of another platform.
func TestInstallShRunsToolInstallFromTheArchiveOfThePlatform(t *testing.T) {
	tests := []struct {
		name    string
		uname   []string
		tools   []string
		compact bool
		archive string
	}{
		{
			name:    "linux x86_64 with curl and sha256sum",
			uname:   []string{"Linux", "x86_64"},
			tools:   []string{"curl", "sha256sum"},
			archive: "/safedep/0.13.0/cli_Linux_x86_64.tar.gz",
		},
		{
			name:    "linux aarch64 with wget and shasum",
			uname:   []string{"Linux", "aarch64"},
			tools:   []string{"wget", "shasum"},
			archive: "/safedep/0.13.0/cli_Linux_arm64.tar.gz",
		},
		{
			name:    "macOS arm64 takes the universal archive",
			uname:   []string{"Darwin", "arm64"},
			tools:   []string{"curl", "shasum"},
			archive: "/safedep/0.13.0/cli_Darwin_all.tar.gz",
		},
		{
			name:    "macOS x86_64 takes the universal archive",
			uname:   []string{"Darwin", "x86_64"},
			tools:   []string{"wget", "sha256sum"},
			archive: "/safedep/0.13.0/cli_Darwin_all.tar.gz",
		},
		{
			name:    "a manifest with no indentation",
			uname:   []string{"Linux", "x86_64"},
			tools:   []string{"curl", "sha256sum"},
			compact: true,
			archive: "/safedep/0.13.0/cli_Linux_x86_64.tar.gz",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pkg := newFakePkg(t)
			m := publishCLI(t, pkg, cliTarGz(t))
			if tt.compact {
				data, err := json.Marshal(m)
				require.NoError(t, err)
				pkg.put(manifestPath, data)
			}

			res := runInstallSh(t, pkg, shInstall{uname: tt.uname, tools: tt.tools})

			require.Equal(t, 0, res.code, res.stderr)
			require.NotNil(t, res.stub, "the script did not run safedep")
			assert.Equal(t, []string{"tool", "install", "safedep"}, res.stub.Args)
			assertRanFrom(t, res.stub, res.tmpDir)
			assert.Equal(t, []string{manifestPath, tt.archive}, pkg.requested())
			assertEmptyDir(t, res.tmpDir)
		})
	}
}

// The digest in the manifest is the one check before the CLI runs. An archive that does not match
// it must never run, whoever changed it on the way.
func TestInstallShRunsNothingWhenTheArchiveDigestDiffers(t *testing.T) {
	pkg := newFakePkg(t)
	archive := cliTarGz(t)
	cli := cliArtifacts(pkg.URL(), archive)
	a := cli["linux/amd64"]
	a.SHA256 = sha256Hex([]byte("another archive"))
	cli["linux/amd64"] = a
	pkg.put(manifestPath, indentedJSON(t, stableManifest(pkg.URL(), cli)))
	pkg.put("/safedep/0.13.0/cli_Linux_x86_64.tar.gz", archive)

	res := runInstallSh(t, pkg, shInstall{uname: []string{"Linux", "x86_64"}, tools: []string{"curl", "sha256sum"}})

	assert.Equal(t, 1, res.code)
	assert.Equal(t, "safedep-install: error: SHA-256 mismatch for "+pkg.URL()+"/safedep/0.13.0/cli_Linux_x86_64.tar.gz: "+
		"the manifest gives "+a.SHA256+", the download has "+sha256Hex(archive), errorLine(res.stderr))
	assert.Nil(t, res.stub, "safedep ran from an archive that failed the digest check")
	assertEmptyDir(t, res.tmpDir)
}

// A platform with no CLI build must stop before any download, with an error that says why. On a
// Windows shell the error names the PowerShell command.
func TestInstallShRunsNothingOnAnUnsupportedPlatform(t *testing.T) {
	tests := []struct {
		name  string
		uname []string
		want  string
	}{
		{
			name:  "linux riscv64",
			uname: []string{"Linux", "riscv64"},
			want:  "safedep-install: error: unsupported architecture: Linux riscv64. The SafeDep CLI runs on x86_64 and arm64",
		},
		{
			name:  "linux i686",
			uname: []string{"Linux", "i686"},
			want:  "safedep-install: error: unsupported architecture: Linux i686. The SafeDep CLI runs on x86_64 and arm64",
		},
		{
			name:  "freebsd",
			uname: []string{"FreeBSD", "amd64"},
			want:  "safedep-install: error: unsupported OS: FreeBSD. The SafeDep CLI runs on macOS, Linux and Windows",
		},
		{
			name:  "git bash on windows",
			uname: []string{"MINGW64_NT-10.0-19045", "x86_64"},
			want:  "safedep-install: error: unsupported OS: MINGW64_NT-10.0-19045. On Windows, run in PowerShell: irm https://pkg.safedep.io/cli.ps1 | iex",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pkg := newFakePkg(t)
			publishCLI(t, pkg, cliTarGz(t))

			res := runInstallSh(t, pkg, shInstall{uname: tt.uname, tools: []string{"curl", "sha256sum"}})

			assert.Equal(t, 1, res.code)
			assert.Equal(t, tt.want+"\n", res.stderr)
			assert.Empty(t, pkg.requested())
			assert.Nil(t, res.stub)
		})
	}
}

// A missing file or a manifest that the script cannot read must stop the install with an error
// that names the cause, and leave no temporary files.
func TestInstallShRunsNothingWhenTheManifestOrTheArchiveIsMissing(t *testing.T) {
	tests := []struct {
		name  string
		setup func(t *testing.T, pkg *fakePkg)
		want  func(baseURL string) string
	}{
		{
			name:  "no manifest",
			setup: func(*testing.T, *fakePkg) {},
			want: func(baseURL string) string {
				return "safedep-install: error: cannot download " + baseURL + "/manifest/stable/manifest.json"
			},
		},
		{
			name: "no archive",
			setup: func(t *testing.T, pkg *fakePkg) {
				pkg.put(manifestPath, indentedJSON(t, stableManifest(pkg.URL(), cliArtifacts(pkg.URL(), cliTarGz(t)))))
			},
			want: func(baseURL string) string {
				return "safedep-install: error: cannot download " + baseURL + "/safedep/0.13.0/cli_Linux_x86_64.tar.gz"
			},
		},
		{
			name: "no archive for the platform",
			setup: func(t *testing.T, pkg *fakePkg) {
				cli := cliArtifacts(pkg.URL(), cliTarGz(t))
				delete(cli, "linux/amd64")
				pkg.put(manifestPath, indentedJSON(t, stableManifest(pkg.URL(), cli)))
			},
			want: func(string) string {
				return "safedep-install: error: the manifest has no tools.safedep.artifacts.linux/amd64.url"
			},
		},
		{
			name: "a manifest that stops early",
			setup: func(t *testing.T, pkg *fakePkg) {
				data := indentedJSON(t, stableManifest(pkg.URL(), cliArtifacts(pkg.URL(), cliTarGz(t))))
				pkg.put(manifestPath, data[:len(data)-3])
			},
			want: func(string) string {
				return "safedep-install: error: the manifest is not valid JSON, or does not give one plain value for tools.safedep.version"
			},
		},
		{
			// encoding/json keeps the last of two equal keys, and another reader can keep the first.
			// The script refuses to choose.
			name: "a manifest that names the archive twice",
			setup: func(t *testing.T, pkg *fakePkg) {
				cli := cliArtifacts(pkg.URL(), cliTarGz(t))
				data := indentedJSON(t, stableManifest(pkg.URL(), cli))
				url := `"url": "` + cli["linux/amd64"].URL + `"`
				require.Equal(t, 1, bytes.Count(data, []byte(url)))
				pkg.put(manifestPath, bytes.Replace(data, []byte(url), []byte(`"url": "`+pkg.URL()+`/other.tar.gz", `+url), 1))
			},
			want: func(string) string {
				return "safedep-install: error: the manifest is not valid JSON, or does not give one plain value for tools.safedep.artifacts.linux/amd64.url"
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pkg := newFakePkg(t)
			tt.setup(t, pkg)

			res := runInstallSh(t, pkg, shInstall{uname: []string{"Linux", "x86_64"}, tools: []string{"curl", "sha256sum"}})

			assert.Equal(t, 1, res.code)
			assert.Equal(t, tt.want(pkg.URL()), errorLine(res.stderr))
			assert.Nil(t, res.stub)
			assertEmptyDir(t, res.tmpDir)
		})
	}
}

// The script downloads only from the base URL. A manifest that names another host for the
// archive fails before any download from that host.
func TestInstallShRefusesAnArchiveOutsideTheBaseURL(t *testing.T) {
	pkg := newFakePkg(t)
	other := newFakePkg(t)
	archive := cliTarGz(t)
	pkg.put(manifestPath, indentedJSON(t, stableManifest(pkg.URL(), cliArtifacts(other.URL(), archive))))
	other.put("/safedep/0.13.0/cli_Linux_x86_64.tar.gz", archive)

	res := runInstallSh(t, pkg, shInstall{uname: []string{"Linux", "x86_64"}, tools: []string{"curl", "sha256sum"}})

	assert.Equal(t, 1, res.code)
	assert.Equal(t, "safedep-install: error: the manifest names a CLI archive that is not a .tar.gz under "+pkg.URL()+": "+
		other.URL()+"/safedep/0.13.0/cli_Linux_x86_64.tar.gz", errorLine(res.stderr))
	assert.Empty(t, other.requested())
	assert.Nil(t, res.stub)
}

// SAFEDEP_INSTALL_BASE_URL exists for tests. It must not let a plain http URL reach a host other
// than the loopback address, such as through user info before the host.
func TestInstallShRefusesABaseURLThatLeavesHTTPSOrLoopback(t *testing.T) {
	pkg := newFakePkg(t)
	publishCLI(t, pkg, cliTarGz(t))
	port := strings.TrimPrefix(pkg.URL(), "http://127.0.0.1:")

	for _, base := range []string{
		"http://127.0.0.1:1@127.0.0.1:" + port,
		"http://localhost:1@127.0.0.1:" + port,
		"http://127.0.0.1",
		"http://pkg.safedep.io",
		"ftp://127.0.0.1:" + port,
	} {
		t.Run(base, func(t *testing.T) {
			res := runInstallSh(t, pkg, shInstall{
				uname: []string{"Linux", "x86_64"},
				tools: []string{"curl", "sha256sum"},
				env:   []string{"SAFEDEP_INSTALL_BASE_URL=" + base},
			})

			assert.Equal(t, 1, res.code)
			assert.Equal(t, "safedep-install: error: SAFEDEP_INSTALL_BASE_URL must be https, or http to 127.0.0.1 or localhost with a port: "+base+"\n", res.stderr)
			assert.Empty(t, pkg.requested())
			assert.Nil(t, res.stub)
		})
	}
}

// `curl ... | sh` in a CI job must fail the job when the CLI fails to install itself.
func TestInstallShExitsWithTheCodeOfTheCLI(t *testing.T) {
	pkg := newFakePkg(t)
	publishCLI(t, pkg, cliTarGz(t))

	res := runInstallSh(t, pkg, shInstall{
		uname: []string{"Linux", "x86_64"},
		tools: []string{"curl", "sha256sum"},
		env:   []string{stubExitEnv + "=7"},
	})

	assert.Equal(t, 7, res.code)
	assert.Equal(t, "safedep-install: error: safedep tool install safedep exited with 7", errorLine(res.stderr))
	require.NotNil(t, res.stub)
	assertEmptyDir(t, res.tmpDir)
}

// sh runs a piped script line by line as it arrives. A download that stops at any line must run
// nothing: no request and no safedep.
func TestInstallShRunsNothingWhenTheDownloadStopsEarly(t *testing.T) {
	pkg := newFakePkg(t)
	publishCLI(t, pkg, cliTarGz(t))
	script := repoFile(t, "install.sh")
	tmpDir := t.TempDir()
	record := filepath.Join(t.TempDir(), "stub.json")

	cuts := 0
	for i, b := range script[:len(script)-1] {
		if b != '\n' {
			continue
		}
		cuts++
		runInstallSh(t, pkg, shInstall{
			uname:  []string{"Linux", "x86_64"},
			tools:  []string{"curl", "sha256sum"},
			script: script[:i+1],
			tmpDir: tmpDir,
			record: record,
		})
		require.Empty(t, pkg.requested(), "the script made a request when cut after byte %d", i)
		require.Nil(t, readStubRun(t, record), "safedep ran when the script was cut after byte %d", i)
	}
	assert.Greater(t, cuts, 100)
	assertEmptyDir(t, tmpDir)
}
