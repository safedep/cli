// Package shellword quotes one argument of a command that a person copies
// from a fix, so the shell of the platform reads it back as that argument:
// PowerShell on Windows, a POSIX shell elsewhere.
package shellword

import (
	"strings"
	"unicode"
)

// Quote returns arg as it is when no shell reads a character of it in a
// special way, and quoted otherwise.
func Quote(arg string, windows bool) string {
	plain := arg != "" && !strings.HasPrefix(arg, "-") && !strings.ContainsFunc(arg, func(r rune) bool {
		return !plainRune(r, windows)
	})
	switch {
	case plain:
		return arg
	case windows:
		return "'" + strings.ReplaceAll(arg, "'", "''") + "'"
	default:
		return "'" + strings.ReplaceAll(arg, "'", `'\''`) + "'"
	}
}

// A POSIX shell reads a backslash as an escape, and PowerShell does not.
func plainRune(r rune, windows bool) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("-_./:", r) || (windows && r == '\\')
}
