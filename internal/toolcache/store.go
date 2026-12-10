package toolcache

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/safedep/dry/safefile"
)

// Store installs and removes tools in the folders of a Layout.
type Store struct {
	layout Layout
	env    userEnv
	locked bool
}

// New returns a Store over layout. On Windows it edits the user PATH in the
// registry of the current user.
func New(layout Layout) *Store {
	return &Store{layout: layout, env: newUserEnv()}
}

// Release is one version of a tool, with files that the caller verified.
type Release struct {
	Tool    string
	Version string
	// Suite goes to the receipt. See Receipt.Suite.
	Suite string
	Files []File
}

// File is one file of a release.
type File struct {
	// Name is the file name in the version folder, such as "pmg" or
	// "pmg.exe". It is also the name in the user link folder.
	Name string
	// Source is the path of the verified file. Install copies it.
	Source string
	// Link puts the file in the user link folder.
	Link bool
}

func (r Release) check() error {
	if err := checkTool(r.Tool); err != nil {
		return err
	}
	if err := checkName("version", r.Version, versionPattern); err != nil {
		return err
	}
	if err := checkSuite(r.Suite); err != nil {
		return err
	}
	if len(r.Files) == 0 {
		return fmt.Errorf("%w: release %s %s has no file", ErrInvalidName, r.Tool, r.Version)
	}
	seen := map[string]bool{}
	for _, f := range r.Files {
		if err := CheckFileName(f.Name); err != nil {
			return err
		}
		// Windows folds case, so two names that differ only in case are one file.
		key := strings.ToLower(f.Name)
		if seen[key] {
			return fmt.Errorf("%w: file %q", ErrInvalidName, f.Name)
		}
		seen[key] = true
	}
	return nil
}

// Receipt returns the receipt of tool, or ErrNoReceipt.
func (s *Store) Receipt(tool string) (Receipt, error) {
	if err := checkTool(tool); err != nil {
		return Receipt{}, err
	}
	r, err := readReceipt(s.layout.receiptPath(tool))
	if err != nil {
		return Receipt{}, err
	}
	if r.Tool != tool {
		return Receipt{}, fmt.Errorf("%w: receipt of %s names %q", ErrInvalidReceipt, tool, r.Tool)
	}
	return r, nil
}

// Tools returns the name of each tool that has a receipt, sorted. A tool
// cache that does not exist has none.
func (s *Store) Tools() ([]string, error) {
	entries, err := os.ReadDir(s.layout.Tools)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var tools []string
	for _, e := range entries {
		if !e.IsDir() || checkTool(e.Name()) != nil || !exists(s.layout.receiptPath(e.Name())) {
			continue
		}
		tools = append(tools, e.Name())
	}
	return tools, nil
}

// Install puts rel in its version folder, writes the receipt, and points the
// user links at the new files. It reports whether it changed anything: a
// second Install of the same release changes nothing on disk.
//
// The receipt is written before the links, so a crash leaves a receipt that
// names every path that exists. Files of an earlier version go after the
// links switch. A link path that holds a file of another owner stops the
// install with ErrNotOwned before it writes a tool file, a receipt or a link.
func (s *Store) Install(rel Release) (bool, error) {
	if err := rel.check(); err != nil {
		return false, err
	}
	unlock, err := s.lock()
	if err != nil {
		return false, err
	}
	defer unlock()
	old, err := s.Receipt(rel.Tool)
	if err != nil && !errors.Is(err, ErrNoReceipt) {
		return false, err
	}

	verDir := s.layout.versionDir(rel.Tool, rel.Version)
	files := make([]Action, 0, len(rel.Files))
	var links []Action
	for _, f := range rel.Files {
		digest, err := fileDigest(f.Source)
		if err != nil {
			return false, fmt.Errorf("toolcache: read %s: %w", f.Source, err)
		}
		file := Action{Kind: ActionFile, Path: filepath.Join(verDir, f.Name), SHA256: digest}
		files = append(files, file)
		if f.Link {
			links = append(links, s.linkAction(file, f.Name))
		}
	}
	for _, l := range links {
		if err := s.checkLink(rel.Tool, l, old); err != nil {
			return false, err
		}
	}
	s.removeOldCopies(old)

	changed := false
	for _, dir := range []string{s.layout.Tools, s.layout.toolDir(rel.Tool), verDir} {
		made, err := safefile.MkdirPrivate(dir)
		if err != nil {
			return changed, notOwned(err)
		}
		changed = changed || made
	}
	for i, f := range rel.Files {
		placed, err := placeFile(files[i].Path, f.Source, files[i].SHA256, !s.layout.windows())
		if err != nil {
			return changed, err
		}
		changed = changed || placed
	}

	actions := append([]Action{{Kind: ActionDir, Path: verDir}}, files...)
	actions = append(actions, links...)
	var setup []Action
	for _, a := range old.Actions {
		if a.Kind == ActionSetup {
			setup = append(setup, a)
		}
	}
	stale := staleActions(old.Actions, actions)
	replaced := replacedLinks(old.Actions, actions)
	r := Receipt{Format: ReceiptFormat, Tool: rel.Tool, Version: rel.Version, Suite: rel.Suite, Owner: OwnerSafedep}
	// Setup actions stay last in each receipt that Install writes. Uninstall
	// works in reverse order, so it undoes them while a link still runs the
	// tool, also after an update that failed half way.
	r.Actions = slices.Concat(actions, stale, replaced, setup)
	wrote, err := writeReceipt(s.layout.receiptPath(rel.Tool), r)
	if err != nil {
		return changed, err
	}
	changed = changed || wrote

	if len(links) > 0 {
		if err := ensureUserDir(s.layout.Links); err != nil {
			return changed, err
		}
	}
	for _, l := range links {
		wrote, err := s.writeLink(l, rel.Tool, old)
		if err != nil {
			return changed, err
		}
		changed = changed || wrote
	}

	if len(stale) == 0 && len(replaced) == 0 {
		return changed, nil
	}
	_, kept, remaining, err := s.undoAll(rel.Tool, stale, nil)
	r.Actions = slices.Concat(actions, kept, remaining, setup)
	_, werr := writeReceipt(s.layout.receiptPath(rel.Tool), r)
	return true, errors.Join(err, werr)
}

// replacedLinks returns the link and copy actions of an earlier install
// whose path gets another target or other bytes. The receipt names both
// until the new link or copy is in place, so the old one stays safedep's
// when the replace fails or the CLI stops between the receipt and the link.
func replacedLinks(old, current []Action) []Action {
	var replaced []Action
	for _, a := range old {
		if a.Kind != ActionLink && a.Kind != ActionCopy {
			continue
		}
		if slices.ContainsFunc(current, func(b Action) bool {
			return b.Kind == a.Kind && b.Path == a.Path && (b.Target != a.Target || b.SHA256 != a.SHA256)
		}) {
			replaced = append(replaced, a)
		}
	}
	return replaced
}

func staleActions(old, current []Action) []Action {
	var stale []Action
	for _, a := range old {
		if a.Kind == ActionSetup {
			continue
		}
		if !slices.ContainsFunc(current, func(b Action) bool { return b.Path == a.Path }) {
			stale = append(stale, a)
		}
	}
	return stale
}

// RecordSetup adds a tool command that the CLI ran to the receipt of tool,
// so uninstall can undo it. It writes nothing when the receipt has it.
func (s *Store) RecordSetup(tool string, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("toolcache: record setup of %s: no arguments", tool)
	}
	unlock, err := s.lock()
	if err != nil {
		return err
	}
	defer unlock()
	r, err := s.Receipt(tool)
	if err != nil {
		return err
	}
	a := Action{Kind: ActionSetup, Args: slices.Clone(args)}
	if containsAction(r.Actions, a) {
		return nil
	}
	r.Actions = append(r.Actions, a)
	_, err = writeReceipt(s.layout.receiptPath(tool), r)
	return err
}

// RecordSuite sets the suite of the receipt of tool when the receipt names
// version. It returns ErrReceiptChanged when another run changed the version.
// The caller checks that the suite names that version.
func (s *Store) RecordSuite(tool, version, suite string) error {
	if err := checkSuite(suite); err != nil {
		return err
	}
	unlock, err := s.lock()
	if err != nil {
		return err
	}
	defer unlock()
	r, err := s.Receipt(tool)
	if err != nil {
		return err
	}
	if r.Version != version {
		return fmt.Errorf("%w: %s is at %s, not %s", ErrReceiptChanged, tool, r.Version, version)
	}
	r.Suite = suite
	r.Format = ReceiptFormat
	_, err = writeReceipt(s.layout.receiptPath(tool), r)
	return err
}

// UninstallResult lists what Uninstall removed, and what the receipt names
// but Uninstall left: a link or a copy that another owner changed, or a
// folder that holds files the CLI did not place.
type UninstallResult struct {
	Removed []string
	Kept    []string
	// Leftover lists each copy of the running CLI that moved aside on
	// Windows and that the CLI could not delete. A person deletes it after
	// the CLI exits.
	Leftover []string
}

// Uninstall undoes the receipt of tool in reverse order. It hands each setup
// action to undoSetup first, while the tool binary is still there. When an
// action fails, the receipt keeps the actions not yet undone, so a second
// run continues. It returns ErrNoReceipt when tool has no receipt.
//
// undoSetup runs under the lock of the tool cache. It must not take the lock
// again or run a safedep tool command, or it waits forever.
func (s *Store) Uninstall(tool string, undoSetup func(Action) error) (UninstallResult, error) {
	unlock, err := s.lock()
	if err != nil {
		return UninstallResult{}, err
	}
	defer unlock()
	r, err := s.Receipt(tool)
	if err != nil {
		return UninstallResult{}, err
	}
	res, _, remaining, err := s.undoAll(tool, r.Actions, undoSetup)
	if err != nil {
		r.Actions = remaining
		_, werr := writeReceipt(s.layout.receiptPath(tool), r)
		return res, errors.Join(err, werr)
	}
	if err := removeReceipt(s.layout.receiptPath(tool)); err != nil {
		return res, err
	}
	if err := os.Remove(s.layout.toolDir(tool)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		res.Kept = append(res.Kept, s.layout.toolDir(tool))
	}
	return res, nil
}

// undoAll undoes actions from the last to the first. A setup action goes to
// setup. Without setup, a setup action is an error. It returns the actions
// that it kept and, after an error, the actions not yet undone, the failed
// one included, so the receipt never names an action that is undone.
func (s *Store) undoAll(tool string, actions []Action, setup func(Action) error) (UninstallResult, []Action, []Action, error) {
	var res UninstallResult
	var kept []Action
	for i := len(actions) - 1; i >= 0; i-- {
		a := actions[i]
		var err error
		switch {
		case a.Kind == ActionSetup && setup == nil:
			err = fmt.Errorf("toolcache: setup action %v of %s has no undo", a.Args, tool)
		case a.Kind == ActionSetup:
			err = setup(a)
		default:
			var removed bool
			var leftover string
			removed, leftover, err = s.undo(tool, a)
			if removed {
				res.Removed = append(res.Removed, a.Path)
			}
			if leftover != "" {
				res.Leftover = append(res.Leftover, leftover)
			} else if err == nil && exists(a.Path) {
				kept = append(kept, a)
			}
		}
		if err != nil {
			return res.withKept(kept), kept, slices.Clone(actions[:i+1]), err
		}
	}
	kept = slices.DeleteFunc(kept, func(a Action) bool { return !exists(a.Path) })
	return res.withKept(kept), kept, nil, nil
}

// withKept lists the paths of kept. Two copy actions can name one path, and
// a later one can remove it, so a path is kept only while it exists.
func (r UninstallResult) withKept(kept []Action) UninstallResult {
	for _, a := range kept {
		if exists(a.Path) && !slices.Contains(r.Kept, a.Path) {
			r.Kept = append(r.Kept, a.Path)
		}
	}
	return r
}

// undo removes the path of one action. It checks the path again, because a
// receipt is a file in the home folder that anything running as the user
// can edit. It returns false for a path that it leaves.
func (s *Store) undo(tool string, a Action) (bool, string, error) {
	toolDir := s.layout.toolDir(tool)
	switch a.Kind {
	case ActionFile:
		if !safefile.Within(toolDir, a.Path) || a.Path == toolDir {
			return false, "", fmt.Errorf("%w: %s is outside %s", ErrInvalidReceipt, a.Path, toolDir)
		}
		owns, err := s.ownsFile(tool, a)
		if err != nil || !owns {
			return false, "", err
		}
		removed, err := removeIn(toolDir, a.Path)
		return removed, "", err
	case ActionDir:
		if !safefile.Within(toolDir, a.Path) || a.Path == toolDir {
			return false, "", fmt.Errorf("%w: %s is outside %s", ErrInvalidReceipt, a.Path, toolDir)
		}
		if !s.resolvesInToolDir(tool, a.Path) {
			return false, "", nil
		}
		// A person can put a file where the CLI made a folder. The file is
		// not the CLI's, so it stays.
		if info, err := os.Lstat(a.Path); err == nil && !info.IsDir() {
			return false, "", nil
		}
		removed, err := removeIn(toolDir, a.Path)
		if err != nil && hasEntries(a.Path) {
			// A folder with files that the CLI did not place stays.
			return false, "", nil
		}
		return removed, "", err
	case ActionLink, ActionCopy:
		if filepath.Dir(a.Path) != s.layout.Links {
			return false, "", fmt.Errorf("%w: %s is outside %s", ErrInvalidReceipt, a.Path, s.layout.Links)
		}
		owns, err := s.ownsRecordedLink(tool, a)
		if err != nil || !owns {
			return false, "", err
		}
		if a.Kind == ActionCopy && s.layout.windows() && s.runs(a.Path) {
			return removeRunningCopy(a.Path)
		}
		removed, err := removeIn(s.layout.Links, a.Path)
		return removed, "", err
	default:
		return false, "", fmt.Errorf("%w: a tool receipt names a %s action", ErrInvalidReceipt, a.Kind)
	}
}

// ownsFile reports whether the path of a file action holds the file that the
// CLI placed: a regular file with the recorded digest, reached through
// folders inside the tool folder. A person can replace the file, or a
// version folder with a link to another folder. Uninstall keeps both. A
// file that it cannot read is an error, so the receipt stays and a later
// uninstall can remove the file.
func (s *Store) ownsFile(tool string, a Action) (bool, error) {
	dir := filepath.Dir(a.Path)
	if !s.resolvesInToolDir(tool, dir) {
		return false, nil
	}
	// A person can put a file where the version folder was. No cached file
	// is under it then.
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		return false, nil
	}
	digest, err := regularDigest(a.Path)
	if errors.Is(err, ErrNotOwned) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return digest != "" && digest == a.SHA256, nil
}

func hasEntries(path string) bool {
	entries, err := os.ReadDir(path)
	return err == nil && len(entries) > 0
}

// resolvesInToolDir reports whether path, after the links in it resolve, is
// still inside the tool folder. The home folder itself can be a link, such as
// /var on macOS, so both sides resolve.
func (s *Store) resolvesInToolDir(tool, path string) bool {
	root, err := filepath.EvalSymlinks(s.layout.toolDir(tool))
	if err != nil {
		return false
	}
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&fs.ModeSymlink != 0 {
		return false
	}
	resolved, err := filepath.EvalSymlinks(path)
	return err == nil && safefile.Within(root, resolved)
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// placeFile copies src to dest and checks the digest of the bytes that it
// copied before they replace dest, because src can change after the caller
// verified it. A failed check leaves a working copy at dest in place. It writes
// nothing when dest already holds those bytes and, with checkMode, the mode
// 0700. Go on Windows reports 0666 or 0444 for any file, so a Windows
// layout compares the bytes only.
func placeFile(dest, src, digest string, checkMode bool) (bool, error) {
	info, err := os.Lstat(dest)
	switch {
	case err == nil && info.IsDir():
		return false, fmt.Errorf("%w: %s is a folder", ErrNotOwned, dest)
	case err == nil && info.Mode().IsRegular() && (!checkMode || info.Mode().Perm() == 0o700):
		current, derr := fileDigest(dest)
		if derr != nil {
			return false, derr
		}
		if current == digest {
			return false, nil
		}
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return false, err
	}

	in, err := os.Open(src)
	if err != nil {
		return false, err
	}
	defer func() { _ = in.Close() }()
	h := sha256.New()
	err = safefile.WriteFileFrom(dest, io.TeeReader(in, h), 0o700, func() error {
		if hex.EncodeToString(h.Sum(nil)) != digest {
			return fmt.Errorf("toolcache: %s changed while it was copied", src)
		}
		return nil
	})
	return err == nil, err
}

// VerifiedFile returns the path of the file name in the version folder that
// the receipt of tool names. It returns false when the receipt does not
// name that file, or when the file no longer has the digest of the receipt.
func (s *Store) VerifiedFile(tool, name string) (string, bool) {
	r, err := s.Receipt(tool)
	if err != nil {
		return "", false
	}
	path := filepath.Join(s.layout.versionDir(tool, r.Version), name)
	for _, a := range r.Actions {
		if a.Kind == ActionFile && a.Path == path {
			owns, err := s.ownsFile(tool, a)
			if err != nil || !owns {
				return "", false
			}
			return path, true
		}
	}
	return "", false
}

// CheckFiles reports whether each file of the receipt of tool is in its
// version folder, and whether each one has the digest of the receipt. On
// Windows the link folder holds a copy, so the copy alone does not show that
// the cached file is there.
func (s *Store) CheckFiles(tool string) (present, intact bool) {
	r, err := s.Receipt(tool)
	if err != nil {
		return false, false
	}
	present, intact = true, true
	for _, a := range r.Actions {
		if a.Kind != ActionFile {
			continue
		}
		if _, err := os.Lstat(a.Path); err != nil {
			present = false
		}
		if owns, err := s.ownsFile(tool, a); err != nil || !owns {
			intact = false
		}
	}
	return present, intact
}

// Owns reports whether path, an entry that PATH names, is the link or the
// copy that the receipt of tool names, whether a link still points at the
// file of the receipt, and whether that file still has the digest of the
// receipt. Any other copy belongs to another owner.
func (s *Store) Owns(tool, path string) bool {
	r, err := s.Receipt(tool)
	if err != nil {
		return false
	}
	path = filepath.Clean(path)
	for _, a := range r.Actions {
		if a.Kind != ActionLink && a.Kind != ActionCopy {
			continue
		}
		// During an update the receipt names the old and the new link, so
		// another link action can still match.
		if !s.samePath(a.Path, path) {
			continue
		}
		// A copy that Owns cannot read has no proven owner, so it is not
		// reported as the copy of tool.
		if owns, err := s.ownsRecordedLink(tool, a); err != nil || !owns {
			continue
		}
		if a.Kind == ActionCopy {
			return true
		}
		for _, f := range r.Actions {
			if f.Kind == ActionFile && f.Path == a.Target {
				digest, err := regularDigest(f.Path)
				return err == nil && digest == f.SHA256
			}
		}
	}
	return false
}

// Holds reports whether path is a file of tool in the user tool cache, or the
// link or the copy that the receipt of tool names. A running CLI that an
// update replaced runs from a file that the update removed, and
// os.Executable still names that file. Holds accepts it in the tool folder.
func (s *Store) Holds(tool, path string) bool {
	if resolved, err := filepath.EvalSymlinks(path); err == nil && s.resolvesInToolDir(tool, resolved) {
		return true
	}
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) && s.namesToolDir(tool, path) {
		return true
	}
	return s.Owns(tool, path)
}

func (s *Store) namesToolDir(tool, path string) bool {
	dir := s.layout.toolDir(tool)
	if safefile.Within(dir, filepath.Clean(path)) {
		return true
	}
	root, err := filepath.EvalSymlinks(dir)
	return err == nil && safefile.Within(root, filepath.Clean(path))
}

// samePath also accepts two paths that reach one directory entry, such as
// ~/.local/bin/pmg and ~/bin/pmg when ~/.local/bin is a link to ~/bin.
// PATH can name either folder.
func (s *Store) samePath(a, b string) bool {
	if a == b || s.layout.windows() && strings.EqualFold(a, b) {
		return true
	}
	ai, err := os.Lstat(a)
	if err != nil {
		return false
	}
	bi, err := os.Lstat(b)
	return err == nil && os.SameFile(ai, bi)
}

// notOwned reports a path that safefile refuses, such as a symbolic link
// where the cache expects a file, as ErrNotOwned. Uninstall and the PATH
// check keep such a path in the receipt instead of failing.
func notOwned(err error) error {
	var unsafe *safefile.UnsafeFileError
	if errors.As(err, &unsafe) {
		return fmt.Errorf("%w: %w", ErrNotOwned, err)
	}
	return err
}

// regularDigest returns the digest of a regular file, or "" when the path
// does not exist. Any other kind of file gives ErrNotOwned.
func regularDigest(path string) (string, error) {
	digest, err := fileDigest(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	return digest, notOwned(err)
}

// fileDigest reads a file for its digest. A test replaces it to fail a read,
// which a file with no read permission does.
var fileDigest = safefile.SHA256

// removeIn removes one file or link in a folder. A test replaces it to fail
// a removal, which Windows does when a program holds the file open.
var removeIn = safefile.RemoveIn

// InstallTime returns the time when the CLI last wrote a file in the version
// folder of r, or the zero time when the folder does not exist.
func (s *Store) InstallTime(r Receipt) (time.Time, error) {
	if err := checkTool(r.Tool); err != nil {
		return time.Time{}, err
	}
	if err := checkName("version", r.Version, versionPattern); err != nil {
		return time.Time{}, err
	}
	info, err := os.Lstat(s.layout.versionDir(r.Tool, r.Version))
	if errors.Is(err, fs.ErrNotExist) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	return info.ModTime(), nil
}
