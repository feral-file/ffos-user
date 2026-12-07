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
