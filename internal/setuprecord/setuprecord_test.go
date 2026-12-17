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

// setup install asks for the code folders only while the record holds no
// answer. A person who chose no folder must not get the question again, so
// the record keeps an empty answer apart from no answer.
func TestWriteKeepsTheCodeFolderAnswerApartFromNoAnswer(t *testing.T) {
	folders := []string{"/home/a/code"}
	none := []string{}
	tests := []struct {
		name   string
		answer *[]string
	}{
		{name: "never asked"},
		{name: "no folder", answer: &none},
		{name: "a folder", answer: &folders},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "setup.json")
			require.NoError(t, Write(path, Record{InventoryProjects: tc.answer}))

			r, err := Read(path)

			require.NoError(t, err)
			assert.Equal(t, tc.answer, r.InventoryProjects)
		})
	}
}
