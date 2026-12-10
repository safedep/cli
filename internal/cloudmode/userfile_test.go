package cloudmode

import (
	"os"
	"runtime"
	"testing"

	"github.com/safedep/dry/cloud"
	"github.com/safedep/dry/usefulerror"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"
)

// The user cloud file tells status and a later managed install that this
// machine is in user mode, and gives every tool the tenant and the place of
// the credential. A wrong key storage hides the credential from pmg and vet.
// The write keeps the keys that setup records there and the version of the
// file. It never writes on a managed endpoint and never replaces a file that
// the tools refuse.
func TestWriteUserCloudFile(t *testing.T) {
	tests := []struct {
		name     string
		existing string // empty means no user cloud file
		managed  bool
		storage  cloud.KeyStorage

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
			name:     "a file gets the new tenant and keeps its other keys and its version",
			existing: "version: 2\nuse_cases:\n  packages: {enabled: true}\ncloud:\n  tenant: old.safedep.io # set by setup\n  enabled: true\n",
			storage:  cloud.KeyStorageKeychain,
			wantContent: "version: 2\nuse_cases:\n  packages: {enabled: true}\n" +
				"cloud:\n  tenant: acme.safedep.io # set by setup\n  enabled: true\n  key_storage: keychain\n",
		},
		{
			name:        "an invalid file stays and names itself",
			existing:    "cloud:\n  key_storage: vault\n",
			storage:     cloud.KeyStorageKeychain,
			wantCode:    CodeInvalidUserCloudFile,
			wantInvalid: true,
		},
		{
			name:        "a file with a cloud key that is not a mapping stays",
			existing:    "cloud: linked\n",
			storage:     cloud.KeyStorageKeychain,
			wantCode:    CodeInvalidUserCloudFile,
			wantInvalid: true,
		},
		{
			name:     "a managed endpoint gets no file",
			managed:  true,
			storage:  cloud.KeyStorageKeychain,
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

			err := WriteUserCloudFile("acme.safedep.io", tc.storage)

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
			assert.Equal(t, tc.storage, storage)

			st, err := Detect()
			require.NoError(t, err)
			assert.Equal(t, Status{Mode: User, Source: path, Tenant: "acme.safedep.io"}, st)
		})
	}
}

// A sign-in with --insecure-keychain-fallback on a machine with no OS
// keychain saves the key in the plaintext file. pmg and vet set no fallback,
// so the user cloud file must say file, or they look in a keychain that is
// not there.
func TestKeyStorageInUse(t *testing.T) {
	tests := []struct {
		name       string
		userFile   string
		fallback   bool
		osKeychain bool

		want        cloud.KeyStorage
		wantInvalid bool
	}{
		{name: "the OS keychain", osKeychain: true, want: cloud.KeyStorageKeychain},
		{name: "the fallback with an OS keychain keeps the keychain", fallback: true, osKeychain: true, want: cloud.KeyStorageKeychain},
		{name: "the fallback with no OS keychain is the file", fallback: true, want: cloud.KeyStorageFile},
		{name: "no fallback and no OS keychain stays keychain", want: cloud.KeyStorageKeychain},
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

			got, err := KeyStorageInUse(tc.fallback)

			if tc.wantInvalid {
				require.ErrorIs(t, err, cloud.ErrInvalidUserCloudFile)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

// The write edits a file that a person can change. For any content it
// either refuses and keeps the file, or writes a file that Detect reads
// back with the new tenant and that has the new key storage.
// TestWriteUserCloudFile checks that dry reads the key storage. The fuzz
// does not use dry for it, because the YAML decoder of dry drops
// cloud.key_storage when the file has a key such as "00".
func FuzzWriteUserCloudFile(f *testing.F) {
	f.Add("version: 2\ncloud:\n  tenant: old.safedep.io\n  key_storage: file\n")
	f.Add("use_cases:\n  packages: {enabled: true}\n")
	f.Add("cloud: linked\n")
	f.Add("- a\n- b\n")
	f.Add("# only a comment\n")
	f.Add("")
	f.Fuzz(func(t *testing.T, existing string) {
		path := useUserConfigDir(t)
		useManagedSources(t)
		writeFile(t, path, existing)

		err := WriteUserCloudFile("acme.safedep.io", cloud.KeyStorageFile)

		if err != nil {
			require.ErrorIs(t, err, cloud.ErrInvalidUserCloudFile)
			data, rerr := os.ReadFile(path)
			require.NoError(t, rerr)
			assert.Equal(t, existing, string(data), "the refusal changed the file")
			return
		}
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		var written struct {
			Cloud struct {
				KeyStorage string `yaml:"key_storage"`
			} `yaml:"cloud"`
		}
		require.NoError(t, yaml.Unmarshal(data, &written))
		assert.Equal(t, string(cloud.KeyStorageFile), written.Cloud.KeyStorage)
		st, err := Detect()
		require.NoError(t, err)
		assert.Equal(t, "acme.safedep.io", st.Tenant)
	})
}
