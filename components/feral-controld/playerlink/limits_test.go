package playerlink

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// What a player reports in hello decides what this client sends it and what
// controld advertises to senders (feral-file/feral-file#3597, step 3).
func TestClientReadsThePlayersLimits(t *testing.T) {
	for _, tc := range []struct {
		name      string
		hello     map[string]any
		wantFrame int
		want      PlayerLimits
	}{
		{"a released player: a 4 MiB frame and no limits", map[string]any{"maxFrameBytes": 4 << 20}, 4 << 20, ReleasedLimits},
		{"a player that reports nothing", nil, ReleasedFrameBytes, ReleasedLimits},
		{"a step 3 player", map[string]any{"maxFrameBytes": 24 << 20, "limits": map[string]any{"playlistItems": 10000, "playlistBytes": 16 << 20}}, 24 << 20, PlayerLimits{PlaylistItems: 10000, PlaylistBytes: 16 << 20}},
		{"a frame above this build's own is held to it", map[string]any{"maxFrameBytes": 1 << 30}, MaxFrameBytes, ReleasedLimits},
		{"limits that make no sense are ignored", map[string]any{"limits": map[string]any{"playlistItems": 0, "playlistBytes": -1}}, ReleasedFrameBytes, ReleasedLimits},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host := &fakeHost{version: 2, snapshots: []map[string]any{baseSnapshot()}, hello: tc.hello}
			client := connect(t, host)
			require.Equal(t, ReleasedLimits, client.Limits(), "before any negotiation only the released caps are promised")
			require.NoError(t, client.Call(context.Background(), "state.get", nil, nil, nil))
			require.Equal(t, tc.want, client.Limits())
			require.Equal(t, tc.wantFrame, client.frameLimit)
		})
	}
}

// A request the player's frame cannot carry is refused before anything is
// written: a released player closes the connection on a larger frame, and the
// connection may hold input.
func TestClientRefusesARequestOverThePlayersFrame(t *testing.T) {
	host := &fakeHost{version: 2, snapshots: []map[string]any{baseSnapshot()}, hello: map[string]any{"maxFrameBytes": 64 << 10}}
	client := connect(t, host)
	small := map[string]any{"playlist": map[string]any{"items": []any{}}}
	require.NoError(t, client.Call(context.Background(), "playback.replace", small, nil, nil))

	large := map[string]any{"playlist": map[string]any{"title": strings.Repeat("x", 128<<10), "items": []any{}}}
	err := client.Call(context.Background(), "playback.replace", large, nil, nil)
	require.ErrorIs(t, err, ErrRequestTooLarge)
	require.Equal(t, 1, host.count("playback.replace"), "the oversize request never reached the player")

	require.NoError(t, client.Call(context.Background(), "playback.replace", small, nil, nil))
	require.Equal(t, 1, host.count("hello"), "the connection survived the refusal: no second negotiation")
}

// A frame up to this build's limit, well past a released player's, crosses in
// both directions once the player allows it.
func TestClientCarriesALargeFrame(t *testing.T) {
	document := `{"id":"big","items":[],"title":"` + strings.Repeat("x", 6<<20) + `"}`
	snapshot := baseSnapshot()
	snapshot["playlistRef"] = map[string]any{"digest": digestOf(document), "id": "big", "itemCount": 0, "bytes": len(document)}
	host := &fakeHost{version: 2, snapshots: []map[string]any{snapshot}, documents: map[string]string{digestOf(document): document},
		hello: map[string]any{"maxFrameBytes": 24 << 20, "limits": map[string]any{"playlistItems": 10000, "playlistBytes": 16 << 20}}}
	client := connect(t, host)
	got, err := client.SnapshotWithPlaylists(context.Background())
	require.NoError(t, err)
	require.Len(t, got.Playlist, len(document), "a 6 MiB document is read in one frame")
	large := map[string]any{"playlist": map[string]any{"title": strings.Repeat("y", 6<<20), "items": []any{}}}
	require.NoError(t, client.Call(context.Background(), "playback.replace", large, nil, nil))
}

// Ampersands and angle brackets are written as themselves: escaped, a
// playlist within the player's byte cap could exceed the frame (PR #546
// review). The player reads either form the same.
func TestFramesAreNotHTMLEscaped(t *testing.T) {
	body, err := encodeFrame(map[string]any{"source": "https://example.org/?a=1&b=<2>"})
	require.NoError(t, err)
	require.Equal(t, `{"source":"https://example.org/?a=1&b=<2>"}`, string(body))

	host := &fakeHost{version: 2, snapshots: []map[string]any{baseSnapshot()}, hello: map[string]any{"maxFrameBytes": 64 << 10}}
	client := connect(t, host)
	// 40 KiB of ampersands: 240 KiB escaped, over the 64 KiB frame; 40 KiB as written.
	fits := map[string]any{"playlist": map[string]any{"title": strings.Repeat("&", 40<<10), "items": []any{}}}
	require.NoError(t, client.Call(context.Background(), "playback.replace", fits, nil, nil))
	require.Equal(t, 1, host.count("playback.replace"))
}

// A request over this build's own frame limit is the same known refusal as
// one over the player's: nothing written, the connection kept.
func TestClientRefusesARequestOverItsOwnFrame(t *testing.T) {
	host := &fakeHost{version: 2, snapshots: []map[string]any{baseSnapshot()}, hello: map[string]any{"maxFrameBytes": 1 << 30}}
	client := connect(t, host)
	require.NoError(t, client.Call(context.Background(), "state.get", nil, nil, nil))
	huge := map[string]any{"playlist": map[string]any{"title": strings.Repeat("x", MaxFrameBytes), "items": []any{}}}
	require.ErrorIs(t, client.Call(context.Background(), "playback.replace", huge, nil, nil), ErrRequestTooLarge)
	require.NoError(t, client.Call(context.Background(), "state.get", nil, nil, nil))
	require.Equal(t, 1, host.count("hello"), "the connection survived the refusal")
}

// U+2028 and U+2029 go on the socket as UTF-8, not six-byte escapes, and a
// literal backslash before "u2028" is left alone (PR #546 review).
func TestFramesCarryLineSeparatorsAsUTF8(t *testing.T) {
	for _, tc := range []struct{ value, want string }{
		{"a\u2028b\u2029c", "{\"t\":\"a\u2028b\u2029c\"}"},
		{`\u2028`, `{"t":"\\u2028"}`},
		{"\\\u2028", "{\"t\":\"\\\\\u2028\"}"},
		{"\n\u2029\"", "{\"t\":\"\\n\u2029\\\"\"}"},
		{"plain", `{"t":"plain"}`},
	} {
		body, err := encodeFrame(map[string]any{"t": tc.value})
		require.NoError(t, err)
		require.Equal(t, tc.want, string(body), "value %q", tc.value)
		var back map[string]string
		require.NoError(t, json.Unmarshal(body, &back))
		require.Equal(t, tc.value, back["t"], "the frame decodes to the value it encoded")
		require.NoError(t, ValidateJSON(body), "the player's own JSON policy accepts it")
	}

	// 40,000 separators: 120 KiB as UTF-8, 240 KiB escaped; the frame is 128 KiB.
	host := &fakeHost{version: 2, snapshots: []map[string]any{baseSnapshot()}, hello: map[string]any{"maxFrameBytes": 128 << 10}}
	client := connect(t, host)
	fits := map[string]any{"playlist": map[string]any{"title": strings.Repeat("\u2028", 20000) + strings.Repeat("\u2029", 20000), "items": []any{}}}
	require.NoError(t, client.Call(context.Background(), "playback.replace", fits, nil, nil))
	require.Equal(t, 1, host.count("playback.replace"))
}
