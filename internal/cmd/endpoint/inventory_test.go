package endpoint

import (
	"context"
	"testing"
	"time"

	messagescontroltowerv1 "buf.build/gen/go/safedep/api/protocolbuffers/go/safedep/messages/controltower/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeInvSvc struct {
	pages  map[string]*InventoryItemsResult
	inputs []InventoryItemsInput
}

func (f *fakeInvSvc) ListInventoryItems(_ context.Context, in InventoryItemsInput) (*InventoryItemsResult, error) {
	f.inputs = append(f.inputs, in)
	if out, ok := f.pages[in.PageToken]; ok {
		return out, nil
	}
	return &InventoryItemsResult{}, nil
}

// One item on two endpoints is two rows. A list keyed by item alone shows
// the item on one endpoint and hides that the other holds it too.
func TestRunInventory_keepsAnItemOncePerEndpoint(t *testing.T) {
	f := &fakeInvSvc{pages: map[string]*InventoryItemsResult{
		"": {Items: []InventoryEvent{
			{Timestamp: time.Unix(200, 0), EndpointID: "ep-b", ItemIdentity: "lodash-id", Name: "lodash"},
			{Timestamp: time.Unix(100, 0), EndpointID: "ep-a", ItemIdentity: "lodash-id", Name: "lodash"},
			{Timestamp: time.Unix(100, 0), EndpointID: "ep-a", ItemIdentity: "claude-code-id", Name: "claude-code"},
		}},
	}}
	res, err := runInventory(context.Background(), f, nil, inventoryInput{})
	require.NoError(t, err)
	got := make([]string, 0, len(res.items))
	for _, it := range res.items {
		got = append(got, it.Name+"@"+it.EndpointID)
	}
	assert.Equal(t, []string{"claude-code@ep-a", "lodash@ep-a", "lodash@ep-b"}, got)
}

func TestRunInventory_allPagesFetchesEveryPage(t *testing.T) {
	f := &fakeInvSvc{pages: map[string]*InventoryItemsResult{
		"": {
			Items:    []InventoryEvent{{Timestamp: time.Unix(100, 0), EndpointID: "ep-a", ItemIdentity: "b", Name: "b"}},
			NextPage: "tok-1",
		},
		"tok-1": {
			Items: []InventoryEvent{{Timestamp: time.Unix(200, 0), EndpointID: "ep-a", ItemIdentity: "a", Name: "a"}},
		},
	}}

	res, err := runInventory(context.Background(), f, nil, inventoryInput{AllPages: true, PageSize: 1})

	require.NoError(t, err)
	require.Len(t, f.inputs, 2)
	assert.Equal(t, "", f.inputs[0].PageToken)
	assert.Equal(t, "tok-1", f.inputs[1].PageToken)
	assert.Empty(t, res.nextPage)
	require.Len(t, res.items, 2)
	assert.Equal(t, "a", res.items[0].Name)
	assert.Equal(t, "b", res.items[1].Name)
}

func TestRunInventory_allPagesDetectsPaginationLoop(t *testing.T) {
	f := &fakeInvSvc{pages: map[string]*InventoryItemsResult{
		"": {
			Items:    []InventoryEvent{{Timestamp: time.Unix(100, 0), ItemIdentity: "a", Name: "a"}},
			NextPage: "tok-loop",
		},
		"tok-loop": {
			Items:    []InventoryEvent{{Timestamp: time.Unix(200, 0), ItemIdentity: "b", Name: "b"}},
			NextPage: "tok-loop",
		},
	}}

	_, err := runInventory(context.Background(), f, nil, inventoryInput{AllPages: true})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "pagination loop detected")
}

func TestParseAndMapInventoryScopeToken(t *testing.T) {
	t.Run("empty scope is nil", func(t *testing.T) {
		tok, err := parseInventoryScopeToken("")
		require.NoError(t, err)
		assert.Nil(t, tok)
		assert.Nil(t, mapInventoryScopeToken(tok))
	})

	t.Run("system scope maps to proto enum", func(t *testing.T) {
		tok, err := parseInventoryScopeToken(" SYSTEM ")
		require.NoError(t, err)
		scope := mapInventoryScopeToken(tok)
		require.NotNil(t, scope)
		assert.Equal(t, messagescontroltowerv1.InventoryScope_INVENTORY_SCOPE_SYSTEM, *scope)
	})

	t.Run("project scope maps to proto enum", func(t *testing.T) {
		tok, err := parseInventoryScopeToken("project")
		require.NoError(t, err)
		scope := mapInventoryScopeToken(tok)
		require.NotNil(t, scope)
		assert.Equal(t, messagescontroltowerv1.InventoryScope_INVENTORY_SCOPE_PROJECT, *scope)
	})

	t.Run("invalid scope returns error", func(t *testing.T) {
		_, err := parseInventoryScopeToken("workspace")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "use system|project")
	})
}
