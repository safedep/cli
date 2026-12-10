package toolcache

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"

	"github.com/safedep/dry/safefile"
)

// ReceiptFormat is the receipt format that this CLI writes. A CLI reads every
// format up to its own and refuses a newer one, because a newer receipt can
// name an action that this CLI cannot undo. Format 2 adds the suite.
const ReceiptFormat = 2

// OwnerSafedep is the owner of every tool that a user receipt names.
const OwnerSafedep = "safedep"

const receiptFile = "receipt.json"

// ActionKind names one kind of change that the CLI made.
type ActionKind string

const (
	// ActionDir is a folder that the CLI created in the user tool cache.
	ActionDir ActionKind = "dir"
	// ActionFile is a file that the CLI placed in a version folder.
	ActionFile ActionKind = "file"
	// ActionLink is a symbolic link in the user link folder.
	ActionLink ActionKind = "link"
	// ActionCopy is a copy of a file in the user link folder, on Windows.
	ActionCopy ActionKind = "copy"
	// ActionSetup is a command of the tool that the CLI ran, such as
	// "setup install". Uninstall hands it back to the caller to undo.
	ActionSetup ActionKind = "setup"
	// ActionRCBlock is the marked PATH block in a shell startup file.
	ActionRCBlock ActionKind = "rc_block"
	// ActionUserPath is the entry that the CLI added to the user PATH in
	// the Windows registry.
	ActionUserPath ActionKind = "user_path"
)

// Action is one change that the CLI made. Path is absolute.
type Action struct {
	Kind   ActionKind `json:"kind"`
	Path   string     `json:"path,omitempty"`
	Target string     `json:"target,omitempty"`
	SHA256 string     `json:"sha256,omitempty"`
	Args   []string   `json:"args,omitempty"`
}

// Receipt records what the CLI wrote for one tool.
type Receipt struct {
	Format  int    `json:"format"`
	Tool    string `json:"tool"`
	Version string `json:"version"`
	// Suite is the suite of the tool manifest that names Version as the
	// version of the tool. It is empty for any other version.
	Suite   string   `json:"suite,omitempty"`
	Owner   string   `json:"owner"`
	Actions []Action `json:"actions"`
}

var (
	// ErrInvalidName is returned for a tool, version or file name that
	// could leave its folder.
	ErrInvalidName = errors.New("toolcache: invalid name")
	// ErrInvalidReceipt is returned for a receipt that does not parse or
	// names an action that this CLI does not know.
	ErrInvalidReceipt = errors.New("toolcache: invalid receipt")
	// ErrReceiptTooNew is returned for a receipt of a newer CLI.
	ErrReceiptTooNew = errors.New("toolcache: receipt format is newer than this CLI")
	// ErrNoReceipt is returned when the CLI has no receipt for a tool.
	ErrNoReceipt = errors.New("toolcache: no receipt")
	// ErrReceiptChanged is returned when the receipt no longer names the
	// version that the caller read before, because another run changed it.
	ErrReceiptChanged = errors.New("toolcache: another run changed the receipt")
	// ErrNotOwned is returned when a path that the CLI would write holds a
	// file that another owner placed. The CLI never follows or replaces such
	// a path.
	ErrNotOwned = errors.New("toolcache: path is not owned by safedep")
)

// The names come from the manifest and the command line, and each one
// becomes a path segment. The patterns admit no separator, and a version or
// a file name starts with a character that "." and ".." cannot match.
var (
	toolPattern    = regexp.MustCompile(`^[a-z][a-z0-9-]{0,63}$`)
	versionPattern = regexp.MustCompile(`^v?[0-9][0-9A-Za-z.+_-]{0,127}$`)
	filePattern    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,127}$`)
	digestPattern  = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// CheckFileName returns ErrInvalidName for a file name that a release may not hold.
func CheckFileName(name string) error {
	if err := checkName("file", name, filePattern); err != nil {
		return err
	}
	if name == receiptFile {
		return fmt.Errorf("%w: file %q", ErrInvalidName, name)
	}
	return nil
}

func checkName(kind, name string, pattern *regexp.Regexp) error {
	if !pattern.MatchString(name) {
		return fmt.Errorf("%w: %s %q", ErrInvalidName, kind, name)
	}
	return nil
}

func checkSuite(suite string) error {
	if suite == "" {
		return nil
	}
	return checkName("suite", suite, versionPattern)
}

func checkTool(tool string) error {
	return checkName("tool", tool, toolPattern)
}

// parseReceipt reads a receipt and checks each field, so a damaged or
// hand-edited receipt never steers a remove.
func parseReceipt(data []byte) (Receipt, error) {
	var r Receipt
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return Receipt{}, fmt.Errorf("%w: %w", ErrInvalidReceipt, err)
	}
	if dec.More() {
		return Receipt{}, fmt.Errorf("%w: data after the receipt", ErrInvalidReceipt)
	}
	if r.Format > ReceiptFormat {
		return Receipt{}, fmt.Errorf("%w: format %d", ErrReceiptTooNew, r.Format)
	}
	if r.Format < 1 {
		return Receipt{}, fmt.Errorf("%w: format %d", ErrInvalidReceipt, r.Format)
	}
	if r.Tool != "" || r.Version != "" {
		if err := checkTool(r.Tool); err != nil {
			return Receipt{}, fmt.Errorf("%w: %w", ErrInvalidReceipt, err)
		}
		if err := checkName("version", r.Version, versionPattern); err != nil {
			return Receipt{}, fmt.Errorf("%w: %w", ErrInvalidReceipt, err)
		}
		if r.Owner != OwnerSafedep {
			return Receipt{}, fmt.Errorf("%w: owner %q", ErrInvalidReceipt, r.Owner)
		}
	}
	if err := checkSuite(r.Suite); err != nil {
		return Receipt{}, fmt.Errorf("%w: %w", ErrInvalidReceipt, err)
	}
	for _, a := range r.Actions {
		if err := checkAction(a); err != nil {
			return Receipt{}, fmt.Errorf("%w: %w", ErrInvalidReceipt, err)
		}
	}
	return r, nil
}

func checkAction(a Action) error {
	switch a.Kind {
	case ActionSetup:
		if len(a.Args) == 0 {
			return errors.New("setup action with no arguments")
		}
		return nil
	case ActionDir, ActionFile, ActionLink, ActionCopy, ActionRCBlock, ActionUserPath:
	default:
		return fmt.Errorf("unknown action %q", a.Kind)
	}
	if !filepath.IsAbs(a.Path) || filepath.Clean(a.Path) != a.Path {
		return fmt.Errorf("%s action with path %q", a.Kind, a.Path)
	}
	if (a.Kind == ActionFile || a.Kind == ActionCopy) && !digestPattern.MatchString(a.SHA256) {
		return fmt.Errorf("%s action with digest %q", a.Kind, a.SHA256)
	}
	if a.Kind == ActionLink && (!filepath.IsAbs(a.Target) || filepath.Clean(a.Target) != a.Target) {
		return fmt.Errorf("link action with target %q", a.Target)
	}
	return nil
}

func encodeReceipt(r Receipt) ([]byte, error) {
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

// readReceipt returns ErrNoReceipt when the file does not exist.
func readReceipt(path string) (Receipt, error) {
	data, err := safefile.ReadRegular(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Receipt{}, ErrNoReceipt
	}
	if err != nil {
		return Receipt{}, notOwned(err)
	}
	r, err := parseReceipt(data)
	if err != nil {
		return Receipt{}, fmt.Errorf("%s: %w", path, err)
	}
	return r, nil
}

// writeReceipt writes nothing when the file already holds the same bytes, so
// a repeated install leaves the receipt untouched.
func writeReceipt(path string, r Receipt) (bool, error) {
	data, err := encodeReceipt(r)
	if err != nil {
		return false, err
	}
	current, err := safefile.ReadRegular(path)
	switch {
	case err == nil && bytes.Equal(current, data):
		return false, nil
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return false, notOwned(err)
	}
	return true, safefile.WriteFile(path, data, 0o600)
}

func removeReceipt(path string) error {
	err := os.Remove(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

func containsAction(actions []Action, a Action) bool {
	return slices.ContainsFunc(actions, func(b Action) bool {
		return b.Kind == a.Kind && b.Path == a.Path && b.Target == a.Target &&
			b.SHA256 == a.SHA256 && slices.Equal(b.Args, a.Args)
	})
}
