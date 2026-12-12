package tool

import (
	"github.com/spf13/cobra"

	"github.com/safedep/cli/internal/app"
)

// Register adds the tool commands to root.
func Register(root *cobra.Command, a *app.App) {
	parent := &cobra.Command{
		Use:   "tool",
		Short: "Install, update and inspect SafeDep tools",
		Long:  "Install, update and remove verified releases of SafeDep tools for the current user, and show what is installed.",
	}
	manifest := &cobra.Command{
		Use:   "manifest",
		Short: "Work with the signed tool manifest",
		Long:  "The signed tool manifest lists the tool versions that safedep can install.",
	}
	manifest.AddCommand(manifestSyncCmd(a))
	suite := &cobra.Command{
		Use:   "suite",
		Short: "Show the tool suite",
		Long:  "A suite is a set of tool versions that SafeDep tested together.",
	}
	suite.AddCommand(suiteShowCmd(a))
	parent.AddCommand(manifest, suite, installCmd(a), updateCmd(a), uninstallCmd(a), listCmd(a), showCmd(a))
	root.AddCommand(parent)
}
