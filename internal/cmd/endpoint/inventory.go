package endpoint

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	messagescontroltowerv1 "buf.build/gen/go/safedep/api/protocolbuffers/go/safedep/messages/controltower/v1"
	"github.com/safedep/cli/internal/app"
	"github.com/safedep/cli/internal/duration"
	"github.com/safedep/dry/tui/humanize"
	"github.com/safedep/dry/tui/table"
	"github.com/spf13/cobra"
)

type inventoryInput struct {
	Window      TimeWindow
	EndpointIDs []string
	Kinds       []messagescontroltowerv1.InventoryItemKind
	Scope       *messagescontroltowerv1.InventoryScope
	PageSize    uint32
	PageToken   string
	AllPages    bool
}

type inventoryScopeToken string

const (
	inventoryScopeSystem  inventoryScopeToken = "system"
	inventoryScopeProject inventoryScopeToken = "project"
)

// inventoryKindVocab maps kebab-case CLI flag values to proto enum values.
// Keep in lockstep with the InventoryItemKind enum.
var inventoryKindVocab = map[string]messagescontroltowerv1.InventoryItemKind{
	"mcp-server":        messagescontroltowerv1.InventoryItemKind_INVENTORY_ITEM_KIND_MCP_SERVER,
	"coding-agent":      messagescontroltowerv1.InventoryItemKind_INVENTORY_ITEM_KIND_CODING_AGENT,
	"ai-extension":      messagescontroltowerv1.InventoryItemKind_INVENTORY_ITEM_KIND_AI_EXTENSION,
	"cli-tool":          messagescontroltowerv1.InventoryItemKind_INVENTORY_ITEM_KIND_CLI_TOOL,
	"project-config":    messagescontroltowerv1.InventoryItemKind_INVENTORY_ITEM_KIND_PROJECT_CONFIG,
	"browser-extension": messagescontroltowerv1.InventoryItemKind_INVENTORY_ITEM_KIND_BROWSER_EXTENSION,
	"ide-extension":     messagescontroltowerv1.InventoryItemKind_INVENTORY_ITEM_KIND_IDE_EXTENSION,
	"agent-plugin":      messagescontroltowerv1.InventoryItemKind_INVENTORY_ITEM_KIND_AGENT_PLUGIN,
	"agent-skill":       messagescontroltowerv1.InventoryItemKind_INVENTORY_ITEM_KIND_AGENT_SKILL,
}

func mapKinds(values []string) ([]messagescontroltowerv1.InventoryItemKind, error) {
	out := make([]messagescontroltowerv1.InventoryItemKind, 0, len(values))
	for _, v := range values {
		k, ok := inventoryKindVocab[strings.ToLower(v)]
		if !ok {
			return nil, fmt.Errorf("unknown inventory kind %q (use one of: mcp-server|coding-agent|ai-extension|cli-tool|project-config|browser-extension|ide-extension|agent-plugin|agent-skill)", v)
		}
		out = append(out, k)
	}
	return out, nil
}

func parseInventoryScopeToken(raw string) (*inventoryScopeToken, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	tok := inventoryScopeToken(strings.ToLower(strings.TrimSpace(raw)))
	switch tok {
	case inventoryScopeSystem, inventoryScopeProject:
		return &tok, nil
	default:
		return nil, fmt.Errorf("unknown scope %q (use system|project)", raw)
	}
}

func mapInventoryScopeToken(tok *inventoryScopeToken) *messagescontroltowerv1.InventoryScope {
	if tok == nil {
		return nil
	}
	v := messagescontroltowerv1.InventoryScope_INVENTORY_SCOPE_UNSPECIFIED
	switch *tok {
	case inventoryScopeSystem:
		v = messagescontroltowerv1.InventoryScope_INVENTORY_SCOPE_SYSTEM
	case inventoryScopeProject:
		v = messagescontroltowerv1.InventoryScope_INVENTORY_SCOPE_PROJECT
	}
	return &v
}

func inventoryScopeLabel(s messagescontroltowerv1.InventoryScope) string {
	return prettyEnum(s.String(), "INVENTORY_SCOPE_")
}

func inventoryListCmd(a *app.App) *cobra.Command {
	var (
		scopeFlag, pageTokenFlag string
		since                    time.Duration
		endpoints, kindsRaw      []string
		pageSize                 uint32
		allPagesFlag             bool
	)
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List current endpoint inventory",
		Long:  "List the current inventory snapshot for one or more endpoints. Inventory events are deduped by item identity, keeping the most recent event per identity.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, err := a.ControlPlane()
			if err != nil {
				return err
			}
			window := WindowFromDuration(time.Now(), since)
			dir, err := NewDirectoryFromApp(a)
			if err != nil {
				return err
			}
			ids := make([]string, 0, len(endpoints))
			for _, ref := range endpoints {
				id, err := dir.Resolve(cmd.Context(), ref)
				if err != nil {
					return err
				}
				ids = append(ids, id)
			}
			kinds, err := mapKinds(kindsRaw)
			if err != nil {
				return err
			}
			scopeToken, err := parseInventoryScopeToken(scopeFlag)
			if err != nil {
				return err
			}
			scope := mapInventoryScopeToken(scopeToken)
			in := inventoryInput{
				Window:      window,
				EndpointIDs: ids,
				Kinds:       kinds,
				Scope:       scope,
				PageSize:    pageSize,
				PageToken:   pageTokenFlag,
				AllPages:    allPagesFlag,
			}
			res, err := runInventory(cmd.Context(), NewService(client.Connection()), dir, in)
			if err != nil {
				return err
			}
			return a.Output.Print(res)
		},
	}
	f := cmd.Flags()
	f.Var(duration.NewValue(&since, 7*24*time.Hour), "since", "trailing window length, e.g. 7d, 24h or 30m")
	f.StringSliceVar(&endpoints, "endpoint", nil, "filter by endpoint (ULID or cached hostname); repeatable")
	f.StringSliceVar(&kindsRaw, "kind", nil, "filter by inventory kind (mcp-server|coding-agent|ai-extension|cli-tool|project-config|browser-extension|ide-extension|agent-plugin|agent-skill); repeatable")
	f.StringVar(&scopeFlag, "scope", "", "filter by scope: system|project")
	f.BoolVar(&allPagesFlag, "all", false, "fetch all pages before dedupe for a complete snapshot")
	f.Uint32Var(&pageSize, "limit", 0, "page size, or the server default when 0")
	f.StringVar(&pageTokenFlag, "page-token", "", "continuation token from a prior response")
	return cmd
}

func runInventory(ctx context.Context, svc InventoryItemLister, dir *Directory, in inventoryInput) (*inventoryResult, error) {
	page := func(token string) (*InventoryItemsResult, error) {
		return svc.ListInventoryItems(ctx, InventoryItemsInput{
			Window:      in.Window,
			EndpointIDs: in.EndpointIDs,
			ItemKinds:   in.Kinds,
			Scope:       in.Scope,
			PageSize:    in.PageSize,
			PageToken:   token,
		})
	}
	res, err := page(in.PageToken)
	if err != nil {
		return nil, err
	}

	items := append([]InventoryEvent(nil), res.Items...)
	nextPage := res.NextPage

	if in.AllPages {
		seenTokens := map[string]struct{}{}
		if in.PageToken != "" {
			seenTokens[in.PageToken] = struct{}{}
		}

		for nextPage != "" {
			if _, seen := seenTokens[nextPage]; seen {
				return nil, fmt.Errorf("inventory list: pagination loop detected at token %q", nextPage)
			}
			seenTokens[nextPage] = struct{}{}

			res, err := page(nextPage)
			if err != nil {
				return nil, err
			}
			items = append(items, res.Items...)
			nextPage = res.NextPage
		}
	}

	sortByName(items)

	ids := make([]string, 0, len(items))
	for _, e := range items {
		ids = append(ids, e.EndpointID)
	}
	return &inventoryResult{
		items:          items,
		nextPage:       nextPage,
		window:         in.Window,
		endpointLabels: resolveEndpointLabels(ctx, dir, ids),
	}, nil
}

// sortByName orders items by name, then by endpoint, so each item has one
// place in the output.
func sortByName(items []InventoryEvent) {
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].Name != items[j].Name {
			return items[i].Name < items[j].Name
		}
		return items[i].EndpointID < items[j].EndpointID
	})
}

type inventoryResult struct {
	items          []InventoryEvent
	nextPage       string
	window         TimeWindow
	endpointLabels map[string]string
}

func (r *inventoryResult) windowLabel() string { return r.window.Label() }

type inventoryJSONItem struct {
	EndpointID string            `json:"endpoint_id"`
	Kind       string            `json:"kind"`
	Name       string            `json:"name"`
	App        string            `json:"app"`
	Scope      string            `json:"scope"`
	ConfigPath string            `json:"config_path,omitempty"`
	Metadata   map[string]string `json:"metadata,omitempty"`
	LastSeen   time.Time         `json:"last_seen"`
}

func (r *inventoryResult) RenderJSON() ([]byte, error) {
	items := make([]inventoryJSONItem, 0, len(r.items))
	for _, e := range r.items {
		items = append(items, inventoryJSONItem{
			EndpointID: e.EndpointID,
			Kind:       inventoryKindLabel(e.Kind),
			Name:       inventoryDisplayName(e),
			App:        e.App,
			Scope:      inventoryScopeLabel(e.Scope),
			ConfigPath: e.ConfigPath,
			Metadata:   e.Metadata,
			LastSeen:   e.Timestamp,
		})
	}
	out := struct {
		Items         []inventoryJSONItem `json:"items"`
		NextPageToken string              `json:"next_page_token,omitempty"`
	}{Items: items, NextPageToken: r.nextPage}
	return json.MarshalIndent(out, "", "  ")
}

func (r *inventoryResult) itemRow(e InventoryEvent) []string {
	return []string{
		endpointLabel(e.EndpointID, r.endpointLabels),
		inventoryKindLabel(e.Kind),
		inventoryDisplayName(e),
		e.App,
		inventoryScopeLabel(e.Scope),
		formatTime(e.Timestamp),
	}
}

func (r *inventoryResult) RenderPlain() string {
	if len(r.items) == 0 {
		return fmt.Sprintf("no inventory in %s. Try a wider window with --since.", r.windowLabel())
	}
	var b strings.Builder
	for _, e := range r.items {
		fmt.Fprintf(&b, "%s\n", strings.Join(r.itemRow(e), "\t"))
	}
	return strings.TrimRight(b.String(), "\n")
}

func (r *inventoryResult) RenderTable() string {
	now := time.Now()
	rows := make([][]string, 0, len(r.items))
	for _, e := range r.items {
		row := r.itemRow(e)
		row[len(row)-1] = humanize.Time(e.Timestamp, now)
		rows = append(rows, row)
	}
	t := table.New().
		Title(fmt.Sprintf("Inventory (%s)", humanWindowLabel(r.window))).
		Headers("Endpoint", "Kind", "Name", "App", "Scope", "Last Seen").
		Rows(rows...).
		EmptyMessage(fmt.Sprintf("No inventory in %s. Try a wider window with --since.", humanWindowLabel(r.window)))
	if len(rows) > 0 {
		footer := fmt.Sprintf("%d distinct %s", len(rows), plural(len(rows), "item", "items"))
		if r.nextPage != "" {
			footer += fmt.Sprintf(". More available: --page-token %s", r.nextPage)
		}
		t = t.Footer(footer)
	}
	return t.Render()
}
