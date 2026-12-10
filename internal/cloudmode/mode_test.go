package cloudmode

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/safedep/dry/cloud"
	"github.com/safedep/dry/cloud/managed"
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

// useMode makes the machine report st and err as its mode. A managed source
// is a machine file that a test cannot create.
func useMode(t *testing.T, st managed.Status, err error) {
	t.Helper()
	old := detect
	detect = func() (managed.Status, error) { return st, err }
	t.Cleanup(func() { detect = old })
}

// skipOnManagedHost skips a test that needs the real detect of dry on a
// machine that is not managed. On a managed host the check refuses before
// it reads the user cloud file.
func skipOnManagedHost(t *testing.T) {
	t.Helper()
	sources, err := managed.Sources()
	if err != nil {
		t.Skipf("the managed sources of this host cannot be found: %v", err)
	}
	for _, source := range sources {
		if _, err := os.Lstat(source); !errors.Is(err, fs.ErrNotExist) {
			t.Skipf("this host has the managed source %s, so the check refuses before it reads the user cloud file", source)
		}
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
}

// A user-scope command that writes on a managed endpoint fights the setup
// of IT. The refusal names the managed source and exits with 3, so that an
// agent stops. A managed source that a user can change also stops the
// command with exit 3, and its code does not blame the user cloud file. On
// a machine that is not managed, a broken user cloud file names itself and
// tells the person how to fix it.
func TestCheckUserScope(t *testing.T) {
	const userPath = "/home/a/.config/safedep/cloud.yml"
	tests := []struct {
		name string
		st   managed.Status
		err  error
		// userFile, when set, is the user cloud file of a machine with the
		// real detect of dry in place of a stand-in mode.
		userFile string

		wantSource    string
		wantInvalid   bool
		wantUntrusted bool
	}{
		{
			name:       "a managed endpoint refuses",
			st:         managed.Status{Mode: managed.ModeManaged, Source: "/etc/safedep/cloud.yml"},
			wantSource: "/etc/safedep/cloud.yml",
		},
		{
			name: "user mode goes on",
			st:   managed.Status{Mode: managed.ModeUser, Source: userPath, Tenant: "acme.safedep.io"},
		},
		{name: "an unconfigured machine goes on", st: managed.Status{Mode: managed.ModeUnconfigured}},
		{
			name:          "a managed source that a user can change refuses with its own code",
			err:           fmt.Errorf("%w: /etc/safedep/cloud.yml: owned by uid 1000. Make root the owner", managed.ErrUntrustedSource),
			wantUntrusted: true,
		},
		{
			name:        "an invalid user cloud file names itself",
			err:         fmt.Errorf("%w: %s is not valid YAML", cloud.ErrInvalidUserCloudFile, userPath),
			wantInvalid: true,
		},
		{
			name:        "a real invalid user cloud file names itself",
			userFile:    "cloud:\n  key_storage: vault\n",
			wantInvalid: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			path := useUserConfigDir(t)
			if tc.userFile == "" {
				useMode(t, tc.st, tc.err)
			} else {
				skipOnManagedHost(t)
				writeFile(t, path, tc.userFile)
			}

			err := CheckUserScope()

			if tc.wantUntrusted {
				var refusal *UntrustedManagedSourceError
				require.ErrorAs(t, err, &refusal)
				assert.ErrorIs(t, err, managed.ErrUntrustedSource)
				assert.NotErrorIs(t, err, cloud.ErrInvalidUserCloudFile)
				assert.Equal(t, CodeUntrustedManagedSource, refusal.Code())
				assert.Equal(t, 3, refusal.ExitCode())
				assert.Contains(t, refusal.HumanError(), "/etc/safedep/cloud.yml")
				return
			}
			if tc.wantInvalid {
				require.ErrorIs(t, err, cloud.ErrInvalidUserCloudFile)
				uerr, ok := usefulerror.AsUsefulError(err)
				require.True(t, ok)
				assert.Equal(t, CodeInvalidUserCloudFile, uerr.Code())
				assert.Contains(t, uerr.HumanError(), path)
				return
			}
			if tc.wantSource == "" {
				assert.NoError(t, err)
				return
			}
			var refusal *ManagedEndpointError
			require.ErrorAs(t, err, &refusal)
			assert.Equal(t, tc.wantSource, refusal.Source)
			assert.Equal(t, CodeManagedEndpoint, refusal.Code())
			assert.Equal(t, 3, refusal.ExitCode())
			assert.Contains(t, refusal.HumanError(), tc.wantSource)
		})
	}
}

// The update notice of the CLI stays quiet on a managed endpoint, where IT
// owns the version of each tool. A broken user cloud file does not make a
// machine managed.
func TestManaged(t *testing.T) {
	tests := []struct {
		name string
		st   managed.Status
		err  error
		want bool
	}{
		{name: "a managed endpoint", st: managed.Status{Mode: managed.ModeManaged, Source: "/etc/safedep/cloud.yml"}, want: true},
		{name: "a managed source that a user can change", err: fmt.Errorf("%w: /etc/safedep/cloud.yml", managed.ErrUntrustedSource), want: true},
		{name: "user mode", st: managed.Status{Mode: managed.ModeUser, Tenant: "acme.safedep.io"}},
		{name: "an unconfigured machine", st: managed.Status{Mode: managed.ModeUnconfigured}},
		{name: "an invalid user cloud file", err: fmt.Errorf("%w: not valid YAML", cloud.ErrInvalidUserCloudFile)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			useMode(t, tc.st, tc.err)
			assert.Equal(t, tc.want, Managed())
		})
	}
}
