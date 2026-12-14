// Package app holds the dependency-injection container shared by all
// commands. It is intentionally thin: holders of long-lived collaborators
// (config, output, credentials, plane clients), no business logic.
package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/safedep/dry/adapters"
	"github.com/safedep/dry/cloud"
	"github.com/safedep/dry/log"

	cliauth "github.com/safedep/cli/internal/auth"
	"github.com/safedep/cli/internal/cloudmode"
	"github.com/safedep/cli/internal/config"
	"github.com/safedep/cli/internal/storage"
	"github.com/safedep/cli/internal/tui"
)

const (
	envProfile     = "SAFEDEP_PROFILE"
	defaultProfile = "default"
)

// App is constructed once in main(). Output and profile are populated by
// the root command's PersistentPreRunE before any leaf RunE fires.
type App struct {
	Config *config.Config
	Output *tui.Printer

	mu                       sync.Mutex
	profile                  string
	insecureKeychainFallback bool

	credStore      cloud.CredentialStore
	apiKeyResolver cloud.CredentialResolver
	tokenResolver  cloud.CredentialResolver

	dataPlane    *cloud.Client
	controlPlane *cloud.Client
	tenant       string
	github       *adapters.GithubClient

	storage storage.Storage
}

func New(cfg *config.Config) *App {
	return &App{
		Config:  cfg,
		Output:  tui.NewPrinter(tui.AutoMode()),
		profile: defaultProfile,
	}
}

// SetProfile records the active credential profile. Called by the root
// PersistentPreRunE with the value of --profile (which may be empty).
// Resolution order: flag, then env, then built-in default.
func (a *App) SetProfile(flagValue string) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if v := strings.TrimSpace(flagValue); v != "" {
		a.profile = v
		return
	}
	if v := strings.TrimSpace(os.Getenv(envProfile)); v != "" {
		a.profile = v
		return
	}
	a.profile = defaultProfile
}

// Profile returns the active credential profile name.
func (a *App) Profile() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.profile
}

// SetInsecureKeychainFallback toggles the plaintext-file fallback for the
// keychain. Called by the root PersistentPreRunE with the value of
// --insecure-keychain-fallback. Must be set before the first credential
// store or resolver is constructed; flipping it later has no effect on
// already-cached collaborators.
func (a *App) SetInsecureKeychainFallback(enabled bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.insecureKeychainFallback = enabled
}

// InsecureKeychainFallback reports whether the person allowed the plaintext
// file fallback with --insecure-keychain-fallback.
func (a *App) InsecureKeychainFallback() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.insecureKeychainFallback
}

// KeychainOptions returns the dry/cloud options the auth flows must use
// when constructing stores or resolvers themselves. The profile is scoped
// and the insecure file fallback is enabled when the user opted in via
// --insecure-keychain-fallback. The keychain app name is left at
// dry/cloud's DefaultAppName ("safedep") so credentials saved here are
// visible to vet, pmg, and any other SafeDep tool that shares the same
// default.
func (a *App) KeychainOptions() []cloud.KeychainOption {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.keychainOptsLocked()
}

// CredentialStore returns the keychain-backed credential store, scoped to
// the active profile. Initialised lazily.
func (a *App) CredentialStore() (cloud.CredentialStore, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.credStore != nil {
		return a.credStore, nil
	}

	store, err := cloud.NewKeychainCredentialStore(a.keychainOptsLocked()...)
	if err != nil {
		return nil, cloudmode.UserCloudFileError(fmt.Errorf("app: credential store: %w", err))
	}

	a.credStore = store
	return store, nil
}

// StoredAPIKey returns the API key credentials that the keychain holds for
// the active profile, or nil when it holds none. It ignores SAFEDEP_API_KEY:
// pmg and vet read the key from the keychain, so login must decide on that
// key even when the environment holds another one.
func (a *App) StoredAPIKey() (*cloud.Credentials, error) {
	return a.StoredAPIKeyOf("")
}

// StoredAPIKeyOf is StoredAPIKey for the named profile. An empty profile is
// the active profile. setup status reads the profile of the setup record,
// which the daily audit job and the MCP entries use.
func (a *App) StoredAPIKeyOf(profile string) (*cloud.Credentials, error) {
	opts := a.KeychainOptions()
	if profile != "" {
		opts = append(opts, cloud.WithProfile(profile))
	}
	return cliauth.StoredAPIKey(opts)
}

// APIKeyResolver returns the API-key credential resolver for the active
// profile. Initialised lazily. Env vars (SAFEDEP_API_KEY +
// SAFEDEP_TENANT_ID) win over the keychain, matching the convention
// shared with vet/pmg: CI/headless environments stay self-contained
// without needing an explicit `auth login`.
//
// A keychain construction failure (e.g. headless Linux with no DBus) is
// non-fatal here: we log it and fall back to an env-only chain so the
// documented headless/CI flow keeps working when the env vars are set.
// If neither env vars nor a keychain are usable, the error surfaces at
// Resolve time on the first DataPlane() call.
func (a *App) APIKeyResolver() (cloud.CredentialResolver, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.apiKeyResolver != nil {
		return a.apiKeyResolver, nil
	}

	envResolver, err := cloud.NewEnvCredentialResolver()
	if err != nil {
		return nil, fmt.Errorf("app: env resolver: %w", err)
	}

	resolvers := []cloud.CredentialResolver{envResolver}

	keychainResolver, err := cloud.NewKeychainCredentialResolver(cloud.CredentialTypeAPIKey, a.keychainOptsLocked()...)
	switch {
	case errors.Is(err, cloud.ErrInvalidUserCloudFile):
		// Credentials in the environment do not depend on the file, so they
		// still win. Without them, Resolve returns this error, and DataPlane
		// names the file instead of asking for a sign-in.
		resolvers = append(resolvers, failingResolver{err: err})
	case err != nil:
		log.Warnf("app: keychain unavailable for API-key resolver; falling back to env-only chain: %v", err)
	default:
		resolvers = append(resolvers, keychainResolver)
	}

	a.apiKeyResolver = cloud.NewChainCredentialResolver(resolvers...)
	return a.apiKeyResolver, nil
}

// TokenResolver returns the OAuth-token credential resolver for the
// active profile. Initialised lazily.
func (a *App) TokenResolver() (cloud.CredentialResolver, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.tokenResolver != nil {
		return a.tokenResolver, nil
	}

	r, err := cloud.NewKeychainCredentialResolver(cloud.CredentialTypeToken, a.keychainOptsLocked()...)
	if err != nil {
		return nil, cloudmode.UserCloudFileError(fmt.Errorf("app: token resolver: %w", err))
	}

	a.tokenResolver = r
	return r, nil
}

// DataPlane returns the data plane client for the active profile,
// initialising it on first call. Returns a user-facing error when no
// credentials are available so commands can propagate it directly.
func (a *App) DataPlane() (*cloud.Client, error) {
	resolver, err := a.APIKeyResolver()
	if err != nil {
		return nil, err
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	if a.dataPlane != nil {
		return a.dataPlane, nil
	}

	creds, err := resolver.Resolve()
	if err != nil {
		return nil, resolveError(err)
	}

	client, err := cloud.NewDataPlaneClient(cliauth.GRPCAppName, creds)
	if err != nil {
		return nil, fmt.Errorf("app: data plane client: %w", err)
	}

	a.dataPlane = client
	return a.dataPlane, nil
}

// ControlPlane returns the control plane client for the active profile.
// If the stored access token is expired it attempts a silent refresh via the
// refresh token before building the client. On refresh failure the user is
// directed to re-authenticate.
func (a *App) ControlPlane() (*cloud.Client, error) {
	resolver, err := a.TokenResolver()
	if err != nil {
		return nil, err
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	if a.controlPlane != nil {
		return a.controlPlane, nil
	}

	creds, err := resolver.Resolve()
	if err != nil {
		return nil, resolveError(err)
	}

	creds, err = a.refreshIfExpiredLocked(creds)
	if err != nil {
		return nil, err
	}

	client, err := cloud.NewControlPlaneClient(cliauth.GRPCAppName, creds)
	if err != nil {
		return nil, fmt.Errorf("app: control plane client: %w", err)
	}

	// The tenant domain only labels output, so a credential without one
	// does not stop the command.
	if tenant, terr := creds.GetTenantDomain(); terr == nil {
		a.tenant = tenant
	} else {
		log.Debugf("app: control plane tenant domain: %v", terr)
	}

	a.controlPlane = client
	return a.controlPlane, nil
}

// Tenant returns the tenant domain of the control plane credentials, as in
// "platform-eng.acme.safedep.io". It is empty until ControlPlane succeeds, or
// when the credentials carry no tenant domain.
func (a *App) Tenant() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.tenant
}

// ControlPlaneToken returns a valid OAuth access token for the active profile,
// refreshing it silently if the stored token is expired. It returns the access
// token only, never the refresh token. Intended for handing to an external tool
// or script that calls the SafeDep control plane directly.
func (a *App) ControlPlaneToken() (string, error) {
	resolver, err := a.TokenResolver()
	if err != nil {
		return "", err
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	creds, err := resolver.Resolve()
	if err != nil {
		return "", resolveError(err)
	}

	creds, err = a.refreshIfExpiredLocked(creds)
	if err != nil {
		return "", err
	}

	token, err := creds.GetToken()
	if err != nil {
		return "", fmt.Errorf("app: access token: %w", err)
	}
	return token, nil
}

// GitHub returns the GitHub API client, initialised on first call. It reads
// GITHUB_TOKEN, GITHUB_CLIENT_ID/GITHUB_CLIENT_SECRET and the enterprise
// GITHUB_BASE_URL/GITHUB_UPLOAD_URL pair, the same variables vet uses, so
// one setup serves every SafeDep tool. Without credentials it reaches public
// repositories under the unauthenticated GitHub rate limit.
func (a *App) GitHub() (*adapters.GithubClient, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.github != nil {
		return a.github, nil
	}

	client, err := adapters.NewGithubClient(adapters.DefaultGitHubClientConfig())
	if err != nil {
		return nil, fmt.Errorf("app: github client: %w", err)
	}

	a.github = client
	return a.github, nil
}

// refreshIfExpiredLocked silently refreshes the access token when it is
// expired. It must be called with a.mu held. On success it returns new
// credentials backed by the freshly-saved keychain entry. On refresh
// failure it returns ErrRefreshFailed so the caller can prompt re-login.
//
// The refresh is bounded by a deadline. Without it a hung or unresponsive token
// endpoint blocks the caller forever, since oauth2 falls back to
// http.DefaultClient, which has no timeout.
func (a *App) refreshIfExpiredLocked(creds *cloud.Credentials) (*cloud.Credentials, error) {
	store, err := a.keychainStoreForRefreshLocked()
	if err != nil {
		return nil, fmt.Errorf("app: refresh: credential store: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	fresh, err := cliauth.RefreshAndPersistIfExpired(ctx, store, creds, a.keychainOptsLocked())
	if err != nil {
		return nil, err
	}

	if fresh != creds {
		// Token was refreshed; reset the resolver cache so future calls use the new token.
		a.tokenResolver = nil
	}

	return fresh, nil
}

// keychainStoreForRefreshLocked returns the credential store, constructing it
// if it has not been initialised yet. Must be called with a.mu held.
func (a *App) keychainStoreForRefreshLocked() (cloud.CredentialStore, error) {
	if a.credStore != nil {
		return a.credStore, nil
	}
	store, err := cloud.NewKeychainCredentialStore(a.keychainOptsLocked()...)
	if err != nil {
		return nil, err
	}
	a.credStore = store
	return store, nil
}

// Close releases resources held by lazily-initialised collaborators.
func (a *App) Close() {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.credStore != nil {
		closeAndLog("credential store", a.credStore.Close)
	}

	closeResolverIfCloseable("api-key resolver", a.apiKeyResolver)
	closeResolverIfCloseable("token resolver", a.tokenResolver)

	if a.dataPlane != nil {
		closeAndLog("data plane client", a.dataPlane.Close)
	}

	if a.controlPlane != nil {
		closeAndLog("control plane client", a.controlPlane.Close)
	}

	if a.storage != nil {
		closeAndLog("storage", a.storage.Close)
	}
}

func (a *App) keychainOptsLocked() []cloud.KeychainOption {
	opts := []cloud.KeychainOption{
		cloud.WithProfile(a.profile),
	}
	if a.insecureKeychainFallback {
		opts = append(opts, cloud.WithInsecureFileFallback())
	}
	return opts
}

// resolveError asks for a sign-in when no credentials resolve. A user cloud
// file that is not valid is a setup error, so the person gets its path and
// not a sign-in that cannot fix it.
func resolveError(err error) error {
	if errors.Is(err, cloud.ErrInvalidUserCloudFile) {
		return cloudmode.UserCloudFileError(err)
	}
	return cliauth.LoginRequiredError(err)
}

// failingResolver stands in for a keychain that cannot open, so the chain
// reports why.
type failingResolver struct {
	err error
}

func (r failingResolver) Resolve() (*cloud.Credentials, error) { return nil, r.err }

func closeResolverIfCloseable(label string, r cloud.CredentialResolver) {
	if r == nil {
		return
	}

	c, ok := r.(cloud.CloseableCredentialResolver)
	if !ok {
		return
	}

	closeAndLog(label, c.Close)
}

func closeAndLog(label string, closeFn func() error) {
	if err := closeFn(); err != nil {
		log.Warnf("app: close %s: %v", label, err)
	}
}

// CommandForProfile adds --profile to a command that a person copies to fix
// a profile. Without it the command works on the active profile of the next
// shell. An empty profile adds nothing. The profile is quoted for the shell
// of the platform when the shell would split or read it: PowerShell on
// Windows, a POSIX shell elsewhere.
func CommandForProfile(command, profile string) string {
	if profile == "" {
		return command
	}
	return command + " --profile " + quoteProfile(profile, runtime.GOOS == "windows")
}

func quoteProfile(profile string, windows bool) string {
	plain := !strings.ContainsFunc(profile, func(r rune) bool {
		return r != '-' && r != '_' && r != '.' && !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	switch {
	case plain && !strings.HasPrefix(profile, "-"):
		return profile
	case windows:
		return "'" + strings.ReplaceAll(profile, "'", "''") + "'"
	default:
		return "'" + strings.ReplaceAll(profile, "'", `'\''`) + "'"
	}
}
