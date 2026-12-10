package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/safedep/dry/tui/humanize"
	"github.com/safedep/dry/tui/table"
	"github.com/spf13/cobra"

	"github.com/safedep/cli/internal/app"
	"github.com/safedep/cli/internal/cloudpolicy"
	"github.com/safedep/cli/internal/toolinstall"
	"github.com/safedep/cli/internal/toolrelease"
	"github.com/safedep/cli/internal/toolstate"
	clitui "github.com/safedep/cli/internal/tui"
)

// The report is text from outside the CLI, so the command prints its link and not its content.
const releaseReportURL = "https://github.com/safedep/packages/blob/main/releases/%s.md"

const (
	changeNone       = toolinstall.ChangeNone
	changeInstall    = toolinstall.ChangeInstall
	changeUpdate     = toolinstall.ChangeUpdate
	changeDowngrade  = toolinstall.ChangeDowngrade
	changeOtherOwner = toolinstall.ChangeOtherOwner
	changeNotInSuite = toolinstall.ChangeNotInSuite
)

func suiteShowCmd(a *app.App) *cobra.Command {
	return &cobra.Command{
		Use:   "show",
		Short: "Show the tool versions of the suite",
		Long:  "Show the suite of the cached tool manifest: the version of each tool and the change from the installed versions. The command reads local files only.",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			insp, err := toolstate.NewInspector()
			if err != nil {
				return err
			}
			res, err := suite(cmd.Context(), insp)
			if err != nil {
				return err
			}
			return a.Output.Print(res)
		},
	}
}

type suiteResult struct {
	toolstate.ManifestInfo
	BaseSuite     string      `json:"base_suite"`
	ReleaseReport string      `json:"release_report"`
	Tools         []suiteTool `json:"tools"`
}

type suiteTool struct {
	Name      string `json:"name"`
	Version   string `json:"version"`
	Revoked   bool   `json:"revoked"`
	Installed string `json:"installed"`
	Owner     string `json:"owner"`
	Change    string `json:"change"`
}

func suite(ctx context.Context, i *toolstate.Inspector) (*suiteResult, error) {
	m, err := i.Manifest(ctx)
	if err != nil {
		return nil, err
	}
	if m == nil {
		return nil, noManifestError(toolrelease.ErrNoCachedManifest)
	}
	states, err := i.Tools(m)
	if err != nil {
		return nil, err
	}
	res := &suiteResult{
		ManifestInfo:  *toolstate.NewManifestInfo(m),
		BaseSuite:     toolstate.BaseSuite(states),
		ReleaseReport: fmt.Sprintf(releaseReportURL, m.Suite),
		Tools:         make([]suiteTool, 0, len(states)),
	}
	for _, s := range states {
		t := suiteTool{Name: s.Name, Installed: s.Version, Owner: s.Owner}
		if mt, ok := m.Tools[s.Name]; ok {
			t.Version = mt.Version
			t.Revoked = slices.Contains(m.Revoked[s.Name], mt.Version)
		}
		t.Change = suiteChange(t)
		res.Tools = append(res.Tools, t)
	}
	return res, nil
}

func suiteChange(t suiteTool) string {
	return planChange(t.Owner, t.Installed, t.Version)
}

func (r *suiteResult) RenderJSON() ([]byte, error) {
	return json.MarshalIndent(r, "", "  ")
}

func (r *suiteResult) RenderTable() string {
	now := time.Now()
	rows := make([][]string, 0, len(r.Tools))
	for _, t := range r.Tools {
		version := cloudpolicy.EmptyDash(t.Version)
		if t.Revoked {
			version += " (revoked)"
		}
		rows = append(rows, []string{t.Name, version, cloudpolicy.EmptyDash(t.Installed), ownerLabel(t.Owner), t.Change})
	}
	return table.New().
		Title(fmt.Sprintf("Suite %s, channel %s", r.Suite, r.Channel)).
		Headers("TOOL", "SUITE VERSION", "INSTALLED", "OWNER", "CHANGE").
		Rows(clitui.EscapeCells(rows)...).
		Footer(clitui.EscapeText(fmt.Sprintf("Tool manifest serial %d. Issued %s. Expires %s. Base suite %s.\nRelease report: %s",
			r.Serial, humanize.Time(r.IssuedAt, now), humanize.Time(r.ExpiresAt, now), baseSuiteLabel(r.BaseSuite), r.ReleaseReport))).
		Render()
}

func (r *suiteResult) RenderPlain() string {
	var b strings.Builder
	b.WriteString(clitui.PlainRow("channel", r.Channel) + "\n")
	b.WriteString(clitui.PlainRow("serial", fmt.Sprint(r.Serial)) + "\n")
	b.WriteString(clitui.PlainRow("suite", r.Suite) + "\n")
	b.WriteString(clitui.PlainRow("base_suite", r.BaseSuite) + "\n")
	b.WriteString(clitui.PlainRow("issued_at", r.IssuedAt.Format(time.RFC3339)) + "\n")
	b.WriteString(clitui.PlainRow("expires_at", r.ExpiresAt.Format(time.RFC3339)) + "\n")
	b.WriteString(clitui.PlainRow("release_report", r.ReleaseReport) + "\n")
	b.WriteString("tool\tversion\trevoked\tinstalled\towner\tchange")
	for _, t := range r.Tools {
		b.WriteString("\n" + clitui.PlainRow(t.Name, t.Version, fmt.Sprint(t.Revoked), t.Installed, t.Owner, t.Change))
	}
	return b.String()
}
