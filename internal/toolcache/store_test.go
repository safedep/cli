package toolcache

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/safedep/dry/safefile"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/safedep/cli/internal/toolcache/mocks"
)

// testLayout returns a Layout over a temporary home folder. A "windows"
// layout runs the copy rules of Windows on any OS.
func testLayout(t *testing.T, goos string) Layout {
	t.Helper()
	home := t.TempDir()
	return Layout{
		Tools: filepath.Join(home, ".local", "share", "safedep", "tools"),
		Links: filepath.Join(home, ".local", "bin"),
		Home:  home,
		GOOS:  goos,
		Shell: "zsh",
	}
}

// userPath is the Windows user PATH that the user environment mock keeps in
// memory, with the count of change broadcasts.
type userPath struct {
	path       string
	broadcasts int
}

func testStore(t *testing.T, goos string) (*Store, *userPath) {
	t.Helper()
	state := &userPath{}
	env := mocks.NewUserEnvMock(t)
	env.EXPECT().Path().RunAndReturn(func() (string, error) { return state.path, nil }).Maybe()
	env.EXPECT().SetPath(mock.Anything).RunAndReturn(func(v string) error {
		state.path = v
		return nil
	}).Maybe()
	env.EXPECT().Broadcast().RunAndReturn(func() error {
		state.broadcasts++
		return nil
	}).Maybe()
	return &Store{layout: testLayout(t, goos), env: env}, state
}

// writeSource writes a verified file that a release installs.
func writeSource(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

func pmgRelease(t *testing.T, version, binary string) Release {
	return Release{
		Tool:    "pmg",
		Version: version,
		Files: []File{
			{Name: "pmg", Source: writeSource(t, "pmg", binary), Link: true},
			{Name: "LICENSE", Source: writeSource(t, "LICENSE", "Apache-2.0")},
		},
	}
}

// entry is what a second install must not change for one path.
type entry struct {
	Mode    fs.FileMode
	ModTime time.Time
	Target  string
	Content string
}

// snapshot reads every path below the roots.
func snapshot(t *testing.T, roots ...string) map[string]entry {
	t.Helper()
	out := map[string]entry{}
	for _, root := range roots {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := os.Lstat(path)
			if err != nil {
				return err
			}
			e := entry{Mode: info.Mode(), ModTime: info.ModTime()}
			switch {
			case info.Mode()&fs.ModeSymlink != 0:
				e.Target, err = os.Readlink(path)
			case info.Mode().IsRegular():
				var data []byte
				data, err = os.ReadFile(path) //nolint:gosec // the walk reads a temporary folder of the test
				e.Content = string(data)
			}
			out[path] = e
			return err
		})
		require.NoError(t, err)
	}
	return out
}

func TestInstallTwiceChangesNothingOnDisk(t *testing.T) {
	// The repair of a setup is a second install. It must not rewrite a
	// binary that a shim runs, or touch a receipt that did not change.
	for _, goos := range []string{"linux", "windows"} {
		t.Run(goos, func(t *testing.T) {
			s, _ := testStore(t, goos)
			rel := pmgRelease(t, "1.2.0", "pmg-1.2.0")

			changed, err := s.Install(rel)
			require.NoError(t, err)
			require.True(t, changed)
			before := snapshot(t, s.layout.Tools, s.layout.Links)

			changed, err = s.Install(rel)
			require.NoError(t, err)
			assert.False(t, changed)
			assert.Equal(t, before, snapshot(t, s.layout.Tools, s.layout.Links))
		})
	}
}

func TestInstallWritesTheReceiptAndTheLink(t *testing.T) {
	// The receipt is the only record of what uninstall may remove, and
	// owner detection compares the link with it.
	tests := []struct {
		goos string
		link Action
	}{
		{goos: "linux", link: Action{Kind: ActionLink}},
		{goos: "windows", link: Action{Kind: ActionCopy}},
	}
	for _, tt := range tests {
		t.Run(tt.goos, func(t *testing.T) {
			s, _ := testStore(t, tt.goos)
			_, err := s.Install(pmgRelease(t, "1.2.0", "pmg-1.2.0"))
			require.NoError(t, err)

			verDir := filepath.Join(s.layout.Tools, "pmg", "1.2.0")
			binary := filepath.Join(verDir, "pmg")
			license := filepath.Join(verDir, "LICENSE")
			linkPath := filepath.Join(s.layout.Links, "pmg")
			digest := digestOf(t, binary)
			link := Action{Kind: tt.link.Kind, Path: linkPath, Target: binary}
			if tt.link.Kind == ActionCopy {
				link.SHA256 = digest
			}

			data, err := os.ReadFile(filepath.Join(s.layout.Tools, "pmg", "receipt.json"))
			require.NoError(t, err)
			var r Receipt
			require.NoError(t, json.Unmarshal(data, &r))
			assert.Equal(t, Receipt{
				Format: ReceiptFormat, Tool: "pmg", Version: "1.2.0", Owner: "safedep",
				Actions: []Action{
					{Kind: ActionDir, Path: verDir},
					{Kind: ActionFile, Path: binary, SHA256: digest},
					{Kind: ActionFile, Path: license, SHA256: digestOf(t, license)},
					link,
				},
			}, r)

			got, err := os.ReadFile(linkPath)
			require.NoError(t, err)
			assert.Equal(t, "pmg-1.2.0", string(got))
			assertMode(t, s.layout.Tools, 0o700)
			assertMode(t, filepath.Join(s.layout.Tools, "pmg", "receipt.json"), 0o600)
			assertMode(t, binary, 0o700)
		})
	}
}

func digestOf(t *testing.T, path string) string {
	t.Helper()
	d, err := fileDigest(path)
	require.NoError(t, err)
	return d
}

func assertMode(t *testing.T, path string, want fs.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, want, info.Mode().Perm(), path)
}

func TestUninstallRemovesEveryPathTheReceiptNames(t *testing.T) {
	// A user who removes SafeDep must not keep a binary, a link or a copy
	// that the CLI wrote. A file of the user next to the link stays.
	for _, goos := range []string{"linux", "windows"} {
		t.Run(goos, func(t *testing.T) {
			s, _ := testStore(t, goos)
			_, err := s.Install(pmgRelease(t, "1.2.0", "pmg-1.2.0"))
			require.NoError(t, err)
			require.NoError(t, s.RecordSetup("pmg", []string{"setup", "install"}))
			other := filepath.Join(s.layout.Links, "gh")
			require.NoError(t, os.WriteFile(other, []byte("gh"), 0o600))
			r, err := s.Receipt("pmg")
			require.NoError(t, err)

			var undone [][]string
			res, err := s.Uninstall("pmg", func(a Action) error {
				// The tool binary must still be there to undo its setup.
				assert.FileExists(t, filepath.Join(s.layout.Links, "pmg"))
				undone = append(undone, a.Args)
				return nil
			})
			require.NoError(t, err)

			assert.Equal(t, [][]string{{"setup", "install"}}, undone)
			for _, a := range r.Actions {
				if a.Path != "" {
					assert.NoFileExists(t, a.Path)
					assert.NoDirExists(t, a.Path)
				}
			}
			assert.NoDirExists(t, filepath.Join(s.layout.Tools, "pmg"))
			assert.FileExists(t, other)
			assert.Empty(t, res.Kept)
			assert.Len(t, res.Removed, 4)

			_, err = s.Uninstall("pmg", nil)
			assert.ErrorIs(t, err, ErrNoReceipt)
		})
	}
}

func TestUninstallKeepsALinkPathThatAnotherOwnerReplaced(t *testing.T) {
	// After a person puts their own pmg at the link path, uninstall must
	// not delete it. That holds for a link to another file in the tool
	// folder too: the receipt names the file that the link must reach.
	tests := []struct {
		name    string
		goos    string
		replace func(t *testing.T, s *Store, linkPath string)
	}{
		{
			name: "own file on linux", goos: "linux",
			replace: func(t *testing.T, _ *Store, linkPath string) {
				require.NoError(t, os.WriteFile(linkPath, []byte("their pmg"), 0o600))
			},
		},
		{
			name: "own file on windows", goos: "windows",
			replace: func(t *testing.T, _ *Store, linkPath string) {
				require.NoError(t, os.WriteFile(linkPath, []byte("their pmg"), 0o600))
			},
		},
		{
			name: "link to another file in the tool folder", goos: "linux",
			replace: func(t *testing.T, s *Store, linkPath string) {
				other := filepath.Join(s.layout.toolDir("pmg"), "their-pmg")
				require.NoError(t, os.WriteFile(other, []byte("their pmg"), 0o600))
				require.NoError(t, os.Symlink(other, linkPath))
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, _ := testStore(t, tt.goos)
			_, err := s.Install(pmgRelease(t, "1.2.0", "pmg-1.2.0"))
			require.NoError(t, err)
			linkPath := filepath.Join(s.layout.Links, "pmg")
			require.NoError(t, os.Remove(linkPath))
			tt.replace(t, s, linkPath)

			res, err := s.Uninstall("pmg", nil)
			require.NoError(t, err)

			assert.Contains(t, res.Kept, linkPath)
			got, err := os.ReadFile(linkPath)
			require.NoError(t, err)
			assert.Equal(t, "their pmg", string(got))
		})
	}
}

func TestUninstallKeepsTheReceiptWhenASetupUndoFails(t *testing.T) {
	// When pmg setup remove fails, the binary and the receipt must stay, so
	// the next uninstall can run it again.
	s, _ := testStore(t, "linux")
	_, err := s.Install(pmgRelease(t, "1.2.0", "pmg-1.2.0"))
	require.NoError(t, err)
	require.NoError(t, s.RecordSetup("pmg", []string{"setup", "install"}))
	before, err := s.Receipt("pmg")
	require.NoError(t, err)

	_, err = s.Uninstall("pmg", func(Action) error { return os.ErrPermission })
	require.ErrorIs(t, err, os.ErrPermission)

	after, err := s.Receipt("pmg")
	require.NoError(t, err)
	assert.Equal(t, before, after)
	assert.FileExists(t, filepath.Join(s.layout.Links, "pmg"))

	_, err = s.Uninstall("pmg", func(Action) error { return nil })
	require.NoError(t, err)
	assert.NoFileExists(t, filepath.Join(s.layout.Links, "pmg"))
}

func TestInstallOfANewVersionRemovesTheEarlierVersion(t *testing.T) {
	// An update must not leave every old version in the cache, and the
	// receipt must name only what is on disk.
	for _, goos := range []string{"linux", "windows"} {
		t.Run(goos, func(t *testing.T) {
			s, _ := testStore(t, goos)
			_, err := s.Install(pmgRelease(t, "1.2.0", "pmg-1.2.0"))
			require.NoError(t, err)
			require.NoError(t, s.RecordSetup("pmg", []string{"setup", "install"}))
			// A copy that still ran during an earlier update stays aside
			// under a name of the CLI. A backup of the user has another name
			// and must stay.
			leftover := filepath.Join(s.layout.Links, ".pmg.old-ABCDEFGHIJKLMNOPQRSTUVWXYZ")
			backup := filepath.Join(s.layout.Links, "pmg.old.1")
			require.NoError(t, os.WriteFile(leftover, []byte("pmg-1.1.0"), 0o600))
			require.NoError(t, os.WriteFile(backup, []byte("my pmg"), 0o600))

			changed, err := s.Install(pmgRelease(t, "1.3.0", "pmg-1.3.0"))
			require.NoError(t, err)
			assert.True(t, changed)

			assert.NoDirExists(t, filepath.Join(s.layout.Tools, "pmg", "1.2.0"))
			got, err := os.ReadFile(filepath.Join(s.layout.Links, "pmg"))
			require.NoError(t, err)
			assert.Equal(t, "pmg-1.3.0", string(got))
			r, err := s.Receipt("pmg")
			require.NoError(t, err)
			assert.Equal(t, "1.3.0", r.Version)
			for _, a := range r.Actions {
				if a.Path != "" {
					assert.NotContains(t, a.Path, "1.2.0")
				}
			}
			assert.Equal(t, Action{Kind: ActionSetup, Args: []string{"setup", "install"}}, r.Actions[len(r.Actions)-1])
			olds, err := filepath.Glob(filepath.Join(s.layout.Links, ".pmg.old-*"))
			require.NoError(t, err)
			if goos == "windows" {
				assert.Empty(t, olds)
			} else {
				assert.Equal(t, []string{leftover}, olds, "only a copy install moves a copy aside")
			}
			assert.Equal(t, "my pmg", readString(t, backup))
		})
	}
}

func TestInstallRefusesALinkPathOfAnotherOwner(t *testing.T) {
	// pmg's install script puts its own pmg in ~/.local/bin. The CLI must
	// stop before it writes anything, and leave that copy alone.
	tests := []struct {
		name  string
		goos  string
		plant func(t *testing.T, path string)
	}{
		{
			name: "a file from an install script",
			goos: "linux",
			plant: func(t *testing.T, path string) {
				require.NoError(t, os.WriteFile(path, []byte("script pmg"), 0o600))
			},
		},
		{
			name: "a link into Homebrew",
			goos: "linux",
			plant: func(t *testing.T, path string) {
				require.NoError(t, os.Symlink("/opt/homebrew/Caskroom/pmg/0.9.0/pmg", path))
			},
		},
		{
			name: "a copy of another owner on Windows",
			goos: "windows",
			plant: func(t *testing.T, path string) {
				require.NoError(t, os.WriteFile(path, []byte("msi pmg"), 0o600))
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, _ := testStore(t, tt.goos)
			require.NoError(t, os.MkdirAll(s.layout.Links, 0o700))
			linkPath := filepath.Join(s.layout.Links, "pmg")
			tt.plant(t, linkPath)
			before := snapshot(t, s.layout.Links)

			_, err := s.Install(pmgRelease(t, "1.2.0", "pmg-1.2.0"))

			require.ErrorIs(t, err, ErrNotOwned)
			assert.Equal(t, before, snapshot(t, s.layout.Links))
			// The lock file of the cache is the only file that the refusal leaves.
			entries, err := os.ReadDir(s.layout.Tools)
			require.NoError(t, err)
			require.Len(t, entries, 1)
			assert.Equal(t, s.layout.lockPath(), filepath.Join(s.layout.Tools, entries[0].Name()))
		})
	}
}

func TestInstallRefusesNamesThatLeaveTheCache(t *testing.T) {
	// The tool and the version come from a manifest and the command line.
	// A name with a separator must never become a path outside the cache.
	tests := []struct {
		name    string
		tool    string
		version string
		file    string
	}{
		{name: "tool with dots", tool: "..", version: "1.0.0", file: "pmg"},
		{name: "tool with a separator", tool: "pmg/../../x", version: "1.0.0", file: "pmg"},
		{name: "version that climbs", tool: "pmg", version: "../../../etc", file: "pmg"},
		{name: "version with a separator", tool: "pmg", version: "1.0.0/../../x", file: "pmg"},
		{name: "version with a backslash", tool: "pmg", version: `1.0.0\..\x`, file: "pmg"},
		{name: "file that climbs", tool: "pmg", version: "1.0.0", file: "../pmg"},
		{name: "file with a separator", tool: "pmg", version: "1.0.0", file: "bin/pmg"},
		{name: "file named like the receipt", tool: "pmg", version: "1.0.0", file: "receipt.json"},
		{name: "absolute file", tool: "pmg", version: "1.0.0", file: "/etc/passwd"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, _ := testStore(t, "linux")
			_, err := s.Install(Release{
				Tool: tt.tool, Version: tt.version,
				Files: []File{{Name: tt.file, Source: writeSource(t, "x", "x"), Link: true}},
			})
			require.ErrorIs(t, err, ErrInvalidName)
			entries, err := os.ReadDir(s.layout.Home)
			require.NoError(t, err)
			assert.Empty(t, entries)
		})
	}
}

func TestUninstallRefusesAReceiptPathOutsideTheCache(t *testing.T) {
	// The receipt is a file in the home folder. A receipt that someone
	// edited must not make uninstall delete a file elsewhere.
	tests := []struct {
		name   string
		action func(victim string) Action
	}{
		{name: "file", action: func(v string) Action {
			return Action{Kind: ActionFile, Path: v, SHA256: "0000000000000000000000000000000000000000000000000000000000000000"}
		}},
		{name: "dir", action: func(v string) Action { return Action{Kind: ActionDir, Path: filepath.Dir(v)} }},
		{name: "link", action: func(v string) Action { return Action{Kind: ActionLink, Path: v, Target: v} }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, _ := testStore(t, "linux")
			_, err := s.Install(pmgRelease(t, "1.2.0", "pmg-1.2.0"))
			require.NoError(t, err)
			victim := writeSource(t, "notes.txt", "keep me")
			r, err := s.Receipt("pmg")
			require.NoError(t, err)
			r.Actions = append(r.Actions, tt.action(victim))
			_, err = writeReceipt(s.layout.receiptPath("pmg"), r)
			require.NoError(t, err)

			_, err = s.Uninstall("pmg", nil)

			require.ErrorIs(t, err, ErrInvalidReceipt)
			assert.FileExists(t, victim)
		})
	}
}

func TestReceiptOfANewerCLIIsRefused(t *testing.T) {
	// A newer receipt can name an action that this CLI cannot undo, so a
	// partial uninstall would leave it behind.
	s, _ := testStore(t, "linux")
	require.NoError(t, os.MkdirAll(filepath.Join(s.layout.Tools, "pmg"), 0o700))
	require.NoError(t, os.WriteFile(s.layout.receiptPath("pmg"),
		fmt.Appendf(nil, `{"format":%d,"tool":"pmg","version":"1.0.0","owner":"safedep","actions":[]}`, ReceiptFormat+1), 0o600))

	_, err := s.Uninstall("pmg", nil)
	assert.ErrorIs(t, err, ErrReceiptTooNew)
}

// A receipt of an earlier CLI has no suite. The tool must still uninstall.
func TestReceiptOfAnEarlierFormatUninstalls(t *testing.T) {
	s, _ := testStore(t, "linux")
	_, err := s.Install(pmgRelease(t, "1.2.0", "pmg-1.2.0"))
	require.NoError(t, err)
	r, err := s.Receipt("pmg")
	require.NoError(t, err)
	r.Format = 1
	_, err = writeReceipt(s.layout.receiptPath("pmg"), r)
	require.NoError(t, err)

	res, err := s.Uninstall("pmg", nil)

	require.NoError(t, err)
	assert.Contains(t, res.Removed, filepath.Join(s.layout.Links, "pmg"))
	assert.NoFileExists(t, s.layout.receiptPath("pmg"))
}

// The commands print the suite of a receipt, which anything that runs as
// the user can edit.
func TestReceiptWithASuiteThatIsNotAVersionIsInvalid(t *testing.T) {
	s, _ := testStore(t, "linux")
	_, err := s.Install(pmgRelease(t, "1.2.0", "pmg-1.2.0"))
	require.NoError(t, err)
	r, err := s.Receipt("pmg")
	require.NoError(t, err)
	r.Suite = "26.12.1\x1b[2J"
	_, err = writeReceipt(s.layout.receiptPath("pmg"), r)
	require.NoError(t, err)

	_, err = s.Receipt("pmg")

	assert.ErrorIs(t, err, ErrInvalidReceipt)
}

// tool update moves a tool whose version stays to the new suite.
func TestRecordSuiteSetsTheSuiteOfTheReceipt(t *testing.T) {
	s, _ := testStore(t, "linux")
	rel := pmgRelease(t, "1.2.0", "pmg-1.2.0")
	rel.Suite = "26.12.1"
	_, err := s.Install(rel)
	require.NoError(t, err)

	require.NoError(t, s.RecordSuite("pmg", "1.2.0", "26.12.2"))

	r, err := s.Receipt("pmg")
	require.NoError(t, err)
	assert.Equal(t, "26.12.2", r.Suite)
	assert.Equal(t, "1.2.0", r.Version)
	assert.Len(t, r.Actions, 4)
}

// Another run can install another version between the plan of tool update
// and its write. The suite of the plan does not name that version.
func TestRecordSuiteKeepsAReceiptOfAnotherVersion(t *testing.T) {
	s, _ := testStore(t, "linux")
	rel := pmgRelease(t, "1.3.0", "pmg-1.3.0")
	rel.Suite = "26.12.1"
	_, err := s.Install(rel)
	require.NoError(t, err)

	err = s.RecordSuite("pmg", "1.2.0", "26.12.2")

	require.ErrorIs(t, err, ErrReceiptChanged)
	r, err := s.Receipt("pmg")
	require.NoError(t, err)
	assert.Equal(t, "26.12.1", r.Suite)
}

func FuzzParseReceipt(f *testing.F) {
	f.Add([]byte(`{"format":1,"tool":"pmg","version":"1.2.0","owner":"safedep","actions":[` +
		`{"kind":"dir","path":"/h/t/pmg/1.2.0"},` +
		`{"kind":"file","path":"/h/t/pmg/1.2.0/pmg","sha256":"` + zeros64 + `"},` +
		`{"kind":"link","path":"/h/bin/pmg","target":"/h/t/pmg/1.2.0/pmg"},` +
		`{"kind":"setup","args":["setup","install"]}]}`))
	f.Add([]byte(`{"format":1,"tool":"","version":"","owner":"","actions":[{"kind":"rc_block","path":"/h/.zshrc"}]}`))
	f.Add([]byte(`{"format":2}`))
	f.Add([]byte(`{"format":1,"tool":"../x","version":"1","owner":"safedep","actions":[]}`))
	f.Add([]byte(`{"format":1,"actions":[{"kind":"file","path":"../x"}]}`))
	f.Add([]byte(`{} {}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		r, err := parseReceipt(data)
		if err != nil {
			return
		}
		// A receipt that parses encodes to a receipt that parses the same.
		out, err := encodeReceipt(r)
		require.NoError(t, err)
		again, err := parseReceipt(out)
		require.NoError(t, err)
		assert.Equal(t, r, again)
		for _, a := range r.Actions {
			if a.Kind != ActionSetup {
				assert.True(t, filepath.IsAbs(a.Path), a.Path)
			}
		}
	})
}

const zeros64 = "0000000000000000000000000000000000000000000000000000000000000000"

func TestInstallKeepsTheLinkItsOwnWhenTheLinkWriteFails(t *testing.T) {
	// The receipt of an update is written before the link or the copy
	// moves to the new version. When that move fails, for example while a
	// scanner holds a Windows copy open, the old link or copy must stay
	// safedep's, or every later install stops with EXISTING_INSTALL and
	// uninstall leaves it.
	tests := []struct {
		goos string
		kind ActionKind
	}{
		{goos: "linux", kind: ActionLink},
		{goos: "windows", kind: ActionCopy},
	}
	for _, tt := range tests {
		t.Run(tt.goos, func(t *testing.T) {
			s, _ := testStore(t, tt.goos)
			_, err := s.Install(pmgRelease(t, "1.2.0", "pmg-1.2.0"))
			require.NoError(t, err)
			linkPath := filepath.Join(s.layout.Links, "pmg")

			renameIntoPlace = func(string, string) error { return os.ErrPermission }
			_, err = s.Install(pmgRelease(t, "1.3.0", "pmg-1.3.0"))
			renameIntoPlace = os.Rename
			require.ErrorIs(t, err, os.ErrPermission)
			assert.Equal(t, "pmg-1.2.0", readString(t, linkPath))
			assert.True(t, s.Owns("pmg", linkPath))

			_, err = s.Install(pmgRelease(t, "1.3.0", "pmg-1.3.0"))
			require.NoError(t, err)
			assert.Equal(t, "pmg-1.3.0", readString(t, linkPath))
			assert.True(t, s.Owns("pmg", linkPath))
			r, err := s.Receipt("pmg")
			require.NoError(t, err)
			links := 0
			for _, a := range r.Actions {
				if a.Kind == tt.kind {
					links++
				}
			}
			assert.Equal(t, 1, links)

			res, err := s.Uninstall("pmg", nil)
			require.NoError(t, err)
			assert.Empty(t, res.Kept)
			assert.NoFileExists(t, linkPath)
		})
	}
}

func TestInstallTwiceOnWindowsComparesOnlyTheBytes(t *testing.T) {
	// Go on Windows reports 0666 or 0444 for a file, never 0700. A repair
	// must not rewrite every binary because of the mode.
	s, _ := testStore(t, "windows")
	rel := pmgRelease(t, "1.2.0", "pmg-1.2.0")
	_, err := s.Install(rel)
	require.NoError(t, err)
	verDir := filepath.Join(s.layout.Tools, "pmg", "1.2.0")
	for _, name := range []string{"pmg", "LICENSE"} {
		require.NoError(t, os.Chmod(filepath.Join(verDir, name), 0o666)) //nolint:gosec // the mode that Go reports on Windows
	}
	before := snapshot(t, s.layout.Tools, s.layout.Links)

	changed, err := s.Install(rel)

	require.NoError(t, err)
	assert.False(t, changed)
	assert.Equal(t, before, snapshot(t, s.layout.Tools, s.layout.Links))
}

func TestUninstallDoesNotUndoASetupTwiceAfterALaterFailure(t *testing.T) {
	// pmg setup remove ran already. When a later removal fails, the retry
	// must not run it again on a setup that is gone.
	s, _ := testStore(t, "linux")
	_, err := s.Install(pmgRelease(t, "1.2.0", "pmg-1.2.0"))
	require.NoError(t, err)
	require.NoError(t, s.RecordSetup("pmg", []string{"setup", "install"}))
	license := filepath.Join(s.layout.Tools, "pmg", "1.2.0", "LICENSE")
	removeIn = func(dir, path string) (bool, error) {
		if path == license {
			return false, os.ErrPermission
		}
		return safefile.RemoveIn(dir, path)
	}
	t.Cleanup(func() { removeIn = safefile.RemoveIn })

	undone := 0
	undo := func(Action) error {
		undone++
		return nil
	}
	_, err = s.Uninstall("pmg", undo)
	require.Error(t, err)
	require.Equal(t, 1, undone)

	removeIn = safefile.RemoveIn
	_, err = s.Uninstall("pmg", undo)
	require.NoError(t, err)
	assert.Equal(t, 1, undone)
	assert.NoDirExists(t, filepath.Join(s.layout.Tools, "pmg"))
}

func TestUninstallKeepsACachedFileThatAPersonChanged(t *testing.T) {
	// The receipt is a file that anything running as the user can edit, and
	// a person can change the cache. Uninstall removes only the files that
	// the CLI placed, and never a file outside the cache.
	tests := []struct {
		name    string
		replace func(t *testing.T, s *Store) (kept, outside string)
	}{
		{
			name: "other bytes in a cached file",
			replace: func(t *testing.T, s *Store) (string, string) {
				license := filepath.Join(s.layout.toolDir("pmg"), "1.2.0", "LICENSE")
				require.NoError(t, os.WriteFile(license, []byte("their license"), 0o600))
				return license, license
			},
		},
		{
			name: "cached file replaced with a link to a file outside the cache",
			replace: func(t *testing.T, s *Store) (string, string) {
				license := filepath.Join(s.layout.toolDir("pmg"), "1.2.0", "LICENSE")
				outside := filepath.Join(t.TempDir(), "LICENSE")
				require.NoError(t, os.WriteFile(outside, []byte("Apache-2.0"), 0o600))
				require.NoError(t, os.Remove(license))
				require.NoError(t, os.Symlink(outside, license))
				return license, outside
			},
		},
		{
			name: "version folder replaced with a link to another folder",
			replace: func(t *testing.T, s *Store) (string, string) {
				verDir := filepath.Join(s.layout.toolDir("pmg"), "1.2.0")
				outside := t.TempDir()
				require.NoError(t, os.WriteFile(filepath.Join(outside, "LICENSE"), []byte("Apache-2.0"), 0o600))
				require.NoError(t, os.RemoveAll(verDir))
				require.NoError(t, os.Symlink(outside, verDir))
				return verDir, filepath.Join(outside, "LICENSE")
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, _ := testStore(t, "linux")
			_, err := s.Install(pmgRelease(t, "1.2.0", "pmg-1.2.0"))
			require.NoError(t, err)
			kept, outside := tt.replace(t, s)

			res, err := s.Uninstall("pmg", nil)
			require.NoError(t, err)

			assert.Contains(t, res.Kept, kept)
			assert.FileExists(t, outside)
		})
	}
}

func TestUninstallKeepsAFileOutsideTheCacheWhenAFolderBecomesALinkDuringTheRemoval(t *testing.T) {
	// Another process can replace a version folder with a link after
	// Uninstall checked the cached file. The removal must not follow the link
	// and delete the file of the same name in the other folder.
	s, _ := testStore(t, "linux")
	_, err := s.Install(pmgRelease(t, "1.2.0", "pmg-1.2.0"))
	require.NoError(t, err)
	verDir := filepath.Join(s.layout.toolDir("pmg"), "1.2.0")
	outside := t.TempDir()
	outsideLicense := filepath.Join(outside, "LICENSE")
	require.NoError(t, os.WriteFile(outsideLicense, []byte("Apache-2.0"), 0o600))
	removeIn = func(dir, path string) (bool, error) {
		if path == filepath.Join(verDir, "LICENSE") {
			require.NoError(t, os.Rename(verDir, verDir+".moved"))
			require.NoError(t, os.Symlink(outside, verDir))
		}
		return safefile.RemoveIn(dir, path)
	}
	t.Cleanup(func() { removeIn = safefile.RemoveIn })

	_, err = s.Uninstall("pmg", nil)

	require.Error(t, err)
	assert.FileExists(t, outsideLicense)
}

func TestUninstallUndoesTheSetupFirstAfterAFailedUpdate(t *testing.T) {
	// pmg setup remove runs the pmg binary. After an update that failed half
	// way, uninstall must still undo the setup while the link runs pmg.
	s, _ := testStore(t, "linux")
	_, err := s.Install(pmgRelease(t, "1.2.0", "pmg-1.2.0"))
	require.NoError(t, err)
	require.NoError(t, s.RecordSetup("pmg", []string{"setup", "install"}))
	linkPath := filepath.Join(s.layout.Links, "pmg")

	renameIntoPlace = func(string, string) error { return os.ErrPermission }
	_, err = s.Install(pmgRelease(t, "1.3.0", "pmg-1.3.0"))
	renameIntoPlace = os.Rename
	require.ErrorIs(t, err, os.ErrPermission)

	var linkAtSetup string
	_, err = s.Uninstall("pmg", func(Action) error {
		linkAtSetup = readString(t, linkPath)
		return nil
	})
	require.NoError(t, err)
	assert.Equal(t, "pmg-1.2.0", linkAtSetup)
}

func TestInstallRefusesALinkThatAPersonPointedAtAnotherFile(t *testing.T) {
	// A person can point the pmg link at their own build in the tool folder.
	// An update must not replace that link.
	s, _ := testStore(t, "linux")
	_, err := s.Install(pmgRelease(t, "1.2.0", "pmg-1.2.0"))
	require.NoError(t, err)
	linkPath := filepath.Join(s.layout.Links, "pmg")
	other := filepath.Join(s.layout.toolDir("pmg"), "their-pmg")
	require.NoError(t, os.WriteFile(other, []byte("their pmg"), 0o600))
	require.NoError(t, os.Remove(linkPath))
	require.NoError(t, os.Symlink(other, linkPath))

	_, err = s.Install(pmgRelease(t, "1.3.0", "pmg-1.3.0"))

	require.ErrorIs(t, err, ErrNotOwned)
	assert.Equal(t, "their pmg", readString(t, linkPath))
}

func TestInstallKeepsTheCachedFileWhenTheSourceChangesDuringTheCopy(t *testing.T) {
	// A repair copies the verified source over a cached file. When the
	// source changes after the check, the cached file that works must stay.
	dest := filepath.Join(t.TempDir(), "pmg")
	require.NoError(t, os.WriteFile(dest, []byte("pmg-1.2.0"), 0o600))
	verified, err := fileDigest(writeSource(t, "pmg", "pmg-1.2.1"))
	require.NoError(t, err)
	changed := writeSource(t, "pmg", "changed pmg")

	_, err = placeFile(dest, changed, verified, true)

	require.ErrorContains(t, err, "changed while it was copied")
	assert.Equal(t, "pmg-1.2.0", readString(t, dest))
}

func TestInstallKeepsACopyThatAnotherOwnerWroteDuringTheCopy(t *testing.T) {
	// The link path is empty when the copy starts. An installer of another
	// owner can write pmg.exe while the CLI copies the file. The rename must
	// not replace that copy.
	s, _ := testStore(t, "windows")
	linkPath := filepath.Join(s.layout.Links, "pmg")
	require.NoError(t, os.MkdirAll(s.layout.Links, 0o700))
	source := writeSource(t, "pmg", "pmg-1.3.0")
	digest, err := fileDigest(source)
	require.NoError(t, err)
	a := Action{Kind: ActionCopy, Path: linkPath, Target: source, SHA256: digest}
	copyStaged = func() { require.NoError(t, os.WriteFile(linkPath, []byte("msi pmg"), 0o600)) }
	t.Cleanup(func() { copyStaged = func() {} })

	_, err = s.writeLink(a, "pmg", Receipt{})

	require.ErrorIs(t, err, ErrNotOwned)
	assert.Equal(t, "msi pmg", readString(t, linkPath))
	matches, err := filepath.Glob(filepath.Join(s.layout.Links, ".pmg*"))
	require.NoError(t, err)
	assert.Empty(t, matches)
}

func TestInstallPutsNoCopyOnPathWhenTheCachedFileChangesDuringTheCopy(t *testing.T) {
	// Install verified the cached file before the copy. When the cached file
	// changes after that check, its new bytes must not reach PATH.
	s, _ := testStore(t, "windows")
	linkPath := filepath.Join(s.layout.Links, "pmg")
	require.NoError(t, os.MkdirAll(s.layout.Links, 0o700))
	verified, err := fileDigest(writeSource(t, "pmg", "pmg-1.3.0"))
	require.NoError(t, err)
	changed := writeSource(t, "pmg", "changed pmg")
	a := Action{Kind: ActionCopy, Path: linkPath, Target: changed, SHA256: verified}

	_, err = s.writeLink(a, "pmg", Receipt{})

	require.ErrorContains(t, err, "changed while it was copied")
	assert.NoFileExists(t, linkPath)
	matches, err := filepath.Glob(filepath.Join(s.layout.Links, ".pmg*"))
	require.NoError(t, err)
	assert.Empty(t, matches)
}

func TestUninstallKeepsAFileThatAPersonPutWhereAVersionFolderWas(t *testing.T) {
	// The receipt records the version folder. A person can move the folder
	// and put a file of their own at its path. That file is not the CLI's.
	s, _ := testStore(t, "linux")
	_, err := s.Install(pmgRelease(t, "1.2.0", "pmg-1.2.0"))
	require.NoError(t, err)
	verDir := filepath.Join(s.layout.toolDir("pmg"), "1.2.0")
	require.NoError(t, os.Rename(verDir, filepath.Join(t.TempDir(), "moved")))
	require.NoError(t, os.WriteFile(verDir, []byte("notes"), 0o600))

	res, err := s.Uninstall("pmg", nil)

	require.NoError(t, err)
	assert.Contains(t, res.Kept, verDir)
	assert.Equal(t, "notes", readString(t, verDir))
}

func TestUninstallKeepsTheReceiptWhenItCannotRemoveAnEmptyVersionFolder(t *testing.T) {
	// A version folder with files of a person stays. A removal that fails
	// for another reason is an error, so the receipt stays and the next
	// uninstall removes the folder.
	s, _ := testStore(t, "linux")
	_, err := s.Install(pmgRelease(t, "1.2.0", "pmg-1.2.0"))
	require.NoError(t, err)
	verDir := filepath.Join(s.layout.toolDir("pmg"), "1.2.0")
	removeIn = func(dir, path string) (bool, error) {
		if path == verDir {
			return false, os.ErrPermission
		}
		return safefile.RemoveIn(dir, path)
	}
	t.Cleanup(func() { removeIn = safefile.RemoveIn })

	_, err = s.Uninstall("pmg", nil)

	require.ErrorIs(t, err, os.ErrPermission)
	after, err := s.Receipt("pmg")
	require.NoError(t, err)
	assert.Contains(t, after.Actions, Action{Kind: ActionDir, Path: verDir})

	removeIn = safefile.RemoveIn
	_, err = s.Uninstall("pmg", nil)
	require.NoError(t, err)
	assert.NoDirExists(t, s.layout.toolDir("pmg"))
}

func TestUninstallKeepsTheReceiptWhenItCannotReadAFile(t *testing.T) {
	// A cached file or a Windows PATH copy that Uninstall cannot read is not
	// proof that a person replaced it. The receipt stays, so the next
	// uninstall removes the file after the read works again.
	tests := []struct {
		name string
		goos string
		path func(s *Store) string
	}{
		{
			name: "cached file",
			goos: "linux",
			path: func(s *Store) string { return filepath.Join(s.layout.toolDir("pmg"), "1.2.0", "LICENSE") },
		},
		{
			name: "PATH copy on Windows",
			goos: "windows",
			path: func(s *Store) string { return filepath.Join(s.layout.Links, "pmg") },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, _ := testStore(t, tt.goos)
			_, err := s.Install(pmgRelease(t, "1.2.0", "pmg-1.2.0"))
			require.NoError(t, err)
			before, err := s.Receipt("pmg")
			require.NoError(t, err)
			unreadable := tt.path(s)
			i := slices.IndexFunc(before.Actions, func(a Action) bool { return a.Path == unreadable })
			require.GreaterOrEqual(t, i, 0)
			action := before.Actions[i]
			fileDigest = func(path string) (string, error) {
				if path == unreadable {
					return "", os.ErrPermission
				}
				return safefile.SHA256(path)
			}
			t.Cleanup(func() { fileDigest = safefile.SHA256 })

			_, err = s.Uninstall("pmg", nil)

			require.ErrorIs(t, err, os.ErrPermission)
			after, err := s.Receipt("pmg")
			require.NoError(t, err)
			assert.Contains(t, after.Actions, action)
			assert.FileExists(t, unreadable)

			fileDigest = safefile.SHA256
			_, err = s.Uninstall("pmg", nil)
			require.NoError(t, err)
			assert.NoFileExists(t, unreadable)
			assert.NoDirExists(t, s.layout.toolDir("pmg"))
		})
	}
}

func TestInstallPutsBackACopyThatAnotherOwnerWroteDuringTheInstall(t *testing.T) {
	// Install checks the copy on Windows before it places the files. An
	// installer of another owner can write pmg.exe after that check. The
	// update must leave that copy in place.
	s, _ := testStore(t, "windows")
	_, err := s.Install(pmgRelease(t, "1.2.0", "pmg-1.2.0"))
	require.NoError(t, err)
	old, err := s.Receipt("pmg")
	require.NoError(t, err)
	linkPath := filepath.Join(s.layout.Links, "pmg")
	require.NoError(t, os.WriteFile(linkPath, []byte("msi pmg"), 0o600))
	digest, err := fileDigest(writeSource(t, "pmg", "pmg-1.3.0"))
	require.NoError(t, err)
	a := Action{Kind: ActionCopy, Path: linkPath, Target: writeSource(t, "pmg", "pmg-1.3.0"), SHA256: digest}

	_, err = s.writeLink(a, "pmg", old)

	require.ErrorIs(t, err, ErrNotOwned)
	assert.Equal(t, "msi pmg", readString(t, linkPath))
	matches, err := filepath.Glob(filepath.Join(s.layout.Links, ".pmg*"))
	require.NoError(t, err)
	assert.Empty(t, matches)
}

func TestConcurrentInstallsLeaveAReceiptThatNamesTheLinkedVersion(t *testing.T) {
	// When the receipt names one version and the link runs the other, every
	// later install refuses the link as another owner's.
	for _, goos := range []string{"linux", "windows"} {
		t.Run(goos, func(t *testing.T) {
			for range 20 {
				first, _ := testStore(t, goos)
				second := &Store{layout: first.layout, env: first.env}
				releases := []Release{pmgRelease(t, "1.2.0", "pmg-1.2.0"), pmgRelease(t, "1.3.0", "pmg-1.3.0")}
				errs := make([]error, len(releases))
				var wg sync.WaitGroup
				for i, s := range []*Store{first, second} {
					wg.Go(func() { _, errs[i] = s.Install(releases[i]) })
				}
				wg.Wait()
				require.NoError(t, errors.Join(errs...))

				r, err := first.Receipt("pmg")
				require.NoError(t, err)
				assert.Equal(t, "pmg-"+r.Version, readString(t, filepath.Join(first.layout.Links, "pmg")))
				_, err = first.Install(pmgRelease(t, "1.4.0", "pmg-1.4.0"))
				require.NoError(t, err)
			}
		})
	}
}

func TestLockKeepsOtherRunsOutUntilItsHolderIsDone(t *testing.T) {
	// Two runs that change one receipt, link or startup file at once can
	// leave a receipt that misses a change.
	s, _ := testStore(t, "linux")
	other := &Store{layout: s.layout, env: s.env}
	busy := 0
	_, unlock, err := s.Lock(t.Context(), func() { busy++ })
	require.NoError(t, err)
	assert.Zero(t, busy, "a free lock is taken with no wait")
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	_, _, err = other.Lock(ctx, func() { busy++ })
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Equal(t, 1, busy, "a held lock calls busy once before the wait")
	unlock()

	next := pmgRelease(t, "1.3.0", "pmg-1.3.0")
	tests := []struct {
		name      string
		pathFirst bool
		change    func(s *Store) error
	}{
		{name: "Install", change: func(s *Store) error {
			_, err := s.Install(next)
			return err
		}},
		{name: "RecordSetup", change: func(s *Store) error {
			return s.RecordSetup("pmg", []string{"setup", "install"})
		}},
		{name: "Uninstall", change: func(s *Store) error {
			_, err := s.Uninstall("pmg", nil)
			return err
		}},
		{name: "EnsurePath", change: func(s *Store) error {
			_, err := s.EnsurePath()
			return err
		}},
		{name: "RemovePath", pathFirst: true, change: func(s *Store) error {
			_, err := s.RemovePath()
			return err
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := testStore(t, "linux")
			if tc.pathFirst {
				_, err := s.EnsurePath()
				require.NoError(t, err)
			}
			held, unlock, err := s.Lock(t.Context(), nil)
			require.NoError(t, err)
			_, err = held.Install(pmgRelease(t, "1.2.0", "pmg-1.2.0"))
			require.NoError(t, err)
			before := snapshot(t, s.layout.Home)

			done := make(chan error, 1)
			go func() { done <- tc.change(&Store{layout: s.layout, env: s.env}) }()
			select {
			case err := <-done:
				unlock()
				require.Failf(t, tc.name+" ran while another Store held the lock", "error: %v", err)
			case <-time.After(100 * time.Millisecond):
			}
			assert.Equal(t, before, snapshot(t, s.layout.Home), "nothing changes while the lock is held")

			unlock()
			select {
			case err := <-done:
				require.NoError(t, err)
			case <-time.After(5 * time.Second):
				require.Fail(t, tc.name+" did not run after the lock was released")
			}
			assert.NotEqual(t, before, snapshot(t, s.layout.Home), "the change lands after the release")
		})
	}
}

// On Windows the CLI cannot delete the copy that it runs from. An uninstall
// of the CLI must still free the path and drop the receipt, so the PATH entry
// can go, and name a copy that stays.
func TestUninstallMovesTheCopyOfTheRunningCLIAside(t *testing.T) {
	tests := []struct {
		name         string
		deleteAside  bool
		failRename   bool
		wantLeftover bool
	}{
		{name: "the delete fails while the copy runs", wantLeftover: true},
		{name: "the delete works", deleteAside: true},
		{name: "the rename fails", failRename: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := testStore(t, "windows")
			_, err := s.Install(pmgRelease(t, "1.2.0", "pmg-1.2.0"))
			require.NoError(t, err)
			link := filepath.Join(s.layout.Links, "pmg")
			executable = func() (string, error) { return link, nil }
			// Windows refuses to delete the file of a running program.
			removeIn = func(dir, path string) (bool, error) {
				if path == link || (!tc.deleteAside && strings.HasPrefix(path, oldCopyPrefix(link))) {
					return false, os.ErrPermission
				}
				return safefile.RemoveIn(dir, path)
			}
			if tc.failRename {
				renameAside = func(string, string) error { return os.ErrPermission }
			}
			t.Cleanup(func() { executable, removeIn, renameAside = os.Executable, safefile.RemoveIn, os.Rename })

			res, err := s.Uninstall("pmg", nil)

			if tc.failRename {
				require.ErrorIs(t, err, os.ErrPermission)
				r, rerr := s.Receipt("pmg")
				require.NoError(t, rerr)
				assert.True(t, slices.ContainsFunc(r.Actions, func(a Action) bool { return a.Kind == ActionCopy && a.Path == link }),
					"the receipt keeps the copy that is still there")
				assert.FileExists(t, link)
				return
			}
			require.NoError(t, err)
			assert.NoFileExists(t, link)
			assert.Contains(t, res.Removed, link)
			_, err = s.Receipt("pmg")
			assert.ErrorIs(t, err, ErrNoReceipt)
			aside, err := filepath.Glob(globEscape(oldCopyPrefix(link)) + "*")
			require.NoError(t, err)
			if !tc.wantLeftover {
				assert.Empty(t, aside)
				assert.Empty(t, res.Leftover)
				return
			}
			require.Len(t, aside, 1)
			assert.Equal(t, aside, res.Leftover)
		})
	}
}
