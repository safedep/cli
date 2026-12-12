package setup

import (
	"github.com/safedep/cli/internal/app"
	"github.com/safedep/cli/internal/cmd/setup/mcp"
	"github.com/spf13/cobra"
)

// Register adds the setup command tree to root.
func Register(root *cobra.Command, a *app.App) {
	parent := &cobra.Command{
		Use:   "setup",
		Short: "Set up SafeDep for first-time use",
		Long:  "Set up SafeDep on this machine: sign in, install pmg and vet, and configure your AI coding agents.",
	}
	parent.AddCommand(installCmd(a), statusCmd(a))
	mcp.Register(parent, a)
	parent.AddCommand(uninstallCmd(a))
	root.AddCommand(parent)
}
