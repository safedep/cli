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
		Long:  "Install verified releases of SafeDep tools for the current user.",
	}
	manifest := &cobra.Command{
		Use:   "manifest",
		Short: "Work with the signed tool manifest",
		Long:  "The signed tool manifest names the tool versions that the CLI may install.",
	}
	manifest.AddCommand(manifestSyncCmd(a))
	parent.AddCommand(manifest, installCmd(a))
	root.AddCommand(parent)
}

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
