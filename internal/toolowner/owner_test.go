package toolowner

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/safedep/dry/usefulerror"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/safedep/cli/internal/toolcache"
)

// machine is a fake file system root with a home folder.
type machine struct {
	root string
	home string
}

func newMachine(t *testing.T) machine {
	t.Helper()
	root := t.TempDir()
	m := machine{root: root, home: filepath.Join(root, "home", "dev")}
	require.NoError(t, os.MkdirAll(m.home, 0o700))
	return m
}

func (m machine) path(rel string) string {
	return filepath.Join(m.root, filepath.FromSlash(rel))
}

// file writes an executable file below the root and returns its path.
func (m machine) file(t *testing.T, rel, content string) string {
	t.Helper()
	p := m.path(rel)
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o700))
	require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
	require.NoError(t, os.Chmod(p, 0o700)) //nolint:gosec // a tool on PATH must be executable
	return p
}

// link writes a symbolic link below the root and returns its path.
func (m machine) link(t *testing.T, rel, target string) string {
	t.Helper()
	p := m.path(rel)
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o700))
	require.NoError(t, os.Symlink(target, p))
	return p
}

func TestFindNamesTheOwnerOfEachCopyOnPath(t *testing.T) {
	// The refusal names the owner and the commands that remove the copy. A
	// wrong command leaves the old pmg in place, and its shims keep naming
	// it.
	tests := []struct {
		name  string
		goos  string
		setup func(t *testing.T, m machine) (pathDirs []string, want []Copy)
	}{
		{
			name: "Homebrew cask",
			goos: "darwin",
			setup: func(t *testing.T, m machine) ([]string, []Copy) {
				m.file(t, "opt/homebrew/Caskroom/pmg/0.30.1/pmg", "pmg")
				bin := m.link(t, "opt/homebrew/bin/pmg", "../Caskroom/pmg/0.30.1/pmg")
				return []string{m.path("opt/homebrew/bin")}, []Copy{{
					Tool: "pmg", Path: bin, Owner: OwnerExternal, Channel: ChannelHomebrew, Package: "pmg",
					Steps: []string{"'" + bin + "' setup remove", "brew uninstall --cask pmg"},
				}}
			},
		},
		{
			name: "Homebrew formula of vet v1",
			goos: "linux",
			setup: func(t *testing.T, m machine) ([]string, []Copy) {
				m.file(t, "home/linuxbrew/.linuxbrew/Cellar/vet/1.12.0/bin/vet", "vet")
				bin := m.link(t, "home/linuxbrew/.linuxbrew/bin/vet", "../Cellar/vet/1.12.0/bin/vet")
				return []string{m.path("home/linuxbrew/.linuxbrew/bin")}, []Copy{{
					Tool: "vet", Path: bin, Owner: OwnerExternal, Channel: ChannelHomebrew, Package: "vet",
					Steps: []string{"brew uninstall vet"},
				}}
			},
		},
		{
			name: "global npm install",
			goos: "linux",
			setup: func(t *testing.T, m machine) ([]string, []Copy) {
				m.file(t, "home/dev/.nvm/versions/node/v22.1.0/lib/node_modules/@safedep/pmg/bin/pmg.js", "#!/usr/bin/env node")
				bin := m.link(t, "home/dev/.nvm/versions/node/v22.1.0/bin/pmg", "../lib/node_modules/@safedep/pmg/bin/pmg.js")
				prefix := m.path("home/dev/.nvm/versions/node/v22.1.0")
				return []string{filepath.Dir(bin)}, []Copy{{
					Tool: "pmg", Path: bin, Owner: OwnerExternal, Channel: ChannelNPM, Package: "@safedep/pmg",
					Steps: []string{
						"'" + bin + "' setup remove",
						"npm uninstall -g --prefix '" + prefix + "' @safedep/pmg",
					},
				}}
			},
		},
		{
			name: "global npm install on Windows",
			goos: "windows",
			setup: func(t *testing.T, m machine) ([]string, []Copy) {
				m.file(t, "AppData/Roaming/npm/node_modules/@safedep/vet/bin/vet.js", "")
				bin := m.file(t, "AppData/Roaming/npm/vet.cmd",
					"@ECHO off\r\n\"%dp0%\\node_modules\\@safedep\\vet\\bin\\vet.js\" %*\r\n")
				return []string{filepath.Dir(bin)}, []Copy{{
					Tool: "vet", Path: bin, Owner: OwnerExternal, Channel: ChannelNPM, Package: "@safedep/vet",
					Steps: []string{"npm uninstall -g --prefix '" + filepath.Dir(bin) + "' @safedep/vet"},
				}}
			},
		},
		{
			name: "global pnpm install",
			goos: "linux",
			setup: func(t *testing.T, m machine) ([]string, []Copy) {
				bin := m.file(t, "home/dev/.local/share/pnpm/pmg", "#!/bin/sh\n"+
					`exec node "$basedir/global/5/.pnpm/@safedep+pmg@0.30.1/node_modules/@safedep/pmg/bin/pmg.js" "$@"`+"\n")
				return []string{filepath.Dir(bin)}, []Copy{{
					Tool: "pmg", Path: bin, Owner: OwnerExternal, Channel: ChannelPNPM, Package: "@safedep/pmg",
					Steps: []string{"'" + bin + "' setup remove", "pnpm remove -g @safedep/pmg"},
				}}
			},
		},
		{
			name: "GitHub release from the install script",
			goos: "linux",
			setup: func(t *testing.T, m machine) ([]string, []Copy) {
				bin := m.file(t, "home/dev/.local/bin/pmg", "pmg")
				return []string{filepath.Dir(bin)}, []Copy{{
					Tool: "pmg", Path: bin, Owner: OwnerExternal, Channel: ChannelRelease,
					Steps: []string{"'" + bin + "' setup remove", "rm '" + bin + "'"},
				}}
			},
		},
		{
			name: "pmg MSI",
			goos: "windows",
			setup: func(t *testing.T, m machine) ([]string, []Copy) {
				bin := m.file(t, "Program Files/safedep/pmg/pmg.exe", "pmg")
				return []string{filepath.Dir(bin)}, []Copy{{
					Tool: "pmg", Path: bin, Owner: OwnerPackage, Channel: ChannelMSI,
					Steps: []string{
						"& '" + bin + "' setup remove",
						"Uninstall pmg in Settings, Apps, Installed apps. It needs an administrator.",
					},
				}}
			},
		},
		{
			name: "unknown binary in a quoted Windows PATH entry",
			goos: "windows",
			setup: func(t *testing.T, m machine) ([]string, []Copy) {
				// Windows drops the quotes of an entry and reads a ";" in
				// them as part of the folder. PowerShell reads [1] in
				// -Path as a wildcard.
				bin := m.file(t, "Legacy;Tools[1]/vet.exe", "vet")
				return []string{`"` + filepath.Dir(bin) + `"`}, []Copy{{
					Tool: "vet", Path: bin, Owner: OwnerExternal, Channel: ChannelUnknown,
					Steps: []string{"Remove-Item -LiteralPath '" + bin + "'"},
				}}
			},
		},
		{
			name: "unknown binary with a quote in its path",
			goos: "linux",
			setup: func(t *testing.T, m machine) ([]string, []Copy) {
				bin := m.file(t, "opt/dev's tools/vet", "vet")
				return []string{filepath.Dir(bin)}, []Copy{{
					Tool: "vet", Path: bin, Owner: OwnerExternal, Channel: ChannelUnknown,
					Steps: []string{"rm '" + strings.ReplaceAll(bin, "'", `'\''`) + "'"},
				}}
			},
		},
		{
			name: "global npm install inside a Homebrew node",
			goos: "darwin",
			setup: func(t *testing.T, m machine) ([]string, []Copy) {
				m.file(t, "usr/local/Cellar/node/22.1.0/lib/node_modules/@safedep/pmg/bin/pmg.js", "#!/usr/bin/env node")
				bin := m.link(t, "usr/local/Cellar/node/22.1.0/bin/pmg", "../lib/node_modules/@safedep/pmg/bin/pmg.js")
				prefix := m.path("usr/local/Cellar/node/22.1.0")
				return []string{filepath.Dir(bin)}, []Copy{{
					Tool: "pmg", Path: bin, Owner: OwnerExternal, Channel: ChannelNPM, Package: "@safedep/pmg",
					Steps: []string{
						"'" + bin + "' setup remove",
						"npm uninstall -g --prefix '" + prefix + "' @safedep/pmg",
					},
				}}
			},
		},
		{
			name: "a file that is not executable, a relative entry and a repeated folder",
			goos: "linux",
			setup: func(t *testing.T, m machine) ([]string, []Copy) {
				plain := m.path("opt/plain/pmg")
				require.NoError(t, os.MkdirAll(filepath.Dir(plain), 0o700))
				require.NoError(t, os.WriteFile(plain, []byte("pmg"), 0o600))
				m.file(t, "opt/relative/pmg", "pmg")
				t.Chdir(m.root)
				bin := m.file(t, "opt/tools/pmg", "pmg")
				return []string{filepath.Dir(plain), "opt/relative", "", filepath.Dir(bin), filepath.Dir(bin)}, []Copy{{
					Tool: "pmg", Path: bin, Owner: OwnerExternal, Channel: ChannelUnknown,
					Steps: []string{"'" + bin + "' setup remove", "rm '" + bin + "'"},
				}}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := newMachine(t)
			dirs, want := tt.setup(t, m)
			sep := ":"
			if tt.goos == "windows" {
				sep = ";"
			}
			f := Finder{Env: Env{
				PATH:         strings.Join(dirs, sep),
				GOOS:         tt.goos,
				Home:         m.home,
				ProgramFiles: m.path("Program Files"),
			}}

			got, err := f.Find("pmg", "vet")

			require.NoError(t, err)
			assert.Equal(t, want, got)
		})
	}
}

func TestFindTellsACopyOfSafedepFromATamperedOne(t *testing.T) {
	// A copy that the user tool cache installed is safedep's only while the
	// link points at the file of the receipt and its bytes match the
	// receipt. Otherwise the CLI must not treat it as its own, and an
	// install must not replace it.
	const cached = "home/dev/.local/share/safedep/tools/pmg/0.31.0/pmg"
	tests := []struct {
		name   string
		tamper func(t *testing.T, m machine, link string)
	}{
		{
			name: "changed bytes",
			tamper: func(t *testing.T, m machine, _ string) {
				require.NoError(t, os.WriteFile(m.path(cached), []byte("not pmg"), 0o600))
			},
		},
		{
			name: "link to another file in the tool folder",
			tamper: func(t *testing.T, m machine, link string) {
				other := m.file(t, "home/dev/.local/share/safedep/tools/pmg/0.31.0/other", "not pmg")
				require.NoError(t, os.Remove(link))
				require.NoError(t, os.Symlink(other, link))
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := newMachine(t)
			layout := toolcache.Layout{
				Tools: m.path("home/dev/.local/share/safedep/tools"),
				Links: m.path("home/dev/.local/bin"),
				Home:  m.home,
				GOOS:  "linux",
			}
			store := toolcache.New(layout)
			src := m.file(t, "download/pmg", "pmg 0.31.0")
			_, err := store.Install(toolcache.Release{
				Tool: "pmg", Version: "0.31.0",
				Files: []toolcache.File{{Name: "pmg", Source: src, Link: true}},
			})
			require.NoError(t, err)
			f := Finder{Env: Env{PATH: layout.Links, GOOS: "linux", Home: m.home}, Receipts: store}
			link := filepath.Join(layout.Links, "pmg")

			got, err := f.Find("pmg")
			require.NoError(t, err)
			assert.Equal(t, []Copy{{Tool: "pmg", Path: link, Owner: OwnerSafedep, Channel: ChannelSafedep}}, got)
			require.NoError(t, f.Check(nil, "pmg"))

			tt.tamper(t, m, link)
			got, err = f.Find("pmg")
			require.NoError(t, err)
			require.Len(t, got, 1)
			assert.Equal(t, OwnerExternal, got[0].Owner)
			assert.Equal(t, ChannelUnknown, got[0].Channel)
		})
	}
}

func TestFindKnowsTheCopyOfSafedepThroughALinkedLinkFolder(t *testing.T) {
	// Some users make ~/.local/bin a link to ~/bin and put ~/bin on PATH.
	// The receipt names ~/.local/bin/pmg, but PATH reaches the same entry
	// as ~/bin/pmg. The CLI must still see its own copy, or every install
	// stops on its own pmg.
	m := newMachine(t)
	require.NoError(t, os.MkdirAll(m.path("home/dev/bin"), 0o700))
	require.NoError(t, os.MkdirAll(m.path("home/dev/.local"), 0o700))
	require.NoError(t, os.Symlink(m.path("home/dev/bin"), m.path("home/dev/.local/bin")))
	layout := toolcache.Layout{
		Tools: m.path("home/dev/.local/share/safedep/tools"),
		Links: m.path("home/dev/.local/bin"),
		Home:  m.home,
		GOOS:  "linux",
	}
	store := toolcache.New(layout)
	src := m.file(t, "download/pmg", "pmg 0.31.0")
	_, err := store.Install(toolcache.Release{
		Tool: "pmg", Version: "0.31.0",
		Files: []toolcache.File{{Name: "pmg", Source: src, Link: true}},
	})
	require.NoError(t, err)
	f := Finder{Env: Env{PATH: m.path("home/dev/bin"), GOOS: "linux", Home: m.home}, Receipts: store}

	got, err := f.Find("pmg")
	require.NoError(t, err)
	assert.Equal(t, []Copy{{Tool: "pmg", Path: m.path("home/dev/bin/pmg"), Owner: OwnerSafedep, Channel: ChannelSafedep}}, got)
	assert.NoError(t, f.Check(nil, "pmg"))
}

func TestCheckRefusesASecondLinkToTheCopyOfSafedep(t *testing.T) {
	// A person can link ~/bin/pmg to the cached pmg by hand. The receipt
	// does not name that link, so it has another owner, also when the link
	// of the receipt comes first on PATH.
	m := newMachine(t)
	layout := toolcache.Layout{
		Tools: m.path("home/dev/.local/share/safedep/tools"),
		Links: m.path("home/dev/.local/bin"),
		Home:  m.home,
		GOOS:  "linux",
	}
	store := toolcache.New(layout)
	src := m.file(t, "download/pmg", "pmg 0.31.0")
	_, err := store.Install(toolcache.Release{
		Tool: "pmg", Version: "0.31.0",
		Files: []toolcache.File{{Name: "pmg", Source: src, Link: true}},
	})
	require.NoError(t, err)
	second := m.link(t, "home/dev/bin/pmg", filepath.Join(layout.Tools, "pmg", "0.31.0", "pmg"))
	f := Finder{Env: Env{PATH: layout.Links + ":" + filepath.Dir(second), GOOS: "linux", Home: m.home}, Receipts: store}

	got, err := f.Find("pmg")

	require.NoError(t, err)
	require.Len(t, got, 2)
	assert.Equal(t, OwnerSafedep, got[0].Owner)
	assert.Equal(t, second, got[1].Path)
	assert.Equal(t, OwnerExternal, got[1].Owner)
	var refusal *ExistingInstallError
	assert.ErrorAs(t, f.Check(nil, "pmg"), &refusal)
}

func TestCheckRefusesACopyThatTheUserCannotRead(t *testing.T) {
	// A root-owned /usr/local/bin/pmg with mode 0711 runs but does not
	// open for the user. The install must still stop with EXISTING_INSTALL
	// and the remove steps, not with a read error.
	m := newMachine(t)
	pmg := m.file(t, "usr/local/bin/pmg", "pmg")
	openFile = func(name string) (*os.File, error) {
		if name == pmg {
			return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrPermission}
		}
		return os.Open(name)
	}
	t.Cleanup(func() { openFile = os.Open })
	f := Finder{Env: Env{PATH: filepath.Dir(pmg), GOOS: "linux", Home: m.home}}

	err := f.Check(nil, "pmg")

	var refusal *ExistingInstallError
	require.ErrorAs(t, err, &refusal)
	assert.Equal(t, []Copy{{
		Tool: "pmg", Path: pmg, Owner: OwnerExternal, Channel: ChannelUnknown,
		Steps: []string{"'" + pmg + "' setup remove", "rm '" + pmg + "'"},
	}}, refusal.Copies)
}

func TestCheckRefusesACopyOfAnotherOwnerAndNeverRemovesIt(t *testing.T) {
	// In CI the install must stop at once with exit 3 and the code that a
	// script reads. At a terminal the person removes the copy and goes on.
	m := newMachine(t)
	m.file(t, "opt/homebrew/Caskroom/pmg/0.30.1/pmg", "pmg")
	pmg := m.link(t, "opt/homebrew/bin/pmg", "../Caskroom/pmg/0.30.1/pmg")
	vet := m.file(t, "usr/local/bin/vet", "vet")
	f := Finder{Env: Env{PATH: filepath.Dir(pmg) + ":" + filepath.Dir(vet), GOOS: "darwin", Home: m.home}}

	t.Run("no terminal", func(t *testing.T) {
		err := f.Check(nil, "pmg", "vet")

		var refusal *ExistingInstallError
		require.ErrorAs(t, err, &refusal)
		useful, ok := usefulerror.AsUsefulError(err)
		require.True(t, ok)
		assert.Equal(t, "EXISTING_INSTALL", useful.Code())
		assert.Equal(t, 3, refusal.ExitCode())
		assert.Equal(t, "pmg at "+pmg+" is installed by Homebrew. "+
			"vet at "+vet+" is installed by an unknown owner. "+
			"safedep installs no second copy and changed nothing.", useful.HumanError())
		assert.Equal(t, "Run these commands in order, then run the safedep command again:\n"+
			"  1. '"+pmg+"' setup remove\n"+
			"  2. brew uninstall --cask pmg\n"+
			"  3. rm '"+vet+"'\n"+
			"safedep installs vet v2, which replaces the vet at "+vet+".", useful.Help())
		assert.FileExists(t, pmg)
		assert.FileExists(t, vet)
	})

	t.Run("the person says no", func(t *testing.T) {
		asked := 0
		err := f.Check(func(string) (bool, error) {
			asked++
			return false, nil
		}, "pmg")

		var refusal *ExistingInstallError
		require.ErrorAs(t, err, &refusal)
		assert.Equal(t, 1, asked)
		assert.FileExists(t, pmg)
	})

	t.Run("the prompt fails", func(t *testing.T) {
		boom := errors.New("no input")
		err := f.Check(func(string) (bool, error) { return false, boom }, "pmg")
		assert.ErrorIs(t, err, boom)
	})

	t.Run("the person removes the copies and checks again", func(t *testing.T) {
		var questions []string
		err := f.Check(func(q string) (bool, error) {
			questions = append(questions, q)
			require.NoError(t, os.Remove(pmg))
			require.NoError(t, os.Remove(vet))
			return true, nil
		}, "pmg", "vet")

		require.NoError(t, err)
		require.Len(t, questions, 1)
		assert.Contains(t, questions[0], "brew uninstall --cask pmg")
		assert.True(t, strings.HasSuffix(questions[0], "Check again now?"))
	})
}
