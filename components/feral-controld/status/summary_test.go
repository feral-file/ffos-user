package status

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	dp1playlist "github.com/display-protocol/dp1-go/playlist"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/feral-file/ffos-user/components/feral-controld/dp1"
	"github.com/feral-file/ffos-user/components/feral-controld/mediahealth"
	"github.com/feral-file/ffos-user/components/feral-controld/relayer"
	"github.com/feral-file/ffos-user/components/feral-controld/statusform"
	"github.com/feral-file/ffos-user/components/feral-controld/wrapper"
)

// Both digests are wire contracts a controller reproduces from the document
// it sent; the vectors were computed outside controld (Python hashlib) and
// are the file ff-app checks against too.
func TestItemsDigest_SharedVectors(t *testing.T) {
	raw, err := os.ReadFile("testdata/items-digest-vectors.json")
	require.NoError(t, err)
	var vectors struct {
		Cases []struct {
			Name          string                     `json:"name"`
			Items         []dp1playlist.PlaylistItem `json:"items"`
			ItemsDigest   string                     `json:"itemsDigest"`
			ItemIdsDigest string                     `json:"itemIdsDigest"`
		} `json:"cases"`
	}
	require.NoError(t, json.Unmarshal(raw, &vectors))
	require.NotEmpty(t, vectors.Cases)
	seen := map[string]string{}
	byName := map[string]string{}
	for _, c := range vectors.Cases {
		got := ItemsDigest(c.Items)
		assert.Equal(t, c.ItemsDigest, got, c.Name)
		assert.Len(t, got, 43, "%s: base64url of 32 bytes, unpadded", c.Name)
		if other, dup := seen[got]; dup {
			t.Errorf("%q and %q share an itemsDigest", c.Name, other)
		}
		seen[got] = c.Name
		gotIDs := ItemIdsDigest(c.Items)
		assert.Equal(t, c.ItemIdsDigest, gotIDs, c.Name)
		assert.Len(t, gotIDs, 43, c.Name)
		byName[c.Name] = gotIDs
	}
	// The cases the ids digest exists for.
	assert.Equal(t, byName["order a,b"], byName["signed source rotated (vs order a,b)"], "a rotated source keeps the works' identity")
	assert.Equal(t, byName["order a,b"], byName["padded id is trimmed (ids digest only)"], "ids are compared trimmed")
	assert.NotEqual(t, byName["id equal to another item source"], byName["no id, that source"], "an id never matches an id-less item's source")
	assert.NotEqual(t, byName["order a,b"], byName["order b,a"], "order still matters")
}

func summaryTestStatus() *PlayerStatus {
	items := []dp1playlist.PlaylistItem{
		{ID: "a", Title: "A", Source: "https://o/a"},
		{ID: "b", Title: "B", Source: "https://o/b"},
		{ID: "c", Title: "C", Source: "https://o/c"},
	}
	index := 1
	pl := &dp1.Playlist{}
	pl.ID = "playlist-1"
	pl.Items = items
	return &PlayerStatus{Ok: true, Playlist: pl, Items: &pl.Items, Index: &index}
}

func TestSummarize(t *testing.T) {
	ps := summaryTestStatus()
	health := mediahealth.ItemHealth{State: mediahealth.StateOK}
	Summarize(ps, &health, 7)

	require.NotNil(t, ps.PlaylistSummary)
	assert.Equal(t, PlaylistSummary{ID: "playlist-1", ItemCount: 3, ItemsDigest: ItemsDigest(*ps.Items), ItemIdsDigest: ItemIdsDigest(*ps.Items), HealthRevision: 7}, *ps.PlaylistSummary)
	require.NotNil(t, ps.CurrentItem)
	assert.Equal(t, "b", ps.CurrentItem.ID)
	assert.Empty(t, ps.CurrentItem.Source, "the current item obeys the status egress rule")
	assert.Equal(t, "https://o/b", (*ps.Items)[1].Source, "and is a copy: the list keeps its sources")
	require.NotNil(t, ps.CurrentItemHealth)
	assert.Equal(t, mediahealth.StateOK, ps.CurrentItemHealth.State)
}

func TestSummarize_EdgeCases(t *testing.T) {
	t.Run("nothing playing drops spoofed values and encodes null", func(t *testing.T) {
		item := dp1playlist.PlaylistItem{ID: "x"}
		ps := &PlayerStatus{PlaylistSummary: &PlaylistSummary{ItemCount: 9}, CurrentItem: &item, CurrentItemHealth: &mediahealth.ItemHealth{}}
		Summarize(ps, nil, 1)
		assert.Nil(t, ps.PlaylistSummary)
		assert.Nil(t, ps.CurrentItem)
		assert.Nil(t, ps.CurrentItemHealth)
		encoded, err := json.Marshal(ps)
		require.NoError(t, err)
		assert.Contains(t, string(encoded), `"playlistSummary":null`)
	})
	t.Run("index out of range keeps the summary only", func(t *testing.T) {
		ps := summaryTestStatus()
		bad := 3
		ps.Index = &bad
		Summarize(ps, &mediahealth.ItemHealth{}, 1)
		require.NotNil(t, ps.PlaylistSummary)
		assert.Nil(t, ps.CurrentItem)
		assert.Nil(t, ps.CurrentItemHealth)
	})
	t.Run("no index", func(t *testing.T) {
		ps := summaryTestStatus()
		ps.Index = nil
		Summarize(ps, nil, 1)
		require.NotNil(t, ps.PlaylistSummary)
		assert.Nil(t, ps.CurrentItem)
	})
	t.Run("no playlist document keeps an empty id", func(t *testing.T) {
		ps := summaryTestStatus()
		ps.Playlist = nil
		Summarize(ps, nil, 1)
		assert.Equal(t, "", ps.PlaylistSummary.ID)
		assert.Equal(t, 3, ps.PlaylistSummary.ItemCount)
	})
}

// SummaryForm (the poller's and checkStatus' projection, on the Go type) and
// statusform.Summary (the sealing layer's, on JSON) must describe the same
// form.
func TestSummaryForm_MatchesStatusformSummary(t *testing.T) {
	ps := summaryTestStatus()
	ps.MediaHealth = []mediahealth.ItemHealth{{State: mediahealth.StateOK}, {State: mediahealth.StateUnknown}, {State: mediahealth.StateOK}}
	Summarize(ps, &ps.MediaHealth[1], 2)

	full, err := json.Marshal(ps)
	require.NoError(t, err)
	viaJSON, err := statusform.Summary(full)
	require.NoError(t, err)
	viaType, err := json.Marshal(SummaryForm(ps))
	require.NoError(t, err)
	assert.JSONEq(t, string(viaJSON), string(viaType))

	assert.NotNil(t, ps.Items, "SummaryForm does not modify its input")
	for _, key := range []string{`"items"`, `"mediaHealth"`, `"playlist"`} {
		assert.NotContains(t, string(viaType), key+":")
	}
	assert.Contains(t, string(viaType), `"playlistSummary"`)
	assert.Contains(t, string(viaType), `"currentItem"`)
}

func TestHealthRevision(t *testing.T) {
	var r healthRevision
	assert.Equal(t, uint64(0), r.current())
	ok := []mediahealth.ItemHealth{{State: mediahealth.StateOK}}
	broken := []mediahealth.ItemHealth{{State: mediahealth.StateBroken}}

	list := []dp1playlist.PlaylistItem{{ID: "a", Source: "https://o/a"}, {ID: "b", Source: "https://o/b", Title: "old"}}
	retitled := []dp1playlist.PlaylistItem{list[0], {ID: "b", Source: "https://o/b", Title: "new"}}
	require.Equal(t, ItemsDigest(list), ItemsDigest(retitled), "the case the identity digests cannot see")

	first := r.observe(list, ok)
	assert.Equal(t, uint64(1), first, "the first observation starts the count")
	assert.Equal(t, first, r.observe(list, ok), "an unchanged round keeps it")
	assert.Equal(t, first+1, r.observe(list, broken), "a health change raises it")
	assert.Equal(t, first+2, r.observe(retitled, broken), "a title changed under the same id and source raises it")
	assert.Equal(t, first+3, r.observe(retitled[:1], broken), "a list change raises it")
	assert.Equal(t, first+4, r.observe(retitled[:1], nil), "losing the health raises it")
	assert.Equal(t, first+4, r.current())

	assert.Equal(t, uint64(0), HealthRevision(nil), "a Poller other than the concrete one answers 0")
}

func summaryPoller(reply map[string]any) (*poller, *fakeWS) {
	ws := &fakeWS{}
	return &poller{
		player:                  &fakePlayer{reply: reply},
		relayer:                 &fakeRelayer{connectedResponses: []bool{true}},
		ws:                      ws,
		json:                    wrapper.NewJSON(),
		logger:                  zap.NewNop(),
		lastRelayerStatusHashes: make(map[relayer.NotificationType]string),
		lastWSStatusHashes:      make(map[relayer.NotificationType]string),
	}, ws
}

// The push carries the summary members alongside today's list, with the
// digest over the real sources and the revision the router reads.
func TestPollPlayerStatus_CarriesSummary(t *testing.T) {
	p, ws := summaryPoller(map[string]any{"message": map[string]any{
		"ok": true, "castCommand": "displayPlaylist", "index": 1,
		"playlist": map[string]any{"id": "pl"},
		"items": []any{
			map[string]any{"id": "a", "source": "https://o/a"},
			map[string]any{"id": "b", "source": "https://o/b"},
		},
	}})
	p.itemHealthSource = func(items []dp1playlist.PlaylistItem, _ []int) []mediahealth.ItemHealth {
		return []mediahealth.ItemHealth{{State: mediahealth.StateOK}, {State: mediahealth.StateBroken}}
	}

	p.pollPlayerStatus(context.Background())

	message := ws.lastPayload.(map[string]any)["message"].(*PlayerStatus)
	require.NotNil(t, message.Items, "a status that fits stays in the full form")
	require.NotNil(t, message.PlaylistSummary)
	want := ItemsDigest([]dp1playlist.PlaylistItem{{ID: "a", Source: "https://o/a"}, {ID: "b", Source: "https://o/b"}})
	assert.Equal(t, want, message.PlaylistSummary.ItemsDigest, "the digest covers the sources the push blanks")
	assert.Equal(t, 2, message.PlaylistSummary.ItemCount)
	assert.Equal(t, uint64(1), message.PlaylistSummary.HealthRevision)
	assert.Equal(t, HealthRevision(p), message.PlaylistSummary.HealthRevision)
	require.NotNil(t, message.CurrentItem)
	assert.Equal(t, "b", message.CurrentItem.ID)
	assert.Empty(t, message.CurrentItem.Source)
	require.NotNil(t, message.CurrentItemHealth)
	assert.Equal(t, mediahealth.StateBroken, message.CurrentItemHealth.State)
}

// A refresh that changes only a title of an item that is not the current one
// leaves both digests and the summary's other members as they were. The
// revision is then the only thing that tells a summary-form controller its
// pages are out of date (PR #530 review, F2).
func TestPollPlayerStatus_RetitledItemAdvancesRevision(t *testing.T) {
	round := func(title string) map[string]any {
		return map[string]any{"message": map[string]any{
			"ok": true, "castCommand": "displayPlaylist", "index": 0,
			"items": []any{
				map[string]any{"id": "a", "source": "https://o/a"},
				map[string]any{"id": "b", "source": "https://o/b", "title": title},
			},
		}}
	}
	p, ws := summaryPoller(round("old"))
	summary := func() PlaylistSummary {
		p.pollPlayerStatus(context.Background())
		return *ws.lastPayload.(map[string]any)["message"].(*PlayerStatus).PlaylistSummary
	}

	before := summary()
	p.player.(*fakePlayer).reply = round("new")
	after := summary()

	assert.Equal(t, before.ItemsDigest, after.ItemsDigest)
	assert.Equal(t, before.ItemIdsDigest, after.ItemIdsDigest)
	assert.Equal(t, before.HealthRevision+1, after.HealthRevision)
}

// The poller always publishes the full form, however large: the "cannot fit"
// rule is per sealed copy (controlgate), and a plaintext copy, which has no
// device-side bound, must keep today's list for a released app. Its summary
// form stays small whatever the list.
func TestPollPlayerStatus_OversizeStillPublishesFull(t *testing.T) {
	pad := strings.Repeat("t", 1024)
	n := statusform.MaxSealedNotificationBodyBytes/len(pad) + 10
	items := make([]any, n)
	for i := range items {
		items[i] = map[string]any{"id": "x", "title": pad, "source": "https://o/x"}
	}
	p, ws := summaryPoller(map[string]any{"message": map[string]any{
		"ok": true, "castCommand": "displayPlaylist", "index": 0, "items": items,
	}})

	p.pollPlayerStatus(context.Background())

	message := ws.lastPayload.(map[string]any)["message"].(*PlayerStatus)
	require.NotNil(t, message.Items, "the published body keeps the list")
	assert.Len(t, *message.Items, n)
	require.NotNil(t, message.PlaylistSummary)
	assert.Equal(t, n, message.PlaylistSummary.ItemCount)
	encoded, err := json.Marshal(SummaryForm(message))
	require.NoError(t, err)
	assert.Less(t, len(encoded), 16<<10, "the summary form is small whatever the list")
}
