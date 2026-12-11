package acceptance

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A script with no catalog entry would run as a guarantee that nobody
// reviewed. A catalog entry with no script is a gap, and the report shows it.
func TestCatalogIntegrity(t *testing.T) {
	cat, err := loadCatalog("catalog.yaml")
	require.NoError(t, err)

	scripts, err := discoverScripts("scripts")
	require.NoError(t, err)
	require.NotEmpty(t, scripts)
	for _, s := range scripts {
		assert.Truef(t, cat.has(s.id), "script %s.txtar has no entry in catalog.yaml", s.id)
	}
}
