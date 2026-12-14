package agent

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewRegistry(t *testing.T) {
	agents := NewRegistry()
	require.NotEmpty(t, agents)

	names := make(map[string]bool, len(agents))
	for _, a := range agents {
		names[a.Name()] = true
	}

	assert.True(t, names["claude-code"], "registry must include claude-code")
	assert.True(t, names["cursor"], "registry must include cursor")
	assert.True(t, names["vscode"], "registry must include vscode")
	assert.True(t, names["gemini-cli"], "registry must include gemini-cli")
	assert.True(t, names["opencode"], "registry must include opencode")
	assert.True(t, names["antigravity"], "registry must include antigravity")
}

// Login reads the key of an entry back to decide whether to replace it, so
// each agent format must give back the URL and headers that it wrote.
func TestGlobalEntryReadsBackTheEntryOfEachAgent(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cfg := MCPConfig{URL: "https://mcp.example.test/v1", Headers: map[string]string{"Authorization": "Bearer sk-1", "X-Tenant-ID": "acme"}}

	for _, a := range NewRegistry() {
		t.Run(a.Name(), func(t *testing.T) {
			inj, ok := a.AsGlobalInjector()
			require.True(t, ok)
			entry, err := inj.GlobalEntry()
			require.NoError(t, err)
			assert.Nil(t, entry, "no config file means no entry")

			require.NoError(t, inj.InjectGlobal(cfg))
			entry, err = inj.GlobalEntry()
			require.NoError(t, err)
			assert.Equal(t, &cfg, entry)

			require.NoError(t, inj.RemoveGlobal())
			entry, err = inj.GlobalEntry()
			require.NoError(t, err)
			assert.Nil(t, entry)
		})
	}
}
