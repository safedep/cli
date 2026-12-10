// Package toolcache owns the user-mode install of SafeDep tools: one folder
// for each tool version in the user tool cache, a receipt for each tool that
// names every path the CLI wrote, the entries in the user link folder, and the
// PATH entry for that folder. Uninstall reads the receipt, so it removes
// exactly what an install wrote and nothing that another owner placed.
package toolcache

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/safedep/cli/internal/config"
)

// Layout holds the folders of the user install. UserLayout fills it for the
// current user. A test builds one over a temporary folder.
type Layout struct {
	// Tools is the user tool cache. Each tool has a folder, with one folder
	// for each version and the receipt of the tool.
	Tools string
	// Links is the user link folder that PATH names.
	Links string
	// Home is the home folder of the user.
	Home string
	// GOOS selects the platform rules. On windows the link folder holds
	// copies, because a symbolic link needs a privilege, and the user PATH
	// lives in the registry.
	GOOS string
	// Shell is the base name of the login shell, for example "zsh".
	Shell string
	// ZDotDir and XDGConfigHome locate the zsh and fish startup files when
	// the user sets them.
	ZDotDir       string
	XDGConfigHome string
}

// UserLayout returns the folders of the current user:
//
//	Linux:   $XDG_DATA_HOME/safedep/tools, links in ~/.local/bin
//	macOS:   ~/Library/Application Support/safedep/tools, links in ~/.local/bin
//	Windows: %LOCALAPPDATA%\safedep\tools, copies in %LOCALAPPDATA%\safedep\bin
func UserLayout() (Layout, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return Layout{}, fmt.Errorf("toolcache: home folder: %w", err)
	}
	l := Layout{
		Home:          home,
		GOOS:          runtime.GOOS,
		Shell:         filepath.Base(config.EnvVar("SHELL")),
		ZDotDir:       config.EnvVar("ZDOTDIR"),
		XDGConfigHome: config.EnvVar("XDG_CONFIG_HOME"),
	}
	switch l.GOOS {
	case "windows":
		local := config.EnvVar("LOCALAPPDATA")
		if local == "" {
			return Layout{}, errors.New("toolcache: LOCALAPPDATA is not set")
		}
		l.Tools = filepath.Join(local, "safedep", "tools")
		l.Links = filepath.Join(local, "safedep", "bin")
	case "darwin":
		l.Tools = filepath.Join(home, "Library", "Application Support", "safedep", "tools")
		l.Links = filepath.Join(home, ".local", "bin")
	default:
		data := config.EnvVar("XDG_DATA_HOME")
		if !filepath.IsAbs(data) {
			data = filepath.Join(home, ".local", "share")
		}
		l.Tools = filepath.Join(data, "safedep", "tools")
		l.Links = filepath.Join(home, ".local", "bin")
	}
	return l, nil
}

func (l Layout) windows() bool {
	return l.GOOS == "windows"
}

func (l Layout) toolDir(tool string) string {
	return filepath.Join(l.Tools, tool)
}

func (l Layout) versionDir(tool, version string) string {
	return filepath.Join(l.Tools, tool, version)
}

func (l Layout) receiptPath(tool string) string {
	return filepath.Join(l.Tools, tool, receiptFile)
}

// lockPath is the lock of the tool cache. A tool name has no dot, so the
// file never meets a tool folder.
func (l Layout) lockPath() string {
	return filepath.Join(l.Tools, "tools.lock")
}

// pathReceiptPath is the receipt of the PATH entry. It is shared by every
// tool, so removing one tool keeps the link folder on PATH for the others.
// A tool name has no dot, so the file never meets a tool folder.
func (l Layout) pathReceiptPath() string {
	return filepath.Join(l.Tools, "path.json")
}
