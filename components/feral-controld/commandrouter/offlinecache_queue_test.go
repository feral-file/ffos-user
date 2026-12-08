package commandrouter_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	dp1playlist "github.com/display-protocol/dp1-go/playlist"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/feral-file/ffos-user/components/feral-controld/commands"
	"github.com/feral-file/ffos-user/components/feral-controld/dp1"
)

// Under the queue ceiling every series keeps its representative, even when an
// earlier series alone would fill the budget.
func TestCommandHandler_DownloadPlaylist_QueuesEveryRepresentativeFirst(t *testing.T) {
	ts, mockOfflineCache := setupOfflineCache(t)
	defer ts.teardown()

	url := "https://example.com/daily.json"
	group := func(name string) dp1.CastSegment {
		editions := make([]dp1playlist.PlaylistItem, 300)
		for i := range editions {
			editions[i] = dp1playlist.PlaylistItem{Source: fmt.Sprintf("https://example.com/%s/%d", name, i)}
		}
		return dp1.CastSegment{Group: &dp1.ResolvedSeriesGroup{
			Representative: dp1playlist.PlaylistItem{Source: "https://example.com/" + name},
			Editions:       editions,
		}}
	}
	playlist := &dp1.Playlist{Playlist: dp1playlist.Playlist{ID: "playlist-1", Items: []dp1playlist.PlaylistItem{{ID: "today"}, {ID: "tomorrow"}}}}
	ts.mockDP1.EXPECT().FetchPlaylist(ts.ctx, url).Return(playlist, json.RawMessage(`{}`), nil)
	ts.mockDP1.EXPECT().ResolveSeriesDownloadPlan(ts.ctx, *playlist, gomock.Any(), false).
		Return(dp1.CastPlan{Segments: []dp1.CastSegment{group("today"), group("tomorrow")}}, []int{0, 1})
	var queue []dp1playlist.PlaylistItem
	mockOfflineCache.EXPECT().DownloadPlaylist(ts.ctx, gomock.Any(), url, dp1.MAX_PLAYLIST_ITEMS_LIMIT, gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, _ json.RawMessage, _ string, _ int, _ map[string]json.RawMessage, q []dp1playlist.PlaylistItem) (int, int, error) {
			queue = q
			return 0, len(q), nil
		})

	result, err := ts.handler.Process(ts.ctx, commands.Command{
		Type:      commands.CMD_DOWNLOAD_PLAYLIST,
		Arguments: map[string]any{"playlistUrl": url},
	})

	require.NoError(t, err)
	assertOkResponse(t, result)
	require.Len(t, queue, 602)
	assert.Equal(t, "https://example.com/today", queue[0].Source)
	assert.Equal(t, "https://example.com/tomorrow", queue[1].Source)
	assert.Equal(t, "https://example.com/today/0", queue[2].Source)
}
