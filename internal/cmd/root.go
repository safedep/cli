package cmd

import (
	"github.com/safedep/dry/tui/banner"
	tuioutput "github.com/safedep/dry/tui/output"
	"github.com/spf13/cobra"

	"github.com/safedep/cli/internal/app"
	"github.com/safedep/cli/internal/toolupdate"
	"github.com/safedep/cli/internal/tui"
	"github.com/safedep/cli/internal/version"
)

const bannerArt = `█▀ ▄▀█ █▀▀ █▀▀ █▀▄ █▀▀ █▀█ 
▄█ █▀█ █▀░ ██▄ █▄▀ ██▄ █▀▀ `

var (
	outputFlag                   string
	profileFlag                  string
	insecureKeychainFallbackFlag bool
	verboseFlag                  bool
)

type updateNotice interface{ Show() }

var startNotice = func(cmd *cobra.Command, jsonOutput bool) updateNotice {
	return toolupdate.StartNotice(cmd.Context(), jsonOutput)
}

// NewRootCommand creates the root cobra command. Persistent flags are
// resolved in PersistentPreRunE before any RunE fires, so domain commands
// can read App.Output and the resolved profile at call time.
func NewRootCommand(a *app.App) *cobra.Command {
	root := &cobra.Command{
		Use:           "safedep",
		Short:         "The SafeDep Platform CLI",
		SilenceUsage:  true,
		SilenceErrors: true,
	}

	root.PersistentFlags().StringVarP(&outputFlag, "output", "o", "", "output mode: table, plain, json (auto-detected when empty)")
	root.PersistentFlags().StringVar(&profileFlag, "profile", "", "credential profile (overrides SAFEDEP_PROFILE; defaults to \"default\")")
	root.PersistentFlags().BoolVar(&insecureKeychainFallbackFlag, "insecure-keychain-fallback", false, "store credentials in a plaintext file when no OS keychain is available (insecure)")
	root.PersistentFlags().BoolVarP(&verboseFlag, "verbose", "v", false, "show verbose error diagnostics")

	var notice updateNotice
	root.PersistentPreRunE = func(cmd *cobra.Command, args []string) error {
		mode, err := tui.ParseMode(outputFlag)
		if err != nil {
			return err
		}
		a.Output = tui.NewPrinter(mode)
		a.SetProfile(profileFlag)
		a.SetInsecureKeychainFallback(insecureKeychainFallbackFlag)
		if verboseFlag {
			tuioutput.SetVerbosity(tuioutput.Verbose)
		} else {
			tuioutput.SetVerbosity(tuioutput.Normal)
		}
		// A shell shows the stderr of a completion request while the person types.
		if cmd.Name() != cobra.ShellCompRequestCmd && cmd.Name() != cobra.ShellCompNoDescRequestCmd {
			notice = startNotice(cmd, mode == tui.ModeJSON)
		}
		return nil
	}
	root.PersistentPostRunE = func(*cobra.Command, []string) error {
		if notice != nil {
			notice.Show()
		}
		return nil
	}

	// Rich-only banner on the root help so interactive first contact has
	// identity. Plain and agent modes keep cobra's unmodified help output.
	defaultHelp := root.HelpFunc()
	root.SetHelpFunc(func(cmd *cobra.Command, args []string) {
		if cmd == root && tuioutput.CurrentMode() == tuioutput.Rich {
			banner.Banner{
				Art:     bannerArt,
				Name:    "CLI",
				Version: version.Version,
				Tagline: "The unified CLI for the SafeDep platform\n",
			}.Print()
		}
		defaultHelp(cmd, args)
	})

	return root
}
