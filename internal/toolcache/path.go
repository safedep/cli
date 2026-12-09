package toolcache

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
)

// ErrNoStartupFile is returned on macOS and Linux when the user has no
// startup file of zsh, bash or fish and another login shell. The caller
// then shows the PATH line to add by hand.
var ErrNoStartupFile = errors.New("toolcache: no startup file of zsh, bash or fish")

// PathResult names what EnsurePath or RemovePath did.
type PathResult struct {
	// Changed names each startup file that the call edited, or the link
	// folder when the Windows user PATH changed.
	Changed []string
	// Kept names each startup file that the call could not edit safely: a
	// symbolic link, a file with an unmatched marker, or one that changed
	// during the edit. The error of the call says why.
	Kept []string
}

// EnsurePath puts the user link folder on the PATH of new shells: a marked
// block in the shell startup files on macOS and Linux, and the user PATH in
// the registry on Windows. A shell that runs already keeps its PATH. It
// edits every startup file that it can, and joins the errors of the others.
// The receipt of the PATH entry names a startup file after its edit, so a
// file that the CLI did not edit never blocks RemovePath.
func (s *Store) EnsurePath() (PathResult, error) {
	r, err := s.pathReceipt()
	if err != nil {
		return PathResult{}, err
	}
	if s.layout.windows() {
		return s.ensureUserPath(r)
	}
	files, err := s.layout.startupFiles()
	if err != nil {
		return PathResult{}, err
	}
	if len(files) == 0 {
		return PathResult{}, ErrNoStartupFile
	}
	var res PathResult
	var errs []error
	done := slices.Clone(r.Actions)
	for _, f := range files {
		edited, err := editStartupFile(f.path, true, func(c []byte) ([]byte, error) { return withBlock(c, f.block) })
		if err != nil {
			res.Kept = append(res.Kept, f.path)
			errs = append(errs, err)
			continue
		}
		if edited {
			res.Changed = append(res.Changed, f.path)
		}
		if a := (Action{Kind: ActionRCBlock, Path: f.path}); !containsAction(done, a) {
			done = append(done, a)
		}
	}
	if _, err := s.writePathReceipt(r, done); err != nil {
		errs = append(errs, err)
	}
	return res, errors.Join(errs...)
}

func (s *Store) ensureUserPath(r Receipt) (PathResult, error) {
	if s.env == nil {
		return PathResult{}, errors.New("toolcache: no access to the user PATH")
	}
	list, err := s.env.Path()
	if err != nil {
		return PathResult{}, err
	}
	next, added := addPathEntry(list, s.layout.Links)
	if !added {
		return PathResult{}, nil
	}
	a := Action{Kind: ActionUserPath, Path: s.layout.Links}
	planned := slices.Clone(r.Actions)
	if !containsAction(planned, a) {
		planned = append(planned, a)
	}
	// The entry is recorded before the registry write: a user PATH entry
	// that RemovePath does not find is harmless, an unrecorded one stays.
	if _, err := s.writePathReceipt(r, planned); err != nil {
		return PathResult{}, err
	}
	if err := s.env.SetPath(next); err != nil {
		return PathResult{}, err
	}
	return PathResult{Changed: []string{s.layout.Links}}, s.env.Broadcast()
}

// RemovePath undoes each change that the receipt of the PATH entry names:
// it drops the marked block from each startup file and the entry from the
// Windows user PATH. A user PATH entry that was there before EnsurePath is
// not in the receipt, so it stays. A startup file that it cannot edit safely
// is kept, and the receipt goes, because a later run cannot edit it either.
// After any other error the receipt keeps the changes not yet undone.
func (s *Store) RemovePath() (PathResult, error) {
	r, err := s.pathReceipt()
	if err != nil {
		return PathResult{}, err
	}
	var res PathResult
	var errs []error
	var left []Action
	for i := len(r.Actions) - 1; i >= 0; i-- {
		a := r.Actions[i]
		var edited bool
		switch a.Kind {
		case ActionRCBlock:
			if !slices.Contains([]string{".zshrc", ".bashrc", ".bash_profile", "config.fish"}, filepath.Base(a.Path)) {
				return res, fmt.Errorf("%w: %s is not a shell startup file", ErrInvalidReceipt, a.Path)
			}
			edited, err = editStartupFile(a.Path, false, withoutBlock)
			if errors.Is(err, ErrNotOwned) || errors.Is(err, ErrBrokenBlock) {
				res.Kept = append(res.Kept, a.Path)
				continue
			}
		case ActionUserPath:
			edited, err = s.removeUserPath(a.Path)
		default:
			return res, fmt.Errorf("%w: the PATH receipt names a %s action", ErrInvalidReceipt, a.Kind)
		}
		if err != nil {
			errs = append(errs, err)
			left = append([]Action{a}, left...)
			continue
		}
		if edited {
			res.Changed = append(res.Changed, a.Path)
		}
	}
	if len(r.Actions) == 0 {
		return res, nil
	}
	if len(errs) > 0 {
		r.Actions = left
		_, err := writeReceipt(s.layout.pathReceiptPath(), r)
		return res, errors.Join(append(errs, err)...)
	}
	return res, removeReceipt(s.layout.pathReceiptPath())
}

func (s *Store) removeUserPath(entry string) (bool, error) {
	if s.env == nil {
		return false, errors.New("toolcache: no access to the user PATH")
	}
	list, err := s.env.Path()
	if err != nil {
		return false, err
	}
	next, removed := removePathEntry(list, entry)
	if !removed {
		return false, nil
	}
	if err := s.env.SetPath(next); err != nil {
		return false, err
	}
	return true, s.env.Broadcast()
}

func (s *Store) pathReceipt() (Receipt, error) {
	r, err := readReceipt(s.layout.pathReceiptPath())
	if errors.Is(err, ErrNoReceipt) {
		return Receipt{Format: ReceiptFormat}, nil
	}
	if err != nil {
		return Receipt{}, err
	}
	if r.Tool != "" {
		return Receipt{}, fmt.Errorf("%w: the PATH receipt names the tool %q", ErrInvalidReceipt, r.Tool)
	}
	return r, nil
}

func (s *Store) writePathReceipt(r Receipt, actions []Action) (bool, error) {
	if len(actions) == len(r.Actions) {
		return false, nil
	}
	if _, err := ensureDir(s.layout.Tools); err != nil {
		return false, err
	}
	r.Format = ReceiptFormat
	r.Actions = actions
	return writeReceipt(s.layout.pathReceiptPath(), r)
}
