package setuprecord

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An uninstall reads the record to undo the setup. A record that a newer CLI
// wrote can name a change that this CLI does not know, so this CLI must not
// act on part of it.
func TestReadRefusesAMissingRecordAndANewerFormat(t *testing.T) {
	tests := []struct {
		name    string
		content string
		wantErr error
	}{
		{name: "no record", wantErr: ErrNoRecord},
		{name: "a newer format", content: `{"format": 2, "use_cases": ["packages"]}`, wantErr: ErrNewerFormat},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "setup.json")
			if tc.content != "" {
				require.NoError(t, os.WriteFile(path, []byte(tc.content), 0o600))
			}

			_, err := Read(path)

			assert.ErrorIs(t, err, tc.wantErr)
		})
	}
}
