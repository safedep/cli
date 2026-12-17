package setuprecord

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A person can edit the record, and setup uninstall removes the MCP entries
// that it names. Read must give back what a later Write keeps, and must
// refuse each record that a newer CLI wrote.
func FuzzReadKeepsOnlyARecordOfAKnownFormat(f *testing.F) {
	for _, seed := range []string{
		"",
		"{}",
		"null",
		"[]",
		`{"format": 1, "use_cases": ["packages", "inventory", "mcp"], "failed_use_cases": ["inventory"],
		  "mcp_entries": {"claude-code": "/home/a/.claude.json"}, "cloud": "linked",
		  "missing_features": [], "key_storage": "keychain", "profile": "default"}`,
		`{"format": 2, "use_cases": ["packages"]}`,
		`{"format": 0}`,
		`{"format": -1}`,
		`{"format": 1.5}`,
		`{"format": "1"}`,
		`{"format": 99999999999999999999}`,
		`{"FORMAT": 2}`,
		`{"format": 2, "format": 1}`,
		`{"mcp_entries": {"": ""}, "use_cases": null}`,
		`{"format": 1}{}`,
		`{"format": 1, "inventory_projects": []}`,
		`{"format": 1, "inventory_projects": null}`,
		`{"format": 1, "inventory_projects": ["/home/a/code", ""]}`,
		`{"format": 1, "inventory_projects": "/home/a/code"}`,
		"\xef\xbb\xbf{}",
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		path := filepath.Join(t.TempDir(), "setup.json")
		require.NoError(t, os.WriteFile(path, data, 0o600))

		r, err := Read(path)

		if err != nil {
			assert.NotErrorIs(t, err, ErrNoRecord)
			return
		}
		assert.LessOrEqual(t, r.Format, Format)
		require.NoError(t, Write(path, r))
		again, err := Read(path)
		require.NoError(t, err)
		assert.Equal(t, written(r), again)

		r.Format = Format + 1
		newer, err := json.Marshal(r)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(path, newer, 0o600))
		_, err = Read(path)
		assert.ErrorIs(t, err, ErrNewerFormat)
	})
}

func written(r Record) Record {
	r.Format = Format
	if r.UseCases == nil {
		r.UseCases = []string{}
	}
	if r.FailedUseCases == nil {
		r.FailedUseCases = []string{}
	}
	if r.MCPEntries == nil {
		r.MCPEntries = map[string]string{}
	}
	if r.MissingFeatures == nil {
		r.MissingFeatures = []string{}
	}
	return r
}
