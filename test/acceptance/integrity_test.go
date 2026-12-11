package acceptance

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A script with no catalog entry would run as a guarantee that nobody
// reviewed. A catalog entry with no script and no gap would hide a deleted or
// renamed script. An entry with a script and a gap reports a gap that is gone.
func TestCatalogIntegrity(t *testing.T) {
	cat, err := loadCatalog("catalog.yaml")
	require.NoError(t, err)

	scripts, err := discoverScripts("scripts")
	require.NoError(t, err)
	require.NotEmpty(t, scripts)
	hasScript := map[string]bool{}
	for _, s := range scripts {
		hasScript[s.id] = true
		assert.Truef(t, cat.has(s.id), "script %s.txtar has no entry in catalog.yaml", s.id)
	}
	for id, g := range cat.byID {
		if hasScript[id] {
			assert.Emptyf(t, g.Gap, "catalog entry %s has a script and a gap", id)
		} else {
			assert.NotEmptyf(t, g.Gap, "catalog entry %s has no script and no gap", id)
		}
	}
}
