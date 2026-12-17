package commandrouter_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	dp1playlist "github.com/display-protocol/dp1-go/playlist"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/feral-file/ffos-user/components/feral-controld/commandrouter"
	"github.com/feral-file/ffos-user/components/feral-controld/commands"
	"github.com/feral-file/ffos-user/components/feral-controld/dp1"
	"github.com/feral-file/ffos-user/components/feral-controld/mediahealth"
	"github.com/feral-file/ffos-user/components/feral-controld/playerlink"
)

// fakeOnchfs records each Ensure; order is shared with orderedProber so a
// test can see which ran first.
type fakeOnchfs struct {
	order *[]string
	items [][]dp1playlist.PlaylistItem
	wait  time.Duration
	// pending is the read Pending reports as still running, if any.
	pending func() error
}

func (f *fakeOnchfs) Pending(string, bool) (func() error, bool) { return f.pending, f.pending != nil }

func (f *fakeOnchfs) Ensure(_ context.Context, items []dp1playlist.PlaylistItem, wait time.Duration) int {
	*f.order = append(*f.order, "onchfs")
	f.items = append(f.items, items)
	f.wait = wait
	return 0
}

type orderedProber struct {
	fakeMediaHealth
	order *[]string
}

func (p *orderedProber) Preflight(ctx context.Context, sources []string) []mediahealth.ProbeResult {
	*p.order = append(*p.order, "preflight")
	return p.fakeMediaHealth.Preflight(ctx, sources)
}

// A display request reads its onchfs works from chain before the preflight and before
// anything reaches the player, with the items' device-local sources.
func TestCommandHandler_Process_DisplayPlaylist_ReadsOnchfsWorksBeforeThePreflight(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	onchfsSource := dp1.OnchfsSource("onchfs://1639e8c989cddd2c0f9e951b126a21b1964309854c0a8e0a9b1193a655c6712a/?fxhash=0x06ec")
	playlistURL := "https://example.com/playlist.json"
	ts.mockDP1.EXPECT().
		ProcessPlaylistURLForCast(ts.ctx, playlistURL, gomock.Any()).
		Return(probeTestPlaylist(onchfsSource, "https://origin.example/dead"), dp1.CastPlan{}, nil).
		Times(1)

	var order []string
	materializer := &fakeOnchfs{order: &order}
	commandrouter.SetDeviceLocalMaterializer(ts.handler, materializer, ts.logger)
	// Both dead keeps the test away from the player: the display request is rejected
	// after the preflight, and only the order is under test.
	prober := &orderedProber{order: &order, fakeMediaHealth: fakeMediaHealth{results: []mediahealth.ProbeResult{
		{Source: onchfsSource, Verdict: mediahealth.VerdictDead, Status: 404},
		{Source: "https://origin.example/dead", Verdict: mediahealth.VerdictDead, Status: 404},
	}}}
	commandrouter.SetMediaHealth(ts.handler, prober, ts.logger)

	_, err := ts.handler.Process(ts.ctx, displayPlaylistURLCommand(playlistURL))
	require.Error(t, err)

	assert.Equal(t, []string{"onchfs", "preflight"}, order)
	require.Len(t, materializer.items, 1)
	assert.Equal(t, onchfsSource, materializer.items[0][0].Source)
	assert.Positive(t, materializer.wait)
}

// overlayPlayer records the host calls a held display request makes.
type overlayPlayer struct {
	mu         sync.Mutex
	generation uint64
	stopped    bool
	calls      []string
}

func (p *overlayPlayer) set(change func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	change()
}

func (p *overlayPlayer) Snapshot(context.Context) (playerlink.Snapshot, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return playerlink.Snapshot{Generation: p.generation, Stopped: p.stopped}, nil
}

func (p *overlayPlayer) SnapshotWithPlaylists(ctx context.Context) (playerlink.Snapshot, error) {
	return p.Snapshot(ctx)
}

func (p *overlayPlayer) Call(_ context.Context, method string, _, _ any, _ *playerlink.Preconditions) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, method)
	return nil
}

func (p *overlayPlayer) seen() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.calls...)
}

// The previous work stays on screen while a cast is held: nothing is sent to the
// player until the read ends.
func TestCommandHandler_Process_DisplayPlaylist_HeldUntilTheOpeningWorkIsRead(t *testing.T) {
	source := dp1.OnchfsSource("onchfs://1639e8c989cddd2c0f9e951b126a21b1964309854c0a8e0a9b1193a655c6712a")
	for name, tc := range map[string]struct {
		readErr error
		// during runs while the read is still going on.
		during  func(t *testing.T, ts *testSetup, player *overlayPlayer)
		want    []string
		replays int
	}{
		"read ok":     {replays: 1, want: []string{"display.rejected"}},
		"read failed": {readErr: errors.New("gateway"), want: []string{"display.rejected"}},
		"previous playlist advanced": {during: func(_ *testing.T, _ *testSetup, p *overlayPlayer) {
			p.set(func() { p.generation++ })
		}, replays: 1, want: []string{"display.rejected"}},
		"player stopped": {during: func(_ *testing.T, _ *testSetup, p *overlayPlayer) {
			p.set(func() { p.stopped = true })
		}},
		"disconnected": {during: func(t *testing.T, ts *testSetup, _ *overlayPlayer) {
			// Only the supersede matters here, not what the command then does.
			ts.mockCDP.EXPECT().Send(gomock.Any(), gomock.Any()).AnyTimes()
			ts.mockStatusPoller.EXPECT().ForceRefresh().AnyTimes()
			_, _ = ts.handler.Process(ts.ctx, commands.Command{Type: "disconnect", Arguments: map[string]any{}})
		}},
	} {
		t.Run(name, func(t *testing.T) {
			ts := setup(t)
			defer ts.teardown()
			url := "https://example.com/playlist.json"
			// The second load is the held request going on; a dead source ends it
			// before the player with a rejection, which is all this test needs to see of it.
			var loads atomic.Int32
			ts.mockDP1.EXPECT().ProcessPlaylistURLForCast(gomock.Any(), url, gomock.Any()).
				DoAndReturn(func(context.Context, string, any) (*dp1.Playlist, dp1.CastPlan, error) {
					loads.Add(1)
					return probeTestPlaylist(source), dp1.CastPlan{}, nil
				}).Times(1 + tc.replays)
			ts.mockExecutor.EXPECT().Execute(gomock.Any(), gomock.Any()).AnyTimes()

			release := make(chan struct{})
			var order []string
			materializer := &fakeOnchfs{order: &order, pending: func() error { <-release; return tc.readErr }}
			commandrouter.SetDeviceLocalMaterializer(ts.handler, materializer, ts.logger)
			player := &overlayPlayer{}
			commandrouter.SetNativeControls(ts.handler, player)

			result, err := ts.handler.Process(ts.ctx, displayPlaylistURLCommand(url))
			require.NoError(t, err)
			assert.Equal(t, map[string]any{"message": map[string]any{"ok": true, "deferred": true}}, result)
			assert.Empty(t, player.seen(), "nothing may reach the screen while the work is read")

			if tc.replays > 0 {
				commandrouter.SetMediaHealth(ts.handler, &fakeMediaHealth{results: []mediahealth.ProbeResult{
					{Source: source, Verdict: mediahealth.VerdictDead, Status: 404},
				}}, ts.logger)
			}
			if tc.during != nil {
				tc.during(t, ts, player)
				time.Sleep(2500 * time.Millisecond) // one poll of the player
			}
			close(release)
			assert.Eventually(t, func() bool {
				return int(loads.Load()) == 1+tc.replays && len(player.seen()) == len(tc.want)
			}, 5*time.Second, 10*time.Millisecond)
			time.Sleep(100 * time.Millisecond)
			assert.Equal(t, 1+tc.replays, int(loads.Load()))
			assert.Equal(t, tc.want, player.seen())
		})
	}
}
