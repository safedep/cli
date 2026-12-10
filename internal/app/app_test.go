package app

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/safedep/dry/cloud"
	"github.com/safedep/dry/usefulerror"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	cliauth "github.com/safedep/cli/internal/auth"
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

// Only the complete pair skips the sign-in of setup install. One variable
// alone leaves the run on the stored sign-in, whose refusal names both
// variables, so a typo does not link a tenant that the person did not name.
func TestEnvAPIKeyReadsOnlyTheCompletePair(t *testing.T) {
	tests := []struct {
		name   string
		key    string
		tenant string
		want   *cliauth.APIKeyInput
	}{
		{name: "both", key: "sk-ci", tenant: "ci.safedep.io", want: &cliauth.APIKeyInput{APIKey: "sk-ci", Tenant: "ci.safedep.io"}},
		{name: "the key alone", key: "sk-ci"},
		{name: "the tenant alone", tenant: "ci.safedep.io"},
		{name: "neither"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("SAFEDEP_API_KEY", tc.key)
			t.Setenv("SAFEDEP_TENANT_ID", tc.tenant)

			assert.Equal(t, tc.want, EnvAPIKey())
		})
	}
}
