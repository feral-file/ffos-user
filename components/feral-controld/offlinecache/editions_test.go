package offlinecache_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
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

// The body lists no editions, so a download whose edition cache cannot be
// written queues only what the body lists: an edition's capture could not be
// cleared with the playlist.
func TestService_DownloadPlaylist_EditionCacheFailureQueuesOnlyListedItems(t *testing.T) {
	ts := setupService(t, 0, nil)
	require.NoError(t, ts.service.Start(context.Background()))
	defer ts.service.Stop()
	ts.mockClassifier.EXPECT().Classify(gomock.Any(), gomock.Any()).Return(offlinecache.ClassMedia, nil).AnyTimes()
	// The worker may reach the queued item before Stop; only the queueing matters.
	ts.mockMediaCapturer.EXPECT().Capture(gomock.Any(), gomock.Any()).Return(nil, errors.New("not captured here")).AnyTimes()
	// A directory where the edition file belongs fails the write.
	require.NoError(t, os.MkdirAll(filepath.Join(ts.dir, "playlists", "editions", "playlist-1.json", "x"), 0o750))

	queued, total, err := ts.service.DownloadPlaylist(context.Background(),
		json.RawMessage(`{"id":"playlist-1","items":[{"source":"https://example.com/plain"}]}`), "", 0,
		map[string]json.RawMessage{"monday": json.RawMessage(`{"items":[]}`)},
		[]dp1playlist.PlaylistItem{{Source: "https://example.com/monday/1"}, {Source: "https://example.com/plain"}})

	assert.ErrorIs(t, err, offlinecache.ErrPlaylistEditionsNotSaved)
	assert.ErrorContains(t, err, "1 series edition(s) not queued")
	assert.Equal(t, 1, queued)
	assert.Equal(t, 2, total)
	_, err = ts.store.LoadPlaylist("playlist-1")
	assert.NoError(t, err, "the record makes the listed item clearable")
}

// A save that brings no editions replaces an unreadable edition file rather
// than being refused by it for good.
func TestService_DownloadPlaylist_UnreadableEditionCacheIsReplacedWithoutEditions(t *testing.T) {
	ts := setupService(t, 0, nil)
	require.NoError(t, ts.service.Start(context.Background()))
	defer ts.service.Stop()
	path := filepath.Join(ts.dir, "playlists", "editions", "playlist-1.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte("not json"), 0o600))

	require.NoError(t, ts.service.IndexPlaylistForOfflineDisplay(json.RawMessage(`{"id":"playlist-1","items":[]}`), "", 0, nil))

	assert.NoFileExists(t, path)
}

// A failed body save leaves no edition file behind: nothing reclaims one that
// has no playlist record.
func TestService_DownloadPlaylist_BodySaveFailureLeavesNoEditionFile(t *testing.T) {
	ts := setupService(t, 0, nil)
	require.NoError(t, ts.service.Start(context.Background()))
	defer ts.service.Stop()
	// A directory where the playlist body belongs fails that write alone.
	require.NoError(t, os.MkdirAll(filepath.Join(ts.dir, "playlists", "playlist-1.json", "x"), 0o750))

	err := ts.service.IndexPlaylistForOfflineDisplay(json.RawMessage(`{"id":"playlist-1","items":[{"id":"monday"}]}`), "", 0,
		map[string]json.RawMessage{"monday": json.RawMessage(`{"items":[]}`)})

	assert.ErrorContains(t, err, "save playlist playlist-1")
	assert.NoFileExists(t, filepath.Join(ts.dir, "playlists", "editions", "playlist-1.json"))
}

// A failed body save puts back the editions the previous record had.
func TestService_DownloadPlaylist_BodySaveFailureRestoresPreviousEditions(t *testing.T) {
	ts := setupService(t, 0, nil)
	require.NoError(t, ts.service.Start(context.Background()))
	defer ts.service.Stop()
	body := json.RawMessage(`{"id":"playlist-1","items":[{"id":"monday"}]}`)
	require.NoError(t, ts.service.IndexPlaylistForOfflineDisplay(body, "", 0,
		map[string]json.RawMessage{"monday": json.RawMessage(`{"items":[{"source":"https://example.com/old"}]}`)}))
	// A directory where the playlist body belongs fails that write alone.
	path := filepath.Join(ts.dir, "playlists", "playlist-1.json")
	require.NoError(t, os.Remove(path))
	require.NoError(t, os.MkdirAll(filepath.Join(path, "x"), 0o750))

	err := ts.service.IndexPlaylistForOfflineDisplay(body, "", 0,
		map[string]json.RawMessage{"monday": json.RawMessage(`{"items":[{"source":"https://example.com/new"}]}`)})

	assert.ErrorContains(t, err, "save playlist playlist-1")
	editions, err := ts.store.LoadPlaylistEditions("playlist-1")
	require.NoError(t, err)
	assert.JSONEq(t, `{"items":[{"source":"https://example.com/old"}]}`, string(editions["monday"]))
}
