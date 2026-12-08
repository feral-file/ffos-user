package dp1_test

import (
	encjson "encoding/json"
	"fmt"
	"testing"

	dp1playlist "github.com/display-protocol/dp1-go/playlist"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/feral-file/ffos-user/components/feral-controld/dp1"
)

func mode(m dp1.SeriesPlaybackMode) *dp1.SeriesPlaybackMode { return &m }

func TestResolveSeriesPlaybackMode_DeviceWinsOverDocument(t *testing.T) {
	got := dp1.ResolveSeriesPlaybackMode(mode(dp1.SeriesPlaybackFull), mode(dp1.SeriesPlaybackFirst))
	assert.Equal(t, dp1.SeriesPlaybackFirst, got)
}

func TestResolveSeriesPlaybackMode_DocumentWinsWhenNoDeviceOverride(t *testing.T) {
	got := dp1.ResolveSeriesPlaybackMode(mode(dp1.SeriesPlaybackFirst), nil)
	assert.Equal(t, dp1.SeriesPlaybackFirst, got)
}

// Owner decision, 2026-10-30: content published before this field existed —
// or any series item that simply states nothing — keeps displaying exactly as
// it does today (feral-file/ffos-user#421's always-expand-every-edition
// behavior), so the default must be full, not first.
func TestResolveSeriesPlaybackMode_DefaultsToFullWhenNeitherStatesAnything(t *testing.T) {
	got := dp1.ResolveSeriesPlaybackMode(nil, nil)
	assert.Equal(t, dp1.SeriesPlaybackFull, got)
}

func TestParseSeriesPlaybackMode_AcceptsTheThreeKnownValues(t *testing.T) {
	for _, s := range []string{"first", "full", "random"} {
		got, ok := dp1.ParseSeriesPlaybackMode(s)
		require.True(t, ok, s)
		assert.Equal(t, dp1.SeriesPlaybackMode(s), got)
	}
}

func TestParseSeriesPlaybackMode_RejectsAnUnrecognizedValue(t *testing.T) {
	_, ok := dp1.ParseSeriesPlaybackMode("shuffle")
	assert.False(t, ok)
}

func TestNarrowEditions_FullKeepsEveryEdition(t *testing.T) {
	editions := []dp1playlist.PlaylistItem{editionItem("a"), editionItem("b"), editionItem("c")}
	got := dp1.NarrowEditions(dp1.SeriesPlaybackFull, dp1.SeriesArtworkModelMultiUnique, editionItem("representative"), editions)
	assert.Len(t, got, 3)
}

// An empty artworkModel — the catalog did not state it — must not narrow
// full either: that is the behavior this package had before
// SeriesArtworkModel existed, and content the catalog cannot yet tell us
// about must keep displaying exactly as it does today.
func TestNarrowEditions_FullWithUnknownArtworkModelStillKeepsEveryEdition(t *testing.T) {
	editions := []dp1playlist.PlaylistItem{editionItem("a"), editionItem("b"), editionItem("c")}
	got := dp1.NarrowEditions(dp1.SeriesPlaybackFull, "", editionItem("representative"), editions)
	assert.Len(t, got, 3)
}

// Owner decision, 2026-11-06: full/first is only a real choice for
// multi_unique (editions that genuinely differ). A single (1/1) series has
// only ever one artwork, so full must still narrow to the representative.
func TestNarrowEditions_FullNarrowsToRepresentativeForASingleSeries(t *testing.T) {
	editions := []dp1playlist.PlaylistItem{editionItem("a")}
	got := dp1.NarrowEditions(dp1.SeriesPlaybackFull, dp1.SeriesArtworkModelSingle, editionItem("representative"), editions)
	require.Len(t, got, 1)
	assert.Equal(t, uid("representative"), got[0].ID)
}

// Owner decision, 2026-11-06: a multi series' editions are identical copies
// of one artwork, so full gains nothing by displaying all of them — it must
// narrow to the representative exactly as first would.
func TestNarrowEditions_FullNarrowsToRepresentativeForAMultiSeries(t *testing.T) {
	editions := []dp1playlist.PlaylistItem{editionItem("a"), editionItem("b"), editionItem("c")}
	got := dp1.NarrowEditions(dp1.SeriesPlaybackFull, dp1.SeriesArtworkModelMulti, editionItem("representative"), editions)
	require.Len(t, got, 1)
	assert.Equal(t, uid("representative"), got[0].ID)
}

// feralfile-bot F1, 2026-10-30: first must display the DOCUMENT's own
// representative, not editions[0] — the catalog's ordering has no
// guarantee of matching what the item itself named as representative, so
// the representative here is deliberately absent from editions.
func TestNarrowEditions_FirstKeepsOnlyTheRepresentative(t *testing.T) {
	editions := []dp1playlist.PlaylistItem{editionItem("a"), editionItem("b"), editionItem("c")}
	got := dp1.NarrowEditions(dp1.SeriesPlaybackFirst, dp1.SeriesArtworkModelMultiUnique, editionItem("representative"), editions)
	require.Len(t, got, 1)
	assert.Equal(t, uid("representative"), got[0].ID)
}

// Owner decision, 2026-11-06 (supersedes AC4 of feral-file/ffos-user#425):
// a genuine random PICK at display time is both possible and wanted for a
// multi_unique series, even though FF1 still has no re-roll-per-loop
// behavior. Run enough trials that more than one distinct edition showing
// up is a near-certainty under real randomness and a near-impossibility by
// bad luck alone — with 5 editions, 200 trials all landing on the same one
// has probability 5*(1/5)^199, indistinguishable from zero.
func TestNarrowEditions_RandomPicksAGenuinelyRandomEditionForMultiUnique(t *testing.T) {
	editions := []dp1playlist.PlaylistItem{
		editionItem("a"), editionItem("b"), editionItem("c"), editionItem("d"), editionItem("e"),
	}

	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		got := dp1.NarrowEditions(dp1.SeriesPlaybackRandom, dp1.SeriesArtworkModelMultiUnique, editionItem("representative"), editions)
		require.Len(t, got, 1)
		seen[got[0].ID] = true
	}

	assert.Greater(t, len(seen), 1, "200 random picks over 5 editions must not all land on the same one")
	for id := range seen {
		assert.NotEqual(t, "representative", id, "random must pick from editions, not fall back to representative, when editions genuinely differ")
	}
}

// A single/multi series' editions are not distinguishable to begin with
// (hasDistinctEditions is false), so random has nothing to randomize and
// must narrow to the representative exactly like first does.
func TestNarrowEditions_RandomNarrowsToRepresentativeWhenArtworkModelHasNoDistinctEditions(t *testing.T) {
	editions := []dp1playlist.PlaylistItem{editionItem("a"), editionItem("b"), editionItem("c")}
	got := dp1.NarrowEditions(dp1.SeriesPlaybackRandom, dp1.SeriesArtworkModelMulti, editionItem("representative"), editions)
	require.Len(t, got, 1)
	assert.Equal(t, uid("representative"), got[0].ID)
}

// The unresolved-group fallback (unresolvedSeriesGroup) hands NarrowEditions
// a single-element editions slice holding only the representative itself —
// random must not panic or misbehave on that, and must still return it.
func TestNarrowEditions_RandomWithOneEditionReturnsIt(t *testing.T) {
	editions := []dp1playlist.PlaylistItem{editionItem("representative")}
	got := dp1.NarrowEditions(dp1.SeriesPlaybackRandom, dp1.SeriesArtworkModelMultiUnique, editionItem("representative"), editions)
	require.Len(t, got, 1)
	assert.Equal(t, uid("representative"), got[0].ID)
}

// feralfile-bot F4, 2026-10-30: first/random used to hand back representative
// completely unchanged — still carrying the document's own series marker
// (contract.seriesId, no tokenId) — so a display request built from that output still
// satisfied isSeriesItem and re-triggered catalog expansion on any later
// re-entry (setSeriesPlayback's re-display, a recently-played replay). The
// caller's own representative — kept inside ResolvedSeriesGroup for a later
// re-narrow under a different mode — must come through unmutated.
func TestNarrowEditions_FirstClearsTheSeriesMarkerWithoutMutatingTheCallersRepresentative(t *testing.T) {
	representative := seriesItem()
	editions := []dp1playlist.PlaylistItem{editionItem("a")}

	got := dp1.NarrowEditions(dp1.SeriesPlaybackFirst, dp1.SeriesArtworkModelMultiUnique, representative, editions)

	require.Len(t, got, 1)
	assert.Nil(t, got[0].Provenance.Contract.SeriesID, "the narrowed copy must no longer look like an unresolved series")
	require.NotNil(t, representative.Provenance.Contract.SeriesID, "the caller's own representative must be unaffected by narrowing a copy of it")
	assert.Equal(t, dp1playlist.SeriesID("387"), *representative.Provenance.Contract.SeriesID)
}

// castPlanBody is the raw dp1_call bytes a static display request would have been
// decoded from — the ONE thing ResolveSeriesCastPlan reads seriesPlayback
// from that the typed dp1playlist.PlaylistItem has no field for.
func castPlanBody(items ...map[string]any) []byte {
	b, err := encjson.Marshal(map[string]any{
		"dpVersion": "1.0.0",
		"id":        "playlist-1",
		"items":     items,
	})
	if err != nil {
		panic(err)
	}
	return b
}

func seriesItemRaw(seriesPlayback string) map[string]any {
	m := map[string]any{"id": itemSeriesID, "source": "https://cdn.artworks.feralfile.io/previews/scrampled/0.mp4"}
	if seriesPlayback != "" {
		m["seriesPlayback"] = seriesPlayback
	}
	return m
}

func TestResolveSeriesCastPlan_ReadsTheItemsOwnSeriesPlaybackFromRawBytes(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	raw := castPlanBody(seriesItemRaw("first"))
	serveEditions(ts, "playlist-1", itemSeriesID, editionsBody(3, editionItem("a"), editionItem("b"), editionItem("c")))
	ts.mockJSON.EXPECT().Unmarshal(gomock.Any(), gomock.Any()).AnyTimes().
		DoAndReturn(func(data []byte, v interface{}) error { return encjson.Unmarshal(data, v) })

	playlist := dp1.Playlist{Playlist: dp1playlist.Playlist{ID: "playlist-1", Items: []dp1playlist.PlaylistItem{seriesItem()}}}
	plan := ts.client.ResolveSeriesCastPlan(ts.ctx, playlist, raw, nil, 0)

	require.True(t, plan.HasSeriesGroups())
	narrowed := plan.Narrow(nil)
	require.Len(t, narrowed, 1, "the item's own seriesPlayback:first must narrow the display request to the representative")
	assert.Equal(t, itemSeriesID, narrowed[0].ID, "first must display the item's own representative, not the catalog's first-returned edition")
}

// feralfile-bot F4, 2026-10-30, end to end: recastForMode and
// CMD_PLAY_RECENTLY_PLAYED both rebuild a fresh dp1_call whose sole item IS
// a previous narrow's own output, then re-enter ResolveSeriesCastPlan on it.
// No mockHTTP expectation is registered for that second call below — if the
// narrowed representative still satisfied isSeriesItem, the unexpected
// catalog call would fail this test outright, exactly the regression
// clearing the series marker on the narrowed copy prevents.
func TestResolveSeriesCastPlan_ANarrowedRepresentativeNeverReExpands(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	raw := castPlanBody(seriesItemRaw("first"))
	serveEditions(ts, "playlist-1", itemSeriesID, editionsBody(3, editionItem("a"), editionItem("b"), editionItem("c")))
	ts.mockJSON.EXPECT().Unmarshal(gomock.Any(), gomock.Any()).AnyTimes().
		DoAndReturn(func(data []byte, v interface{}) error { return encjson.Unmarshal(data, v) })

	playlist := dp1.Playlist{Playlist: dp1playlist.Playlist{ID: "playlist-1", Items: []dp1playlist.PlaylistItem{seriesItem()}}}
	plan := ts.client.ResolveSeriesCastPlan(ts.ctx, playlist, raw, nil, 0)
	narrowed := plan.Narrow(nil)
	require.Len(t, narrowed, 1, "the document's own first narrows the initial display request to the representative")

	rebuilt := dp1.Playlist{Playlist: dp1playlist.Playlist{ID: "playlist-1", Items: narrowed}}
	again := ts.client.ResolveSeriesCastPlan(ts.ctx, rebuilt, nil, nil, 0)

	assert.False(t, again.HasSeriesGroups(), "a narrowed representative must never satisfy isSeriesItem again")
	require.Len(t, again.Narrow(nil), 1, "and must pass through unchanged, not re-fetch and re-expand to full")
	assert.Equal(t, itemSeriesID, again.Narrow(nil)[0].ID)
}

func TestResolveSeriesCastPlan_DeviceOverrideWinsOverTheDocument(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	raw := castPlanBody(seriesItemRaw("first"))
	serveEditions(ts, "playlist-1", itemSeriesID, editionsBody(3, editionItem("a"), editionItem("b"), editionItem("c")))
	ts.mockJSON.EXPECT().Unmarshal(gomock.Any(), gomock.Any()).AnyTimes().
		DoAndReturn(func(data []byte, v interface{}) error { return encjson.Unmarshal(data, v) })

	playlist := dp1.Playlist{Playlist: dp1playlist.Playlist{ID: "playlist-1", Items: []dp1playlist.PlaylistItem{seriesItem()}}}
	full := mode(dp1.SeriesPlaybackFull)
	plan := ts.client.ResolveSeriesCastPlan(ts.ctx, playlist, raw, full, 0)

	narrowed := plan.Narrow(full)
	assert.Len(t, narrowed, 3, "a device override of full must win over the document's own first")
}

// Owner decision, 2026-11-06: a multi series (identical editions) must display
// only its representative even under full — the config has nothing real to
// choose between when every edition is the same artwork.
func TestResolveSeriesCastPlan_FullNarrowsToRepresentativeForAMultiSeries(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	serveEditions(ts, "playlist-1", itemSeriesID,
		editionsBodyWithModel(3, dp1.SeriesArtworkModelMulti, editionItem("a"), editionItem("b"), editionItem("c")))
	ts.mockJSON.EXPECT().Unmarshal(gomock.Any(), gomock.Any()).AnyTimes().
		DoAndReturn(func(data []byte, v interface{}) error { return encjson.Unmarshal(data, v) })

	playlist := dp1.Playlist{Playlist: dp1playlist.Playlist{ID: "playlist-1", Items: []dp1playlist.PlaylistItem{seriesItem()}}}
	// No raw bytes and no device override: defaults to full.
	plan := ts.client.ResolveSeriesCastPlan(ts.ctx, playlist, nil, nil, 0)

	narrowed := plan.Narrow(nil)
	require.Len(t, narrowed, 1, "full must still narrow a multi (identical-editions) series to its one representative")
	assert.Equal(t, itemSeriesID, narrowed[0].ID)
}

// Owner decision, 2026-11-06: a single (1/1) series behaves the same way —
// included for symmetry with the multi case above, even though a single
// series' own edition count already makes full and first equivalent.
func TestResolveSeriesCastPlan_FullNarrowsToRepresentativeForASingleSeries(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	serveEditions(ts, "playlist-1", itemSeriesID,
		editionsBodyWithModel(1, dp1.SeriesArtworkModelSingle, editionItem("a")))
	ts.mockJSON.EXPECT().Unmarshal(gomock.Any(), gomock.Any()).AnyTimes().
		DoAndReturn(func(data []byte, v interface{}) error { return encjson.Unmarshal(data, v) })

	playlist := dp1.Playlist{Playlist: dp1playlist.Playlist{ID: "playlist-1", Items: []dp1playlist.PlaylistItem{seriesItem()}}}
	plan := ts.client.ResolveSeriesCastPlan(ts.ctx, playlist, nil, nil, 0)

	narrowed := plan.Narrow(nil)
	require.Len(t, narrowed, 1)
	assert.Equal(t, itemSeriesID, narrowed[0].ID)
}

// A multi_unique series is the one shape full/first actually chooses
// between — full must keep every genuinely different edition.
func TestResolveSeriesCastPlan_FullKeepsEveryEditionForAMultiUniqueSeries(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	serveEditions(ts, "playlist-1", itemSeriesID,
		editionsBodyWithModel(3, dp1.SeriesArtworkModelMultiUnique, editionItem("a"), editionItem("b"), editionItem("c")))
	ts.mockJSON.EXPECT().Unmarshal(gomock.Any(), gomock.Any()).AnyTimes().
		DoAndReturn(func(data []byte, v interface{}) error { return encjson.Unmarshal(data, v) })

	playlist := dp1.Playlist{Playlist: dp1playlist.Playlist{ID: "playlist-1", Items: []dp1playlist.PlaylistItem{seriesItem()}}}
	plan := ts.client.ResolveSeriesCastPlan(ts.ctx, playlist, nil, nil, 0)

	narrowed := plan.Narrow(nil)
	assert.Len(t, narrowed, 3, "full must keep every edition of a genuinely multi_unique series")
}

func TestResolveSeriesCastPlan_NoDocumentModeDefaultsToFull(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	raw := castPlanBody(seriesItemRaw(""))
	serveEditions(ts, "playlist-1", itemSeriesID, editionsBody(2, editionItem("a"), editionItem("b")))
	ts.mockJSON.EXPECT().Unmarshal(gomock.Any(), gomock.Any()).AnyTimes().
		DoAndReturn(func(data []byte, v interface{}) error { return encjson.Unmarshal(data, v) })

	playlist := dp1.Playlist{Playlist: dp1playlist.Playlist{ID: "playlist-1", Items: []dp1playlist.PlaylistItem{seriesItem()}}}
	plan := ts.client.ResolveSeriesCastPlan(ts.ctx, playlist, raw, nil, 0)

	assert.Len(t, plan.Narrow(nil), 2)
}

// rawPlaylist may be nil: an internally rebuilt re-display (setSeriesPlayback's
// re-narrow) has no wire form. Every item must then read as absent, falling
// through to the device override or the built-in default, not error out.
func TestResolveSeriesCastPlan_NilRawPlaylistFallsThroughToDeviceOrDefault(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	serveEditions(ts, "playlist-1", itemSeriesID, editionsBody(2, editionItem("a"), editionItem("b")))

	playlist := dp1.Playlist{Playlist: dp1playlist.Playlist{ID: "playlist-1", Items: []dp1playlist.PlaylistItem{seriesItem()}}}
	plan := ts.client.ResolveSeriesCastPlan(ts.ctx, playlist, nil, nil, 0)

	assert.Len(t, plan.Narrow(nil), 2, "no raw bytes and no device override must fall through to the full default")
}

func TestResolveSeriesCastPlan_CatalogUnreachableKeepsTheRepresentative(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	ts.mockHTTP.EXPECT().GetContext(gomock.Any(), editionsURL("playlist-1", itemSeriesID)).
		Return(nil, assert.AnError)

	playlist := dp1.Playlist{Playlist: dp1playlist.Playlist{ID: "playlist-1", Items: []dp1playlist.PlaylistItem{seriesItem()}}}
	plan := ts.client.ResolveSeriesCastPlan(ts.ctx, playlist, nil, nil, 0)

	// Wrapped as its own one-edition group now (feralfile-bot F5,
	// 2026-11-02; unresolvedSeriesGroup), not a bare Item, so the document's
	// mode survives into the cache — but it is NOT a "resolved" group
	// (Resolved stays false), so HasSeriesGroups must still read false: a
	// lone unresolved series is not worth tracking for a re-display, and
	// treating it as tracked reintroduced a synchronous catalog retry on the
	// next setSeriesPlayback call (feralfile-bot F1 on this fix,
	// 2026-11-02). The marker is cleared unconditionally at construction
	// (feralfile-bot F1 pass 2 on this fix, 2026-11-02), not only for
	// first/random: there is only ever this one item to show, under any
	// mode, so there is nothing lost by never letting it look like an
	// unresolved series again.
	assert.False(t, plan.HasSeriesGroups())
	narrowed := plan.Narrow(nil)
	require.Len(t, narrowed, 1)
	assert.Equal(t, itemSeriesID, narrowed[0].ID)
	assert.Nil(t, narrowed[0].Provenance.Contract.SeriesID, "full must not carry the series marker either — there is no catalog data behind this fallback to re-resolve from")
}

// CastPlan.Full feeds the offline-cache download list (feral-file/ffos-user
// #455, #453): it must keep expanding every series in full, unaffected by
// ArtworkModel — unlike Narrow, which collapses a single/multi series to
// its representative. Downloading only the representative for a multi
// series would under-cache it relative to today's expandSeriesItems
// behavior (docs/api-design.md's accepted #446 scope).
//
// It must ALSO keep the representative itself alongside the catalog's
// editions: the catalog's /editions answer only guarantees each edition's
// OWN source, never that the series item's own declared source (seriesItem's
// Source, distinct from editionItem's here) is among them — and Narrow's
// default case selects the representative verbatim for first/single/multi,
// so a download that only ever queued the editions left that exact
// selection un-cached (feralfile-bot F1, 2026-11-12).
func TestCastPlan_FullKeepsEveryEditionForAMultiSeriesUnlikeNarrow(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	serveEditions(ts, "playlist-1", itemSeriesID,
		editionsBodyWithModel(3, dp1.SeriesArtworkModelMulti, editionItem("a"), editionItem("b"), editionItem("c")))
	ts.mockJSON.EXPECT().Unmarshal(gomock.Any(), gomock.Any()).AnyTimes().
		DoAndReturn(func(data []byte, v interface{}) error { return encjson.Unmarshal(data, v) })

	playlist := dp1.Playlist{Playlist: dp1playlist.Playlist{ID: "playlist-1", Items: []dp1playlist.PlaylistItem{seriesItem()}}}
	plan := ts.client.ResolveSeriesCastPlan(ts.ctx, playlist, nil, nil, 0)

	require.Len(t, plan.Narrow(nil), 1, "sanity: Narrow still collapses a multi series to its representative")
	full := plan.Full()
	assert.Len(t, full, 4, "Full must keep every edition regardless of artworkModel, plus the representative itself")
	assert.Equal(t, itemSeriesID, full[0].ID, "the representative, whose own source the catalog's editions never carried, leads so a queue bound keeps it")
}

func TestCastPlan_FullKeepsEveryEditionForASingleSeriesUnlikeNarrow(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	serveEditions(ts, "playlist-1", itemSeriesID,
		editionsBodyWithModel(1, dp1.SeriesArtworkModelSingle, editionItem("a")))
	ts.mockJSON.EXPECT().Unmarshal(gomock.Any(), gomock.Any()).AnyTimes().
		DoAndReturn(func(data []byte, v interface{}) error { return encjson.Unmarshal(data, v) })

	playlist := dp1.Playlist{Playlist: dp1playlist.Playlist{ID: "playlist-1", Items: []dp1playlist.PlaylistItem{seriesItem()}}}
	plan := ts.client.ResolveSeriesCastPlan(ts.ctx, playlist, nil, nil, 0)

	assert.Len(t, plan.Full(), 2, "the single real edition, plus the representative since its source differs")
}

func TestCastPlan_FullKeepsEveryEditionForAMultiUniqueSeries(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	serveEditions(ts, "playlist-1", itemSeriesID,
		editionsBodyWithModel(3, dp1.SeriesArtworkModelMultiUnique, editionItem("a"), editionItem("b"), editionItem("c")))
	ts.mockJSON.EXPECT().Unmarshal(gomock.Any(), gomock.Any()).AnyTimes().
		DoAndReturn(func(data []byte, v interface{}) error { return encjson.Unmarshal(data, v) })

	playlist := dp1.Playlist{Playlist: dp1playlist.Playlist{ID: "playlist-1", Items: []dp1playlist.PlaylistItem{seriesItem()}}}
	plan := ts.client.ResolveSeriesCastPlan(ts.ctx, playlist, nil, nil, 0)

	assert.Len(t, plan.Full(), 4, "3 editions plus the representative")
}

// TestCastPlan_FullDoesNotDuplicateARepresentativeTheCatalogAlreadyIncluded
// pins the dedup half of the F1 fix: when the catalog's editions answer
// already carries an item under the exact same source as the series item's
// own representative, Full must not queue it twice.
func TestCastPlan_FullDoesNotDuplicateARepresentativeTheCatalogAlreadyIncluded(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	sameAsRepresentative := editionItem("a")
	sameAsRepresentative.Source = seriesItem().Source
	serveEditions(ts, "playlist-1", itemSeriesID,
		editionsBodyWithModel(2, dp1.SeriesArtworkModelMultiUnique, sameAsRepresentative, editionItem("b")))
	ts.mockJSON.EXPECT().Unmarshal(gomock.Any(), gomock.Any()).AnyTimes().
		DoAndReturn(func(data []byte, v interface{}) error { return encjson.Unmarshal(data, v) })

	playlist := dp1.Playlist{Playlist: dp1playlist.Playlist{ID: "playlist-1", Items: []dp1playlist.PlaylistItem{seriesItem()}}}
	plan := ts.client.ResolveSeriesCastPlan(ts.ctx, playlist, nil, nil, 0)

	assert.Len(t, plan.Full(), 2, "the representative's source is already one of the editions, so it is not queued a second time")
}

// An unresolved group (catalog unreachable) has only its one representative
// to offer either way — Full must return it, same as Narrow, not an empty
// list.
func TestCastPlan_FullReturnsTheRepresentativeWhenCatalogUnreachable(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	ts.mockHTTP.EXPECT().GetContext(gomock.Any(), editionsURL("playlist-1", itemSeriesID)).
		Return(nil, assert.AnError)

	playlist := dp1.Playlist{Playlist: dp1playlist.Playlist{ID: "playlist-1", Items: []dp1playlist.PlaylistItem{seriesItem()}}}
	plan := ts.client.ResolveSeriesCastPlan(ts.ctx, playlist, nil, nil, 0)

	full := plan.Full()
	require.Len(t, full, 1)
	assert.Equal(t, itemSeriesID, full[0].ID)
}

// A plain (non-series) item must pass through Full unchanged, same as
// Narrow, and a playlist mixing a plain item with a genuinely resolved
// series must keep both — Full is not series-only.
func TestCastPlan_FullPassesThroughAPlainItemAndKeepsAMixedSeriesInFull(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	serveEditions(ts, "playlist-1", itemSeriesID,
		editionsBodyWithModel(3, dp1.SeriesArtworkModelMultiUnique, editionItem("a"), editionItem("b"), editionItem("c")))
	ts.mockJSON.EXPECT().Unmarshal(gomock.Any(), gomock.Any()).AnyTimes().
		DoAndReturn(func(data []byte, v interface{}) error { return encjson.Unmarshal(data, v) })

	plain := dp1playlist.PlaylistItem{ID: uid("plain-item"), Source: "https://cdn/plain.png"}
	playlist := dp1.Playlist{Playlist: dp1playlist.Playlist{ID: "playlist-1", Items: []dp1playlist.PlaylistItem{plain, seriesItem()}}}
	plan := ts.client.ResolveSeriesCastPlan(ts.ctx, playlist, nil, nil, 0)

	full := plan.Full()
	require.Len(t, full, 5, "the plain item plus all 3 editions plus the representative of the resolved series")
	assert.Equal(t, uid("plain-item"), full[0].ID)
}

// TestCastPlan_RandomPicksFromNarrowed_ReportsTheRandomGroupsChosenEdition
// pins RandomPicksFromNarrowed's core contract (feral-file/ffos-user#459,
// F6 reopened): given items a PRIOR Narrow(device) call already produced,
// it reports exactly the edition that call picked for a SeriesPlaybackRandom
// distinct-editions group — read from items, never re-rolled.
func TestCastPlan_RandomPicksFromNarrowed_ReportsTheRandomGroupsChosenEdition(t *testing.T) {
	key := dp1.SeriesGroupKey{Chain: "evm", Address: "0xabc", SeriesID: "42"}
	random := mode(dp1.SeriesPlaybackRandom)
	plan := dp1.CastPlan{Segments: []dp1.CastSegment{
		{Group: &dp1.ResolvedSeriesGroup{
			Key:            key,
			DocumentMode:   random,
			Representative: editionItem("item-series"),
			Editions:       []dp1playlist.PlaylistItem{editionItem("a"), editionItem("b"), editionItem("c")},
			Resolved:       true,
			ArtworkModel:   dp1.SeriesArtworkModelMultiUnique,
		}},
	}}

	items := plan.Narrow(nil)
	require.Len(t, items, 1, "sanity: random narrows a distinct-editions group to one picked item")

	picks := plan.RandomPicksFromNarrowed(nil, items)
	require.Len(t, picks, 1)
	assert.Equal(t, key, picks[0].Key)
	assert.Equal(t, items[0].Source, picks[0].Source, "the reported pick must be the exact edition Narrow already chose")
	assert.Equal(t, dp1.SeriesArtworkModelMultiUnique, picks[0].ArtworkModel)
}

// TestCastPlan_RandomPicksFromNarrowed_SkipsFullModeGroups: a full-mode
// group never makes a random choice, so it must never report a pick.
func TestCastPlan_RandomPicksFromNarrowed_SkipsFullModeGroups(t *testing.T) {
	plan := dp1.CastPlan{Segments: []dp1.CastSegment{
		{Group: &dp1.ResolvedSeriesGroup{
			Key:            dp1.SeriesGroupKey{Chain: "evm", Address: "0xabc", SeriesID: "42"},
			DocumentMode:   mode(dp1.SeriesPlaybackFull),
			Representative: editionItem("item-series"),
			Editions:       []dp1playlist.PlaylistItem{editionItem("a"), editionItem("b")},
			Resolved:       true,
			ArtworkModel:   dp1.SeriesArtworkModelMultiUnique,
		}},
	}}

	items := plan.Narrow(nil)
	require.Len(t, items, 2, "sanity: full keeps every edition")
	assert.Empty(t, plan.RandomPicksFromNarrowed(nil, items))
}

// TestCastPlan_RandomPicksFromNarrowed_SkipsSingleMultiGroupsEvenUnderRandom:
// NarrowEditions collapses random to the representative when the group has
// no distinct editions (single/multi) — not a choice, so not a pick.
func TestCastPlan_RandomPicksFromNarrowed_SkipsSingleMultiGroupsEvenUnderRandom(t *testing.T) {
	plan := dp1.CastPlan{Segments: []dp1.CastSegment{
		{Group: &dp1.ResolvedSeriesGroup{
			Key:            dp1.SeriesGroupKey{Chain: "evm", Address: "0xabc", SeriesID: "42"},
			DocumentMode:   mode(dp1.SeriesPlaybackRandom),
			Representative: editionItem("item-series"),
			Editions:       []dp1playlist.PlaylistItem{editionItem("a")},
			Resolved:       true,
			ArtworkModel:   dp1.SeriesArtworkModelMulti,
		}},
	}}

	items := plan.Narrow(nil)
	require.Len(t, items, 1)
	assert.Equal(t, itemSeriesID, items[0].ID, "sanity: a multi series always collapses to the representative")
	assert.Empty(t, plan.RandomPicksFromNarrowed(nil, items))
}

// TestCastPlan_RandomPicksFromNarrowed_SkipsUnresolvedGroupsEvenUnderRandom
// pins run-reviewer's consolidated F1 on pass 5 of this fix (2026-11-16):
// unresolvedSeriesGroup's catalog-failure fallback leaves ArtworkModel at
// its zero value "", which hasDistinctEditions() treats as true BY DESIGN
// for the displaying decision (empty/unrecognized defaults to "has a real
// choice" so content pre-dating the field keeps displaying as before) — but
// an unresolved group's lone Editions entry is just the representative,
// behind no real catalog data, so NarrowEditions' "random" pick here is
// not a genuine choice at all. Resolved must gate the pick the same way
// Full()/HasSeriesGroups already gate caching for the identical reason.
func TestCastPlan_RandomPicksFromNarrowed_SkipsUnresolvedGroupsEvenUnderRandom(t *testing.T) {
	representative := editionItem("item-series")
	plan := dp1.CastPlan{Segments: []dp1.CastSegment{
		{Group: &dp1.ResolvedSeriesGroup{
			Key:            dp1.SeriesGroupKey{Chain: "evm", Address: "0xabc", SeriesID: "42"},
			DocumentMode:   mode(dp1.SeriesPlaybackRandom),
			Representative: representative,
			Editions:       []dp1playlist.PlaylistItem{representative},
			Resolved:       false,
			// ArtworkModel deliberately left unset (""), matching
			// unresolvedSeriesGroup's own zero-value construction.
		}},
	}}

	items := plan.Narrow(nil)
	require.Len(t, items, 1)
	assert.Equal(t, itemSeriesID, items[0].ID, "sanity: an unresolved group narrows to its representative")
	assert.Empty(t, plan.RandomPicksFromNarrowed(nil, items),
		"an unresolved group must never report a pick, even though its empty ArtworkModel would otherwise read as hasDistinctEditions()")
}

// TestCastPlan_RandomPicksFromNarrowed_StaysInLockstepPastAnEarlierFullGroup
// pins the lockstep walk against the one shape that can desync it: an
// earlier FULL-mode distinct-editions segment contributes more than one
// item, so a random-mode group after it must still be read from its own,
// correctly offset position in items — not position len(plan.Segments)-1.
func TestCastPlan_RandomPicksFromNarrowed_StaysInLockstepPastAnEarlierFullGroup(t *testing.T) {
	plain := editionItem("plain-item")
	fullKey := dp1.SeriesGroupKey{Chain: "evm", Address: "0xabc", SeriesID: "1"}
	randomKey := dp1.SeriesGroupKey{Chain: "evm", Address: "0xabc", SeriesID: "2"}
	plan := dp1.CastPlan{Segments: []dp1.CastSegment{
		{Item: &plain},
		{Group: &dp1.ResolvedSeriesGroup{
			Key:            fullKey,
			DocumentMode:   mode(dp1.SeriesPlaybackFull),
			Representative: editionItem("full-series"),
			Editions:       []dp1playlist.PlaylistItem{editionItem("f1"), editionItem("f2"), editionItem("f3")},
			Resolved:       true,
			ArtworkModel:   dp1.SeriesArtworkModelMultiUnique,
		}},
		{Group: &dp1.ResolvedSeriesGroup{
			Key:            randomKey,
			DocumentMode:   mode(dp1.SeriesPlaybackRandom),
			Representative: editionItem("random-series"),
			Editions:       []dp1playlist.PlaylistItem{editionItem("r1"), editionItem("r2")},
			Resolved:       true,
			ArtworkModel:   dp1.SeriesArtworkModelMultiUnique,
		}},
	}}

	items := plan.Narrow(nil)
	require.Len(t, items, 5, "plain item + 3 full editions + 1 random pick")

	picks := plan.RandomPicksFromNarrowed(nil, items)
	require.Len(t, picks, 1, "only the random group reports a pick")
	assert.Equal(t, randomKey, picks[0].Key)
	assert.Equal(t, items[4].Source, picks[0].Source, "the random group's own item sits at index 4, after the plain item and all 3 full editions")
}

// feralfile-bot F5, 2026-11-02, end to end: an unresolved series item (the
// catalog failed) used to come through as a plain Item segment, still
// carrying the document's series marker. commandrouter's recastForMode
// rebuilds a fresh dp1_call from exactly this kind of Narrow output and
// re-enters Process with it — so a marker-carrying fallback there still
// satisfied isSeriesItem and was resolved a second time, and because that
// rebuild's JSON round trip has already dropped the document's own
// seriesPlayback (not a typed field), the second resolution silently
// defaulted to full instead of the document's actual first, re-fetching the
// catalog along the way. No mockHTTP expectation is registered for a second
// fetch of item-b below — an unexpected call there would fail this test
// outright, exactly the regression wrapping the fallback as its own group
// prevents.
func TestResolveSeriesCastPlan_AnUnresolvedRepresentativeNeverReExpandsEither(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	seriesIDA, seriesIDB := dp1playlist.SeriesID("387"), dp1playlist.SeriesID("512")
	itemA := dp1playlist.PlaylistItem{
		ID: "item-a", Source: "https://cdn/a.mp4",
		Provenance: &dp1playlist.ProvenanceBlock{
			Type:     dp1playlist.ProvenanceSeriesRegistry,
			Contract: &dp1playlist.ProvenanceContract{Chain: "evm", SeriesID: &seriesIDA},
		},
	}
	itemB := dp1playlist.PlaylistItem{
		ID: "item-b", Source: "https://cdn/b.mp4",
		Provenance: &dp1playlist.ProvenanceBlock{
			Type:     dp1playlist.ProvenanceSeriesRegistry,
			Contract: &dp1playlist.ProvenanceContract{Chain: "evm", SeriesID: &seriesIDB},
		},
	}
	raw := castPlanBody(
		map[string]any{"id": "item-a", "source": "https://cdn/a.mp4", "seriesPlayback": "first"},
		map[string]any{"id": "item-b", "source": "https://cdn/b.mp4", "seriesPlayback": "first"},
	)

	serveEditions(ts, "playlist-1", "item-a", editionsBody(3, editionItem("a1"), editionItem("a2"), editionItem("a3")))
	ts.mockHTTP.EXPECT().GetContext(gomock.Any(), editionsURL("playlist-1", "item-b")).
		Return(nil, assert.AnError)
	ts.mockJSON.EXPECT().Unmarshal(gomock.Any(), gomock.Any()).AnyTimes().
		DoAndReturn(func(data []byte, v interface{}) error { return encjson.Unmarshal(data, v) })

	playlist := dp1.Playlist{Playlist: dp1playlist.Playlist{ID: "playlist-1", Items: []dp1playlist.PlaylistItem{itemA, itemB}}}
	plan := ts.client.ResolveSeriesCastPlan(ts.ctx, playlist, raw, nil, 0)

	// A's genuine resolution alone makes the MIXED plan worth tracking —
	// unaffected by F1's fix, which only changes the LONE-unresolved case
	// (see TestResolveSeriesCastPlan_CatalogUnreachableKeepsTheRepresentative).
	require.True(t, plan.HasSeriesGroups())
	narrowed := plan.Narrow(nil)
	require.Len(t, narrowed, 2, "A's representative and B's still-unresolved representative must both survive the first narrow")
	assert.Equal(t, "item-a", narrowed[0].ID)
	assert.Equal(t, "item-b", narrowed[1].ID)

	// The internal rebuild: no raw bytes, exactly as recastForMode's re-entry
	// has none, and critically no second mockHTTP expectation for item-b.
	rebuilt := dp1.Playlist{Playlist: dp1playlist.Playlist{ID: "playlist-1", Items: narrowed}}
	again := ts.client.ResolveSeriesCastPlan(ts.ctx, rebuilt, nil, nil, 0)

	require.Len(t, again.Narrow(nil), 2, "must pass both through unchanged, not re-fetch and re-expand either")
	assert.Equal(t, "item-a", again.Narrow(nil)[0].ID)
	assert.Equal(t, "item-b", again.Narrow(nil)[1].ID)
}

// feralfile-bot F1 pass 2 on this fix, 2026-11-02: the sibling of the test
// above, under the (common, default) full mode instead of first. A, the
// genuinely resolved series, alone keeps this MIXED plan tracked
// (HasSeriesGroups true) — B's still-unresolved fallback rides along inside
// it. First/random already cleared B's marker (the test above); full did
// not, until unresolvedSeriesGroup started clearing it unconditionally. No
// mockHTTP expectation is registered for a second fetch of item-b below.
func TestResolveSeriesCastPlan_AnUnresolvedRepresentativeNeverReExpandsUnderFullEither(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	seriesIDA, seriesIDB := dp1playlist.SeriesID("387"), dp1playlist.SeriesID("512")
	itemA := dp1playlist.PlaylistItem{
		ID: "item-a", Source: "https://cdn/a.mp4",
		Provenance: &dp1playlist.ProvenanceBlock{
			Type:     dp1playlist.ProvenanceSeriesRegistry,
			Contract: &dp1playlist.ProvenanceContract{Chain: "evm", SeriesID: &seriesIDA},
		},
	}
	itemB := dp1playlist.PlaylistItem{
		ID: "item-b", Source: "https://cdn/b.mp4",
		Provenance: &dp1playlist.ProvenanceBlock{
			Type:     dp1playlist.ProvenanceSeriesRegistry,
			Contract: &dp1playlist.ProvenanceContract{Chain: "evm", SeriesID: &seriesIDB},
		},
	}

	serveEditions(ts, "playlist-1", "item-a", editionsBody(3, editionItem("a1"), editionItem("a2"), editionItem("a3")))
	ts.mockHTTP.EXPECT().GetContext(gomock.Any(), editionsURL("playlist-1", "item-b")).
		Return(nil, assert.AnError)

	playlist := dp1.Playlist{Playlist: dp1playlist.Playlist{ID: "playlist-1", Items: []dp1playlist.PlaylistItem{itemA, itemB}}}
	// No raw bytes: neither item states a mode, so both default to full.
	plan := ts.client.ResolveSeriesCastPlan(ts.ctx, playlist, nil, nil, 0)
	require.True(t, plan.HasSeriesGroups(), "A's genuine resolution alone keeps this mixed plan worth tracking")

	narrowed := plan.Narrow(nil)
	require.Len(t, narrowed, 4, "full keeps every one of A's 3 editions, plus B's single unresolved representative")
	assert.Nil(t, narrowed[3].Provenance.Contract.SeriesID, "B's fallback must not carry the series marker under full either — there is nothing else to show")

	rebuilt := dp1.Playlist{Playlist: dp1playlist.Playlist{ID: "playlist-1", Items: narrowed}}
	again := ts.client.ResolveSeriesCastPlan(ts.ctx, rebuilt, nil, nil, 0)

	assert.False(t, again.HasSeriesGroups(), "neither A's editions nor B's cleared fallback must look like a series again")
	require.Len(t, again.Narrow(nil), 4, "must pass all four through unchanged, not re-fetch and re-expand B")
}

func TestResolveSeriesCastPlan_LeavesAPlainPlaylistAlone(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	playlist := dp1.Playlist{Playlist: dp1playlist.Playlist{ID: "playlist-1", Items: []dp1playlist.PlaylistItem{editionItem("a"), editionItem("b")}}}
	plan := ts.client.ResolveSeriesCastPlan(ts.ctx, playlist, nil, nil, 0)

	assert.False(t, plan.HasSeriesGroups())
	narrowed := plan.Narrow(nil)
	require.Len(t, narrowed, 2)
	assert.Equal(t, uid("a"), narrowed[0].ID)
	assert.Equal(t, uid("b"), narrowed[1].ID)
}

// feralfile-bot F6, 2026-11-02: a plain playlist (no series items at all)
// was still handed the series-expansion item cap as its maxItems, so
// CastPlan.Narrow truncated it exactly like a series expansion would —
// silently dropping every item past CAST_PLAYLIST_ITEMS_LIMIT from content
// that never expanded anything to bound. The cap must apply only to a
// narrowed series expansion, never to an ordinary pass-through.
func TestResolveSeriesCastPlan_APlainPlaylistLongerThanTheCastCapIsNotTruncated(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	items := make([]dp1playlist.PlaylistItem, dp1.CAST_PLAYLIST_ITEMS_LIMIT+1)
	for i := range items {
		items[i] = editionItem(fmt.Sprintf("plain-%d", i))
	}
	playlist := dp1.Playlist{Playlist: dp1playlist.Playlist{ID: "playlist-1", Items: items}}

	// maxItems set exactly as the live-display request call site does, so this
	// reproduces the handler's real call shape rather than only the
	// zero-maxItems case TestResolveSeriesCastPlan_LeavesAPlainPlaylistAlone
	// already covers.
	plan := ts.client.ResolveSeriesCastPlan(ts.ctx, playlist, nil, nil, dp1.CAST_PLAYLIST_ITEMS_LIMIT)

	assert.False(t, plan.HasSeriesGroups())
	narrowed := plan.Narrow(nil)
	require.Len(t, narrowed, dp1.CAST_PLAYLIST_ITEMS_LIMIT+1, "no series was expanded, so nothing here is subject to the display cap")
}

// The full edition set is kept on the plan regardless of which mode it
// narrows to — AC5 of feral-file/ffos-user#425: a later device-setting
// change re-narrows the SAME plan without a second catalog call.
func TestResolveSeriesCastPlan_KeepsTheFullEditionSetForANetworkFreeRenarrow(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	raw := castPlanBody(seriesItemRaw("first"))
	// Fetched exactly ONCE: resolving the plan (narrowed to "first" below)
	// must not re-fetch when Narrow is called again with a different mode.
	serveEditions(ts, "playlist-1", itemSeriesID, editionsBody(3, editionItem("a"), editionItem("b"), editionItem("c")))
	ts.mockJSON.EXPECT().Unmarshal(gomock.Any(), gomock.Any()).AnyTimes().
		DoAndReturn(func(data []byte, v interface{}) error { return encjson.Unmarshal(data, v) })

	playlist := dp1.Playlist{Playlist: dp1playlist.Playlist{ID: "playlist-1", Items: []dp1playlist.PlaylistItem{seriesItem()}}}
	plan := ts.client.ResolveSeriesCastPlan(ts.ctx, playlist, raw, nil, 0)

	require.Len(t, plan.Narrow(nil), 1, "the document's own first narrows the initial display request")
	full := mode(dp1.SeriesPlaybackFull)
	require.Len(t, plan.Narrow(full), 3, "re-narrowing the SAME plan under a new device mode needs no second catalog call")
}

// feralfile-bot F3, 2026-10-30: a series whose initial resolution already
// fills the item-count cap by itself (full, 255 editions) used to make the
// resolve walk stop right there, permanently discarding the ordinary tail
// item it had not visited yet. A later re-narrow under a mode with room to
// spare (first) could then never recover it from the cache. The cap must
// apply only when flattening (Narrow), never while resolving the plan.
func TestResolveSeriesCastPlan_PreservesTrailingSegmentsForALaterNarrowerMode(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	editions := make([]dp1playlist.PlaylistItem, dp1.CAST_PLAYLIST_ITEMS_LIMIT)
	for i := range editions {
		editions[i] = editionItem(fmt.Sprintf("e%d", i))
	}
	serveEditions(ts, "playlist-1", itemSeriesID, editionsBody(len(editions), editions...))
	ts.mockJSON.EXPECT().Unmarshal(gomock.Any(), gomock.Any()).AnyTimes().
		DoAndReturn(func(data []byte, v interface{}) error { return encjson.Unmarshal(data, v) })

	tail := editionItem("tail")
	playlist := dp1.Playlist{Playlist: dp1playlist.Playlist{
		ID:    "playlist-1",
		Items: []dp1playlist.PlaylistItem{seriesItem(), tail},
	}}

	// No raw bytes and no device override: the series item states nothing,
	// so ResolveSeriesPlaybackMode's own default (full) applies, and full
	// alone already reaches the cap — exactly the shape that used to cut
	// the walk short before it ever reached the tail item.
	plan := ts.client.ResolveSeriesCastPlan(ts.ctx, playlist, nil, nil, dp1.CAST_PLAYLIST_ITEMS_LIMIT)

	full := plan.Narrow(nil)
	require.Len(t, full, dp1.CAST_PLAYLIST_ITEMS_LIMIT, "full narrows to exactly the cap, leaving no room for the tail")

	first := mode(dp1.SeriesPlaybackFirst)
	narrowed := plan.Narrow(first)
	require.Len(t, narrowed, 2, "first leaves room for both the representative and the tail — the SAME plan must still carry it")
	assert.Equal(t, itemSeriesID, narrowed[0].ID)
	assert.Equal(t, uid("tail"), narrowed[1].ID)
}

// feralfile-bot's F1 evidence on ff-player#320 was exactly two different
// contracts sharing one numeric seriesId being collapsed together. AC8 of
// feral-file/ffos-user#425 requires grouping by chain+address+seriesId.
func TestResolveSeriesCastPlan_GroupsByChainAddressAndSeriesIdNotSeriesIdAlone(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	seriesID := dp1playlist.SeriesID("387")
	itemA := dp1playlist.PlaylistItem{
		ID: "series-a", Source: "https://cdn/a.mp4",
		Provenance: &dp1playlist.ProvenanceBlock{
			Type:     dp1playlist.ProvenanceSeriesRegistry,
			Contract: &dp1playlist.ProvenanceContract{Chain: "evm", Address: "0xAAA", SeriesID: &seriesID},
		},
	}
	itemB := dp1playlist.PlaylistItem{
		ID: "series-b", Source: "https://cdn/b.mp4",
		Provenance: &dp1playlist.ProvenanceBlock{
			Type:     dp1playlist.ProvenanceSeriesRegistry,
			Contract: &dp1playlist.ProvenanceContract{Chain: "evm", Address: "0xBBB", SeriesID: &seriesID},
		},
	}
	ts.mockHTTP.EXPECT().GetContext(gomock.Any(), editionsURL("playlist-1", "series-a")).
		Return(nil, assert.AnError)
	ts.mockHTTP.EXPECT().GetContext(gomock.Any(), editionsURL("playlist-1", "series-b")).
		Return(nil, assert.AnError)

	playlist := dp1.Playlist{Playlist: dp1playlist.Playlist{ID: "playlist-1", Items: []dp1playlist.PlaylistItem{itemA, itemB}}}
	// Both unreachable, so this only pins that the two are addressed
	// (and would be cached) as DISTINCT groups despite the shared seriesId —
	// the catalog calls above are matched by item id, which is already
	// address-scoped per playlist item, and each must fire independently.
	ts.client.ResolveSeriesCastPlan(ts.ctx, playlist, nil, nil, 0)
}
