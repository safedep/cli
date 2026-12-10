package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/safedep/dry/tui/humanize"
	"github.com/safedep/dry/tui/table"
	"github.com/spf13/cobra"

	"github.com/safedep/cli/internal/app"
	"github.com/safedep/cli/internal/cloudpolicy"
	"github.com/safedep/cli/internal/toolrelease"
	"github.com/safedep/cli/internal/toolstate"
	"github.com/safedep/cli/internal/toolupdate"
	clitui "github.com/safedep/cli/internal/tui"
)

func listCmd(a *app.App) *cobra.Command {
	var outdated bool
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List the SafeDep tools and their install state",
		Long:  "List each SafeDep tool with its version, owner and path for the current user. The command reads local files only.",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			insp, err := toolstate.NewInspector()
			if err != nil {
				return err
			}
			res, err := list(cmd.Context(), insp, outdated)
			if err != nil {
				return err
			}
			return a.Output.Print(res)
		},
	}
	cmd.Flags().BoolVar(&outdated, "outdated", false, "show only the tools whose version is older than the latest version of the cached tool manifest")
	return cmd
}

type listResult struct {
	Manifest  *toolstate.ManifestInfo `json:"manifest"`
	BaseSuite string                  `json:"base_suite"`
	CLIUpdate *toolupdate.Update      `json:"cli_update,omitempty"`
	Tools     []listTool              `json:"tools"`
}

type listTool struct {
	toolstate.Tool
	Update *toolupdate.Update `json:"update,omitempty"`
}

func list(ctx context.Context, i *toolstate.Inspector, outdated bool) (*listResult, error) {
	m, err := i.Manifest(ctx)
	if err != nil {
		return nil, err
	}
	if outdated && m == nil {
		return nil, noManifestError(toolrelease.ErrNoCachedManifest)
	}
	tools, err := i.Tools(m)
	if err != nil {
		return nil, err
	}
	base, err := toolstate.BaseSuite(tools)
	if err != nil {
		return nil, err
	}
	res := &listResult{Manifest: toolstate.NewManifestInfo(m), BaseSuite: base, Tools: []listTool{}}
	updates := toolupdate.Updates{}
	if m != nil {
		if updates, err = toolupdate.Find(*m, i.Store); err != nil {
			return nil, err
		}
		res.CLIUpdate = updates.CLI
	}
	for _, t := range tools {
		if !outdated || t.Outdated {
			res.Tools = append(res.Tools, listTool{Tool: t, Update: updates.Tools[t.Name]})
		}
	}
	return res, nil
}

func (r *listResult) RenderJSON() ([]byte, error) {
	return json.MarshalIndent(r, "", "  ")
}

func (r *listResult) RenderTable() string {
	rows := make([][]string, 0, len(r.Tools))
	var others []string
	for _, t := range r.Tools {
		rows = append(rows, []string{t.Name, cloudpolicy.EmptyDash(t.Version), ownerLabel(t.Owner),
			cloudpolicy.EmptyDash(t.Integrity), cloudpolicy.EmptyDash(t.LatestVersion()), cloudpolicy.EmptyDash(t.VersionState()),
			cloudpolicy.EmptyDash(t.Path)})
		for _, c := range t.Copies {
			if c.Path != t.Path {
				others = append(others, fmt.Sprintf("%s at %s (%s%s)", t.Name, c.Path, c.Owner, shadowNote(c)))
			}
		}
	}
	footer := "Base suite " + baseSuiteLabel(r.BaseSuite) + ". " + manifestFooter(r.Manifest)
	if len(others) > 0 {
		footer = "Other copies: " + strings.Join(others, ", ") + ".\n" + footer
	}
	return table.New().
		Title("SafeDep tools").
		Headers("TOOL", "VERSION", "OWNER", "INTEGRITY", "LATEST", "MANIFEST", "PATH").
		Rows(clitui.EscapeCells(rows)...).
		EmptyMessage("No tool is older than the latest version of the tool manifest.").
		Footer(clitui.EscapeText(footer)).
		Render()
}

func (r *listResult) RenderPlain() string {
	var b strings.Builder
	b.WriteString(clitui.PlainRow("base_suite", r.BaseSuite) + "\n")
	b.WriteString("tool\tversion\towner\tintegrity\tlatest\tmanifest\toutdated\tpath")
	for _, t := range r.Tools {
		b.WriteString("\n" + clitui.PlainRow(t.Name, t.Version, t.Owner, t.Integrity, t.LatestVersion(), t.VersionState(), fmt.Sprint(t.Outdated), t.Path))
	}
	return b.String()
}

func ownerLabel(owner string) string {
	if owner == "" {
		return "not installed"
	}
	return owner
}

func shadowNote(c toolstate.Copy) string {
	if c.Shadow {
		return ", comes first on PATH"
	}
	return ""
}

func manifestFooter(m *toolstate.ManifestInfo) string {
	if m == nil {
		return "No verified tool manifest is in the cache. Run safedep tool manifest sync to see the latest versions."
	}
	now := time.Now()
	return fmt.Sprintf("Tool manifest %s, serial %d, suite %s. Issued %s. Expires %s.",
		m.Channel, m.Serial, m.Suite, humanize.Time(m.IssuedAt, now), humanize.Time(m.ExpiresAt, now))
}
