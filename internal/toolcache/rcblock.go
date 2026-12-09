package toolcache

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const (
	blockBegin = "# >>> safedep PATH >>>"
	blockEnd   = "# <<< safedep PATH <<<"
	blockNote  = "# safedep setup uninstall removes this block."
)

var (
	// ErrBrokenBlock is returned for a startup file with a begin marker and
	// no end marker, or the reverse. The CLI does not guess where a block
	// that a person edited ends.
	ErrBrokenBlock = errors.New("toolcache: unmatched safedep block marker")
	// ErrChangedDuringEdit is returned when a startup file changed while the
	// CLI edited it. The CLI keeps the other change and writes nothing.
	ErrChangedDuringEdit = errors.New("toolcache: file changed during the edit")
)

// startupFile is a shell startup file and the block that it gets.
type startupFile struct {
	path  string
	block []string
}

// startupFiles lists the shell startup files that get the PATH block: zsh
// reads .zshrc in every interactive shell. bash reads .bashrc on Linux, and
// macOS Terminal starts bash as a login shell, which reads bashLoginFile.
// fish gets the block only when the user has fish. A file that does not
// exist is listed only for the login shell of the user.
func (l Layout) startupFiles() ([]startupFile, error) {
	dir, err := shellPath(l.Home, l.Links)
	if err != nil {
		return nil, err
	}
	sh := shBlock(dir)
	zdot := l.ZDotDir
	if !filepath.IsAbs(zdot) {
		zdot = l.Home
	}
	bash := filepath.Join(l.Home, ".bashrc")
	if l.GOOS == "darwin" {
		bash = bashLoginFile(l.Home)
	}
	configHome := l.XDGConfigHome
	if !filepath.IsAbs(configHome) {
		configHome = filepath.Join(l.Home, ".config")
	}
	fishDir := filepath.Join(configHome, "fish")

	var files []startupFile
	add := func(shell, path string, block []string, present bool) {
		if present || l.Shell == shell {
			files = append(files, startupFile{path: path, block: block})
		}
	}
	add("zsh", filepath.Join(zdot, ".zshrc"), sh, exists(filepath.Join(zdot, ".zshrc")))
	add("bash", bash, sh, exists(bash))
	add("fish", filepath.Join(fishDir, "config.fish"), fishBlock(dir), exists(fishDir))
	return files, nil
}

// bashLoginFile returns the file that a login bash reads: the first of
// .bash_profile, .bash_login and .profile that exists. A new .bash_profile
// would hide an existing .bash_login or .profile, and bash would stop
// reading the setup of the user in it.
func bashLoginFile(home string) string {
	for _, name := range []string{".bash_profile", ".bash_login", ".profile"} {
		if path := filepath.Join(home, name); exists(path) {
			return path
		}
	}
	return filepath.Join(home, ".bash_profile")
}

// shellPath writes the link folder for a startup file. Below the home folder
// it uses $HOME, so the file stays right when the home folder moves. The
// path goes inside double quotes, so a character that the shell expands
// there is refused.
func shellPath(home, dir string) (string, error) {
	if rel, err := filepath.Rel(home, dir); err == nil && within(home, dir) && rel != "." {
		dir = "$HOME/" + filepath.ToSlash(rel)
		if strings.ContainsAny(rel, "\"$`\\\n\r") {
			return "", fmt.Errorf("%w: link folder %q", ErrInvalidName, dir)
		}
		return dir, nil
	}
	if strings.ContainsAny(dir, "\"$`\\\n\r") {
		return "", fmt.Errorf("%w: link folder %q", ErrInvalidName, dir)
	}
	return dir, nil
}

func shBlock(dir string) []string {
	return []string{
		blockBegin,
		blockNote,
		`case ":$PATH:" in`,
		`  *":` + dir + `:"*) ;;`,
		`  *) export PATH="` + dir + `:$PATH" ;;`,
		`esac`,
		blockEnd,
	}
}

func fishBlock(dir string) []string {
	return []string{
		blockBegin,
		blockNote,
		`if not contains -- "` + dir + `" $PATH`,
		`    set -gx PATH "` + dir + `" $PATH`,
		`end`,
		blockEnd,
	}
}

// blockSpan is the byte range of one block, its end line included.
type blockSpan struct {
	start, end int
	lines      []string
}

// findBlocks returns each marked block of content. A marker line may carry
// space and a carriage return around it.
func findBlocks(content []byte) ([]blockSpan, error) {
	var spans []blockSpan
	var open *blockSpan
	offset := 0
	for line := range bytes.Lines(content) {
		text := strings.TrimSpace(string(line))
		switch {
		case text == blockBegin && open == nil:
			open = &blockSpan{start: offset}
		case text == blockBegin || (text == blockEnd && open == nil):
			return nil, ErrBrokenBlock
		}
		if open != nil {
			open.lines = append(open.lines, strings.TrimRight(string(line), "\r\n"))
		}
		offset += len(line)
		if text == blockEnd {
			open.end = offset
			spans = append(spans, *open)
			open = nil
		}
	}
	if open != nil {
		return nil, ErrBrokenBlock
	}
	return spans, nil
}

func lineEnding(content []byte) string {
	if bytes.Contains(content, []byte("\r\n")) {
		return "\r\n"
	}
	return "\n"
}

// withBlock returns content with exactly one block that holds lines. A file
// that has the block already comes back unchanged. A changed block is
// replaced where it stands, so the PATH order that the user chose holds. A
// new block goes at the end, with the line ending of the file.
func withBlock(content []byte, lines []string) ([]byte, error) {
	spans, err := findBlocks(content)
	if err != nil {
		return nil, err
	}
	eol := lineEnding(content)
	block := []byte(strings.Join(lines, eol) + eol)
	if len(spans) == 1 && equalLines(spans[0].lines, lines) {
		return content, nil
	}
	if len(spans) == 0 {
		out := bytes.Clone(content)
		if len(out) > 0 && out[len(out)-1] != '\n' {
			out = append(out, eol...)
		}
		return append(out, block...), nil
	}
	out := append(bytes.Clone(content[:spans[0].start]), block...)
	out = append(out, cutBlocks(content[spans[0].end:], spans[1:], spans[0].end)...)
	return out, nil
}

// withoutBlock returns content with no block.
func withoutBlock(content []byte) ([]byte, error) {
	spans, err := findBlocks(content)
	if err != nil {
		return nil, err
	}
	if len(spans) == 0 {
		return content, nil
	}
	return cutBlocks(content, spans, 0), nil
}

// cutBlocks drops spans from content, whose first byte is at base in the
// file that the spans index.
func cutBlocks(content []byte, spans []blockSpan, base int) []byte {
	out := make([]byte, 0, len(content))
	at := 0
	for _, s := range spans {
		out = append(out, content[at:s.start-base]...)
		at = s.end - base
	}
	return append(out, content[at:]...)
}

func equalLines(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if strings.TrimRight(a[i], " \t") != b[i] {
			return false
		}
	}
	return true
}

// editStartupFile applies edit to the file at path. It refuses a symbolic
// link, because the link often points into a dotfiles repository that the
// CLI does not own, and a rename would replace the link with a file. A
// missing file is created only when create is set. Before the rename it
// reads the file again and stops when another program changed it.
func editStartupFile(path string, create bool, edit func([]byte) ([]byte, error)) (bool, error) {
	info, err := os.Lstat(path)
	perm := os.FileMode(0o600)
	existed := err == nil
	var current []byte
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if !create {
			return false, nil
		}
	case err != nil:
		return false, err
	case !info.Mode().IsRegular():
		return false, fmt.Errorf("%w: %s is not a regular file", ErrNotOwned, path)
	default:
		perm = info.Mode().Perm()
		if current, err = os.ReadFile(path); err != nil {
			return false, err
		}
	}
	next, err := edit(current)
	if err != nil {
		return false, fmt.Errorf("%s: %w", path, err)
	}
	if existed && bytes.Equal(next, current) {
		return false, nil
	}
	// The folder may be a link, such as a ~/.config/fish that GNU Stow
	// manages. Only the startup file itself must not be one.
	if err := ensureUserDir(filepath.Dir(path)); err != nil {
		return false, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".safedep-*")
	if err != nil {
		return false, err
	}
	if err := fillTemp(tmp, bytes.NewReader(next), perm); err != nil {
		return false, errors.Join(err, os.Remove(tmp.Name()))
	}
	again, err := os.ReadFile(path)
	if (err == nil) != existed || !bytes.Equal(again, current) {
		return false, errors.Join(fmt.Errorf("%w: %s", ErrChangedDuringEdit, path), os.Remove(tmp.Name()))
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return false, errors.Join(err, os.Remove(tmp.Name()))
	}
	return true, nil
}
