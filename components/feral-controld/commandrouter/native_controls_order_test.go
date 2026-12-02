package commandrouter

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/feral-file/ffos-user/components/feral-controld/commands"
	"github.com/feral-file/ffos-user/components/feral-controld/playerlink"
)

func TestMoveToArtworkCountsInPlayOrderWhileShuffled(t *testing.T) {
	playlist := json.RawMessage(`{"items":[{"source":"https://example.org/a"},{"source":"https://example.org/b"},{"source":"https://example.org/c"}]}`)
	for _, tc := range []struct {
		name    string
		shuffle bool
		order   []int
		index   any
		want    any
	}{
		{"play position maps to its document index", true, []int{2, 0, 1}, float64(0), 2},
		{"past the end wraps to the first played work", true, []int{2, 0, 1}, float64(3), 2},
		{"before the start wraps to the last played work", true, []int{2, 0, 1}, float64(-1), 1},
		{"document order passes the index through", false, []int{2, 0, 1}, float64(1), float64(1)},
		{"an unusable order passes the index through", true, []int{0, 0, 1}, float64(1), float64(1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := playerlink.Snapshot{Playlist: playlist, Shuffle: tc.shuffle, Order: tc.order}
			method, params, err := nativeControlOperation(commands.Command{Type: "moveToArtwork", Arguments: map[string]any{"index": tc.index}}, state)
			require.NoError(t, err)
			require.Equal(t, "playback.select", method)
			require.Equal(t, tc.want, params["index"])
		})
	}
}
