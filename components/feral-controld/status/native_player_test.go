package status

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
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

// isPaused is the controller's "asleep" flag (the 3.1.0 web player set it only
// on its sleep screen). A phone reads it as "Sleeping" and stops polling, so
// no other host state may raise it.
func TestNativeStatusReportsPausedOnlyWhenSleeping(t *testing.T) {
	tests := []struct {
		name        string
		mutate      func(*playerlink.Snapshot)
		wantPaused  bool
		wantPlaying bool
	}{
		{name: "playing", mutate: func(*playerlink.Snapshot) {}, wantPlaying: true},
		{name: "sleeping", mutate: func(s *playerlink.Snapshot) { s.Sleeping = true }, wantPaused: true},
		{name: "stopped", mutate: func(s *playerlink.Snapshot) { s.Stopped = true }},
		{name: "media held before autoplay", mutate: func(s *playerlink.Snapshot) { s.MediaPaused = true }, wantPlaying: true},
		{name: "host paused", mutate: func(s *playerlink.Snapshot) { s.Paused = true }, wantPlaying: true},
		{name: "stopped and sleeping", mutate: func(s *playerlink.Snapshot) { s.Stopped, s.Sleeping = true, true }, wantPaused: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := nativeSnapshot()
			tt.mutate(&s)
			got, err := NativePlayerStatus(s)
			require.NoError(t, err)
			require.Equal(t, tt.wantPaused, *got.IsPaused)
			require.Equal(t, s.Stopped, got.Runtime.Stopped)
			require.Equal(t, s.Sleeping, got.Runtime.Sleeping)
			require.Equal(t, tt.wantPlaying, isArtworkPlaying(got))
		})
	}
}

func TestNativeStatusReportsPlayOrderWhileShuffled(t *testing.T) {
	document := json.RawMessage(`{"dpVersion":"1.0.0","id":"p","title":"t","items":[{"id":"a","source":"https://example.org/a"},{"id":"b","source":"https://example.org/b"},{"id":"c","source":"https://example.org/c"}]}`)
	owns, foreign := true, false
	occurrence := func(index int) *playerlink.Occurrence {
		return &playerlink.Occurrence{ID: "occurrence", Index: index, Generation: 2, Stage: "presented", NavigationCommitted: true, Context: "personal",
			Item: json.RawMessage(`{"id":"a","source":"https://example.org/a"}`), Display: playerlink.Display{Scaling: "fit", Margin: json.RawMessage(`0`), Background: "#000000"}}
	}
	for _, tc := range []struct {
		name      string
		shuffle   bool
		order     []int
		owns      *bool
		wantItems []string
		wantIndex int
	}{
		{"shuffled order and position", true, []int{2, 0, 1}, &owns, []string{"c", "a", "b"}, 1},
		{"not shuffled keeps document order", false, []int{2, 0, 1}, &owns, []string{"a", "b", "c"}, 0},
		{"outgoing work of an older cast keeps document order", true, []int{2, 0, 1}, &foreign, []string{"a", "b", "c"}, 0},
		{"order of the wrong length is ignored", true, []int{1, 0}, &owns, []string{"a", "b", "c"}, 0},
		{"order that is not a permutation is ignored", true, []int{0, 0, 1}, &owns, []string{"a", "b", "c"}, 0},
		{"older host without an order", true, nil, &owns, []string{"a", "b", "c"}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot := nativeSnapshot()
			snapshot.Shuffle, snapshot.Order, snapshot.PresentedOwnsCast = tc.shuffle, tc.order, tc.owns
			snapshot.Playlist, snapshot.PresentedPlaylist = document, document
			snapshot.Selected, snapshot.Presented = occurrence(0), occurrence(0)
			got, err := NativePlayerStatus(snapshot)
			if err != nil {
				t.Fatal(err)
			}
			var ids []string
			for _, item := range *got.Items {
				ids = append(ids, item.ID)
			}
			if !slices.Equal(ids, tc.wantItems) || *got.Index != tc.wantIndex {
				t.Fatalf("items %v index %d, want %v index %d", ids, *got.Index, tc.wantItems, tc.wantIndex)
			}
			if got.Playlist.Items[0].ID != "a" {
				t.Fatalf("playlist document must stay in document order, got %q first", got.Playlist.Items[0].ID)
			}
		})
	}
}

func TestNativePlanProvenanceFollowsPresentedDocumentAndPeer(t *testing.T) {
	s := nativeSnapshot()
	s.PresentedPlaylistRef = &playerlink.PlaylistRef{Digest: "outgoing"}
	const digest = "1234567890abcdef1234567890abcdef1234567890abcdef1234567890abcdef"
	s.PresentedPlaylist = json.RawMessage(`{"id":"outgoing","ffPlanV1":{"version":1,"original":{"id":"poster","sha256":"` + digest + `","verification":"valid"}},"items":[{"source":"https://example.org/same"}]}`)
	source := &scriptedSnapshots{next: s}
	player := &NativePlayer{Source: source}
	for _, supported := range []bool{false, true, false} {
		source.next.PlaybackPlanV1 = supported
		got, err := player.FetchPlayerStatus(t.Context())
		require.NoError(t, err)
		if supported {
			require.NotNil(t, got.Playlist.Original)
			require.Equal(t, digest, got.Playlist.Original.SHA256)
			require.Equal(t, "poster", got.Playlist.Original.ID)
			require.Equal(t, "valid", got.Playlist.Original.Verification)
		} else {
			require.Nil(t, got.Playlist.Original)
		}
		require.Nil(t, got.SignatureStatus)
		encoded, err := json.Marshal(got)
		require.NoError(t, err)
		require.NotContains(t, string(encoded), "ffPlanV1")
		require.NotContains(t, string(encoded), digest)
	}
	s.PlaybackPlanV1 = true
	for _, replacement := range [][2]string{{"ffPlanV1", "FFPLANV1"}, {digest, "invalid-digest"}, {"valid", "unsupported"}, {`"version":1`, `"version":2`}} {
		bad := s
		bad.PresentedPlaylist = json.RawMessage(strings.Replace(string(s.PresentedPlaylist), replacement[0], replacement[1], 1))
		got, err := NativePlayerStatus(bad)
		require.NoError(t, err)
		require.Nil(t, got.Playlist.Original)
	}
}
