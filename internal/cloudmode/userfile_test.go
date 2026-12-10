package cloudmode

import (
	"os"
	"runtime"
	"testing"

	"github.com/safedep/dry/cloud"
	"github.com/safedep/dry/usefulerror"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The user cloud file tells status and a later managed install that this
// machine is in user mode, and gives every tool the tenant. The write keeps
// the key storage, because a wrong key storage hides the credential from
// pmg and vet. It never writes on a managed endpoint and never replaces a
// file that the tools refuse.
func TestWriteUserCloudFile(t *testing.T) {
	tests := []struct {
		name     string
		existing string // empty means no user cloud file
		managed  bool

		wantContent string // empty means the file keeps existing
		wantStorage cloud.KeyStorage
		wantCode    string
		wantInvalid bool
	}{
		{
			name: "a new file names the tenant and the keychain",
			wantContent: "# The SafeDep CLI writes this file. Do not edit it.\n" +
				"version: 1\ncloud:\n  tenant: acme.safedep.io\n  key_storage: keychain\n",
			wantStorage: cloud.KeyStorageKeychain,
		},
		{
			name:     "a file with the file key storage keeps it and gets the new tenant",
			existing: "version: 1\ncloud:\n  tenant: old.safedep.io\n  key_storage: file\n",
			wantContent: "# The SafeDep CLI writes this file. Do not edit it.\n" +
				"version: 1\ncloud:\n  tenant: acme.safedep.io\n  key_storage: file\n",
			wantStorage: cloud.KeyStorageFile,
		},
		{
			name:        "an invalid file stays and names itself",
			existing:    "cloud:\n  key_storage: vault\n",
			wantCode:    CodeInvalidUserCloudFile,
			wantInvalid: true,
		},
		{
			name:     "a managed endpoint gets no file",
			managed:  true,
			wantCode: CodeManagedEndpoint,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			path := useUserConfigDir(t)
			_, shared := useManagedSources(t)
			if tc.managed {
				writeFile(t, shared, "version: 1\n")
			}
			if tc.existing != "" {
				writeFile(t, path, tc.existing)
			}

			err := WriteUserCloudFile("acme.safedep.io")

			if tc.wantCode != "" {
				uerr, ok := usefulerror.AsUsefulError(err)
				require.True(t, ok, "error %v", err)
				assert.Equal(t, tc.wantCode, uerr.Code())
				if tc.wantInvalid {
					assert.ErrorIs(t, err, cloud.ErrInvalidUserCloudFile)
					assert.Contains(t, uerr.HumanError(), path)
				}
				data, rerr := os.ReadFile(path)
				if tc.existing == "" {
					assert.ErrorIs(t, rerr, os.ErrNotExist, "the refusal wrote a file")
					return
				}
				require.NoError(t, rerr)
				assert.Equal(t, tc.existing, string(data), "the refusal changed the file")
				return
			}

			require.NoError(t, err)
			data, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Equal(t, tc.wantContent, string(data))
			if runtime.GOOS != "windows" {
				info, err := os.Stat(path)
				require.NoError(t, err)
				assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
			}

			storage, err := cloud.ReadKeyStorage()
			require.NoError(t, err, "the tools read the file through dry")
			assert.Equal(t, tc.wantStorage, storage)

			st, err := Detect()
			require.NoError(t, err)
			assert.Equal(t, Status{Mode: User, Source: path, Tenant: "acme.safedep.io"}, st)
		})
	}
}
