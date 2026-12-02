package status

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/feral-file/ffos-user/components/feral-controld/playerlink"
	"github.com/feral-file/ffos-user/components/feral-controld/relayer"
)

func nativeSnapshot() playerlink.Snapshot {
	return playerlink.Snapshot{Instance: "host-a", Generation: 2, Revision: 20, Host: "responsive", Renderer: "loading", Loop: "playlist", Context: "personal",
		Playlist: json.RawMessage(`{"id":"incoming","items":[{"source":"https://example.org/same"}]}`), PlaylistURL: "https://example.org/feed",
		PresentedPlaylist: json.RawMessage(`{"id":"outgoing","items":[{"source":"https://example.org/same"}]}`), PresentedPlaylistURL: "https://example.org/feed",
		Settings: playerlink.Settings{Framing: "artwork", Tombstone: "timed"},
		Selected: &playerlink.Occurrence{ID: "second", Generation: 2, Stage: "loading", Context: "personal", Item: json.RawMessage(`{"source":"https://example.org/same"}`)},
		Presented: &playerlink.Occurrence{ID: "first", Generation: 1, Stage: "presented", NavigationCommitted: true, Context: "curated", Item: json.RawMessage(`{"source":"https://example.org/same"}`),
			Display: playerlink.Display{Scaling: "fit", Margin: json.RawMessage(`"2%"`), Background: "#ffffff"}}}
}

func TestNativeStatusReportsPresentedPlaylistDuringReplacement(t *testing.T) {
	s := nativeSnapshot()
	got, err := NativePlayerStatus(s)
	require.NoError(t, err)
	require.Equal(t, "outgoing", got.Playlist.ID)
	require.Equal(t, "curated", got.ContentContext)
	require.Equal(t, 2, *got.RenderStatus)
	require.Equal(t, "first", *got.DeviceSettings.ShowingKey)
	require.Equal(t, "second", got.Runtime.Selected.ID)
	require.Equal(t, uint64(1), got.Runtime.Presented.Generation)
	require.Equal(t, uint64(2), got.Runtime.Generation)
	require.Nil(t, got.SignatureStatus)
	// The incoming renderer's failure remains observable without attributing
	// either its metadata or its failure to the retained outgoing occurrence.
	s.Selected.Stage = "failed"
	s.Selected.Error = "renderer terminated"
	s.Renderer = "failed"
	got, err = NativePlayerStatus(s)
	require.NoError(t, err)
	require.Equal(t, "outgoing", got.Playlist.ID)
	require.Equal(t, "renderer terminated", got.Runtime.Selected.Error)
	require.Equal(t, 2, *got.RenderStatus)
	s.Recovery = &playerlink.RecoveryStatus{Exhausted: true}
	got, err = NativePlayerStatus(s)
	require.NoError(t, err)
	require.Equal(t, 3, *got.RenderStatus)
	require.Equal(t, "renderer terminated", *got.Error)
	require.Equal(t, "first", *got.DeviceSettings.ShowingKey)
}

func TestNativeStatusRetainsWaitingSourceWithoutReportingArtwork(t *testing.T) {
	s := nativeSnapshot()
	s.Selected, s.Presented = nil, nil
	s.WaitingSource = &playerlink.WaitingSource{Playlist: s.Playlist, PlaylistURL: "https://example.org/new-feed", Context: "curated"}
	got, err := NativePlayerStatus(s)
	require.NoError(t, err)
	require.True(t, got.Runtime.WaitingForSource)
	require.Equal(t, "https://example.org/new-feed", *got.PlaylistURL)
	require.Equal(t, "curated", got.ContentContext)
	require.Nil(t, got.RenderStatus)
	require.Nil(t, got.DeviceSettings.ShowingKey)
}

func TestNativeStatusNeverPromotesNavigationToReady(t *testing.T) {
	s := nativeSnapshot()
	s.Presented = nil
	s.PresentedPlaylist = nil
	for _, stage := range []string{"loading", "committed", "failed"} {
		s.Selected.Stage = stage
		got, err := NativePlayerStatus(s)
		require.NoError(t, err)
		require.NotEqual(t, 2, *got.RenderStatus)
		require.Nil(t, got.DeviceSettings.ShowingKey)
	}
	s.Selected = nil
	s.Stopped = true
	got, err := NativePlayerStatus(s)
	require.NoError(t, err)
	require.Nil(t, got.RenderStatus)
	require.Nil(t, got.Index)
}

func TestNativeStatusRetainsRecoveryFailureWhileReplacementLoads(t *testing.T) {
	s := nativeSnapshot()
	s.Recovery = &playerlink.RecoveryStatus{Attempt: 1, Limit: 3, LastError: "Decoder terminated", FailedOccurrence: "failed-attempt"}
	got, err := NativePlayerStatus(s)
	require.NoError(t, err)
	require.Equal(t, "outgoing", got.Playlist.ID)
	require.Equal(t, "Decoder terminated", got.Runtime.Recovery.LastError)
	require.Equal(t, "failed-attempt", got.Runtime.Recovery.FailedOccurrence)
	require.Equal(t, "loading", got.Runtime.Selected.Stage)
}

func TestNativeVerificationRequiresPresentedGeneration(t *testing.T) {
	got, err := NativePlayerStatus(nativeSnapshot())
	require.NoError(t, err)
	p := &poller{verificationLookup: func(string, string) (string, bool) { t.Fatal("unfenced legacy lookup used"); return "", false }}
	spoofed := "valid"
	got.SignatureStatus = &spoofed
	p.annotateSignatureStatus(got)
	require.Nil(t, got.SignatureStatus)
	p.nativeVerificationLookup = func(instance string, generation uint64, id, url string) (string, bool) {
		require.Equal(t, "host-a", instance)
		require.Equal(t, uint64(1), generation)
		require.Equal(t, "outgoing", id)
		require.Equal(t, "https://example.org/feed", url)
		return "valid", true
	}
	p.annotateSignatureStatus(got)
	require.Equal(t, "valid", *got.SignatureStatus)
}

func TestNativeStatusRejectsContradictoryIdentity(t *testing.T) {
	s := nativeSnapshot()
	s.Selected.Generation = s.Generation + 1
	_, err := NativePlayerStatus(s)
	require.Error(t, err)
	s = nativeSnapshot()
	s.Presented.NavigationCommitted = false
	_, err = NativePlayerStatus(s)
	require.Error(t, err)
}

func TestNativeStatusKeepsDeferredDocumentGeneration(t *testing.T) {
	s := nativeSnapshot()
	s.Selected.Generation = 1
	s.PendingUpdate = &playerlink.PendingUpdate{ID: "refresh", ItemCount: 3}
	s.UpdateOutcome = &playerlink.UpdateOutcome{ID: "refresh", Outcome: "deferred"}
	got, err := NativePlayerStatus(s)
	require.NoError(t, err)
	require.Equal(t, uint64(1), got.Runtime.Selected.Generation)
	require.Equal(t, s.Generation, got.Runtime.Generation)
	require.Equal(t, s.PendingUpdate, got.Runtime.PendingUpdate)
	require.Equal(t, s.UpdateOutcome, got.Runtime.UpdateOutcome)
}

func TestNativeStatusMetadataMismatchKeepsHostOutcomeObservable(t *testing.T) {
	s := nativeSnapshot()
	s.PresentedPlaylist = json.RawMessage(`{"items":[{"id":123,"source":"https://example.org/art"}]}`)
	got, err := NativePlayerStatus(s)
	require.NoError(t, err)
	require.False(t, got.Ok)
	require.Nil(t, got.Playlist)
	require.Nil(t, got.Items)
	require.NotEmpty(t, got.Runtime.MetadataError)
	require.Equal(t, "responsive", got.Runtime.Host)
	require.Equal(t, "first", got.Runtime.Presented.ID)
}

func TestPollNativeUnavailableReportsErrorAndStopsPlaybackAccounting(t *testing.T) {
	f := &fakePlayer{err: errors.New("native socket unavailable")}
	ws := &fakeWS{}
	p := &poller{player: f, ws: ws, relayer: &fakeRelayer{}, logger: zap.NewNop(),
		lastRelayerStatusHashes: map[relayer.NotificationType]string{}, lastWSStatusHashes: map[relayer.NotificationType]string{}}
	p.pollPlayerStatus(context.Background())
	require.Equal(t, 1, f.calls)
	require.False(t, p.lastIsPlaying)
	require.Equal(t, 1, ws.sendAllCalls)
	p.pollPlayerStatus(context.Background())
	require.Equal(t, 1, ws.sendAllCalls, "same outage notification is deduplicated")
}

func TestNativeStatusRetainsComposedSettingsWhilePreviewIsPending(t *testing.T) {
	s := nativeSnapshot()
	s.Presented.DisplayRevision = 3
	s.Presented.Display.Scaling = "fill"
	s.Presented.Display.Margin = json.RawMessage(`20`)
	s.Composition = &playerlink.Composition{Occurrence: s.Presented.ID, Revision: 8, DisplayRevision: 2,
		Display: playerlink.Display{Scaling: "fit", Margin: json.RawMessage(`"10%"`), Background: "#123456"}}
	got, err := NativePlayerStatus(s)
	require.NoError(t, err)
	require.Equal(t, "fit", *got.DeviceSettings.Scaling)
	require.JSONEq(t, `"10%"`, string(got.DeviceSettings.Margin))
	require.Equal(t, uint64(8), *got.DeviceSettings.CompositionRevision)
	s.Composition.Occurrence = "retired"
	_, err = NativePlayerStatus(s)
	require.ErrorContains(t, err, "composition identity")
}

type scriptedSnapshots struct{ next playerlink.Snapshot }

func (s *scriptedSnapshots) SnapshotWithPlaylists(context.Context) (playerlink.Snapshot, error) {
	return s.next, nil
}

// Protocol version 2 (feral-file/feral-file#3597): the snapshot names the
// document by digest, and the status source decodes it once per digest.
func TestNativePlayerDecodesADocumentOncePerDigest(t *testing.T) {
	first := json.RawMessage(`{"id":"first","items":[{"id":"a","source":"https://example.org/a"},{"id":"b","source":"https://example.org/b"}]}`)
	second := json.RawMessage(`{"id":"second","items":[{"id":"c","source":"https://example.org/c"}]}`)
	source := &scriptedSnapshots{next: playerlink.Snapshot{Instance: "host", Generation: 1, Revision: 1, Host: "responsive", Loop: "playlist",
		Playlist: first, PlaylistRef: &playerlink.PlaylistRef{Digest: "digest-first"}}}
	player := &NativePlayer{Source: source}

	one, err := player.FetchPlayerStatus(context.Background())
	require.NoError(t, err)
	require.Equal(t, "first", one.Playlist.ID)
	require.Len(t, *one.Items, 2)

	// A caller may replace, reorder or re-slice its items; the next caller
	// still sees the document as decoded.
	(*one.Items)[0], (*one.Items)[1] = (*one.Items)[1], (*one.Items)[0]
	*one.Items = (*one.Items)[:1]
	one.Playlist.ID = "edited"

	// The same digest with different bytes proves the memo, not a fresh
	// decode, answered: a digest is trusted as the document's identity
	// (playerlink verifies it when the document is fetched).
	source.next.Playlist = second
	two, err := player.FetchPlayerStatus(context.Background())
	require.NoError(t, err)
	require.Equal(t, "first", two.Playlist.ID)
	require.Len(t, *two.Items, 2)
	require.Equal(t, "a", (*two.Items)[0].ID)

	// A new digest is decoded.
	source.next.PlaylistRef = &playerlink.PlaylistRef{Digest: "digest-second"}
	three, err := player.FetchPlayerStatus(context.Background())
	require.NoError(t, err)
	require.Equal(t, "second", three.Playlist.ID)
	require.Len(t, *three.Items, 1)
}

func TestNativePlayerWithoutAReferenceDecodesEveryTime(t *testing.T) {
	// A version 1 player sends documents and no reference: nothing is memoized.
	source := &scriptedSnapshots{next: playerlink.Snapshot{Instance: "host", Generation: 1, Revision: 1, Host: "responsive", Loop: "playlist",
		Playlist: json.RawMessage(`{"id":"first","items":[{"source":"https://example.org/a"}]}`)}}
	player := &NativePlayer{Source: source}

	one, err := player.FetchPlayerStatus(context.Background())
	require.NoError(t, err)
	require.Equal(t, "first", one.Playlist.ID)

	source.next.Playlist = json.RawMessage(`{"id":"second","items":[{"source":"https://example.org/b"}]}`)
	two, err := player.FetchPlayerStatus(context.Background())
	require.NoError(t, err)
	require.Equal(t, "second", two.Playlist.ID)
}

func TestNativePlayerMemoFollowsThePresentedDocument(t *testing.T) {
	// While a new cast loads, the status is built from the presented
	// document; the memo must key on that document's reference, not the
	// selected one's.
	s := nativeSnapshot()
	s.PlaylistRef = &playerlink.PlaylistRef{Digest: "digest-incoming"}
	s.PresentedPlaylistRef = &playerlink.PlaylistRef{Digest: "digest-outgoing"}
	source := &scriptedSnapshots{next: s}
	player := &NativePlayer{Source: source}

	got, err := player.FetchPlayerStatus(context.Background())
	require.NoError(t, err)
	require.Equal(t, "outgoing", got.Playlist.ID)

	// The new cast is presented: same snapshot shape, the presented document
	// is now the incoming one under its own digest.
	source.next.PresentedPlaylist = source.next.Playlist
	source.next.PresentedPlaylistRef = source.next.PlaylistRef
	got, err = player.FetchPlayerStatus(context.Background())
	require.NoError(t, err)
	require.Equal(t, "incoming", got.Playlist.ID)
}
