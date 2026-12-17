package shellword

import (
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A fix that a person copies must name the profile that it fixes, in a form
// that the shell of the platform keeps as one argument: PowerShell on
// Windows, a POSIX shell elsewhere.
func TestQuoteKeepsTheArgumentAsOneWord(t *testing.T) {
	tests := []struct{ profile, posix, windows string }{
		{"default", "default", "default"},
		{"work-2.eu_x", "work-2.eu_x", "work-2.eu_x"},
		{"work team", "'work team'", "'work team'"},
		{"o'neil", `'o'\''neil'`, "'o''neil'"},
		{"@work", "'@work'", "'@work'"},
		{"-x", "'-x'", "'-x'"},
		{"/home/a/code", "/home/a/code", "/home/a/code"},
		{`C:\Users\a\code`, `'C:\Users\a\code'`, `C:\Users\a\code`},
		{"/home/a/R&D", "'/home/a/R&D'", "'/home/a/R&D'"},
		{"/home/a/x;y", "'/home/a/x;y'", "'/home/a/x;y'"},
		{"/home/a/$HOME", "'/home/a/$HOME'", "'/home/a/$HOME'"},
		{"a,b", "'a,b'", "'a,b'"},
		{"a\u2019;echo x;#", "'a\u2019;echo x;#'", "'a\u2019\u2019;echo x;#'"},
	}
	for _, tc := range tests {
		assert.Equal(t, tc.posix, Quote(tc.profile, false), tc.profile)
		assert.Equal(t, tc.windows, Quote(tc.profile, true), tc.profile)
	}
}

// A profile name is free-form text that a person types, and the quoted form
// goes into a command that the person copies. Each shell must read it back
// as one argument that equals the profile.
func FuzzQuoteKeepsOneArgument(f *testing.F) {
	for _, seed := range []string{"/home/a/R&D", "/srv/x;y", `C:\Users\a b`, "default", "work team", "o'neil", "@work", "-x", "a$b", "a`b`", "a;b", `a"b`, "a\\b", "'", "''", "a b\tc", "%P%", "ü-prod", "a\u2018b", "a\u2019;b", "\u201A\u201B", "'\u2019"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, profile string) {
		if profile == "" || !utf8.ValidString(profile) || strings.ContainsFunc(profile, unicode.IsControl) {
			return
		}
		assert.Equal(t, []string{profile}, posixWords(t, Quote(profile, false)))
		assert.Equal(t, []string{profile}, powerShellWords(t, Quote(profile, true)))
	})
}

// posixWords splits s as a POSIX shell does for the quoting that
// Quote uses: single quotes, a backslash outside quotes, and blanks.
// A character with a special meaning outside quotes fails the test.
func posixWords(t *testing.T, s string) []string {
	t.Helper()
	var words []string
	var word strings.Builder
	inWord, quoted := false, false
	rs := []rune(s)
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch {
		case quoted && r == '\'':
			quoted = false
		case quoted:
			word.WriteRune(r)
		case r == '\'':
			quoted, inWord = true, true
		case r == '\\' && i+1 < len(rs):
			i++
			word.WriteRune(rs[i])
			inWord = true
		case r == ' ' || r == '\t':
			if inWord {
				words = append(words, word.String())
				word.Reset()
				inWord = false
			}
		case strings.ContainsRune("|&;<>()$`\"*?[]#~=%!{}\\", r):
			require.Failf(t, "unquoted shell character", "%q in %q", r, s)
		default:
			word.WriteRune(r)
			inWord = true
		}
	}
	require.False(t, quoted, "unterminated quote in %q", s)
	if inWord {
		words = append(words, word.String())
	}
	return words
}

// psQuotes are the characters that PowerShell reads as a single quote.
const psQuotes = "'\u2018\u2019\u201A\u201B"

// powerShellWords splits s as PowerShell does for a single-quoted string, in
// which two quote characters stand for one, and a bare word. A bare word that
// starts with a character with a special meaning fails the test.
func powerShellWords(t *testing.T, s string) []string {
	t.Helper()
	rs := []rune(s)
	if !strings.ContainsRune(psQuotes, rs[0]) {
		require.NotContains(t, []rune("@-$`\"(){}[];,|&<>#%"), rs[0], "bare word %q", s)
		require.False(t, strings.ContainsAny(s, " \t$`\"(){};,|&<>"+psQuotes), "bare word %q", s)
		return []string{s}
	}
	var word strings.Builder
	for i := 1; i < len(rs); i++ {
		if !strings.ContainsRune(psQuotes, rs[i]) {
			word.WriteRune(rs[i])
			continue
		}
		if i+1 < len(rs) && strings.ContainsRune(psQuotes, rs[i+1]) {
			word.WriteRune(rs[i+1])
			i++
			continue
		}
		require.Equal(t, len(rs)-1, i, "quote ends the string early in %q", s)
		return []string{word.String()}
	}
	require.Fail(t, "unterminated quote", "%q", s)
	return nil
}
