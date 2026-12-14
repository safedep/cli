package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/safedep/dry/cloud"
	"github.com/safedep/dry/usefulerror"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/safedep/cli/internal/cloudmode"
	"github.com/safedep/cli/internal/config"
)

// A broken user cloud file hides where pmg and vet find the credential. A
// "run safedep auth login" hint cannot fix it, so each accessor names the
// file. Credentials in the environment do not read the file and still work.
func TestAccessorsNameAnInvalidUserCloudFile(t *testing.T) {
	tests := []struct {
		name    string
		envKey  bool
		call    func(a *App) error
		wantErr bool
	}{
		{name: "data plane", call: func(a *App) error { _, err := a.DataPlane(); return err }, wantErr: true},
		{name: "control plane", call: func(a *App) error { _, err := a.ControlPlane(); return err }, wantErr: true},
		{name: "control plane token", call: func(a *App) error { _, err := a.ControlPlaneToken(); return err }, wantErr: true},
		{name: "credential store", call: func(a *App) error { _, err := a.CredentialStore(); return err }, wantErr: true},
		{
			name:   "data plane with an API key in the environment",
			envKey: true,
			call:   func(a *App) error { _, err := a.DataPlane(); return err },
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			t.Setenv("HOME", root)
			t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "xdg"))
			t.Setenv("APPDATA", filepath.Join(root, "appdata"))
			t.Setenv("SAFEDEP_API_KEY", "")
			t.Setenv("SAFEDEP_TENANT_ID", "")
			if tc.envKey {
				t.Setenv("SAFEDEP_API_KEY", "sk-env")
				t.Setenv("SAFEDEP_TENANT_ID", "acme.safedep.io")
			}
			path, err := cloud.UserCloudFilePath()
			require.NoError(t, err)
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
			require.NoError(t, os.WriteFile(path, []byte("cloud:\n  key_storage: vault\n"), 0o600))

			a := New(&config.Config{})
			t.Cleanup(a.Close)

			err = tc.call(a)

			if !tc.wantErr {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, cloud.ErrInvalidUserCloudFile)
			uerr, ok := usefulerror.AsUsefulError(err)
			require.True(t, ok)
			assert.Equal(t, cloudmode.CodeInvalidUserCloudFile, uerr.Code())
			assert.Contains(t, uerr.HumanError(), path)
		})
	}
}

// A fix that a person copies must name the profile that it fixes, in a form
// that the shell of the platform keeps as one argument: PowerShell on
// Windows, a POSIX shell elsewhere.
func TestQuoteProfileKeepsTheProfileAsOneArgument(t *testing.T) {
	tests := []struct{ profile, posix, windows string }{
		{"default", "default", "default"},
		{"work-2.eu_x", "work-2.eu_x", "work-2.eu_x"},
		{"work team", "'work team'", "'work team'"},
		{"o'neil", `'o'\''neil'`, "'o''neil'"},
		{"@work", "'@work'", "'@work'"},
		{"-x", "'-x'", "'-x'"},
	}
	for _, tc := range tests {
		assert.Equal(t, tc.posix, quoteProfile(tc.profile, false), tc.profile)
		assert.Equal(t, tc.windows, quoteProfile(tc.profile, true), tc.profile)
	}
	assert.Equal(t, "safedep auth login", CommandForProfile("safedep auth login", ""))
}

// A profile name is free-form text that a person types, and the quoted form
// goes into a command that the person copies. Each shell must read it back
// as one argument that equals the profile.
func FuzzQuoteProfileKeepsOneArgument(f *testing.F) {
	for _, seed := range []string{"default", "work team", "o'neil", "@work", "-x", "a$b", "a`b`", "a;b", `a"b`, "a\\b", "'", "''", "a b\tc", "%P%", "ü-prod"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, profile string) {
		if profile == "" || !utf8.ValidString(profile) || strings.ContainsFunc(profile, unicode.IsControl) {
			return
		}
		assert.Equal(t, []string{profile}, posixWords(t, quoteProfile(profile, false)))
		assert.Equal(t, []string{profile}, powerShellWords(t, quoteProfile(profile, true)))
	})
}

// posixWords splits s as a POSIX shell does for the quoting that
// quoteProfile uses: single quotes, a backslash outside quotes, and blanks.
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

// powerShellWords splits s as PowerShell does for a single-quoted string, in
// which two single quotes stand for one quote, and a bare word. A bare word that starts with
// a character with a special meaning fails the test.
func powerShellWords(t *testing.T, s string) []string {
	t.Helper()
	if !strings.HasPrefix(s, "'") {
		require.NotContains(t, []rune("@-$`\"'(){}[];,|&<>#%"), []rune(s)[0], "bare word %q", s)
		require.False(t, strings.ContainsAny(s, " \t$`\"'(){};,|&<>"), "bare word %q", s)
		return []string{s}
	}
	require.True(t, len(s) >= 2 && strings.HasSuffix(s, "'"), "unterminated quote in %q", s)
	body := s[1 : len(s)-1]
	require.NotContains(t, strings.ReplaceAll(body, "''", ""), "'", "lone quote in %q", s)
	return []string{strings.ReplaceAll(body, "''", "'")}
}
