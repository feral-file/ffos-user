package dp1_test

import (
	"context"
	encjson "encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	dp1playlist "github.com/display-protocol/dp1-go/playlist"

	"github.com/feral-file/ffos-user/components/feral-controld/dp1"
)

// dailyPlaylist is the shape of feral-file/ffos-user#558: one series per day,
// published out of date order, today's well past the cast item cap's reach if
// the other days were expanded first.
func dailyPlaylist() dp1.Playlist {
	day := func(id, at string) dp1playlist.PlaylistItem {
		item := seriesItem()
		item.ID = uid(id)
		item.Source = "https://example.com/" + id + "/representative.mp4"
		item.DisplayAt = &at
		return item
	}
	return dp1.Playlist{Playlist: dp1playlist.Playlist{ID: "playlist-daily", Items: []dp1playlist.PlaylistItem{
		day("past", "2026-11-26T00:00:00"),
		day("tomorrow", "2026-12-08T00:00:00"),
		day("today", "2026-12-07T00:00:00"),
	}}}
}

func bigSeries(name string) string {
	items := make([]dp1playlist.PlaylistItem, 255)
	for i := range items {
		items[i] = editionItem(fmt.Sprintf("%s-%d", name, i))
	}
	return editionsBodyWithModel(len(items), dp1.SeriesArtworkModelMultiUnique, items...)
}

func pinDay(ts *testSetup, at string) {
	now, _ := time.Parse(time.RFC3339, at)
	dp1.SetScheduleClock(ts.client, func() time.Time { return now }, func() *time.Location { return time.UTC })
}

func realCodecs(ts *testSetup) {
	ts.mockJSON.EXPECT().Unmarshal(gomock.Any(), gomock.Any()).AnyTimes().
		DoAndReturn(func(data []byte, v interface{}) error { return encjson.Unmarshal(data, v) })
}

func serveOnce(ts *testSetup, itemID, body string) {
	ts.mockHTTP.EXPECT().GetContext(gomock.Any(), editionsURL("playlist-daily", itemID)).
		Return(createMockResponse(http.StatusOK, body), nil).Times(1)
	ts.mockIO.EXPECT().ReadAll(gomock.Any()).Return([]byte(body), nil).Times(1)
}

// Only the due day is fetched; the other days stay as published and count
// against no cap, whatever their position in the document.
func TestResolveSeries_SelectsTheDueDayBeforeExpanding(t *testing.T) {
	for _, tc := range []struct{ now, due string }{
		{"2026-12-07T10:00:00Z", "today"},
		{"2026-12-08T00:00:00Z", "tomorrow"},
	} {
		t.Run(tc.due, func(t *testing.T) {
			ts := setup(t)
			defer ts.teardown()
			realCodecs(ts)
			pinDay(ts, tc.now)
			serveOnce(ts, uid(tc.due), bigSeries(tc.due))

			plan := ts.client.ResolveSeriesCastPlan(ts.ctx, dailyPlaylist(), nil, nil, dp1.CAST_PLAYLIST_ITEMS_LIMIT)
			items := plan.Narrow(nil)

			require.Len(t, items, 255+2, "255 due editions plus the two other days as published")
			editions := 0
			for _, item := range items {
				if item.DisplayAt != nil && *item.DisplayAt == dueAt(tc.due) {
					editions++
				}
			}
			assert.Equal(t, 255, editions)
		})
	}
}

func dueAt(day string) string {
	for _, item := range dailyPlaylist().Items {
		if item.ID == uid(day) {
			return *item.DisplayAt
		}
	}
	return ""
}

type editionStore map[string]encjson.RawMessage

func (s editionStore) CachedSeriesEditions(_, itemID string) (encjson.RawMessage, error) {
	if body, ok := s[itemID]; ok {
		return body, nil
	}
	return nil, errors.New("not cached")
}

func (editionStore) HasReplayableItem(...string) bool { return false }

// heldStore is an editionStore with some sources captured on disk.
type heldStore struct {
	editionStore
	held map[string]bool
}

func (s heldStore) HasReplayableItem(sources ...string) bool {
	for _, source := range sources {
		if s.held[source] {
			return true
		}
	}
	return false
}

// Offline, the same resolver over the cached answer yields the same items as
// online, even once the walk's deadline has passed.
func TestResolveSeries_OfflineMatchesOnline(t *testing.T) {
	body := bigSeries("today")

	online := setup(t)
	defer online.teardown()
	realCodecs(online)
	pinDay(online, "2026-12-07T10:00:00Z")
	serveOnce(online, uid("today"), body)
	want := online.client.ResolveSeriesCastPlan(online.ctx, dailyPlaylist(), nil, nil, dp1.CAST_PLAYLIST_ITEMS_LIMIT).Narrow(nil)

	offline := setup(t)
	defer offline.teardown()
	realCodecs(offline)
	pinDay(offline, "2026-12-07T10:00:00Z")
	dp1.SetEditionStore(offline.client, editionStore{uid("today"): encjson.RawMessage(body)})
	offline.mockHTTP.EXPECT().GetContext(gomock.Any(), gomock.Any()).Return(nil, errors.New("offline")).Times(1)
	ctx, cancel := context.WithCancel(offline.ctx)
	cancel()
	got := offline.client.ResolveSeriesCastPlan(ctx, dailyPlaylist(), nil, nil, dp1.CAST_PLAYLIST_ITEMS_LIMIT).Narrow(nil)

	assert.Equal(t, want, got)
}

// A download reaches past the due day: today, then upcoming soonest first, and
// past days only when asked.
func TestResolveSeriesDownloadPlan_OrdersByDate(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()
	realCodecs(ts)
	pinDay(ts, "2026-12-07T10:00:00Z")
	for _, day := range []string{"today", "tomorrow"} {
		serveOnce(ts, uid(day), editionsBodyWithModel(1, dp1.SeriesArtworkModelMultiUnique, editionItem(day)))
	}

	plan, order := ts.client.ResolveSeriesDownloadPlan(ts.ctx, dailyPlaylist(), nil, false)

	assert.Equal(t, []int{2, 1}, order)
	assert.NotEmpty(t, plan.Segments[1].Group.Answer, "the answer is what the edition cache stores")
	assert.Nil(t, plan.Segments[0].Group, "a past day is not fetched")
}

// Read from the cache, a series never trades a captured work for editions that
// were not downloaded; with nothing captured it keeps the whole answer.
func TestResolveSeries_OfflineKeepsToWhatWasDownloaded(t *testing.T) {
	const representative = "https://example.com/today/representative.mp4"
	body := editionsBodyWithModel(2, dp1.SeriesArtworkModelMultiUnique, editionItem("a"), editionItem("b"))
	a, b := editionItem("a").Source, editionItem("b").Source
	random := dp1.SeriesPlaybackRandom

	for name, tc := range map[string]struct {
		inline string // replaces the representative's source
		held   []string
		mode   *dp1.SeriesPlaybackMode
		want   []string
	}{
		"inline representative":       {inline: "DATA:text/html,rep", want: []string{"DATA:text/html,rep"}},
		"representative only":         {held: []string{representative}, want: []string{representative}},
		"representative only, random": {held: []string{representative}, mode: &random, want: []string{representative}},
		"some editions":               {held: []string{representative, b}, want: []string{b}},
		"some editions, random":       {held: []string{representative, b}, mode: &random, want: []string{b}},
		"nothing captured":            {want: []string{a, b}},
	} {
		t.Run(name, func(t *testing.T) {
			ts := setup(t)
			defer ts.teardown()
			realCodecs(ts)
			pinDay(ts, "2026-12-07T10:00:00Z")
			held := map[string]bool{}
			for _, source := range tc.held {
				held[source] = true
			}
			dp1.SetEditionStore(ts.client, heldStore{editionStore{uid("today"): encjson.RawMessage(body)}, held})
			ts.mockHTTP.EXPECT().GetContext(gomock.Any(), gomock.Any()).Return(nil, errors.New("offline")).Times(1)

			playlist := dailyPlaylist()
			if tc.inline != "" {
				playlist.Items[2].Source = tc.inline
			}
			plan := ts.client.ResolveSeriesCastPlan(ts.ctx, playlist, nil, tc.mode, dp1.CAST_PLAYLIST_ITEMS_LIMIT)

			var got []string
			for i, seg := range plan.Segments {
				if !seg.Deferred {
					for _, item := range (dp1.CastPlan{Segments: plan.Segments[i : i+1]}).Narrow(tc.mode) {
						got = append(got, item.Source)
					}
				}
			}
			assert.Equal(t, tc.want, got)
		})
	}
}

// An inline edition needs no capture, so it stays beside the captured ones.
func TestResolveSeries_OfflineKeepsInlineEditions(t *testing.T) {
	inline := editionItem("inline")
	inline.Source = "data:text/html,hi"
	captured := editionItem("a")
	body := editionsBodyWithModel(3, dp1.SeriesArtworkModelMultiUnique, inline, captured, editionItem("b"))
	ts := setup(t)
	defer ts.teardown()
	realCodecs(ts)
	pinDay(ts, "2026-12-07T10:00:00Z")
	dp1.SetEditionStore(ts.client, heldStore{editionStore{uid("today"): encjson.RawMessage(body)}, map[string]bool{captured.Source: true}})
	ts.mockHTTP.EXPECT().GetContext(gomock.Any(), gomock.Any()).Return(nil, errors.New("offline")).Times(1)

	plan := ts.client.ResolveSeriesCastPlan(ts.ctx, dailyPlaylist(), nil, nil, dp1.CAST_PLAYLIST_ITEMS_LIMIT)

	var got []string
	for _, item := range plan.Segments[2].Group.Editions {
		got = append(got, item.Source)
	}
	assert.Equal(t, []string{inline.Source, captured.Source}, got)
}

// An item without displayAt is always due, but it must not spend the whole cap
// ahead of the scheduled release: the player would then show an older day.
func TestResolveSeries_ScheduledReleaseTakesTheCapFirst(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()
	realCodecs(ts)
	pinDay(ts, "2026-12-07T10:00:00Z")
	serveOnce(ts, uid("archive"), bigSeries("archive"))

	daily := dailyPlaylist()
	past, today := daily.Items[0], daily.Items[2]
	always := daily.Items[1]
	always.ID, always.DisplayAt = uid("archive"), nil
	today.Provenance, past.Provenance = nil, nil
	daily.Items = []dp1playlist.PlaylistItem{past, always, today}

	plan := ts.client.ResolveSeriesCastPlan(ts.ctx, daily, nil, nil, dp1.CAST_PLAYLIST_ITEMS_LIMIT)
	items := plan.Narrow(nil)

	require.Len(t, items, 255+1, "255 due items plus the past day as published")
	assert.Equal(t, past.ID, items[0].ID)
	assert.Equal(t, today.ID, items[255].ID, "today stays, in document order")
	assert.Equal(t, []int{1, 254, 1}, plan.Quota(nil))
}
