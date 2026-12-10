package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/safedep/dry/tui/humanize"
	"github.com/safedep/dry/tui/panel"
	"github.com/safedep/dry/tui/table"
	"github.com/spf13/cobra"

	"github.com/safedep/cli/internal/app"
	"github.com/safedep/cli/internal/toolcache"
	"github.com/safedep/cli/internal/toolrelease"
	"github.com/safedep/cli/internal/toolstate"
	clitui "github.com/safedep/cli/internal/tui"
)

func showCmd(a *app.App) *cobra.Command {
	return &cobra.Command{
		Use:   "show <tool>",
		Short: "Show the install state of one SafeDep tool",
		Long:  "Show the receipt, the manifest state and each copy of one SafeDep tool for the current user. The command reads local files only.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := toolrelease.CheckTool(args[0]); err != nil {
				return err
			}
			insp, err := toolstate.NewInspector()
			if err != nil {
				return err
			}
			res, err := show(cmd.Context(), insp, args[0])
			if err != nil {
				return err
			}
			return a.Output.Print(res)
		},
	}
}

type showResult struct {
	toolstate.Tool
	Receipt *receiptView `json:"receipt"`
}

type receiptView struct {
	Format      int        `json:"format"`
	InstalledAt *time.Time `json:"installed_at,omitempty"`
	Files       []fileView `json:"files"`
	Links       []linkView `json:"links"`
	Setup       [][]string `json:"setup"`
}

type fileView struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

type linkView struct {
	Kind   string `json:"kind"`
	Path   string `json:"path"`
	Target string `json:"target,omitempty"`
}

func show(ctx context.Context, i *toolstate.Inspector, tool string) (*showResult, error) {
	m, err := i.Manifest(ctx)
	if err != nil {
		return nil, err
	}
	s, err := i.Tool(m, tool)
	if err != nil {
		return nil, err
	}
	res := &showResult{Tool: s}
	if s.Receipt() == nil {
		return res, nil
	}
	installed, err := i.Store.InstallTime(*s.Receipt())
	if err != nil {
		return nil, err
	}
	res.Receipt = newReceiptView(*s.Receipt(), installed)
	return res, nil
}

func newReceiptView(r toolcache.Receipt, installed time.Time) *receiptView {
	v := &receiptView{Format: r.Format, Files: []fileView{}, Links: []linkView{}, Setup: [][]string{}}
	if !installed.IsZero() {
		v.InstalledAt = &installed
	}
	for _, a := range r.Actions {
		switch a.Kind {
		case toolcache.ActionFile:
			v.Files = append(v.Files, fileView{Path: a.Path, SHA256: a.SHA256})
		case toolcache.ActionLink, toolcache.ActionCopy:
			v.Links = append(v.Links, linkView{Kind: string(a.Kind), Path: a.Path, Target: a.Target})
		case toolcache.ActionSetup:
			v.Setup = append(v.Setup, a.Args)
		}
	}
	return v
}

func (r *showResult) RenderJSON() ([]byte, error) {
	return json.MarshalIndent(r, "", "  ")
}

func (r *showResult) RenderTable() string {
	now := time.Now()
	e := clitui.EscapeLine
	p := panel.New(e(r.Name)).
		Field("Owner", e(ownerLabel(r.Owner))).
		FieldIf(r.Version != "", "Version", e(r.Version)).
		FieldIf(r.Path != "", "Path", e(r.Path)).
		FieldIf(r.Integrity != "", "Integrity", e(r.Integrity)).
		FieldIf(r.LatestVersion() != "", "Latest", e(r.LatestVersion())).
		FieldIf(r.VersionState() != "", "Manifest", e(r.VersionState()))
	if r.Receipt != nil && r.Receipt.InstalledAt != nil {
		p.Field("Installed", humanize.Time(*r.Receipt.InstalledAt, now))
	}
	if r.Manifest == nil {
		p.Field("Manifest", "not in the cache. Run safedep tool manifest sync")
	}
	parts := []string{p.Render()}

	if rc := r.Receipt; rc != nil {
		rows := make([][]string, 0, len(rc.Files)+len(rc.Links)+len(rc.Setup))
		for _, f := range rc.Files {
			rows = append(rows, []string{"file", f.Path, f.SHA256})
		}
		for _, l := range rc.Links {
			rows = append(rows, []string{l.Kind, l.Path, l.Target})
		}
		for _, s := range rc.Setup {
			rows = append(rows, []string{"setup", strings.Join(s, " "), ""})
		}
		parts = append(parts, table.New().Title("Receipt").Headers("KIND", "PATH", "DETAIL").
			Rows(clitui.EscapeCells(rows)...).Render())
	}
	if len(r.Copies) > 0 {
		rows := make([][]string, 0, len(r.Copies))
		for _, c := range r.Copies {
			rows = append(rows, []string{c.Path, c.Owner, c.Channel, shadowWord(c), strings.Join(c.Steps, ", then ")})
		}
		parts = append(parts, table.New().Title("Copies on PATH and in the link folder").
			Headers("PATH", "OWNER", "CHANNEL", "SHADOW", "REMOVE WITH").Rows(clitui.EscapeCells(rows)...).Render())
	}
	return strings.Join(parts, "\n")
}

func (r *showResult) RenderPlain() string {
	rows := [][]string{
		{"tool", r.Name},
		{"owner", r.Owner},
		{"version", r.Version},
		{"path", r.Path},
		{"integrity", r.Integrity},
		{"latest", r.LatestVersion()},
		{"manifest", r.VersionState()},
		{"outdated", fmt.Sprint(r.Outdated)},
	}
	if rc := r.Receipt; rc != nil {
		if rc.InstalledAt != nil {
			rows = append(rows, []string{"installed_at", rc.InstalledAt.Format(time.RFC3339)})
		}
		for _, f := range rc.Files {
			rows = append(rows, []string{"file", f.Path, f.SHA256})
		}
		for _, l := range rc.Links {
			rows = append(rows, []string{l.Kind, l.Path, l.Target})
		}
		for _, s := range rc.Setup {
			rows = append(rows, append([]string{"setup"}, s...))
		}
	}
	for _, c := range r.Copies {
		rows = append(rows, []string{"copy", c.Path, c.Owner, c.Channel, shadowWord(c)})
	}
	lines := make([]string, 0, len(rows))
	for _, row := range rows {
		lines = append(lines, clitui.PlainRow(row...))
	}
	return strings.Join(lines, "\n")
}

func shadowWord(c toolstate.Copy) string {
	if c.Shadow {
		return "shadow"
	}
	return "-"
}
