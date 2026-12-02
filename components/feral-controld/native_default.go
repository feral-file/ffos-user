package main

import (
	"context"
	"sync/atomic"
	"time"

	"go.uber.org/zap"

	"github.com/feral-file/ffos-user/components/feral-controld/commandrouter"
	"github.com/feral-file/ffos-user/components/feral-controld/commands"
	"github.com/feral-file/ffos-user/components/feral-controld/mintpairing"
	"github.com/feral-file/ffos-user/components/feral-controld/playercontrol"
)

// nativeDefaultPlaylistURL is the playlist an FF1 shows when nothing else is
// selected. It goes through the same resolution, admission and verification
// pipeline as an external cast.
//
// It matches ff-player's built-in DEFAULT_PLAYLIST_URL and the URL
// feral-file/remote-config configs/display.json serves. Keep it on a Feral File zone:
// the former default named a deleted autonomy-system.workers.dev worker, which
// answered 404, so every default request failed and an idle FF1 stayed black.
const nativeDefaultPlaylistURL = "https://feed.feralfile.com/api/v1/playlists/1bbefbc9-0226-439a-921b-12c6cf6a809e"

func wireNativeDefault(player *playercontrol.Native, router commandrouter.Handler) {
	player.Default = func(ctx context.Context, only bool) (interface{}, error) {
		if only {
			snapshot, err := player.Player.Snapshot(ctx)
			if err != nil {
				return nil, err
			}
			if snapshot.HoldsPlayback() {
				return map[string]any{"message": map[string]any{"ok": true, "outcome": "applied"}}, nil
			}
		}
		return router.Process(ctx, commands.Command{Type: commands.CMD_DISPLAY_PLAYLIST, Arguments: map[string]any{"playlistUrl": nativeDefaultPlaylistURL, "contentContext": "curated", "onlyIfNoPlaylist": only}})
	}
}

// Retry bounds for the idle default. Variables so tests can shorten them.
var (
	idleDefaultFirstRetry = 5 * time.Second
	idleDefaultMaxRetry   = time.Minute
)

// nativeIdleDefaultReconciler starts the default playlist when a new player
// instance comes up holding nothing, on a claimed FF1.
//
// Why: the native host restores its saved cast, boot playlist or schedule
// before it exposes its socket, but when none survives (a never-cast device,
// or an OTA import that dropped an oversized or blocked cast) it idles on a
// black screen. ff-player showed the default playlist in that case
// (BootHydration "No castInfo found"), and owners rely on it.
//
// Unclaimed devices are skipped: the setup screen owns the display, and the
// claim itself pushes the default (devicectl sendDisplayDefaultPlaylist).
//
// The push is onlyIfNoPlaylist, so a cast that lands first always wins, and a
// retry after it lands is a no-op that ends the loop. A transport or fetch
// error (no network yet at boot, feed unreachable) is retried, with backoff
// capped at idleDefaultMaxRetry for the daemon's lifetime, as ff-player did.
// A refusal ends the loop: the router returns content-policy, dead-media and
// invalid-playlist refusals as typed errors, and retrying the same document
// would re-probe every item, count a playback failure and, for dead media,
// flash the wall's rejection notice every minute. The next player instance
// tries again. One loop at a time: a player restart while it is retrying
// does not start another.
func nativeIdleDefaultReconciler(def func(context.Context, bool) (interface{}, error), claimed func() bool, logger *zap.Logger) func(context.Context) {
	var running atomic.Bool
	return func(ctx context.Context) {
		if !claimed() || !running.CompareAndSwap(false, true) {
			return
		}
		// Asynchronous: a default fetch can take the full HTTP timeout and
		// reconcilers run in sequence on the snapshot watcher.
		go func() {
			defer running.Store(false)
			wait := idleDefaultFirstRetry
			for {
				_, err := def(ctx, true)
				if err == nil || idleDefaultRefused(err) {
					if err != nil {
						logger.Warn("Idle default playlist refused; not retrying", zap.Error(err))
					}
					return
				}
				logger.Warn("Idle default playlist not started; retrying",
					zap.Duration("retryIn", wait), zap.Error(err))
				select {
				case <-ctx.Done():
					return
				case <-time.After(wait):
				}
				wait = min(wait*2, idleDefaultMaxRetry)
			}
		}()
	}
}

// idleDefaultRefused reports the router's deterministic refusals: the same
// document would get the same answer on every retry.
func idleDefaultRefused(err error) bool {
	return commandrouter.IsContentBlocked(err) || commandrouter.IsSourceUnreachable(err) || commandrouter.IsPlaylistInvalid(err)
}

func nativePairingReconciler(pairing mintpairing.Service) func(context.Context) {
	return func(context.Context) { mintpairing.ResyncNative(pairing) }
}
