package cloudmode

import (
	"os"
	"testing"

	"github.com/safedep/dry/cloud"
	"github.com/safedep/dry/cloud/managed"
	"github.com/safedep/dry/usefulerror"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The user cloud file tells status and a later managed install that this
// machine is in user mode, and gives every tool the tenant and the place of
// the credential. A wrong key storage hides the credential from pmg and vet.
// The CLI never writes on a managed endpoint, and a file that dry refuses
// reaches the person as a setup error that names the file. dry tests the
// edit of the file itself.
func TestWriteUserCloudFile(t *testing.T) {
	tests := []struct {
		name        string
		existing    string // empty means no user cloud file
		managed     bool
		noConfigDir bool
		storage     cloud.KeyStorage

		wantContent string
		wantCode    string
		wantInvalid bool
	}{
		{
			name:    "a new file names the tenant and the keychain",
			storage: cloud.KeyStorageKeychain,
			wantContent: "# The SafeDep CLI writes this file. Do not edit it.\n\n" +
				"version: 1\ncloud:\n  tenant: acme.safedep.io\n  key_storage: keychain\n",
		},
		{
			name:    "a sign-in that saved the key in the plaintext file writes file",
			storage: cloud.KeyStorageFile,
			wantContent: "# The SafeDep CLI writes this file. Do not edit it.\n\n" +
				"version: 1\ncloud:\n  tenant: acme.safedep.io\n  key_storage: file\n",
		},
		{
			name:        "an invalid file stays and names itself",
			existing:    "cloud:\n  key_storage: vault\n",
			storage:     cloud.KeyStorageKeychain,
			wantCode:    CodeInvalidUserCloudFile,
			wantInvalid: true,
		},
		{
			// dry reads this file, but its edit would break the alias.
			name:        "a file that dry refuses to edit stays and names itself",
			existing:    "cloud: {tenant: &t old.safedep.io, key_storage: file}\nother: *t\n",
			storage:     cloud.KeyStorageFile,
			wantCode:    CodeInvalidUserCloudFile,
			wantInvalid: true,
		},
		{
			name:        "no user config folder names the cause",
			noConfigDir: true,
			storage:     cloud.KeyStorageKeychain,
		},
		{
			name:     "a managed endpoint gets no file",
			managed:  true,
			storage:  cloud.KeyStorageKeychain,
			wantCode: CodeManagedEndpoint,
		},
		{
			name:     "a managed endpoint keeps the user cloud file",
			existing: "version: 2\ncloud:\n  tenant: old.safedep.io\n",
			managed:  true,
			storage:  cloud.KeyStorageKeychain,
			wantCode: CodeManagedEndpoint,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			path := useUserConfigDir(t)
			useMode(t, managed.Status{Mode: managed.ModeUnconfigured}, nil)
			if tc.managed {
				useMode(t, managed.Status{Mode: managed.ModeManaged, Source: "/etc/safedep/cloud.yml"}, nil)
			}
			if tc.existing != "" {
				writeFile(t, path, tc.existing)
			}
			if tc.noConfigDir {
				t.Setenv("HOME", "")
				t.Setenv("XDG_CONFIG_HOME", "")
				t.Setenv("APPDATA", "")
			}

			err := WriteUserCloudFile("acme.safedep.io", tc.storage)

			if tc.noConfigDir {
				_, cause := os.UserConfigDir()
				require.Error(t, cause)
				assert.ErrorContains(t, err, cause.Error())
				return
			}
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

			got, err := cloud.ReadUserCloudFile()
			require.NoError(t, err, "the tools read the file through dry")
			assert.Equal(t, cloud.UserCloudFile{Path: path, Tenant: "acme.safedep.io", KeyStorage: tc.storage}, got)
		})
	}
}

// A sign-in with --insecure-keychain-fallback on a machine with no OS
// keychain saves the key in the plaintext file. pmg and vet set no fallback,
// so the user cloud file must say file, or they look in a keychain that is
// not there. With no keychain and no fallback, the sign-in has nowhere to
// keep the key, so the command stops and names the flag.
func TestCheckKeyStorage(t *testing.T) {
	tests := []struct {
		name       string
		userFile   string
		fallback   bool
		osKeychain bool

		want        cloud.KeyStorage
		wantInvalid bool
		wantRefusal bool
	}{
		{name: "the OS keychain", osKeychain: true, want: cloud.KeyStorageKeychain},
		{name: "the fallback with an OS keychain keeps the keychain", fallback: true, osKeychain: true, want: cloud.KeyStorageKeychain},
		{name: "the fallback with no OS keychain is the file", fallback: true, want: cloud.KeyStorageFile},
		{name: "no fallback and no OS keychain refuses and names the flag", wantRefusal: true},
		{name: "a file key storage in the user cloud file", userFile: "cloud:\n  key_storage: file\n", osKeychain: true, want: cloud.KeyStorageFile},
		{name: "an invalid user cloud file", userFile: "cloud:\n  key_storage: vault\n", wantInvalid: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			path := useUserConfigDir(t)
			if tc.userFile != "" {
				writeFile(t, path, tc.userFile)
			}
			old := osKeychainAvailable
			osKeychainAvailable = func() bool { return tc.osKeychain }
			t.Cleanup(func() { osKeychainAvailable = old })

			got, err := CheckKeyStorage(tc.fallback)

			if tc.wantInvalid {
				require.ErrorIs(t, err, cloud.ErrInvalidUserCloudFile)
				return
			}
			if tc.wantRefusal {
				var refusal *NoKeychainError
				require.ErrorAs(t, err, &refusal)
				assert.Equal(t, CodeNoKeychain, refusal.Code())
				assert.Equal(t, 3, refusal.ExitCode())
				assert.Contains(t, refusal.Help(), "--insecure-keychain-fallback")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}
