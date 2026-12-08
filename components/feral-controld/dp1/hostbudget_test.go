package dp1_test

import (
	encjson "encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/feral-file/ffos-user/components/feral-controld/dp1"
)

// The player refuses a whole document over its item or byte cap, so the cast
// fits both: every position keeps a work before today's series gets more
// editions, and past days are the first left out (feral-file/ffos-user#558).
func TestDP1_ResolveSeriesCastPlan_FitsTheHostLimits(t *testing.T) {
	plain := func(id, date string) string {
		return `{"id":"` + uid(id) + `","source":"https://example.com/` + id + `","displayAt":"` + date + `"}`
	}
	today := `{"id":"` + itemSeriesID + `","source":"https://example.com/today","displayAt":"2000-01-02T00:00:00",` +
		`"provenance":{"type":"seriesRegistry","contract":{"chain":"evm","seriesId":"387"}}}`
	body := `{"dpVersion":"1.1.0","id":"` + playlistUUID1 + `","title":"t","items":[` +
		plain("past", "2000-01-01T00:00:00") + `,` + today + `,` + plain("next", "2999-01-01T00:00:00") + `]}`

	tests := []struct {
		name         string
		items, bytes int
		want         []string
		editions     int
		unbounded    bool
	}{
		{name: "room for all", items: 100, bytes: 1 << 20, want: []string{"past", "next"}, editions: 20},
		{name: "item cap keeps every day", items: 5, bytes: 1 << 20, want: []string{"past", "next"}, editions: 3},
		{name: "too small for every day drops the past one", items: 2, bytes: 1 << 20, want: []string{"next"}, editions: 1},
		{name: "byte cap", items: 100, bytes: 18 << 10, want: []string{"past", "next"}},
		{name: "cap too small for anything bounds nothing", items: 100, bytes: 10, want: []string{"past", "next"}, editions: 20, unbounded: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ts := setup(t)
			defer ts.teardown()
			dp1.SetHostLimits(ts.client, func() (int, int) { return tt.items, tt.bytes })
			serveEditions(ts, playlistUUID1, itemSeriesID, manyEditionsBody(playlistUUID1, 20, "multi_unique"))
			allowRawItemModeDecode(ts)
			var playlist dp1.Playlist
			require.NoError(t, encjson.Unmarshal([]byte(body), &playlist))

			plan := ts.client.ResolveSeriesCastPlan(ts.ctx, playlist, []byte(body), nil, dp1.CAST_PLAYLIST_ITEMS_LIMIT)
			playlist.Items = plan.Narrow(nil)

			var kept []string
			editions := 0
			for _, item := range playlist.Items {
				if name := strings.TrimPrefix(item.Source, "https://example.com/"); strings.HasSuffix(name, ".mp4") {
					editions++
				} else {
					kept = append(kept, name)
				}
			}
			assert.Equal(t, tt.want, kept)
			if tt.editions > 0 {
				assert.Equal(t, tt.editions, editions)
			} else {
				assert.Positive(t, editions)
				assert.Less(t, editions, 20)
			}
			raw, err := encjson.Marshal(playlist)
			require.NoError(t, err)
			if !tt.unbounded {
				assert.LessOrEqual(t, len(raw), tt.bytes)
			}
			total := 0
			for _, n := range plan.Quota(nil) {
				total += n
			}
			assert.Equal(t, len(playlist.Items), total)
		})
	}
}

// A cached plan is flattened again long after its resolve (setSeriesPlayback),
// when the player may report other caps.
func TestDP1_CastPlanRebound_ReadsTheHostLimitsAgain(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()
	limit := 100
	dp1.SetHostLimits(ts.client, func() (int, int) { return limit, 1 << 20 })
	serveEditions(ts, playlistUUID1, itemSeriesID, manyEditionsBody(playlistUUID1, 20, "multi_unique"))
	allowRawItemModeDecode(ts)
	body := `{"dpVersion":"1.1.0","id":"` + playlistUUID1 + `","title":"t","items":[{"id":"` + itemSeriesID +
		`","source":"https://example.com/today","provenance":{"type":"seriesRegistry","contract":{"chain":"evm","seriesId":"387"}}}]}`
	var playlist dp1.Playlist
	require.NoError(t, encjson.Unmarshal([]byte(body), &playlist))
	plan := ts.client.ResolveSeriesCastPlan(ts.ctx, playlist, []byte(body), nil, dp1.CAST_PLAYLIST_ITEMS_LIMIT)

	limit = 5

	assert.Len(t, plan.Narrow(nil), 20, "one flatten and its Quota keep the caps they were read with")
	assert.Len(t, plan.Rebound().Narrow(nil), 5)
}
