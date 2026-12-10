package cloudmode

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/safedep/dry/cloud"
	"github.com/safedep/dry/usefulerror"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// useUserConfigDir points the user config folder of every OS at a temp
// folder and returns the path of the user cloud file in it.
func useUserConfigDir(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "xdg"))
	t.Setenv("APPDATA", filepath.Join(root, "appdata"))
	path, err := cloud.UserCloudFilePath()
	require.NoError(t, err)
	return path
}

// useManagedSources replaces the managed sources with paths in a temp
// folder: a profile and a shared managed file, in the order of macOS.
func useManagedSources(t *testing.T) (profile, shared string) {
	t.Helper()
	dir := t.TempDir()
	profile = filepath.Join(dir, "io.safedep.cloud.plist")
	shared = filepath.Join(dir, "cloud.yml")
	old := managedSources
	managedSources = func() []string { return []string{profile, shared} }
	t.Cleanup(func() { managedSources = old })
	return profile, shared
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
}

// A user-scope command that writes on a managed endpoint fights the setup
// of IT, and status that names the wrong mode sends the person to the wrong
// fix. Each mode comes from its files, a managed signal wins over the user
// cloud file, and a broken user cloud file names itself.
func TestDetectAndCheckUserScope(t *testing.T) {
	tests := []struct {
		name      string
		profile   bool
		shared    bool
		unchecked bool // the shared managed file cannot be checked
		userFile  string

		wantMode    Mode
		wantSource  string // "profile", "shared", "user" or ""
		wantTenant  string
		wantInvalid bool
	}{
		{name: "no file is unconfigured", wantMode: Unconfigured},
		{
			name:       "a user cloud file with a tenant is user mode",
			userFile:   "version: 1\ncloud:\n  tenant: acme.safedep.io\n",
			wantMode:   User,
			wantSource: "user",
			wantTenant: "acme.safedep.io",
		},
		{
			name:     "a user cloud file with no tenant is unconfigured",
			userFile: "cloud:\n  key_storage: file\n",
			wantMode: Unconfigured,
		},
		{
			name:       "a shared managed file wins over the user cloud file",
			shared:     true,
			userFile:   "cloud:\n  tenant: acme.safedep.io\n",
			wantMode:   Managed,
			wantSource: "shared",
		},
		{
			name:       "a managed endpoint ignores a broken user cloud file",
			shared:     true,
			userFile:   "cloud:\n  key_storage: vault\n",
			wantMode:   Managed,
			wantSource: "shared",
		},
		{name: "the managed profile is managed", profile: true, wantMode: Managed, wantSource: "profile"},
		{name: "the managed profile wins over the shared managed file", profile: true, shared: true, wantMode: Managed, wantSource: "profile"},
		{name: "a managed source that cannot be checked is managed", unchecked: true, wantMode: Managed, wantSource: "shared"},
		{name: "an unknown key storage is an invalid user cloud file", userFile: "cloud:\n  key_storage: vault\n", wantInvalid: true},
		{name: "a user cloud file that does not parse is invalid", userFile: "cloud: [tenant\n", wantInvalid: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			userPath := useUserConfigDir(t)
			profile, shared := useManagedSources(t)
			if tc.profile {
				writeFile(t, profile, "<plist/>")
			}
			if tc.shared {
				writeFile(t, shared, "version: 1\n")
			}
			if tc.unchecked {
				// A file in place of the folder makes the check fail with
				// an error other than "does not exist", also for root.
				writeFile(t, filepath.Dir(shared)+"/blocker", "")
				shared = filepath.Join(filepath.Dir(shared), "blocker", "cloud.yml")
				managedSources = func() []string { return []string{profile, shared} }
			}
			if tc.userFile != "" {
				writeFile(t, userPath, tc.userFile)
			}
			sources := map[string]string{"profile": profile, "shared": shared, "user": userPath}

			st, err := Detect()
			scopeErr := CheckUserScope()

			if tc.wantInvalid {
				require.ErrorIs(t, err, cloud.ErrInvalidUserCloudFile)
				uerr, ok := usefulerror.AsUsefulError(err)
				require.True(t, ok)
				assert.Equal(t, CodeInvalidUserCloudFile, uerr.Code())
				assert.Contains(t, uerr.HumanError(), userPath)
				assert.NoError(t, scopeErr, "an invalid user cloud file is not a managed endpoint")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, Status{Mode: tc.wantMode, Source: sources[tc.wantSource], Tenant: tc.wantTenant}, st)

			if tc.wantMode != Managed {
				assert.NoError(t, scopeErr)
				return
			}
			var refusal *ManagedEndpointError
			require.ErrorAs(t, scopeErr, &refusal)
			assert.Equal(t, sources[tc.wantSource], refusal.Source)
			assert.Equal(t, CodeManagedEndpoint, refusal.Code())
			assert.Equal(t, 3, refusal.ExitCode())
			assert.Contains(t, refusal.HumanError(), sources[tc.wantSource])
		})
	}
}

// Every SafeDep tool and the IT install scripts use these paths. A path that
// moves makes a managed endpoint look like a user machine.
func TestDefaultManagedSourcesAreThePathsOfEachOS(t *testing.T) {
	got := defaultManagedSources()
	switch runtime.GOOS {
	case "linux":
		assert.Equal(t, []string{"/etc/safedep/cloud.yml"}, got)
	case "darwin":
		assert.Equal(t, []string{
			"/Library/Managed Preferences/io.safedep.cloud.plist",
			"/Library/Application Support/safedep/cloud.yml",
			"/etc/safedep/cloud.yml",
		}, got)
	case "windows":
		require.Len(t, got, 1)
		assert.Equal(t, filepath.Join("safedep", "cloud.yml"), filepath.Join(filepath.Base(filepath.Dir(got[0])), filepath.Base(got[0])))
		if appData := os.Getenv("APPDATA"); appData != "" {
			assert.NotContains(t, got[0], appData, "a machine file is not in the roaming profile")
		}
	default:
		t.Skipf("no managed sources are defined for %s", runtime.GOOS)
	}
}

// The user cloud file is free text that a person can change. Any content
// gives a mode or an error that names the invalid file, never a panic or an
// error that looks like a missing sign-in.
func FuzzDetectUserCloudFile(f *testing.F) {
	f.Add("version: 1\ncloud:\n  tenant: acme.safedep.io\n  key_storage: keychain\n")
	f.Add("cloud:\n  key_storage: file\n")
	f.Add("cloud:\n  key_storage: vault\n")
	f.Add("cloud: [tenant\n")
	f.Add("cloud:\n  tenant: [a, b]\n")
	f.Add("")
	f.Fuzz(func(t *testing.T, content string) {
		path := useUserConfigDir(t)
		useManagedSources(t)
		writeFile(t, path, content)

		st, err := Detect()
		if err != nil {
			assert.ErrorIs(t, err, cloud.ErrInvalidUserCloudFile)
			return
		}
		assert.Contains(t, []Mode{User, Unconfigured}, st.Mode)
		assert.Equal(t, st.Mode == User, st.Tenant != "")
	})
}
