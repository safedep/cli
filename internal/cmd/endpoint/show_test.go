package endpoint

import (
	"context"
	"errors"
	"testing"
	"time"

	messagescontroltowerv1 "buf.build/gen/go/safedep/api/protocolbuffers/go/safedep/messages/controltower/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeFullSvc struct {
	getOut     *GetResult
	getErr     error
	guardOut   *GuardEventsResult
	guardErr   error
	invOut     *InventorySnapshot
	invErr     error
	capturedID string
}

func (f *fakeFullSvc) Get(_ context.Context, in GetInput) (*GetResult, error) {
	f.capturedID = in.EndpointID
	return f.getOut, f.getErr
}

func (f *fakeFullSvc) ListGuardEvents(_ context.Context, _ GuardEventsInput) (*GuardEventsResult, error) {
	return f.guardOut, f.guardErr
}

func (f *fakeFullSvc) InventorySnapshot(_ context.Context, _ string) (*InventorySnapshot, error) {
	return f.invOut, f.invErr
}

func TestRunShow_resolvesByHostname(t *testing.T) {
	dir := newNopDirectory(t)
	require.NoError(t, dir.Upsert(context.Background(), []DirectoryEntry{{ID: "01KR0EKN6PMW0ZRFRN992H1PKX", Hostname: "lap"}}))
	svc := &fakeFullSvc{
		getOut:   &GetResult{ID: "01KR0EKN6PMW0ZRFRN992H1PKX", Hostname: "lap"},
		guardOut: &GuardEventsResult{},
		invOut:   &InventorySnapshot{},
	}
	res, err := runShow(context.Background(), svc, dir, showInput{Ref: "lap", Window: TimeWindow{Start: time.Unix(0, 0), End: time.Unix(1, 0)}})
	require.NoError(t, err)
	assert.Equal(t, "01KR0EKN6PMW0ZRFRN992H1PKX", svc.capturedID)
	assert.Equal(t, "lap", res.endpoint.Hostname)
}

// The inventory is the latest scan, not the --since window, so its label
// names the scan and the per-tool counts keep the window the server counted.
func TestRunShow_labelsPerToolCountsWithTheServedWindowAndInventoryWithTheScan(t *testing.T) {
	asked := TimeWindow{Start: time.Unix(0, 0), End: time.Unix(0, 0).Add(120 * 24 * time.Hour)}
	served := TimeWindow{Start: time.Unix(0, 0).Add(30 * 24 * time.Hour), End: asked.End}
	svc := &fakeFullSvc{
		getOut: &GetResult{
			ID:             "01KR0EKN6PMW0ZRFRN992H1PKX",
			PerToolVolumes: []ToolEventVolume{{Tool: "pmg", Count: 3}},
			Window:         served,
		},
		guardOut: &GuardEventsResult{},
		invOut:   &InventorySnapshot{ScannedAt: time.Now().Add(-3 * time.Hour)},
	}
	res, err := runShow(context.Background(), svc, newNopDirectory(t),
		showInput{Ref: "01KR0EKN6PMW0ZRFRN992H1PKX", Window: asked})
	require.NoError(t, err)
	out := res.RenderTable()
	assert.Contains(t, out, "Per-tool events ("+humanWindowLabel(served)+")")
	assert.Contains(t, out, "Inventory items (latest scan, 3h ago)")
}

// inventory_count is the number of distinct items of the kinds asked for.
// The snapshot RPC has no kind filter, and holds one item per event of the
// scan.
func TestRunShow_countsEachItemOfTheAskedKindsOnce(t *testing.T) {
	mcp := messagescontroltowerv1.InventoryItemKind_INVENTORY_ITEM_KIND_MCP_SERVER
	agent := messagescontroltowerv1.InventoryItemKind_INVENTORY_ITEM_KIND_CODING_AGENT
	svc := &fakeFullSvc{
		getOut:   &GetResult{ID: "01KR0EKN6PMW0ZRFRN992H1PKX"},
		guardOut: &GuardEventsResult{},
		invOut: &InventorySnapshot{Items: []InventoryEvent{
			{ItemIdentity: "github-mcp", Name: "github", Kind: mcp},
			{ItemIdentity: "github-mcp", Name: "github", Kind: mcp},
			{ItemIdentity: "claude-code", Name: "claude-code", Kind: agent},
		}},
	}
	res, err := runShow(context.Background(), svc, newNopDirectory(t), showInput{
		Ref: "01KR0EKN6PMW0ZRFRN992H1PKX", ShowInventory: true,
		InventoryKinds: []messagescontroltowerv1.InventoryItemKind{mcp},
	})
	require.NoError(t, err)
	assert.Equal(t, 1, res.inventoryCount)
	require.Len(t, res.inventoryItems, 1)
	assert.Equal(t, "github", res.inventoryItems[0].Name)
}

func TestRunShow_propagatesGetError(t *testing.T) {
	svc := &fakeFullSvc{getErr: errors.New("boom")}
	_, err := runShow(context.Background(), svc, newNopDirectory(t), showInput{Ref: "01KR0EKN6PMW0ZRFRN992H1PKX"})
	require.Error(t, err)
}

func TestRunShow_secondaryFailuresDoNotBlock(t *testing.T) {
	svc := &fakeFullSvc{
		getOut:   &GetResult{ID: "01KR0EKN6PMW0ZRFRN992H1PKX"},
		guardErr: errors.New("guard down"),
		invErr:   errors.New("inv down"),
	}
	res, err := runShow(context.Background(), svc, newNopDirectory(t), showInput{Ref: "01KR0EKN6PMW0ZRFRN992H1PKX"})
	require.NoError(t, err)
	assert.Empty(t, res.guardEvents)
	assert.Equal(t, 0, res.inventoryCount)
}

func TestShowArgs(t *testing.T) {
	t.Run("accepts one endpoint arg", func(t *testing.T) {
		err := showArgs(nil, []string{"01KR0EKN6PMW0ZRFRN992H1PKX"})
		require.NoError(t, err)
	})

	t.Run("errors with explicit guidance when missing arg", func(t *testing.T) {
		err := showArgs(nil, nil)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "missing endpoint")
		assert.Contains(t, err.Error(), "safedep endpoint list")
		assert.Contains(t, err.Error(), "safedep endpoint show <ENDPOINT-ID>")
	})

	t.Run("errors for too many args", func(t *testing.T) {
		err := showArgs(nil, []string{"a", "b"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "accepts exactly 1 endpoint argument")
	})
}
