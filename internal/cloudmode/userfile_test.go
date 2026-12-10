package cloudmode

import (
	"os"
	"runtime"
	"strings"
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
// The write keeps the keys that setup records there and the version of the
// file. It never writes on a managed endpoint and never replaces a file that
// the tools refuse.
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
		wantErrText string
		// marker is text of the file that the error must not show. A
		// person can paste an API key into the file, and the error goes to
		// stderr and to logs.
		marker string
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
			// The new value replaces the anchored node, and the alias then
			// names no anchor. No decoder reads such a file.
			name:        "a file with an alias of the tenant stays",
			existing:    "cloud: {tenant: &t old.safedep.io, key_storage: file}\nother: *t\n",
			storage:     cloud.KeyStorageFile,
			wantCode:    CodeInvalidUserCloudFile,
			wantInvalid: true,
		},
		{
			// The decoder of dry drops every field of the file when a key
			// such as 00 is in it, so pmg and vet would read keychain.
			name:        "a file that the decoder of dry misreads stays",
			existing:    "00: x\ncloud:\n  tenant: old.safedep.io\n",
			storage:     cloud.KeyStorageFile,
			wantCode:    CodeInvalidUserCloudFile,
			wantInvalid: true,
		},
		{
			// A rewrite keeps only the first document.
			name:        "a file with a second YAML document stays",
			existing:    "cloud:\n  tenant: old.safedep.io\n---\nnotes: keep\n",
			storage:     cloud.KeyStorageKeychain,
			wantCode:    CodeInvalidUserCloudFile,
			wantInvalid: true,
		},
		{
			// dry refuses a file above the read limit.
			name:        "a write that would pass the read limit of dry stays",
			existing:    "# " + strings.Repeat("x", maxUserCloudFileSize-40) + "\ncloud:\n  tenant: a\n",
			storage:     cloud.KeyStorageKeychain,
			wantCode:    CodeInvalidUserCloudFile,
			wantInvalid: true,
		},
		{
			// The edit drops the anchor, so the decoder of dry fails on the
			// alias of the new content. Its message quotes the lines around
			// the alias.
			name:        "a file whose alias the edit breaks stays and the error quotes no line of it",
			existing:    "cloud:\n  tenant: &t old.safedep.io\napi_key: sk-pasted-key-1234\nnote: *t\n",
			storage:     cloud.KeyStorageFile,
			wantCode:    CodeInvalidUserCloudFile,
			wantInvalid: true,
			wantErrText: "line 5, column 8",
			marker:      "sk-pasted-key-1234",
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
				if tc.marker != "" {
					assert.NotContains(t, err.Error(), tc.marker)
				}
				if tc.wantErrText != "" {
					assert.ErrorContains(t, err, tc.wantErrText)
				}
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

			got, err := cloud.ReadUserCloudFile()
			require.NoError(t, err, "the tools read the file through dry")
			assert.Equal(t, cloud.UserCloudFile{Path: path, Tenant: "acme.safedep.io", KeyStorage: tc.storage}, got)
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
// either refuses and keeps the file, or writes a file from which dry, as
// pmg and vet use it, reads the new tenant and key storage.
func FuzzWriteUserCloudFile(f *testing.F) {
	f.Add("version: 2\ncloud:\n  tenant: old.safedep.io\n  key_storage: file\n")
	f.Add("use_cases:\n  packages: {enabled: true}\n")
	f.Add("cloud: linked\n")
	f.Add("- a\n- b\n")
	f.Add("# only a comment\n")
	f.Add("")
	f.Add("cloud: {tenant: &t old.safedep.io, key_storage: file}\nother: *t\n")
	f.Add("00: x\ncloud:\n  tenant: old.safedep.io\n")
	f.Add("cloud:\n  tenant: old.safedep.io\n---\nnotes: keep\n")
	f.Add("cloud:\n  tenant: &t old.safedep.io\napi_key: sk-pasted-key-1234\nnote: *t\n")
	f.Fuzz(func(t *testing.T, existing string) {
		path := useUserConfigDir(t)
		useMode(t, managed.Status{Mode: managed.ModeUnconfigured}, nil)
		writeFile(t, path, existing)

		err := WriteUserCloudFile("acme.safedep.io", cloud.KeyStorageFile)

		if err != nil {
			require.ErrorIs(t, err, cloud.ErrInvalidUserCloudFile)
			// A long word of the file in the error is a quote of the file.
			for _, word := range strings.Fields(existing) {
				if len(word) >= 16 && !strings.Contains(path, word) {
					assert.NotContains(t, err.Error(), word, "the error quotes the file")
				}
			}
			data, rerr := os.ReadFile(path)
			require.NoError(t, rerr)
			assert.Equal(t, existing, string(data), "the refusal changed the file")
			return
		}
		got, err := cloud.ReadUserCloudFile()
		require.NoError(t, err)
		assert.Equal(t, "acme.safedep.io", got.Tenant)
		assert.Equal(t, cloud.KeyStorageFile, got.KeyStorage)
	})
}

// The YAML library of the edit can name an anchor or a tag of the file in
// its message, and a person can paste an API key into the file. dry reads
// the file first and refuses most such files, but the edit must not rely
// on that order. Its error gives a line or a fixed text only.
func TestSetTenantErrorQuotesNoContent(t *testing.T) {
	tests := []struct {
		name     string
		existing string
		marker   string
		wantText string
	}{
		{
			name:     "an unknown anchor",
			existing: "cloud:\n  tenant: *sk-pasted-key-1234\n",
			marker:   "sk-pasted-key-1234",
			wantText: "the edit cannot parse the file",
		},
		{
			name:     "an unknown anchor in a second document",
			existing: "cloud:\n  tenant: old.safedep.io\n---\nnote: *sk-pasted-key-1234\n",
			marker:   "sk-pasted-key-1234",
			wantText: "the edit cannot parse the file",
		},
		{
			name:     "a syntax error",
			existing: "cloud:\n  tenant: old.safedep.io\nsk-pasted-key-1234\n",
			marker:   "sk-pasted-key-1234",
			wantText: "line 3",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := setTenant([]byte(tc.existing), "acme.safedep.io", cloud.KeyStorageKeychain)

			require.Error(t, err)
			assert.NotContains(t, err.Error(), tc.marker)
			assert.ErrorContains(t, err, tc.wantText)
		})
	}
}
