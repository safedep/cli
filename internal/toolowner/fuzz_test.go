package toolowner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// unquotePOSIX reads a word of single-quoted parts and \' escapes, as a
// POSIX shell does.
func unquotePOSIX(s string) (string, bool) {
	var b strings.Builder
	for s != "" {
		switch {
		case strings.HasPrefix(s, `\'`):
			b.WriteByte('\'')
			s = s[2:]
		case s[0] == '\'':
			end := strings.IndexByte(s[1:], '\'')
			if end < 0 {
				return "", false
			}
			b.WriteString(s[1 : 1+end])
			s = s[2+end:]
		default:
			return "", false
		}
	}
	return b.String(), true
}

func FuzzQuoteGivesBackThePath(f *testing.F) {
	for _, seed := range []string{"/opt/tools/pmg", "/home/dev's/pmg", "/a b/$(rm -rf ~)/pmg", "/x\n/pmg", "'''"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, p string) {
		quoted, ok := Finder{Env: Env{GOOS: "linux"}}.quote(p)
		if !ok {
			assert.True(t, strings.ContainsFunc(p, func(r rune) bool { return visible(r) != r }))
			return
		}
		got, ok := unquotePOSIX(quoted)
		require.True(t, ok, quoted)
		assert.Equal(t, p, got)
	})
}

func FuzzFindReadsAnyShim(f *testing.F) {
	for _, seed := range []string{
		"#!/bin/sh\nexec node \"$basedir/.pnpm/node_modules/@safedep/pmg/bin/pmg.js\"\n",
		"#!/bin/sh\n/node_modules/@safedep/pmg-linux-x64/bin/pmg\n",
		"#!/bin/sh\n/node_modules/@safedep/pmgx\n",
		"\x7fELF\x02\x01\x01",
		"",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, content string) {
		dir := t.TempDir()
		bin := filepath.Join(dir, "pmg")
		require.NoError(t, os.WriteFile(bin, []byte(content), 0o600))
		require.NoError(t, os.Chmod(bin, 0o700)) //nolint:gosec // a tool on PATH must be executable

		copies, err := Finder{Env: Env{PATH: dir, GOOS: "linux"}}.Find("pmg")

		require.NoError(t, err)
		require.Len(t, copies, 1)
		assert.NotEqual(t, OwnerSafedep, copies[0].Owner)
		require.NotEmpty(t, copies[0].Steps)
		for _, step := range copies[0].Steps {
			assert.False(t, strings.ContainsFunc(step, func(r rune) bool { return visible(r) != r }), step)
		}
	})
}

func FuzzSplitWindowsPathGivesBackAQuotedEntry(f *testing.F) {
	for _, seed := range [][2]string{
		{`C:\Legacy Tools`, `C:\Go\bin`},
		{`C:\a;b`, `D:\c`},
		{"", ""},
		{`C:\x`, `"D:\y"`},
	} {
		f.Add(seed[0], seed[1])
	}
	f.Fuzz(func(t *testing.T, entry, rest string) {
		entry = strings.ReplaceAll(entry, `"`, "")
		if strings.Count(rest, `"`)%2 != 0 {
			rest += `"`
		}

		got := splitWindowsPath(`"` + entry + `";` + rest)

		require.NotEmpty(t, got)
		assert.Equal(t, entry, got[0])
		for _, e := range got {
			assert.NotContains(t, e, `"`)
		}
		if !strings.Contains(rest, `"`) {
			assert.Equal(t, append([]string{entry}, strings.Split(rest, ";")...), got)
		}
	})
}
