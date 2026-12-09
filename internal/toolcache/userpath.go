package toolcache

import "strings"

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

// removePathEntry drops every copy of entry and keeps the other entries as
// they are.
func removePathEntry(list, entry string) (string, bool) {
	parts := strings.Split(list, ";")
	kept := parts[:0]
	for _, e := range parts {
		if !samePathEntry(e, entry) {
			kept = append(kept, e)
		}
	}
	if len(kept) == len(parts) {
		return list, false
	}
	return strings.Join(kept, ";"), true
}

func samePathEntry(a, b string) bool {
	clean := func(s string) string {
		return strings.TrimRight(strings.TrimSpace(s), `\/`)
	}
	return clean(a) != "" && strings.EqualFold(clean(a), clean(b))
}
