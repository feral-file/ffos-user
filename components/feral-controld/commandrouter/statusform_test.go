package commandrouter_test

// Player status without the full item list (feral-file/feral-file#3597 step
// 2): setStatusForm's per-controller opt-in, getPlaylistItems' pages, and the
// summary members and form of checkStatus.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	dp1playlist "github.com/display-protocol/dp1-go/playlist"

	"github.com/feral-file/ffos-user/components/feral-controld/commandrouter"
	"github.com/feral-file/ffos-user/components/feral-controld/commands"
	"github.com/feral-file/ffos-user/components/feral-controld/control"
	"github.com/feral-file/ffos-user/components/feral-controld/dp1"
	"github.com/feral-file/ffos-user/components/feral-controld/mediahealth"
	"github.com/feral-file/ffos-user/components/feral-controld/playerlink"
	"github.com/feral-file/ffos-user/components/feral-controld/status"
	"github.com/feral-file/ffos-user/components/feral-controld/statusform"
)

func sealedAs(ctx context.Context, ctl string) context.Context {
	return control.WithPrincipal(ctx, control.Principal{Role: control.RoleController, ControllerID: ctl})
}

func replyMap(t *testing.T, result any) map[string]any {
	t.Helper()
	b, err := json.Marshal(result)
	require.NoError(t, err)
	var m map[string]any
	require.NoError(t, json.Unmarshal(b, &m))
	return m
}

func TestSetStatusForm(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()
	forms := statusform.NewRegistry(nil)
	commandrouter.SetStatusForms(ts.handler, forms, nil)
	set := func(ctx context.Context, args map[string]any) map[string]any {
		result, err := ts.handler.Process(ctx, commands.Command{Type: commands.CMD_SET_STATUS_FORM, Arguments: args})
		require.NoError(t, err)
		return replyMap(t, result)
	}

	got := set(sealedAs(ts.ctx, "c1"), map[string]any{"playerStatus": "summary"})
	assert.Equal(t, map[string]any{"ok": true, "playerStatus": "summary", "ttlSeconds": float64(3600)}, got)
	assert.True(t, forms.Summary("c1"))
	assert.False(t, forms.Summary("c2"), "the opt-in is the sender's own")

	got = set(sealedAs(ts.ctx, "c1"), map[string]any{"playerStatus": "full"})
	assert.Equal(t, map[string]any{"ok": true, "playerStatus": "full"}, got)
	assert.False(t, forms.Summary("c1"))

	for name, args := range map[string]map[string]any{
		"empty":         {},
		"unknown form":  {"playerStatus": "compact"},
		"not a string":  {"playerStatus": 1},
		"an extra key":  {"playerStatus": "summary", "x": 1},
		"misnamed key":  {"form": "summary"},
		"null argument": {"playerStatus": nil},
	} {
		assert.Equal(t, "invalid_request", set(sealedAs(ts.ctx, "c1"), args)["error"], name)
	}
	assert.False(t, forms.Summary("c1"), "a refused request changes nothing")

	// Plaintext has no controller to apply the form to.
	assert.Equal(t, "sealed_request_required", set(ts.ctx, map[string]any{"playerStatus": "summary"})["error"])

	// A display grant may not send it at all.
	_, err := ts.handler.Process(control.WithPrincipal(ts.ctx, control.Principal{Role: control.RoleDisplay, ControllerID: "d"}),
		commands.Command{Type: commands.CMD_SET_STATUS_FORM, Arguments: map[string]any{"playerStatus": "summary"}})
	require.ErrorIs(t, err, commandrouter.ErrPermissionDenied)
}

func TestSetStatusForm_Unavailable(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()
	result, err := ts.handler.Process(sealedAs(ts.ctx, "c1"), commands.Command{Type: commands.CMD_SET_STATUS_FORM, Arguments: map[string]any{"playerStatus": "summary"}})
	require.NoError(t, err)
	assert.Equal(t, "unavailable", replyMap(t, result)["error"])
}

func pageTestStatus(n int, title string) *status.PlayerStatus {
	items := make([]dp1playlist.PlaylistItem, n)
	for i := range items {
		items[i] = dp1playlist.PlaylistItem{ID: fmt.Sprintf("id-%d", i), Title: title, Source: fmt.Sprintf("https://o/%d", i)}
	}
	items[2].ID = "" // an item without an id
	pl := &dp1.Playlist{}
	pl.ID = "pl"
	pl.Items = items
	index := 0
	return &status.PlayerStatus{Ok: true, Playlist: pl, Items: &pl.Items, Index: &index, SkippedIndices: []int{3, 150}}
}

func TestGetPlaylistItems(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()
	ps := pageTestStatus(250, "t")
	digest := status.ItemsDigest(*ps.Items)
	ts.mockStatusPoller.EXPECT().FetchPlayerStatus(gomock.Any()).Return(ps, nil).AnyTimes()
	var asked []dp1playlist.PlaylistItem
	var askedSkipped []int
	commandrouter.SetStatusForms(ts.handler, nil, func(items []dp1playlist.PlaylistItem, skipped []int) []mediahealth.ItemHealth {
		asked, askedSkipped = items, skipped
		out := make([]mediahealth.ItemHealth, len(items))
		for i := range out {
			out[i] = mediahealth.ItemHealth{State: mediahealth.StateOK}
		}
		return out
	})
	get := func(args map[string]any) map[string]any {
		result, err := ts.handler.Process(sealedAs(ts.ctx, "c1"), commands.Command{Type: commands.CMD_GET_PLAYLIST_ITEMS, Arguments: args})
		require.NoError(t, err)
		return replyMap(t, result)
	}

	t.Run("first page, default limit", func(t *testing.T) {
		got := get(map[string]any{"itemsDigest": digest})
		assert.Equal(t, true, got["ok"])
		assert.Equal(t, digest, got["itemsDigest"])
		assert.Equal(t, status.ItemIdsDigest(*ps.Items), got["itemIdsDigest"])
		assert.Equal(t, float64(250), got["itemCount"])
		assert.Equal(t, float64(0), got["offset"])
		items := got["items"].([]any)
		require.Len(t, items, 100)
		first := items[0].(map[string]any)
		assert.Equal(t, "id-0", first["id"])
		assert.Equal(t, "", first["source"], "sources are blanked")
		assert.Len(t, got["mediaHealth"].([]any), 100)
		assert.Contains(t, got, "healthRevision")
		require.Len(t, asked, 100)
		assert.Equal(t, "https://o/0", asked[0].Source, "health is looked up by the real sources")
		assert.Equal(t, []int{3}, askedSkipped, "skipped indices inside the page")
	})
	t.Run("a middle page shifts skipped indices", func(t *testing.T) {
		got := get(map[string]any{"itemsDigest": digest, "offset": float64(140), "limit": float64(20)})
		assert.Equal(t, float64(140), got["offset"])
		items := got["items"].([]any)
		require.Len(t, items, 20)
		assert.Equal(t, "id-140", items[0].(map[string]any)["id"])
		assert.Equal(t, []int{10}, askedSkipped)
	})
	t.Run("the last page is short and past the end is empty", func(t *testing.T) {
		got := get(map[string]any{"itemsDigest": digest, "offset": float64(200)})
		assert.Len(t, got["items"].([]any), 50)
		got = get(map[string]any{"itemsDigest": digest, "offset": float64(999)})
		assert.Equal(t, true, got["ok"])
		assert.Equal(t, float64(250), got["offset"])
		assert.Empty(t, got["items"].([]any))
		assert.NotContains(t, got, "mediaHealth")
	})
	t.Run("ids form", func(t *testing.T) {
		got := get(map[string]any{"itemsDigest": digest, "form": "ids"})
		ids := got["ids"].([]any)
		require.Len(t, ids, 250, "up to 5000 ids per page")
		assert.Equal(t, "id-0", ids[0])
		assert.Nil(t, ids[2], "an item without an id is null")
		assert.NotContains(t, got, "items")
		assert.NotContains(t, got, "mediaHealth")
	})
	t.Run("stale digest", func(t *testing.T) {
		other := strings.Repeat("A", 43)
		got := get(map[string]any{"itemsDigest": other})
		assert.Equal(t, map[string]any{"ok": false, "error": "stale_playlist", "itemsDigest": digest, "itemIdsDigest": status.ItemIdsDigest(*ps.Items), "itemCount": float64(250)}, got)
	})
	t.Run("invalid requests", func(t *testing.T) {
		for name, args := range map[string]map[string]any{
			"no digest":         {},
			"short digest":      {"itemsDigest": "abc"},
			"negative offset":   {"itemsDigest": digest, "offset": float64(-1)},
			"fractional offset": {"itemsDigest": digest, "offset": 1.5},
			"zero limit":        {"itemsDigest": digest, "limit": float64(0)},
			"items limit > 100": {"itemsDigest": digest, "limit": float64(101)},
			"ids limit > 5000":  {"itemsDigest": digest, "form": "ids", "limit": float64(5001)},
			"unknown form":      {"itemsDigest": digest, "form": "rows"},
			"unknown key":       {"itemsDigest": digest, "cursor": "x"},
		} {
			assert.Equal(t, "invalid_request", get(args)["error"], name)
		}
	})
}

// A page stops at 256 KiB of items, but always holds at least one.
func TestGetPlaylistItems_ByteBound(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()
	ps := pageTestStatus(10, strings.Repeat("x", 60<<10))
	digest := status.ItemsDigest(*ps.Items)
	ts.mockStatusPoller.EXPECT().FetchPlayerStatus(gomock.Any()).Return(ps, nil).AnyTimes()
	result, err := ts.handler.Process(ts.ctx, commands.Command{Type: commands.CMD_GET_PLAYLIST_ITEMS, Arguments: map[string]any{"itemsDigest": digest}})
	require.NoError(t, err)
	got := replyMap(t, result)
	items := got["items"].([]any)
	assert.Len(t, items, 4, "four 60 KiB items fit 256 KiB, a fifth does not")
	assert.NotContains(t, got, "mediaHealth", "no health lookup wired")
}

func TestGetPlaylistItems_NothingPlaying(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()
	ts.mockStatusPoller.EXPECT().FetchPlayerStatus(gomock.Any()).Return(&status.PlayerStatus{Ok: true}, nil)
	result, err := ts.handler.Process(ts.ctx, commands.Command{Type: commands.CMD_GET_PLAYLIST_ITEMS, Arguments: map[string]any{"itemsDigest": strings.Repeat("A", 43)}})
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"ok": false, "error": "stale_playlist", "itemsDigest": nil, "itemIdsDigest": nil, "itemCount": float64(0)}, replyMap(t, result))
}

func summaryTestSnapshot(items string) playerlink.Snapshot {
	selected := &playerlink.Occurrence{ID: "showing-one", Generation: 2, Index: 1, Stage: "presented", NavigationCommitted: true, Item: json.RawMessage(`{"source":"https://o/b"}`)}
	presented := *selected
	return playerlink.Snapshot{Instance: "host-one", Generation: 2, Revision: 7, Host: "responsive", Selected: selected, Presented: &presented,
		PresentedPlaylist: json.RawMessage(`{"id":"pl","items":` + items + `}`)}
}

func TestCheckStatus_SummaryMembersAndForm(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()
	forms := statusform.NewRegistry(nil)
	commandrouter.SetStatusForms(ts.handler, forms, func(items []dp1playlist.PlaylistItem, _ []int) []mediahealth.ItemHealth {
		require.Len(t, items, 1, "checkStatus asks for the current item only")
		require.Equal(t, "https://o/b", items[0].Source)
		return []mediahealth.ItemHealth{{State: mediahealth.StateBroken}}
	})
	commandrouter.SetNativeControls(ts.handler, &controlPlayer{state: summaryTestSnapshot(`[{"id":"a","source":"https://o/a"},{"id":"b","source":"https://o/b"}]`)})
	check := func(ctx context.Context) *status.PlayerStatus {
		result, err := ts.handler.Process(ctx, commands.Command{Type: "checkStatus"})
		require.NoError(t, err)
		reply, ok := result.(map[string]any)["message"].(*status.PlayerStatus)
		require.True(t, ok, "%#v", result)
		return reply
	}

	// Full form: today's reply, unchanged, plus the summary members.
	full := check(sealedAs(ts.ctx, "c1"))
	require.NotNil(t, full.Items)
	require.NotNil(t, full.Playlist)
	assert.Equal(t, "https://o/b", (*full.Items)[1].Source, "checkStatus keeps its sources (ff-cli download --displayed reads them)")
	require.NotNil(t, full.PlaylistSummary)
	sent := []dp1playlist.PlaylistItem{{ID: "a", Source: "https://o/a"}, {ID: "b", Source: "https://o/b"}}
	assert.Equal(t, status.PlaylistSummary{ID: "pl", ItemCount: 2, ItemsDigest: status.ItemsDigest(sent), ItemIdsDigest: status.ItemIdsDigest(sent)}, *full.PlaylistSummary)
	require.NotNil(t, full.CurrentItem)
	assert.Equal(t, "b", full.CurrentItem.ID)
	assert.Empty(t, full.CurrentItem.Source)
	require.NotNil(t, full.CurrentItemHealth)
	assert.Equal(t, mediahealth.StateBroken, full.CurrentItemHealth.State)

	// Summary form for the controller that opted in, and only for it.
	forms.Set("c1", statusform.FormSummary)
	summary := check(sealedAs(ts.ctx, "c1"))
	assert.Nil(t, summary.Items)
	assert.Nil(t, summary.Playlist)
	assert.Nil(t, summary.MediaHealth)
	assert.Equal(t, full.PlaylistSummary, summary.PlaylistSummary)
	assert.Equal(t, full.CurrentItem, summary.CurrentItem)
	assert.NotNil(t, check(sealedAs(ts.ctx, "c2")).Items)
	assert.NotNil(t, check(ts.ctx).Items, "plaintext has no opt-in")
}

// A full reply that cannot fit one sealed reply is answered in the summary
// form to a sealed caller, opted in or not: it would never have arrived. A
// plaintext reply has no such bound and stays full (ff-cli's
// `download --displayed` on a device without the protocol reads its sources).
func TestCheckStatus_Oversize(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()
	pad := strings.Repeat("t", 4096)
	var items []string
	// checkStatus carries the list twice (playlist and items), so half the
	// bound's worth of items is enough.
	for i := 0; i < statusform.MaxSealedReplyBodyBytes/len(pad)/2+10; i++ {
		items = append(items, fmt.Sprintf(`{"id":"%d","title":"%s","source":"https://o/%d"}`, i, pad, i))
	}
	commandrouter.SetNativeControls(ts.handler, &controlPlayer{state: summaryTestSnapshot("[" + strings.Join(items, ",") + "]")})
	check := func(ctx context.Context) *status.PlayerStatus {
		result, err := ts.handler.Process(ctx, commands.Command{Type: "checkStatus"})
		require.NoError(t, err)
		return result.(map[string]any)["message"].(*status.PlayerStatus)
	}

	sealed := check(sealedAs(ts.ctx, "c1"))
	assert.Nil(t, sealed.Items)
	require.NotNil(t, sealed.PlaylistSummary)
	assert.Equal(t, len(items), sealed.PlaylistSummary.ItemCount)
	encoded, err := json.Marshal(sealed)
	require.NoError(t, err)
	assert.Less(t, len(encoded), 16<<10, "the acceptance target for the summary checkStatus reply")

	plain := check(ts.ctx)
	require.NotNil(t, plain.Items, "plaintext keeps today's full reply")
	assert.Len(t, *plain.Items, len(items))
	assert.Equal(t, "https://o/1", (*plain.Items)[1].Source)
}

// Neither command is open to a display grant (§5.7): Permits refuses them
// before the router runs, like every command outside the Play shape.
func TestStatusFormCommands_DisplayGrantRefused(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()
	display := control.WithPrincipal(ts.ctx, control.Principal{Role: control.RoleDisplay, ControllerID: "d"})
	for _, cmd := range []commands.Command{
		{Type: commands.CMD_SET_STATUS_FORM, Arguments: map[string]any{"playerStatus": "summary"}},
		{Type: commands.CMD_GET_PLAYLIST_ITEMS, Arguments: map[string]any{"itemsDigest": strings.Repeat("A", 43)}},
	} {
		_, err := ts.handler.Process(display, cmd)
		require.ErrorIs(t, err, commandrouter.ErrPermissionDenied, cmd.Type)
	}
}
