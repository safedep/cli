package toolcache

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const zshBlock = "# >>> safedep PATH >>>\n" +
	"# safedep setup uninstall removes this block.\n" +
	"case \":$PATH:\" in\n" +
	"  *\":$HOME/.local/bin:\"*) ;;\n" +
	"  *) export PATH=\"$HOME/.local/bin:$PATH\" ;;\n" +
	"esac\n" +
	"# <<< safedep PATH <<<\n"

func TestEnsurePathAddsOneBlockAndRemovePathTakesItOut(t *testing.T) {
	// The block must reach new shells once, never twice, and leave the
	// user's own lines as they were when it goes.
	tests := []struct {
		name        string
		original    *string
		afterEnsure string
		afterRemove string
	}{
		{
			name:        "no file",
			afterEnsure: zshBlock,
			afterRemove: "",
		},
		{
			name:        "lines that end in a newline",
			original:    ptr("export EDITOR=vim\n"),
			afterEnsure: "export EDITOR=vim\n" + zshBlock,
			afterRemove: "export EDITOR=vim\n",
		},
		{
			name:        "no newline at the end",
			original:    ptr("export EDITOR=vim"),
			afterEnsure: "export EDITOR=vim\n" + zshBlock,
			afterRemove: "export EDITOR=vim\n",
		},
		{
			name:        "CRLF line endings",
			original:    ptr("export EDITOR=vim\r\nalias ll='ls -l'\r\n"),
			afterEnsure: "export EDITOR=vim\r\nalias ll='ls -l'\r\n" + strings.ReplaceAll(zshBlock, "\n", "\r\n"),
			afterRemove: "export EDITOR=vim\r\nalias ll='ls -l'\r\n",
		},
		{
			name:        "an older block stays in its place",
			original:    ptr("A=1\n# >>> safedep PATH >>>\nexport PATH=old\n# <<< safedep PATH <<<\nB=2\n"),
			afterEnsure: "A=1\n" + zshBlock + "B=2\n",
			afterRemove: "A=1\nB=2\n",
		},
		{
			name: "two blocks become one",
			original: ptr("A=1\n" + zshBlock + "B=2\n" +
				"# >>> safedep PATH >>>\n# <<< safedep PATH <<<\nC=3\n"),
			afterEnsure: "A=1\n" + zshBlock + "B=2\nC=3\n",
			afterRemove: "A=1\nB=2\nC=3\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, _ := testStore(t, "linux")
			zshrc := filepath.Join(s.layout.Home, ".zshrc")
			if tt.original != nil {
				//nolint:gosec // a startup file is often 0644, and the edit must keep that mode
				require.NoError(t, os.WriteFile(zshrc, []byte(*tt.original), 0o644))
			}

			res, err := s.EnsurePath()
			require.NoError(t, err)
			assert.Equal(t, PathResult{Changed: []string{zshrc}}, res)
			assert.Equal(t, tt.afterEnsure, readString(t, zshrc))

			before := snapshot(t, zshrc, s.layout.Tools)
			res, err = s.EnsurePath()
			require.NoError(t, err)
			assert.Equal(t, PathResult{}, res)
			assert.Equal(t, before, snapshot(t, zshrc, s.layout.Tools))

			res, err = s.RemovePath()
			require.NoError(t, err)
			assert.Equal(t, PathResult{Changed: []string{zshrc}}, res)
			assert.Equal(t, tt.afterRemove, readString(t, zshrc))
			assert.NoFileExists(t, s.layout.pathReceiptPath())
			if tt.original != nil {
				assertMode(t, zshrc, 0o644)
			}
		})
	}
}

func ptr(s string) *string { return &s }

func readString(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(data)
}

func TestEnsurePathPicksTheStartupFilesOfTheUser(t *testing.T) {
	// The block must reach the shell that the user starts: a login bash on
	// macOS reads .bash_profile, not .bashrc. A shell that the user does not
	// have gets no file. A login bash reads only the first of .bash_profile,
	// .bash_login and .profile, so a new .bash_profile would hide the setup
	// of the user in the other two. RemovePath must take out each block
	// that EnsurePath wrote.
	tests := []struct {
		name    string
		goos    string
		shell   string
		present []string
		want    []string
	}{
		{name: "zsh with no file", goos: "darwin", shell: "zsh", want: []string{".zshrc"}},
		{name: "bash on Linux", goos: "linux", shell: "bash", want: []string{".bashrc"}},
		{name: "bash on macOS", goos: "darwin", shell: "bash", want: []string{".bash_profile"}},
		{
			name: "bash on macOS with only a .profile", goos: "darwin", shell: "bash",
			present: []string{".profile"},
			want:    []string{".profile"},
		},
		{
			name: "bash on macOS with a .bash_login and a .profile", goos: "darwin", shell: "bash",
			present: []string{".bash_login", ".profile"},
			want:    []string{".bash_login"},
		},
		{
			name: "bash on macOS with a .bash_profile and a .profile", goos: "darwin", shell: "bash",
			present: []string{".bash_profile", ".profile"},
			want:    []string{".bash_profile"},
		},
		{
			name: "zsh user who also has bash and fish", goos: "linux", shell: "zsh",
			present: []string{".bashrc", ".config/fish/"},
			want:    []string{".zshrc", ".bashrc", ".config/fish/config.fish"},
		},
		{name: "fish user", goos: "linux", shell: "fish", want: []string{".config/fish/config.fish"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, _ := testStore(t, tt.goos)
			s.layout.Shell = tt.shell
			for _, p := range tt.present {
				path := filepath.Join(s.layout.Home, p)
				if strings.HasSuffix(p, "/") {
					require.NoError(t, os.MkdirAll(path, 0o700))
					continue
				}
				require.NoError(t, os.WriteFile(path, nil, 0o600))
			}

			_, err := s.EnsurePath()
			require.NoError(t, err)

			withBlock := func() []string {
				var got []string
				for _, p := range []string{".zshrc", ".bashrc", ".bash_profile", ".bash_login", ".profile", ".config/fish/config.fish"} {
					data, err := os.ReadFile(filepath.Join(s.layout.Home, p))
					if err == nil && strings.Contains(string(data), blockBegin) {
						got = append(got, p)
					}
				}
				return got
			}
			assert.ElementsMatch(t, tt.want, withBlock())

			_, err = s.RemovePath()
			require.NoError(t, err)
			assert.Empty(t, withBlock())
		})
	}
}

func TestEnsurePathWritesABlockThatFishRuns(t *testing.T) {
	// fish has no case statement. A sh block in config.fish breaks every
	// new fish shell.
	s, _ := testStore(t, "linux")
	s.layout.Shell = "fish"

	_, err := s.EnsurePath()
	require.NoError(t, err)

	assert.Equal(t, "# >>> safedep PATH >>>\n"+
		"# safedep setup uninstall removes this block.\n"+
		"if not contains -- \"$HOME/.local/bin\" $PATH\n"+
		"    set -gx PATH \"$HOME/.local/bin\" $PATH\n"+
		"end\n"+
		"# <<< safedep PATH <<<\n",
		readString(t, filepath.Join(s.layout.Home, ".config", "fish", "config.fish")))
}

func TestEnsurePathLeavesAStartupFileItCannotEditSafely(t *testing.T) {
	// A .zshrc that links into a dotfiles repository, or a block whose end
	// a person deleted, must not be rewritten by a guess.
	tests := []struct {
		name    string
		prepare func(t *testing.T, zshrc string)
		wantErr error
	}{
		{
			name: "symbolic link",
			prepare: func(t *testing.T, zshrc string) {
				target := writeSource(t, "zshrc", "export A=1\n")
				require.NoError(t, os.Symlink(target, zshrc))
			},
			wantErr: ErrNotOwned,
		},
		{
			name: "begin marker with no end",
			prepare: func(t *testing.T, zshrc string) {
				require.NoError(t, os.WriteFile(zshrc, []byte("# >>> safedep PATH >>>\nexport A=1\n"), 0o600))
			},
			wantErr: ErrBrokenBlock,
		},
		{
			name: "end marker with no begin",
			prepare: func(t *testing.T, zshrc string) {
				require.NoError(t, os.WriteFile(zshrc, []byte("export A=1\n# <<< safedep PATH <<<\n"), 0o600))
			},
			wantErr: ErrBrokenBlock,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, _ := testStore(t, "linux")
			zshrc := filepath.Join(s.layout.Home, ".zshrc")
			tt.prepare(t, zshrc)
			resolved, err := filepath.EvalSymlinks(zshrc)
			require.NoError(t, err)
			before := snapshot(t, zshrc, resolved)

			_, err = s.EnsurePath()

			require.ErrorIs(t, err, tt.wantErr)
			assert.Equal(t, before, snapshot(t, zshrc, resolved))
		})
	}
}

func TestEnsurePathOnWindowsEditsTheUserPath(t *testing.T) {
	// Windows reads the user PATH from the registry. The entry goes in
	// once, running programs hear of it, and uninstall takes out only an
	// entry that the CLI added.
	tests := []struct {
		name        string
		before      func(links string) string
		wantAdded   bool
		afterRemove func(links string) string
	}{
		{
			name:        "empty user PATH",
			before:      func(string) string { return "" },
			wantAdded:   true,
			afterRemove: func(string) string { return "" },
		},
		{
			name:        "other entries",
			before:      func(string) string { return `C:\Go\bin;%USERPROFILE%\bin` },
			wantAdded:   true,
			afterRemove: func(string) string { return `C:\Go\bin;%USERPROFILE%\bin` },
		},
		{
			name:        "the entry is there already in other case",
			before:      func(links string) string { return `C:\Go\bin;` + strings.ToUpper(links) + `\` },
			wantAdded:   false,
			afterRemove: func(links string) string { return `C:\Go\bin;` + strings.ToUpper(links) + `\` },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, env := testStore(t, "windows")
			links := s.layout.Links
			env.path = tt.before(links)

			res, err := s.EnsurePath()
			require.NoError(t, err)
			assert.Equal(t, tt.wantAdded, len(res.Changed) > 0)
			if tt.wantAdded {
				assert.Equal(t, 1, strings.Count(strings.ToLower(env.path), strings.ToLower(links)))
				assert.True(t, strings.HasSuffix(env.path, links))
				assert.Equal(t, 1, env.broadcasts)
			}

			res, err = s.EnsurePath()
			require.NoError(t, err)
			assert.Empty(t, res.Changed)

			_, err = s.RemovePath()
			require.NoError(t, err)
			assert.Equal(t, tt.afterRemove(links), env.path)
			assert.NoFileExists(t, filepath.Join(s.layout.Home, ".zshrc"))
		})
	}
}

func TestEnsurePathEditsEveryFileItCanAndRecordsOnlyThose(t *testing.T) {
	// A .zshrc that links into a dotfiles repository must not stop the
	// .bashrc edit, and must not stay in the receipt, where it would make
	// every RemovePath fail and leave the .bashrc block behind.
	s, _ := testStore(t, "linux")
	zshrc := filepath.Join(s.layout.Home, ".zshrc")
	bashrc := filepath.Join(s.layout.Home, ".bashrc")
	dotfile := writeSource(t, "zshrc", "export A=1\n")
	require.NoError(t, os.Symlink(dotfile, zshrc))
	require.NoError(t, os.WriteFile(bashrc, []byte("export B=2\n"), 0o600))

	res, err := s.EnsurePath()

	require.ErrorIs(t, err, ErrNotOwned)
	assert.Equal(t, PathResult{Changed: []string{bashrc}, Kept: []string{zshrc}}, res)
	assert.Equal(t, "export B=2\n"+zshBlock, readString(t, bashrc))
	assert.Equal(t, "export A=1\n", readString(t, dotfile))

	res, err = s.RemovePath()
	require.NoError(t, err)
	assert.Equal(t, PathResult{Changed: []string{bashrc}}, res)
	assert.Equal(t, "export B=2\n", readString(t, bashrc))
	assert.NoFileExists(t, s.layout.pathReceiptPath())
}

func TestRemovePathFindsTheBlocksWhenTheLastReceiptWriteFails(t *testing.T) {
	// A full disk or a killed process can stop the receipt write after the
	// startup files changed. RemovePath must still find and remove each
	// block, and skip the .zshrc link that EnsurePath never edited.
	s, _ := testStore(t, "linux")
	zshrc := filepath.Join(s.layout.Home, ".zshrc")
	bashrc := filepath.Join(s.layout.Home, ".bashrc")
	require.NoError(t, os.Symlink(writeSource(t, "zshrc", ""), zshrc))
	require.NoError(t, os.WriteFile(bashrc, nil, 0o600))
	diskFull := errors.New("disk full")
	savePathReceipt = func(path string, r Receipt) (bool, error) {
		if strings.Contains(readString(t, bashrc), blockBegin) {
			return false, diskFull
		}
		return writeReceipt(path, r)
	}
	t.Cleanup(func() { savePathReceipt = writeReceipt })

	_, err := s.EnsurePath()
	require.ErrorIs(t, err, diskFull)
	require.Equal(t, zshBlock, readString(t, bashrc))
	savePathReceipt = writeReceipt

	res, err := s.RemovePath()

	require.NoError(t, err)
	assert.Equal(t, PathResult{Changed: []string{bashrc}, Kept: []string{zshrc}}, res)
	assert.Equal(t, "", readString(t, bashrc))
	assert.NoFileExists(t, s.layout.pathReceiptPath())
}

func TestRemovePathKeepsAStartupFileThatBecameALink(t *testing.T) {
	// A person can move .zshrc into a dotfiles repository after setup, and
	// run setup again. RemovePath must still remove the other blocks and
	// its receipt, and name the file that needs a hand edit.
	s, _ := testStore(t, "linux")
	zshrc := filepath.Join(s.layout.Home, ".zshrc")
	bashrc := filepath.Join(s.layout.Home, ".bashrc")
	require.NoError(t, os.WriteFile(bashrc, nil, 0o600))
	_, err := s.EnsurePath()
	require.NoError(t, err)
	dotfile := writeSource(t, "zshrc", readString(t, zshrc))
	require.NoError(t, os.Remove(zshrc))
	require.NoError(t, os.Symlink(dotfile, zshrc))
	_, err = s.EnsurePath()
	require.ErrorIs(t, err, ErrNotOwned)

	res, err := s.RemovePath()

	require.NoError(t, err)
	assert.Equal(t, PathResult{Changed: []string{bashrc}, Kept: []string{zshrc}}, res)
	assert.Equal(t, "", readString(t, bashrc))
	assert.Equal(t, zshBlock, readString(t, dotfile))
	assert.NoFileExists(t, s.layout.pathReceiptPath())
}

func TestEnsurePathLeavesNoReceiptWhenItEditsNoFile(t *testing.T) {
	// The receipt names each file before its edit. When every edit fails,
	// a receipt with no change would stay in the tool cache, because
	// RemovePath has nothing to undo.
	s, _ := testStore(t, "linux")
	zshrc := filepath.Join(s.layout.Home, ".zshrc")
	require.NoError(t, os.Symlink(writeSource(t, "zshrc", ""), zshrc))

	res, err := s.EnsurePath()

	require.ErrorIs(t, err, ErrNotOwned)
	assert.Equal(t, PathResult{Kept: []string{zshrc}}, res)
	assert.NoFileExists(t, s.layout.pathReceiptPath())
}

func TestEnsurePathWritesIntoALinkedConfigFolder(t *testing.T) {
	// GNU Stow and similar tools link ~/.config/fish or a ZDOTDIR folder
	// into a dotfiles repository. The startup file inside is a plain file.
	s, _ := testStore(t, "linux")
	s.layout.Shell = "fish"
	stowed := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(s.layout.Home, ".config"), 0o700))
	require.NoError(t, os.Symlink(stowed, filepath.Join(s.layout.Home, ".config", "fish")))

	res, err := s.EnsurePath()

	require.NoError(t, err)
	assert.Len(t, res.Changed, 1)
	assert.Contains(t, readString(t, filepath.Join(stowed, "config.fish")), blockBegin)
}

func TestEnsurePathNamesAShellWithNoStartupFile(t *testing.T) {
	// With tcsh and no zsh, bash or fish file, nothing puts the link folder
	// on PATH. The caller must learn that, to print the line to add.
	s, _ := testStore(t, "linux")
	s.layout.Shell = "tcsh"

	res, err := s.EnsurePath()

	require.ErrorIs(t, err, ErrNoStartupFile)
	assert.Equal(t, PathResult{}, res)
	assert.NoFileExists(t, s.layout.pathReceiptPath())
}

func FuzzStartupFileBlock(f *testing.F) {
	for _, seed := range []string{
		"",
		"export A=1\n",
		"export A=1",
		"a\r\nb\r\n",
		"A=1\n" + zshBlock + "B=2\n",
		"# >>> safedep PATH >>>\n",
		"# <<< safedep PATH <<<\n",
		"  # >>> safedep PATH >>>  \r\nx\n# <<< safedep PATH <<<",
		zshBlock + zshBlock,
	} {
		f.Add([]byte(seed))
	}
	lines := shBlock("$HOME/.local/bin")
	f.Fuzz(func(t *testing.T, content []byte) {
		withB, err := withBlock(content, lines)
		if err != nil {
			assert.ErrorIs(t, err, ErrBrokenBlock)
			return
		}
		spans, err := findBlocks(withB)
		require.NoError(t, err)
		require.Len(t, spans, 1)

		again, err := withBlock(withB, lines)
		require.NoError(t, err)
		assert.Equal(t, withB, again, "a second edit changes nothing")

		without, err := withoutBlock(withB)
		require.NoError(t, err)
		spans, err = findBlocks(without)
		require.NoError(t, err)
		assert.Empty(t, spans)

		original, err := findBlocks(content)
		require.NoError(t, err)
		if len(original) == 0 {
			// Remove gives back the file, with a newline at the end when
			// the block needed one.
			want := string(content)
			if want != "" && !strings.HasSuffix(want, "\n") {
				want += lineEnding(content)
			}
			assert.Equal(t, want, string(without))
		}
	})
}
