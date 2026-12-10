package toolcache

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"

	"github.com/safedep/dry/safefile"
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
	// Kept names each startup file that the call left as it was.
	// EnsurePath puts here each file whose edit failed for any reason, and
	// its error, joined with the others, says why. RemovePath puts here
	// each file that is a symbolic link or has unmatched block markers. It
	// returns no error for those, because no later run can edit them. Such
	// a file may still hold the block, which the person removes by hand.
	Kept []string
}

// EnsurePath puts the user link folder on the PATH of new shells: a marked
// block in the shell startup files on macOS and Linux, and the user PATH in
// the registry on Windows. A shell that runs already keeps its PATH. It
// edits every startup file that it can, and joins the errors of the others.
func (s *Store) EnsurePath() (PathResult, error) {
	unlock, err := s.lock()
	if err != nil {
		return PathResult{}, err
	}
	defer unlock()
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
	planned := slices.Clone(r.Actions)
	for _, f := range files {
		if a := (Action{Kind: ActionRCBlock, Path: f.path}); !containsAction(planned, a) {
			planned = append(planned, a)
		}
	}
	// The receipt names each file before its edit: a block that a crash or
	// a failed write leaves without a receipt stays after RemovePath.
	// RemovePath skips a named file that holds no block or became a link.
	if _, err := s.writePathReceipt(r, planned); err != nil {
		return PathResult{}, err
	}
	var res PathResult
	var errs []error
	for _, f := range files {
		if f.err != nil {
			res.Kept = append(res.Kept, f.path)
			errs = append(errs, f.err)
			continue
		}
		edited, err := editStartupFile(f.path, true, func(c []byte) ([]byte, error) { return withBlock(c, f.block) })
		if err != nil {
			res.Kept = append(res.Kept, f.path)
			errs = append(errs, err)
			continue
		}
		if edited {
			res.Changed = append(res.Changed, f.path)
		}
	}
	done := slices.DeleteFunc(slices.Clone(planned), func(a Action) bool {
		return !containsAction(r.Actions, a) && slices.Contains(res.Kept, a.Path)
	})
	r.Actions = planned
	if len(done) == 0 {
		errs = append(errs, removeReceipt(s.layout.pathReceiptPath()))
	} else if _, err := s.writePathReceipt(r, done); err != nil {
		errs = append(errs, err)
	}
	return res, errors.Join(errs...)
}

// PathLine returns the line that puts the user link folder on PATH in the
// login shell of the layout. A caller shows it when EnsurePath returns
// ErrNoStartupFile. csh and tcsh have no export, so they get setenv. Any
// other shell gets the POSIX line.
func (s *Store) PathLine() (string, error) {
	dir, err := shellPath(s.layout.Home, s.layout.Links)
	if err != nil {
		return "", err
	}
	if s.layout.Shell == "csh" || s.layout.Shell == "tcsh" {
		return `setenv PATH "` + dir + `:$PATH"`, nil
	}
	return `export PATH="` + dir + `:$PATH"`, nil
}

func (s *Store) ensureUserPath(r Receipt) (PathResult, error) {
	if s.env == nil {
		return PathResult{}, errors.New("toolcache: no access to the user PATH")
	}
	list, err := s.env.Path()
	if err != nil {
		return PathResult{}, err
	}
	a := Action{Kind: ActionUserPath, Path: s.layout.Links}
	recorded := containsAction(r.Actions, a)
	if _, added := addPathEntry(list, s.layout.Links); !added {
		// The broadcast of an earlier run can fail after the registry
		// write. The receipt names the entry, so this run sends it again.
		if recorded {
			return PathResult{}, s.env.Broadcast()
		}
		return PathResult{}, nil
	}
	// The entry is recorded before the registry write: a user PATH entry
	// that RemovePath does not find is harmless, an unrecorded one stays.
	if !recorded {
		if _, err := s.writePathReceipt(r, append(slices.Clone(r.Actions), a)); err != nil {
			return PathResult{}, err
		}
	}
	// Another program can change the user PATH while the receipt is
	// written, so the write starts from a new read. The registry has no
	// write that fails on a change after the read, so a change in that
	// short time is still lost.
	list, err = s.env.Path()
	if err != nil {
		return PathResult{}, errors.Join(err, s.forgetUserPath(r, recorded))
	}
	next, added := addPathEntry(list, s.layout.Links)
	if !added {
		return PathResult{}, s.forgetUserPath(r, recorded)
	}
	if err := s.env.SetPath(next); err != nil {
		return PathResult{}, errors.Join(err, s.forgetUserPath(r, recorded))
	}
	return PathResult{Changed: []string{s.layout.Links}}, s.env.Broadcast()
}

// forgetUserPath writes back the receipt r of before ensureUserPath, when the
// entry was not in it and the registry write did not happen. Without that, a
// later RemovePath would take out an entry that the user added.
func (s *Store) forgetUserPath(r Receipt, recorded bool) error {
	if recorded {
		return nil
	}
	if len(r.Actions) == 0 {
		return removeReceipt(s.layout.pathReceiptPath())
	}
	_, err := savePathReceipt(s.layout.pathReceiptPath(), r)
	return err
}

// RemovePath undoes each change that the receipt of the PATH entry names:
// it drops the marked block from each startup file and the entry from the
// Windows user PATH. A user PATH entry that was there before EnsurePath is
// not in the receipt, so it stays. A startup file that it cannot edit safely
// is kept, and the receipt goes, because a later run cannot edit it either.
// After any other error the receipt keeps the changes not yet undone.
func (s *Store) RemovePath() (PathResult, error) {
	unlock, err := s.lock()
	if err != nil {
		return PathResult{}, err
	}
	defer unlock()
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
			if !slices.Contains([]string{".zshrc", ".bashrc", ".bash_profile", ".bash_login", ".profile", "config.fish"}, filepath.Base(a.Path)) {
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
		// A user PATH edit can succeed when its broadcast fails. The edit
		// still happened, so the result names it.
		if edited {
			res.Changed = append(res.Changed, a.Path)
		}
		if err != nil {
			errs = append(errs, err)
			left = append([]Action{a}, left...)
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
		// An earlier run can remove the entry and fail to broadcast. The
		// receipt still names the entry, so this run sends it again.
		return false, s.env.Broadcast()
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
	if _, err := safefile.MkdirPrivate(s.layout.Tools); err != nil {
		return false, notOwned(err)
	}
	r.Format = ReceiptFormat
	r.Actions = actions
	return savePathReceipt(s.layout.pathReceiptPath(), r)
}

// savePathReceipt writes the receipt of the PATH entry. A test replaces it
// to fail a write, as a full disk or a killed process does.
var savePathReceipt = writeReceipt
