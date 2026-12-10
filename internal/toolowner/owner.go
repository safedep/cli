// Package toolowner finds every copy of a SafeDep tool on PATH and the owner
// of each one. A copy that safedep does not own stops a user-mode install:
// a second copy would leave shims and aliases that name the old binary, and
// the PATH order would decide which copy runs. The CLI never removes such a
// copy. It names the owner and the commands that remove it.
package toolowner

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/safedep/dry/log"

	"github.com/safedep/cli/internal/config"
	"github.com/safedep/cli/internal/toolcache"
)

// Owner is who may change a copy.
type Owner string

const (
	// OwnerSafedep is a copy that a receipt of the user tool cache names,
	// with the digest of the receipt.
	OwnerSafedep Owner = "safedep"
	// OwnerPackage is a copy that a package database of the OS owns, such
	// as the pmg MSI on Windows.
	OwnerPackage Owner = "package"
	// OwnerExternal is any other copy.
	OwnerExternal Owner = "external"
)

// Channel is how a copy got onto the machine.
type Channel string

const (
	ChannelSafedep  Channel = "safedep"
	ChannelHomebrew Channel = "homebrew"
	ChannelNPM      Channel = "npm"
	ChannelPNPM     Channel = "pnpm"
	ChannelBun      Channel = "bun"
	ChannelMSI      Channel = "msi"
	// ChannelRelease is a binary from a GitHub release in a folder that the
	// install script of the tool writes to.
	ChannelRelease Channel = "github-release"
	ChannelUnknown Channel = "unknown"
)

// Copy is one copy of a tool that PATH names.
type Copy struct {
	Tool string `json:"tool"`
	// Path is the entry in a PATH folder.
	Path    string  `json:"path"`
	Owner   Owner   `json:"owner"`
	Channel Channel `json:"channel"`
	// Package is the Homebrew formula or cask, or the npm package.
	Package string `json:"package,omitempty"`
	// Steps are the commands that remove the copy, in the order to run them.
	Steps []string `json:"steps,omitempty"`
}

// Env is what Find reads from the machine.
type Env struct {
	PATH         string
	GOOS         string
	Home         string
	ProgramFiles string
}

// CurrentEnv reads the PATH and the folders of the current process.
func CurrentEnv() (Env, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return Env{}, fmt.Errorf("toolowner: home folder: %w", err)
	}
	return Env{
		PATH:         config.EnvVar("PATH"),
		GOOS:         runtime.GOOS,
		Home:         home,
		ProgramFiles: config.EnvVar("ProgramFiles"),
	}, nil
}

// receipts is the part of the user tool cache that tells a copy of safedep
// from a copy of another owner.
type receipts interface {
	Owns(tool, path string) bool
}

var _ receipts = (*toolcache.Store)(nil)

// Finder finds the copies of tools on the PATH of Env.
type Finder struct {
	Env      Env
	Receipts receipts
}

// LinkFolderFinder returns a Finder over env whose PATH also names the user
// link folder of layout. A copy of another owner in that folder stops an
// install even when PATH lacks the folder.
func LinkFolderFinder(env Env, layout toolcache.Layout, store *toolcache.Store) Finder {
	sep := ":"
	if env.GOOS == "windows" {
		sep = ";"
	}
	env.PATH = strings.Join([]string{env.PATH, layout.Links}, sep)
	return Finder{Env: env, Receipts: store}
}

// Find returns each copy of each tool that a PATH folder holds, in PATH
// order. Two PATH folders that resolve to one folder give one copy, such as
// ~/.local/bin when it is a link to ~/bin. Two links in other folders give
// two copies, also when they reach one file: the receipt names one of them,
// and the other has another owner.
func (f Finder) Find(tools ...string) ([]Copy, error) {
	var copies []Copy
	for _, tool := range tools {
		seen := map[string]bool{}
		for _, candidate := range f.candidates(tool) {
			resolved, err := filepath.EvalSymlinks(candidate)
			if err != nil {
				return nil, fmt.Errorf("toolowner: resolve %s: %w", candidate, err)
			}
			dir, err := filepath.EvalSymlinks(filepath.Dir(candidate))
			if err != nil {
				return nil, fmt.Errorf("toolowner: resolve %s: %w", filepath.Dir(candidate), err)
			}
			key := filepath.Join(dir, filepath.Base(candidate))
			if f.windows() {
				key = strings.ToLower(key)
			}
			if seen[key] {
				continue
			}
			seen[key] = true
			c, err := f.classify(tool, candidate, resolved)
			if err != nil {
				return nil, err
			}
			copies = append(copies, c)
		}
	}
	return copies, nil
}

func (f Finder) windows() bool {
	return f.Env.GOOS == "windows"
}

// candidates lists the files named tool in the PATH folders. An empty or
// relative PATH entry names the working folder, which says nothing about
// an install, so it is skipped.
func (f Finder) candidates(tool string) []string {
	sep, names := ":", []string{tool}
	if f.windows() {
		sep, names = ";", []string{tool + ".exe", tool + ".cmd"}
	}
	dirs := strings.Split(f.Env.PATH, sep)
	if f.windows() {
		dirs = splitWindowsPath(f.Env.PATH)
	}
	var out []string
	for _, dir := range dirs {
		if !filepath.IsAbs(dir) {
			continue
		}
		for _, name := range names {
			p := filepath.Join(dir, name)
			info, err := os.Stat(p)
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			if !f.windows() && info.Mode().Perm()&0o111 == 0 {
				continue
			}
			out = append(out, p)
		}
	}
	return out
}

// splitWindowsPath splits a Windows PATH as Windows reads it, the same as
// filepath.SplitList on Windows: a ";" inside double quotes is part of the
// entry, and the quotes go.
func splitWindowsPath(list string) []string {
	var out []string
	start, quoted := 0, false
	for i := 0; i < len(list); i++ {
		switch {
		case list[i] == '"':
			quoted = !quoted
		case list[i] == ';' && !quoted:
			out = append(out, list[start:i])
			start = i + 1
		}
	}
	out = append(out, list[start:])
	for i, entry := range out {
		out[i] = strings.ReplaceAll(entry, `"`, "")
	}
	return out
}

// packageName matches a Homebrew formula or cask name that is safe to print
// in a command.
var packageName = regexp.MustCompile(`^[a-z0-9][a-z0-9@._+-]*$`)

func (f Finder) classify(tool, candidate, resolved string) (Copy, error) {
	c := Copy{Tool: tool, Path: candidate, Owner: OwnerExternal}
	if f.Receipts != nil && f.Receipts.Owns(tool, candidate) {
		c.Owner, c.Channel = OwnerSafedep, ChannelSafedep
		return c, nil
	}
	slash := slashPath(resolved)
	npmRef := f.npmReference(tool, candidate, slash)
	switch {
	case homebrewName(slash, "/Caskroom/", tool) != "":
		c.Channel, c.Package = ChannelHomebrew, homebrewName(slash, "/Caskroom/", tool)
		c.Steps = []string{"brew uninstall --cask " + c.Package}
	case homebrewName(slash, "/Cellar/", tool) != "":
		c.Channel, c.Package = ChannelHomebrew, homebrewName(slash, "/Cellar/", tool)
		c.Steps = []string{"brew uninstall " + c.Package}
	case npmRef != "":
		c.Channel, c.Package = npmManager(npmRef), "@safedep/"+tool
		c.Steps = []string{f.npmUninstall(c.Channel, c.Package, candidate, slash)}
	case f.windows() && f.Env.ProgramFiles != "" &&
		strings.EqualFold(slash, slashPath(filepath.Join(f.Env.ProgramFiles, "safedep", tool, tool+".exe"))):
		c.Owner, c.Channel = OwnerPackage, ChannelMSI
		c.Steps = []string{fmt.Sprintf("Uninstall %s in Settings, Apps, Installed apps. It needs an administrator.", tool)}
	case f.isReleaseCopy(tool, candidate, resolved):
		c.Channel = ChannelRelease
		c.Steps = []string{f.removeFile(candidate)}
	default:
		c.Channel = ChannelUnknown
		c.Steps = []string{f.removeFile(candidate)}
	}
	if tool == "pmg" {
		// The shims and aliases of pmg name this binary, so it must remove
		// them before its owner removes it.
		c.Steps = append([]string{f.run(candidate, "setup remove")}, c.Steps...)
	}
	return c, nil
}

// homebrewName returns the formula or cask folder name in a Cellar or a
// Caskroom path, such as "pmg" or "pmg@edge", or "".
func homebrewName(slash, root, tool string) string {
	_, rest, ok := strings.Cut(slash, root)
	if !ok {
		return ""
	}
	name, _, _ := strings.Cut(rest, "/")
	if (name != tool && !strings.HasPrefix(name, tool+"@")) || !packageName.MatchString(name) {
		return ""
	}
	return name
}

// npmReference returns the text that ties a copy to the npm package of
// tool: the resolved path, or for a script shim the path that the script
// runs. npm on Windows, and pnpm everywhere, write a script shim rather
// than a link. A copy that the user cannot read, such as a root-owned
// /usr/local/bin/pmg with mode 0711, has no reference. The install must
// still refuse it and name its remove step.
func (f Finder) npmReference(tool, candidate, slash string) string {
	pkg := "/node_modules/@safedep/" + tool
	if refersTo(slash, pkg) {
		return slash
	}
	head, err := readHead(candidate)
	if err != nil {
		log.Warnf("toolowner: no npm reference for %s: %v", candidate, err)
		return ""
	}
	if !strings.HasPrefix(head, "#!") && !strings.HasSuffix(strings.ToLower(candidate), ".cmd") {
		return ""
	}
	head = strings.ReplaceAll(head, `\`, "/")
	if refersTo(head, pkg) {
		return head + "\n" + slash
	}
	return ""
}

// refersTo matches the package folder of tool or of one of its platform
// packages, such as @safedep/pmg-linux-x64.
func refersTo(text, pkg string) bool {
	return strings.Contains(text, pkg+"/") || strings.Contains(text, pkg+"-")
}

// openFile opens a copy to read its head. A test replaces it to fail the
// open, as an unreadable copy does for a user that is not root.
var openFile = os.Open

func readHead(path string) (string, error) {
	f, err := openFile(path)
	if err != nil {
		return "", fmt.Errorf("toolowner: read %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()
	buf := make([]byte, 64<<10)
	n, err := io.ReadFull(f, buf)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return "", fmt.Errorf("toolowner: read %s: %w", path, err)
	}
	return string(buf[:n]), nil
}

func npmManager(ref string) Channel {
	switch {
	case strings.Contains(ref, "/.pnpm/") || strings.Contains(ref, "/pnpm/"):
		return ChannelPNPM
	case strings.Contains(ref, "/.bun/"):
		return ChannelBun
	}
	return ChannelNPM
}

// npmUninstall names the prefix of a global npm install, because the
// prefix that npm uses now can differ from the one of this copy, for
// example after nvm changes the Node.js version.
func (f Finder) npmUninstall(channel Channel, pkg, candidate, slash string) string {
	switch channel {
	case ChannelPNPM:
		return "pnpm remove -g " + pkg
	case ChannelBun:
		return "bun remove -g " + pkg
	}
	// npm puts a global bin at <prefix>/bin/<tool> on Unix and at
	// <prefix>\<tool>.cmd on Windows.
	prefix, _, ok := strings.Cut(slash, "/lib/node_modules/"+pkg)
	if f.windows() {
		prefix, ok = filepath.Dir(candidate), strings.HasSuffix(strings.ToLower(candidate), ".cmd")
	}
	if !ok || prefix == "" {
		return "npm uninstall -g " + pkg
	}
	quoted, ok := f.quote(prefix)
	if !ok {
		return "npm uninstall -g " + pkg
	}
	return "npm uninstall -g --prefix " + quoted + " " + pkg
}

// isReleaseCopy matches a plain file in a folder that the install script of
// pmg and vet writes to: ~/.local/bin when PATH has it, else
// /usr/local/bin. The script downloads the GitHub release archive.
func (f Finder) isReleaseCopy(tool, candidate, resolved string) bool {
	if f.windows() || candidate != resolved {
		return false
	}
	dir := filepath.Dir(candidate)
	return dir == "/usr/local/bin" || (f.Env.Home != "" && dir == filepath.Join(f.Env.Home, ".local", "bin"))
}

func (f Finder) removeFile(p string) string {
	quoted, ok := f.quote(p)
	if !ok {
		return "Delete the file " + strings.Map(visible, p)
	}
	if f.windows() {
		// -Path reads [ and ] as a wildcard, so C:\tools[1]\vet.exe would
		// match C:\tools1\vet.exe.
		return "Remove-Item -LiteralPath " + quoted
	}
	return "rm " + quoted
}

func (f Finder) run(p, args string) string {
	quoted, ok := f.quote(p)
	if !ok {
		return fmt.Sprintf("Run the copy at %s with the arguments: %s", strings.Map(visible, p), args)
	}
	if f.windows() {
		return "& " + quoted + " " + args
	}
	return quoted + " " + args
}

// quote quotes a path for a POSIX shell, or for PowerShell on Windows. A
// path with a control character gets no command, because a terminal would
// not show the command that a person copies.
func (f Finder) quote(p string) (string, bool) {
	if strings.IndexFunc(p, func(r rune) bool { return visible(r) != r }) >= 0 {
		return "", false
	}
	if f.windows() {
		return "'" + strings.ReplaceAll(p, "'", "''") + "'", true
	}
	return "'" + strings.ReplaceAll(p, "'", `'\''`) + "'", true
}

func visible(r rune) rune {
	if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
		return '?'
	}
	return r
}

// slashPath cleans a path with forward slashes, so one rule matches the
// paths of every OS.
func slashPath(p string) string {
	return path.Clean(strings.ReplaceAll(p, `\`, "/"))
}
