package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	neturl "net/url"
	"strings"
	"sync/atomic"
	"time"

	"go.uber.org/zap"

	"github.com/feral-file/ffos-user/components/feral-controld/commandrouter"
	"github.com/feral-file/ffos-user/components/feral-controld/commands"
	"github.com/feral-file/ffos-user/components/feral-controld/mintpairing"
	"github.com/feral-file/ffos-user/components/feral-controld/playercontrol"
)

// nativeDefaultPlaylistURL is the playlist an FF1 shows when nothing else is
// selected and display.json cannot be read. It goes through the same
// resolution, admission and verification pipeline as an external cast.
//
// Keep it equal to ff-player's built-in DEFAULT_PLAYLIST_URL and to what
// display.json serves, and on a Feral File zone: the former default named a
// deleted autonomy-system.workers.dev worker, which answered 404, so every
// default request failed and an idle FF1 stayed black.
const nativeDefaultPlaylistURL = "https://feed.feralfile.com/api/v1/playlists/1bbefbc9-0226-439a-921b-12c6cf6a809e"

// nativeDisplayConfigURL is the remote config ff-player reads its default
// from (ffos PUB_DOC_URL + /configs/display.json; PUB_DOC_URL is one
// repository-wide value, so every branch and environment reads this file).
// Reading the same file keeps one source of truth for 3.1.0 and native
// devices, and lets the default move without a release.
const nativeDisplayConfigURL = "https://raw.githubusercontent.com/feral-file/remote-config/main/configs/display.json"

// displayConfigTimeout bounds the read. raw.githubusercontent.com is
// unreachable from some networks (mainland China), where every default push
// waits this long and then falls back to the built-in URL.
const displayConfigTimeout = 5 * time.Second

// maxDisplayConfigBytes caps the body; the file is a few hundred bytes.
const maxDisplayConfigBytes = 64 << 10

// defaultPlaylistResolver returns the default playlist URL: display.json's
// defaultPlaylistURL when it is readable and names an https URL, otherwise
// the built-in nativeDefaultPlaylistURL. Read on every default push, never
// cached: pushes are rare (claim, idle player instance) and a fresh read is
// what makes a changed file take effect. It never fails, because a missing
// remote config must never leave the wall black.
func defaultPlaylistResolver(client *http.Client, configURL string, logger *zap.Logger) func(context.Context) string {
	return func(ctx context.Context) string {
		url, err := readDisplayConfig(ctx, client, configURL)
		if err != nil {
			logger.Warn("display.json unusable; using the built-in default playlist", zap.Error(err))
			return nativeDefaultPlaylistURL
		}
		return url
	}
}

func readDisplayConfig(ctx context.Context, client *http.Client, configURL string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, displayConfigTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, configURL, nil)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }() // read-only body; a close error changes nothing
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("display.json: %s", resp.Status)
	}
	var config struct {
		DefaultPlaylistURL string `json:"defaultPlaylistURL"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxDisplayConfigBytes)).Decode(&config); err != nil {
		return "", fmt.Errorf("display.json: %w", err)
	}
	raw := strings.TrimSpace(config.DefaultPlaylistURL)
	parsed, err := neturl.Parse(raw)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
		return "", fmt.Errorf("display.json: defaultPlaylistURL %q is not an https URL", raw)
	}
	return raw, nil
}

func wireNativeDefault(player *playercontrol.Native, router commandrouter.Handler, playlistURL func(context.Context) string) {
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
		return router.Process(ctx, commands.Command{Type: commands.CMD_DISPLAY_PLAYLIST, Arguments: map[string]any{"playlistUrl": playlistURL(ctx), "contentContext": "curated", "onlyIfNoPlaylist": only}})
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
