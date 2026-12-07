package offlinecache_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	dp1playlist "github.com/display-protocol/dp1-go/playlist"

	"github.com/feral-file/ffos-user/components/feral-controld/offlinecache"
)

// The record is the published playlist and the editions sit beside it; a later
// download of the same playlist keeps the answers it did not refetch, so
// clearing the playlist still reaches every source ever cached for it.
func TestService_EditionCacheIsStoredBesideThePublishedPlaylist(t *testing.T) {
	ts := setupService(t, 0, nil)
	require.NoError(t, ts.service.Start(context.Background()))
	defer ts.service.Stop()

	const url = "https://feed.example.com/daily"
	raw := json.RawMessage(`{"id":"playlist-1","items":[{"id":"monday","source":"https://example.com/monday"},{"id":"tuesday","source":"https://example.com/tuesday"}]}`)
	monday := json.RawMessage(`{"items":[{"source":"https://example.com/monday/1"}]}`)
	tuesday := json.RawMessage(`{"items":[{"source":"https://example.com/tuesday/1"}]}`)

	require.NoError(t, ts.service.IndexPlaylistForOfflineDisplay(raw, url, 0, map[string]json.RawMessage{"monday": monday}))
	require.NoError(t, ts.service.IndexPlaylistForOfflineDisplay(raw, url, 0, map[string]json.RawMessage{"tuesday": tuesday}))

	cached, err := ts.service.CachedPlaylistForURL(url)
	require.NoError(t, err)
	assert.JSONEq(t, string(raw), string(cached))
	for item, want := range map[string]json.RawMessage{"monday": monday, "tuesday": tuesday} {
		got, err := ts.service.CachedSeriesEditions("playlist-1", item)
		require.NoError(t, err)
		assert.JSONEq(t, string(want), string(got))
	}

	cachedSource := "https://example.com/monday/1"
	require.NoError(t, ts.store.SaveItem(&offlinecache.ItemRecord{
		Item: dp1playlist.PlaylistItem{Source: cachedSource}, Entry: cachedSource,
	}))
	require.NoError(t, ts.service.ClearPlaylist("playlist-1"))
	_, err = ts.store.LoadItem(offlinecache.SourceKey(cachedSource))
	assert.Error(t, err, "an edition's capture is cleared with its playlist")
	_, err = ts.service.CachedSeriesEditions("playlist-1", "monday")
	assert.ErrorIs(t, err, offlinecache.ErrPlaylistNotFound)
}

// The queue is the caller's priority order; the ceiling cuts its tail.
func TestService_DownloadPlaylist_QueueCeilingCutsTheTail(t *testing.T) {
	ts := setupService(t, 0, nil)
	require.NoError(t, ts.service.Start(context.Background()))
	defer ts.service.Stop()
	ts.mockClassifier.EXPECT().Classify(gomock.Any(), gomock.Any()).Return(offlinecache.ClassStreaming, nil).Times(1)

	raw := json.RawMessage(`{"id":"playlist-1","items":[]}`)
	queue := []dp1playlist.PlaylistItem{{Source: "https://example.com/today"}, {Source: "https://example.com/tomorrow"}}

	_, total, err := ts.service.DownloadPlaylist(context.Background(), raw, "", 1, nil, queue)

	require.NoError(t, err)
	assert.Equal(t, 2, total)
}
