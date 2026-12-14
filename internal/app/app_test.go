package app

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/safedep/dry/cloud"
	"github.com/safedep/dry/usefulerror"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/safedep/cli/internal/cloudmode"
	"github.com/safedep/cli/internal/config"
)

// A broken user cloud file hides where pmg and vet find the credential. A
// "run safedep auth login" hint cannot fix it, so each accessor names the
// file. Credentials in the environment do not read the file and still work.
func TestAccessorsNameAnInvalidUserCloudFile(t *testing.T) {
	tests := []struct {
		name    string
		envKey  bool
		call    func(a *App) error
		wantErr bool
	}{
		{name: "data plane", call: func(a *App) error { _, err := a.DataPlane(); return err }, wantErr: true},
		{name: "control plane", call: func(a *App) error { _, err := a.ControlPlane(); return err }, wantErr: true},
		{name: "control plane token", call: func(a *App) error { _, err := a.ControlPlaneToken(); return err }, wantErr: true},
		{name: "credential store", call: func(a *App) error { _, err := a.CredentialStore(); return err }, wantErr: true},
		{
			name:   "data plane with an API key in the environment",
			envKey: true,
			call:   func(a *App) error { _, err := a.DataPlane(); return err },
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			t.Setenv("HOME", root)
			t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "xdg"))
			t.Setenv("APPDATA", filepath.Join(root, "appdata"))
			t.Setenv("SAFEDEP_API_KEY", "")
			t.Setenv("SAFEDEP_TENANT_ID", "")
			if tc.envKey {
				t.Setenv("SAFEDEP_API_KEY", "sk-env")
				t.Setenv("SAFEDEP_TENANT_ID", "acme.safedep.io")
			}
			path, err := cloud.UserCloudFilePath()
			require.NoError(t, err)
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
			require.NoError(t, os.WriteFile(path, []byte("cloud:\n  key_storage: vault\n"), 0o600))

			a := New(&config.Config{})
			t.Cleanup(a.Close)

			err = tc.call(a)

			if !tc.wantErr {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, cloud.ErrInvalidUserCloudFile)
			uerr, ok := usefulerror.AsUsefulError(err)
			require.True(t, ok)
			assert.Equal(t, cloudmode.CodeInvalidUserCloudFile, uerr.Code())
			assert.Contains(t, uerr.HumanError(), path)
		})
	}
}

// A fix that a person copies must name the profile that it fixes, in a form
// that the shell of the platform keeps as one argument: PowerShell on
// Windows, a POSIX shell elsewhere.
func TestQuoteProfileKeepsTheProfileAsOneArgument(t *testing.T) {
	tests := []struct{ profile, posix, windows string }{
		{"default", "default", "default"},
		{"work-2.eu_x", "work-2.eu_x", "work-2.eu_x"},
		{"work team", "'work team'", "'work team'"},
		{"o'neil", `'o'\''neil'`, "'o''neil'"},
		{"@work", "'@work'", "'@work'"},
		{"-x", "'-x'", "'-x'"},
	}
	for _, tc := range tests {
		assert.Equal(t, tc.posix, quoteProfile(tc.profile, false), tc.profile)
		assert.Equal(t, tc.windows, quoteProfile(tc.profile, true), tc.profile)
	}
	assert.Equal(t, "safedep auth login", CommandForProfile("safedep auth login", ""))
}
