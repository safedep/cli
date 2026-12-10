package tool

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/safedep/dry/release/schema"
	"github.com/safedep/dry/tui/humanize"
	"github.com/safedep/dry/tui/table"
	"github.com/spf13/cobra"

	"github.com/safedep/cli/internal/app"
	"github.com/safedep/cli/internal/cloudpolicy"
	"github.com/safedep/cli/internal/toolcache"
	clitui "github.com/safedep/cli/internal/tui"
)

func manifestSyncCmd(a *app.App) *cobra.Command {
	return &cobra.Command{
		Use:   "sync",
		Short: "Fetch and verify the tool manifest",
		Long: "Fetch the tool manifest of the stable channel from pkg.safedep.io and verify it: the Sigstore " +
			"signature of the publish workflow of safedep/packages, the channel, the serial against the " +
			"last verified manifest, and the expiry. The CLI keeps the verified manifest in its cache, and " +
			"refuses a later manifest with a lower serial.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			layout, err := toolcache.UserLayout()
			if err != nil {
				return err
			}
			client, err := newClient(cmd.Context(), layout)
			if err != nil {
				return err
			}
			m, err := client.SyncManifest(cmd.Context())
			if err != nil {
				return err
			}
			return a.Output.Print(newSyncResult(m))
		},
	}
}

type syncResult struct {
	Channel   string       `json:"channel"`
	Serial    uint64       `json:"serial"`
	Suite     string       `json:"suite"`
	IssuedAt  time.Time    `json:"issued_at"`
	ExpiresAt time.Time    `json:"expires_at"`
	Tools     []syncedTool `json:"tools"`
}

type syncedTool struct {
	Name       string   `json:"name"`
	Version    string   `json:"version"`
	MinVersion string   `json:"min_version"`
	Allowed    []string `json:"allowed"`
	Revoked    []string `json:"revoked"`
}

func newSyncResult(m schema.Manifest) *syncResult {
	r := &syncResult{
		Channel:   m.Channel,
		Serial:    m.Serial,
		Suite:     m.Suite,
		IssuedAt:  m.IssuedAt,
		ExpiresAt: m.ExpiresAt,
		Tools:     []syncedTool{},
	}
	for name, t := range m.Tools {
		allowed := make([]string, 0, len(t.Allowed))
		for _, v := range t.Allowed {
			allowed = append(allowed, v.Version)
		}
		revoked := append([]string{}, m.Revoked[name]...)
		r.Tools = append(r.Tools, syncedTool{Name: name, Version: t.Version, MinVersion: t.MinVersion, Allowed: allowed, Revoked: revoked})
	}
	sort.Slice(r.Tools, func(i, j int) bool { return r.Tools[i].Name < r.Tools[j].Name })
	return r
}

func (r *syncResult) RenderJSON() ([]byte, error) {
	return json.MarshalIndent(r, "", "  ")
}

func (r *syncResult) RenderTable() string {
	now := time.Now()
	rows := make([][]string, 0, len(r.Tools))
	for _, t := range r.Tools {
		rows = append(rows, []string{t.Name, t.Version, t.MinVersion, strings.Join(t.Allowed, ", "), cloudpolicy.EmptyDash(strings.Join(t.Revoked, ", "))})
	}
	return table.New().
		Title(fmt.Sprintf("Tool manifest %s, serial %d, suite %s", r.Channel, r.Serial, r.Suite)).
		Headers("TOOL", "VERSION", "MIN VERSION", "ALLOWED", "REVOKED").
		Rows(clitui.EscapeCells(rows)...).
		Footer(fmt.Sprintf("Issued %s. Expires %s.", humanize.Time(r.IssuedAt, now), humanize.Time(r.ExpiresAt, now))).
		Render()
}

func (r *syncResult) RenderPlain() string {
	var b strings.Builder
	b.WriteString(clitui.PlainRow("channel", r.Channel) + "\n")
	b.WriteString(clitui.PlainRow("serial", fmt.Sprint(r.Serial)) + "\n")
	b.WriteString(clitui.PlainRow("suite", r.Suite) + "\n")
	b.WriteString(clitui.PlainRow("issued_at", r.IssuedAt.Format(time.RFC3339)) + "\n")
	b.WriteString(clitui.PlainRow("expires_at", r.ExpiresAt.Format(time.RFC3339)) + "\n")
	b.WriteString("tool\tversion\tmin_version\tallowed\trevoked")
	for _, t := range r.Tools {
		b.WriteString("\n" + clitui.PlainRow(t.Name, t.Version, t.MinVersion, strings.Join(t.Allowed, ","), strings.Join(t.Revoked, ",")))
	}
	return b.String()
}
