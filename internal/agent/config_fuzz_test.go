package agent

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The config file of an AI agent is free-form JSON that a person or another
// tool edits. Reading the SafeDep entry back and setting its headers must not
// panic, and a header update must reach the entry and keep the other keys of
// the file.
func FuzzMCPEntryOfAnAgentConfig(f *testing.F) {
	for _, seed := range []string{
		`{"mcpServers":{"safedep":{"url":"https://mcp.example.test","headers":{"Authorization":"Bearer sk-1","X-Tenant-ID":"acme"}}}}`,
		`{"servers":{"safedep":{"type":"http","url":"https://mcp.example.test","headers":{}}}}`,
		`{"mcp":{"safedep":{"type":"remote","url":"u","enabled":false,"timeout":5000}},"counter":9007199254740993}`,
		`{"mcpServers":{"safedep":{"serverUrl":"u","headers":"not an object"}}}`,
		`{"mcpServers":{"safedep":null}}`,
		`{"mcpServers":[]}`,
		`{"mcpServers":{"safedep":{"url":1,"headers":{"Authorization":2}}}}`,
		`{"mcpServers":{"other":{"url":"u"}}}`,
		`{"a":1} {"b":2}`,
		`{"mcpServers":{"safedep":{"url":"u","headers":{"Authorization":"Bearer k","X-Tenant-ID":"t"}}},"a":1}}`,
		`[]`,
		`null`,
		``,
		`{`,
	} {
		f.Add([]byte(seed))
	}
	headers := map[string]string{"Authorization": "Bearer sk-new", "X-Tenant-ID": "acme.safedep.io"}
	f.Fuzz(func(t *testing.T, data []byte) {
		for _, rootKey := range []string{"mcpServers", "servers", "mcp"} {
			path := filepath.Join(t.TempDir(), "config.json")
			require.NoError(t, os.WriteFile(path, data, 0o600))

			_, _ = mcpEntry(path, rootKey)
			err := setMCPHeaders(path, rootKey, headers)
			if len(data) > 0 && !json.Valid(data) {
				// A file that is not JSON is not written, so its owner can fix it.
				require.Error(t, err)
				assert.Equal(t, data, readFile(t, path))
			}
			if err != nil {
				continue
			}

			// A map keeps the exact key. A struct would also match a key
			// such as heAders, which the agent does not read.
			var entry map[string]any
			found, err := decodeMCPEntry(path, rootKey, &entry)
			require.NoError(t, err)
			require.True(t, found)
			got, ok := entry["headers"].(map[string]any)
			require.True(t, ok)
			for k, v := range headers {
				assert.Equal(t, v, got[k])
			}
			before, after := topLevel(t, data), topLevel(t, readFile(t, path))
			delete(before, rootKey)
			delete(after, rootKey)
			assert.Equal(t, before, after, "the other keys of the file stay")
		}
	})
}

func topLevel(t *testing.T, data []byte) map[string]any {
	t.Helper()
	var doc map[string]any
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	require.NoError(t, dec.Decode(&doc))
	return doc
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	return b
}
