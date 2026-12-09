package toolcache

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
)

// EnsurePath puts the user link folder on the PATH of new shells: a marked
// block in the shell startup files on macOS and Linux, and the user PATH in
// the registry on Windows. A shell that runs already keeps its PATH. The
// receipt of the PATH entry names each change before the CLI makes it, so
// RemovePath can undo a change that a crash cut short. It reports whether it
// changed anything.
func (s *Store) EnsurePath() (bool, error) {
	r, err := s.pathReceipt()
	if err != nil {
		return false, err
	}
	if s.layout.windows() {
		return s.ensureUserPath(r)
	}
	files, err := s.layout.startupFiles()
	if err != nil {
		return false, err
	}
	planned := slices.Clone(r.Actions)
	for _, f := range files {
		a := Action{Kind: ActionRCBlock, Path: f.path}
		if !containsAction(planned, a) {
			planned = append(planned, a)
		}
	}
	changed, err := s.writePathReceipt(r, planned)
	if err != nil {
		return changed, err
	}
	for _, f := range files {
		edited, err := editStartupFile(f.path, true, func(c []byte) ([]byte, error) { return withBlock(c, f.block) })
		if err != nil {
			return changed, err
		}
		changed = changed || edited
	}
	return changed, nil
}

func (s *Store) ensureUserPath(r Receipt) (bool, error) {
	if s.env == nil {
		return false, errors.New("toolcache: no access to the user PATH")
	}
	list, err := s.env.Path()
	if err != nil {
		return false, err
	}
	next, added := addPathEntry(list, s.layout.Links)
	if !added {
		return false, nil
	}
	a := Action{Kind: ActionUserPath, Path: s.layout.Links}
	planned := slices.Clone(r.Actions)
	if !containsAction(planned, a) {
		planned = append(planned, a)
	}
	if _, err := s.writePathReceipt(r, planned); err != nil {
		return false, err
	}
	if err := s.env.SetPath(next); err != nil {
		return true, err
	}
	return true, s.env.Broadcast()
}

// RemovePath undoes each change that the receipt of the PATH entry names:
// it drops the marked block from each startup file and the entry from the
// Windows user PATH. A user PATH entry that was there before EnsurePath is
// not in the receipt, so it stays.
func (s *Store) RemovePath() (bool, error) {
	r, err := s.pathReceipt()
	if err != nil {
		return false, err
	}
	changed := false
	for i := len(r.Actions) - 1; i >= 0; i-- {
		a := r.Actions[i]
		var edited bool
		switch a.Kind {
		case ActionRCBlock:
			if !slices.Contains([]string{".zshrc", ".bashrc", ".bash_profile", "config.fish"}, filepath.Base(a.Path)) {
				return changed, fmt.Errorf("%w: %s is not a shell startup file", ErrInvalidReceipt, a.Path)
			}
			edited, err = editStartupFile(a.Path, false, withoutBlock)
		case ActionUserPath:
			edited, err = s.removeUserPath(a.Path)
		default:
			err = fmt.Errorf("%w: the PATH receipt names a %s action", ErrInvalidReceipt, a.Kind)
		}
		if err != nil {
			return changed, err
		}
		changed = changed || edited
	}
	if len(r.Actions) == 0 {
		return changed, nil
	}
	return true, removeReceipt(s.layout.pathReceiptPath())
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
