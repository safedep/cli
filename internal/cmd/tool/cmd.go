package tool

import (
	"context"
	"net/http"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"github.com/safedep/cli/internal/app"
	"github.com/safedep/cli/internal/config"
	"github.com/safedep/cli/internal/toolcache"
	"github.com/safedep/cli/internal/toolrelease"
)

// Register adds the tool commands to root.
func Register(root *cobra.Command, a *app.App) {
	parent := &cobra.Command{
		Use:   "tool",
		Short: "Install SafeDep tools",
		Long: "Install the SafeDep tools (safedep, pmg, vet) for the current user. Each install reads the " +
			"signed tool manifest of pkg.safedep.io and verifies the release against the identity pin of " +
			"the tool that the CLI holds.",
	}
	manifest := &cobra.Command{
		Use:   "manifest",
		Short: "Work with the signed tool manifest",
		Long: "The tool manifest of pkg.safedep.io names the versions of each SafeDep tool that the CLI may " +
			"install, the versions that it must not install, and the archive of each release.",
	}
	manifest.AddCommand(manifestSyncCmd(a))
	parent.AddCommand(manifest, installCmd(a))
	root.AddCommand(parent)
}

// newClient fetches the Sigstore trusted root and returns a client of
// pkg.safedep.io. The client keeps the manifest in the CLI cache and the
// floor record in the data folder of layout, next to the tool folders.
func newClient(ctx context.Context, layout toolcache.Layout) (*toolrelease.Client, error) {
	cacheDir, err := config.CacheDir()
	if err != nil {
		return nil, err
	}
	httpClient := &http.Client{Timeout: 10 * time.Minute}
	v, err := toolrelease.NewVerifier(ctx, cacheDir, httpClient)
	if err != nil {
		return nil, err
	}
	fetcher := toolrelease.NewHTTPFetcher(httpClient)
	return toolrelease.NewClient(toolrelease.DefaultBaseURL, fetcher, v,
		toolrelease.Dirs{Cache: cacheDir, State: filepath.Dir(layout.Tools)}), nil
}
