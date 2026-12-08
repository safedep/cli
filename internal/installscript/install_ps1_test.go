//go:build windows

package installscript

import (
	"archive/zip"
	"bytes"
	"context"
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

type psInstall struct {
	// env is added to the environment of PowerShell, after the base URL of the fake server.
	env []string
	// script replaces install.ps1.
	script []byte
	// tmpDir and record replace the folders of one run, so a test can run the script many times.
	tmpDir, record string
}

type psResult struct {
	code int
	// output holds stdout and stderr of PowerShell.
	output string
	// stub is the run of safedep.exe from the archive, or nil when it did not run.
	stub *stubRun
	// tmpDir is TMP and TEMP of PowerShell.
	tmpDir string
}

// runInstallPs1 serves the script and runs `irm <url> | iex` in Windows PowerShell 5.1, as a user
// runs `irm https://pkg.safedep.io/cli.ps1 | iex`.
func runInstallPs1(t *testing.T, pkg *fakePkg, in psInstall) psResult {
	t.Helper()
	powershell, err := exec.LookPath("powershell.exe")
	require.NoError(t, err)

	script := in.script
	if script == nil {
		script = repoFile(t, "install.ps1")
	}
	pkg.put(scriptPath, script)
	tmpDir := in.tmpDir
	if tmpDir == "" {
		tmpDir = t.TempDir()
	}
	record := in.record
	if record == "" {
		record = filepath.Join(t.TempDir(), "stub.json")
	}

	var env []string
	for _, kv := range os.Environ() {
		key := strings.ToUpper(strings.SplitN(kv, "=", 2)[0])
		switch key {
		case "PROCESSOR_ARCHITEW6432":
			// A test sets the architecture itself.
		case "PSMODULEPATH":
			// A CI step that runs in PowerShell 7 puts its own module folders first. Windows
			// PowerShell 5.1 then autoloads no Get-FileHash. A user console builds its own path.
		default:
			env = append(env, kv)
		}
	}
	env = append(env,
		"TMP="+tmpDir,
		"TEMP="+tmpDir,
		stubRecordEnv+"="+record,
		"SAFEDEP_INSTALL_BASE_URL="+pkg.URL(),
	)
	env = append(env, in.env...)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	//nolint:gosec // G204: powershell.exe comes from the PATH of the test, and the URL is the fake server.
	cmd := exec.CommandContext(ctx, powershell, "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass",
		"-Command", "irm '"+pkg.URL()+scriptPath+"' | iex")
	cmd.Env = env
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output

	code := 0
	err = cmd.Run()
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		code = exitErr.ExitCode()
	} else {
		require.NoError(t, err)
	}
	return psResult{code: code, output: output.String(), stub: readStubRun(t, record), tmpDir: tmpDir}
}

var cliZipOnce = sync.OnceValues(func() ([]byte, error) {
	bin, err := stubBinary()
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	// goreleaser puts the binary, the license and the readme at the top of the archive.
	for _, f := range []struct {
		name string
		data []byte
	}{
		{"LICENSE", []byte("license\n")},
		{"README.md", []byte("readme\n")},
		{"safedep.exe", bin},
	} {
		w, err := zw.Create(f.name)
		if err != nil {
			return nil, err
		}
		if _, err := w.Write(f.data); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
})

// cliZip returns a CLI archive whose safedep.exe is the stub.
func cliZip(t *testing.T) []byte {
	t.Helper()
	data, err := cliZipOnce()
	require.NoError(t, err)
	return data
}

const windowsArchive = "/safedep/0.13.0/cli_Windows_x86_64.zip"

// publishWindowsCLI serves cli.txt with a line for each platform, and the archive of Windows.
// The windows/amd64 line sorts last, so a reader that takes the first line gets another archive.
func publishWindowsCLI(t *testing.T, pkg *fakePkg, archive []byte) {
	t.Helper()
	pkg.put(cliIndexPath, cliIndex(cliLines(pkg.URL(), archive)))
	pkg.put(windowsArchive, archive)
}

// The paved path of the CLI on Windows: the script takes the windows/amd64 line of cli.txt, checks
// the archive and hands over to `safedep tool install safedep`. Windows on Arm and a 32-bit
// PowerShell on 64-bit Windows take the x64 archive too.
func TestInstallPs1RunsToolInstallFromTheWindowsArchive(t *testing.T) {
	tests := []struct {
		name string
		env  []string
	}{
		{name: "x64", env: []string{"PROCESSOR_ARCHITECTURE=AMD64"}},
		{name: "arm64 through x64 emulation", env: []string{"PROCESSOR_ARCHITECTURE=ARM64"}},
		{name: "32-bit PowerShell on x64", env: []string{"PROCESSOR_ARCHITECTURE=x86", "PROCESSOR_ARCHITEW6432=AMD64"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pkg := newFakePkg(t)
			publishWindowsCLI(t, pkg, cliZip(t))

			res := runInstallPs1(t, pkg, psInstall{env: tt.env})

			require.Equal(t, 0, res.code, res.output)
			require.NotNil(t, res.stub, "the script did not run safedep.exe: %s", res.output)
			assert.Equal(t, []string{"tool", "install", "safedep"}, res.stub.Args)
			assertRanFrom(t, res.stub, res.tmpDir)
			assert.Equal(t, []string{cliIndexPath, windowsArchive}, pkg.requested())
			assertEmptyDir(t, res.tmpDir)
		})
	}
}

// An archive that does not match the digest of cli.txt must never run.
func TestInstallPs1RunsNothingWhenTheArchiveDigestDiffers(t *testing.T) {
	pkg := newFakePkg(t)
	archive := cliZip(t)
	other := sha256Hex([]byte("another archive"))
	pkg.put(cliIndexPath, cliIndex(withLine(cliLines(pkg.URL(), archive), "windows/amd64", func(l *cliLine) { l.sha256 = other })))
	pkg.put(windowsArchive, archive)

	res := runInstallPs1(t, pkg, psInstall{})

	assert.NotEqual(t, 0, res.code)
	assert.Contains(t, res.output, "safedep-install: error: SHA-256 mismatch")
	assert.Equal(t, []string{cliIndexPath, windowsArchive}, pkg.requested())
	assert.Nil(t, res.stub, "safedep.exe ran from an archive that failed the digest check")
	assertEmptyDir(t, res.tmpDir)
}

// Windows on x86 has no CLI build. The script stops before any download.
func TestInstallPs1RunsNothingOnAnUnsupportedArchitecture(t *testing.T) {
	pkg := newFakePkg(t)
	publishWindowsCLI(t, pkg, cliZip(t))

	res := runInstallPs1(t, pkg, psInstall{env: []string{"PROCESSOR_ARCHITECTURE=x86"}})

	assert.NotEqual(t, 0, res.code)
	assert.Contains(t, res.output, "safedep-install: error: unsupported architecture: x86")
	assert.Empty(t, pkg.requested())
	assert.Nil(t, res.stub)
}

// A missing file, or a cli.txt that does not give one clear line for windows/amd64, stops the
// install with an error that names the cause, before a download that the script cannot check.
func TestInstallPs1RunsNothingWhenCliTxtOrTheArchiveIsMissingOrUnclear(t *testing.T) {
	tests := []struct {
		name    string
		lines   func(baseURL string, archive []byte) []cliLine
		want    string
		fetched []string
	}{
		{
			name:    "no cli.txt",
			want:    "safedep-install: error: cannot download",
			fetched: []string{cliIndexPath},
		},
		{
			name:    "no archive",
			lines:   cliLines,
			want:    "safedep-install: error: cannot download",
			fetched: []string{cliIndexPath, windowsArchive},
		},
		{
			name: "no line for the platform",
			lines: func(baseURL string, archive []byte) []cliLine {
				var out []cliLine
				for _, l := range cliLines(baseURL, archive) {
					if l.platform != "windows/amd64" {
						out = append(out, l)
					}
				}
				return out
			},
			want:    "safedep-install: error: cli.txt has no line for windows/amd64",
			fetched: []string{cliIndexPath},
		},
		{
			// The script cannot tell which line the release means, so it takes neither.
			name: "two lines for the platform",
			lines: func(baseURL string, archive []byte) []cliLine {
				lines := cliLines(baseURL, archive)
				return append(lines, cliLine{"windows/amd64", sha256Hex(archive), baseURL + "/safedep/0.12.0/cli_Windows_x86_64.zip"})
			},
			want:    "safedep-install: error: cli.txt has more than one line for windows/amd64",
			fetched: []string{cliIndexPath},
		},
		{
			name: "a digest field in capitals",
			lines: func(baseURL string, archive []byte) []cliLine {
				return withLine(cliLines(baseURL, archive), "windows/amd64", func(l *cliLine) { l.sha256 = strings.ToUpper(l.sha256) })
			},
			want:    "safedep-install: error: cli.txt names a SHA-256 that is not valid",
			fetched: []string{cliIndexPath},
		},
		{
			name: "a line with a fourth field",
			lines: func(baseURL string, archive []byte) []cliLine {
				return withLine(cliLines(baseURL, archive), "windows/amd64", func(l *cliLine) { l.url += " extra" })
			},
			want:    "safedep-install: error: the line for windows/amd64 in cli.txt does not have three fields",
			fetched: []string{cliIndexPath},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pkg := newFakePkg(t)
			if tt.lines != nil {
				pkg.put(cliIndexPath, cliIndex(tt.lines(pkg.URL(), cliZip(t))))
			}

			res := runInstallPs1(t, pkg, psInstall{})

			assert.NotEqual(t, 0, res.code)
			assert.Contains(t, res.output, tt.want)
			assert.Equal(t, tt.fetched, pkg.requested())
			assert.Nil(t, res.stub)
			assertEmptyDir(t, res.tmpDir)
		})
	}
}

// The script downloads only from the base URL.
func TestInstallPs1RefusesAnArchiveOutsideTheBaseURL(t *testing.T) {
	pkg := newFakePkg(t)
	other := newFakePkg(t)
	archive := cliZip(t)
	pkg.put(cliIndexPath, cliIndex(cliLines(other.URL(), archive)))
	other.put(windowsArchive, archive)

	res := runInstallPs1(t, pkg, psInstall{})

	assert.NotEqual(t, 0, res.code)
	assert.Contains(t, res.output, "safedep-install: error: cli.txt names a CLI archive")
	assert.Empty(t, other.requested())
	assert.Nil(t, res.stub)
}

// pkg.safedep.io serves each file directly. A redirect means that something is wrong, and
// following it would send a request to another host before the digest check. So the script stops
// at a redirect for cli.txt or for the archive.
func TestInstallPs1StopsAtARedirect(t *testing.T) {
	for name, path := range map[string]string{"cli.txt": cliIndexPath, "archive": windowsArchive} {
		t.Run(name, func(t *testing.T) {
			pkg := newFakePkg(t)
			other := newFakePkg(t)
			archive := cliZip(t)
			publishWindowsCLI(t, pkg, archive)
			// The other host serves the same files, so a script that follows the redirect installs
			// the CLI.
			publishWindowsCLI(t, other, archive)
			other.put(cliIndexPath, cliIndex(cliLines(pkg.URL(), archive)))
			pkg.redirect(path, other.URL()+path)

			res := runInstallPs1(t, pkg, psInstall{})

			assert.NotEqual(t, 0, res.code)
			assert.Contains(t, res.output, "safedep-install: error: the server sent a redirect for")
			assert.Empty(t, other.requested())
			assert.Nil(t, res.stub)
			assertEmptyDir(t, res.tmpDir)
		})
	}
}

// SAFEDEP_INSTALL_BASE_URL exists for tests. It must not let a plain http URL reach a host other
// than the loopback address.
func TestInstallPs1RefusesABaseURLThatLeavesHTTPSOrLoopback(t *testing.T) {
	pkg := newFakePkg(t)
	publishWindowsCLI(t, pkg, cliZip(t))
	port := strings.TrimPrefix(pkg.URL(), "http://127.0.0.1:")

	for _, base := range []string{
		"http://127.0.0.1:1@127.0.0.1:" + port,
		"http://127.0.0.1",
		"http://pkg.safedep.io",
	} {
		t.Run(base, func(t *testing.T) {
			res := runInstallPs1(t, pkg, psInstall{env: []string{"SAFEDEP_INSTALL_BASE_URL=" + base}})

			assert.NotEqual(t, 0, res.code)
			assert.Contains(t, res.output, "safedep-install: error: SAFEDEP_INSTALL_BASE_URL must be https")
			assert.Empty(t, pkg.requested())
			assert.Nil(t, res.stub)
		})
	}
}

// A failed `safedep tool install safedep` must fail the install.
func TestInstallPs1FailsWhenTheCLIFails(t *testing.T) {
	pkg := newFakePkg(t)
	publishWindowsCLI(t, pkg, cliZip(t))

	res := runInstallPs1(t, pkg, psInstall{env: []string{stubExitEnv + "=7"}})

	assert.NotEqual(t, 0, res.code)
	assert.Contains(t, res.output, "safedep-install: error: safedep tool install safedep exited with 7")
	require.NotNil(t, res.stub)
	assertEmptyDir(t, res.tmpDir)
}

// iex parses the whole text before it runs it. A download that stops early must run nothing.
func TestInstallPs1RunsNothingWhenTheDownloadStopsEarly(t *testing.T) {
	pkg := newFakePkg(t)
	publishWindowsCLI(t, pkg, cliZip(t))
	script := repoFile(t, "install.ps1")
	tmpDir := t.TempDir()
	record := filepath.Join(t.TempDir(), "stub.json")

	var cuts []int
	for i, b := range script[:len(script)-1] {
		if b == '\n' {
			cuts = append(cuts, i+1)
		}
	}
	require.Greater(t, len(cuts), 20)
	// PowerShell starts slowly, so the test takes every tenth line and the line before the last.
	var sample []int
	for i := 0; i < len(cuts); i += 10 {
		sample = append(sample, cuts[i])
	}
	sample = append(sample, cuts[len(cuts)-1])

	for _, cut := range sample {
		res := runInstallPs1(t, pkg, psInstall{script: script[:cut], tmpDir: tmpDir, record: record})
		require.Empty(t, pkg.requested(), "the script made a request when cut after byte %d: %s", cut, res.output)
		require.Nil(t, res.stub, "safedep.exe ran when the script was cut after byte %d", cut)
	}
	assertEmptyDir(t, tmpDir)
}
