package toolcache

import (
	"slices"
	"strings"
)

// userEnv is the user PATH of Windows, which lives in the registry.
type userEnv interface {
	// Path returns the user PATH value, or "" when it is not set.
	Path() (string, error)
	// SetPath writes the user PATH value and keeps its registry type.
	SetPath(value string) error
	// Broadcast tells running programs that the environment changed, so a
	// terminal that Explorer starts next reads the new PATH.
	Broadcast() error
}

// addPathEntry appends entry to a Windows PATH list unless the list has it.
// Windows compares paths without case, and a trailing separator names the
// same folder.
func addPathEntry(list, entry string) (string, bool) {
	for _, e := range strings.Split(list, ";") {
		if samePathEntry(e, entry) {
			return list, false
		}
	}
	if list == "" || strings.HasSuffix(list, ";") {
		return list + entry, true
	}
	return list + ";" + entry, true
}

// removePathEntry drops the last copy of entry and keeps the other entries
// as they are. addPathEntry adds one copy at the end. A copy that the user
// added later stays, so the user keeps the folder on PATH.
func removePathEntry(list, entry string) (string, bool) {
	parts := strings.Split(list, ";")
	for i := len(parts) - 1; i >= 0; i-- {
		if samePathEntry(parts[i], entry) {
			return strings.Join(slices.Delete(parts, i, i+1), ";"), true
		}
	}
	return list, false
}

func samePathEntry(a, b string) bool {
	clean := func(s string) string {
		return strings.TrimRight(strings.TrimSpace(s), `\/`)
	}
	return clean(a) != "" && strings.EqualFold(clean(a), clean(b))
}
