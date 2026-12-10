package cmd

import (
	"io"
	"testing"

	"github.com/safedep/dry/tui/output"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/safedep/cli/internal/app"
	"github.com/safedep/cli/internal/config"
)

func TestRootCommandVerboseFlag(t *testing.T) {
	output.SetVerbosity(output.Normal)
	t.Cleanup(func() { output.SetVerbosity(output.Normal) })

	a := app.New(&config.Config{})
	root := NewRootCommand(a)
	root.AddCommand(&cobra.Command{
		Use: "probe",
		RunE: func(_ *cobra.Command, _ []string) error {
			assert.Equal(t, output.Verbose, output.CurrentVerbosity())
			return nil
		},
	})
	root.SetArgs([]string{"probe", "--verbose"})

	require.NoError(t, root.Execute())
}

type fakeNotice struct{ shown int }

func (n *fakeNotice) Show() { n.shown++ }

// The update notice must know about JSON output to stay off it, must show
// after the command, and must stay out of a shell completion.
func TestRootCommandShowsTheUpdateNoticeAfterTheCommand(t *testing.T) {
	tests := []struct {
		name        string
		args        []string
		wantStarted bool
		wantJSON    bool
	}{
		{name: "a command with table output", args: []string{"probe", "-o", "table"}, wantStarted: true},
		{name: "a command with JSON output", args: []string{"probe", "-o", "json"}, wantStarted: true, wantJSON: true},
		{name: "a shell completion", args: []string{cobra.ShellCompRequestCmd, "pro"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var started, gotJSON bool
			notice := &fakeNotice{}
			old := startNotice
			startNotice = func(_ *cobra.Command, jsonOutput bool) updateNotice {
				started, gotJSON = true, jsonOutput
				return notice
			}
			t.Cleanup(func() { startNotice = old })

			root := NewRootCommand(app.New(&config.Config{}))
			root.AddCommand(&cobra.Command{
				Use: "probe",
				RunE: func(*cobra.Command, []string) error {
					assert.Zero(t, notice.shown, "the notice shows after the output of the command")
					return nil
				},
			})
			root.SetArgs(tc.args)
			root.SetOut(io.Discard)

			require.NoError(t, root.Execute())
			assert.Equal(t, tc.wantStarted, started)
			assert.Equal(t, tc.wantJSON, gotJSON)
			if tc.wantStarted {
				assert.Equal(t, 1, notice.shown)
			}
		})
	}
}
