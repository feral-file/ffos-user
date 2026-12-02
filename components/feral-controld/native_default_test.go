package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/feral-file/ffos-user/components/feral-controld/commandrouter"
	"github.com/feral-file/ffos-user/components/feral-controld/commands"
	"github.com/feral-file/ffos-user/components/feral-controld/playercontrol"
	"github.com/feral-file/ffos-user/components/feral-controld/playerlink"
)

type defaultPlaylistSnapshot struct {
	playercontrol.Player
	playlist string
	// ref, when set, is what a version 2 player sends instead of the document.
	ref *playerlink.PlaylistRef
	err error
}

func (s defaultPlaylistSnapshot) Snapshot(context.Context) (playerlink.Snapshot, error) {
	if s.ref != nil {
		return playerlink.Snapshot{PlaylistRef: s.ref}, s.err
	}
	return playerlink.Snapshot{Playlist: json.RawMessage(s.playlist)}, s.err
}

// A version 2 player sends a reference and no document: the count is read
// from the reference, with no fetch (feral-file/feral-file#3597).
func TestConditionalDefaultReadsTheReferenceCount(t *testing.T) {
	for _, tc := range []struct {
		name  string
		count int
		route bool
	}{
		{"playlist already installed", 3, false},
		{"empty playlist", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			route := &defaultRoute{}
			player := &playercontrol.Native{Player: defaultPlaylistSnapshot{ref: &playerlink.PlaylistRef{Digest: "d", ItemCount: tc.count}}}
			wireNativeDefault(player, route, builtInDefault)
			_, err := player.Default(context.Background(), true)
			require.NoError(t, err)
			require.Equal(t, tc.route, len(route.commands) == 1)
		})
	}
}

type defaultRoute struct{ commands []commands.Command }

func (r *defaultRoute) Process(_ context.Context, c commands.Command) (any, error) {
	r.commands = append(r.commands, c)
	return "routed", nil
}

func TestConditionalDefaultPreservesExistingArtwork(t *testing.T) {
	for _, tc := range []struct {
		name, playlist string
		only           bool
		readErr        error
		route          bool
	}{
		{"playlist already installed", `{"items":[{"source":"https://example.org/edition"}]}`, true, nil, false},
		{"empty playlist", `{"items":[]}`, true, nil, true},
		{"missing playlist", "null", true, nil, true},
		{"unavailable device", "", true, errors.New("offline"), false},
		{"explicit default", `{"items":[{}]}`, false, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			player := &playercontrol.Native{Player: defaultPlaylistSnapshot{playlist: tc.playlist, err: tc.readErr}}
			router := &defaultRoute{}
			wireNativeDefault(player, router, builtInDefault)
			reply, err := player.Send(t.Context(), commands.Command{Type: commands.CMD_DISPLAY_DEFAULT_PLAYLIST, Arguments: map[string]any{"onlyIfNoPlaylist": tc.only}})
			if tc.readErr != nil {
				require.ErrorIs(t, err, tc.readErr)
				require.Empty(t, router.commands)
				return
			}
			require.NoError(t, err)
			if !tc.route {
				require.Empty(t, router.commands)
				require.Equal(t, "applied", reply.(map[string]any)["message"].(map[string]any)["outcome"])
				return
			}
			require.Equal(t, "routed", reply)
			require.Len(t, router.commands, 1)
			require.Equal(t, commands.CMD_DISPLAY_PLAYLIST, router.commands[0].Type)
			require.Equal(t, map[string]any{"playlistUrl": nativeDefaultPlaylistURL, "contentContext": "curated", "onlyIfNoPlaylist": tc.only}, router.commands[0].Arguments)
		})
	}
}

func shortIdleDefaultRetry(t *testing.T) {
	first, ceiling := idleDefaultFirstRetry, idleDefaultMaxRetry
	idleDefaultFirstRetry, idleDefaultMaxRetry = time.Millisecond, 2*time.Millisecond
	t.Cleanup(func() { idleDefaultFirstRetry, idleDefaultMaxRetry = first, ceiling })
}

// An FF1 that boots before its network is up must still reach the default
// once the feed answers, and must never replace playback while doing so.
func TestIdleDefaultRetriesUntilTheDefaultStarts(t *testing.T) {
	shortIdleDefaultRetry(t)
	var mu sync.Mutex
	var flags []bool
	started := make(chan struct{})
	def := func(_ context.Context, only bool) (interface{}, error) {
		mu.Lock()
		defer mu.Unlock()
		flags = append(flags, only)
		if len(flags) <= 2 {
			return nil, errors.New("fetch playlist failed: no route to host")
		}
		close(started)
		return "routed", nil
	}
	nativeIdleDefaultReconciler(def, func() bool { return true }, zap.NewNop())(t.Context())
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the default never started")
	}
	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, []bool{true, true, true}, flags, "two failures, one success, every push onlyIfNoPlaylist")
}

func TestIdleDefaultSkipsAnUnclaimedDevice(t *testing.T) {
	var calls atomic.Int32
	def := func(context.Context, bool) (interface{}, error) { calls.Add(1); return nil, nil }
	nativeIdleDefaultReconciler(def, func() bool { return false }, zap.NewNop())(t.Context())
	time.Sleep(20 * time.Millisecond)
	require.Zero(t, calls.Load(), "the setup screen owns an unclaimed FF1; the claim pushes the default")
}

// A player restart while the first push is in flight starts no second loop.
func TestIdleDefaultRunsOneLoopAtATime(t *testing.T) {
	release := make(chan struct{})
	var calls atomic.Int32
	def := func(context.Context, bool) (interface{}, error) {
		calls.Add(1)
		<-release
		return nil, nil
	}
	run := nativeIdleDefaultReconciler(def, func() bool { return true }, zap.NewNop())
	run(t.Context())
	require.Eventually(t, func() bool { return calls.Load() == 1 }, 5*time.Second, time.Millisecond)
	run(t.Context())
	time.Sleep(20 * time.Millisecond)
	close(release)
	require.EqualValues(t, 1, calls.Load())
}

func TestIdleDefaultStopsWithTheDaemon(t *testing.T) {
	shortIdleDefaultRetry(t)
	ctx, cancel := context.WithCancel(t.Context())
	var calls atomic.Int32
	def := func(context.Context, bool) (interface{}, error) {
		if calls.Add(1) == 3 {
			cancel()
		}
		return nil, errors.New("feed unreachable")
	}
	nativeIdleDefaultReconciler(def, func() bool { return true }, zap.NewNop())(ctx)
	require.Eventually(t, func() bool { return calls.Load() == 3 }, 5*time.Second, time.Millisecond)
	time.Sleep(20 * time.Millisecond)
	require.EqualValues(t, 3, calls.Load(), "retries must end with the daemon context")
}

// A refusal is a typed error from the router, not a reply: retrying it would
// re-probe the feed and count a playback failure every minute, forever.
func TestIdleDefaultStopsOnARefusal(t *testing.T) {
	shortIdleDefaultRetry(t)
	for name, refusal := range map[string]error{
		"content policy":   &commandrouter.ContentBlockedError{},
		"dead media":       &commandrouter.SourceUnreachableError{},
		"invalid playlist": &commandrouter.PlaylistInvalidError{},
	} {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int32
			def := func(context.Context, bool) (interface{}, error) {
				calls.Add(1)
				return nil, fmt.Errorf("display default: %w", refusal)
			}
			nativeIdleDefaultReconciler(def, func() bool { return true }, zap.NewNop())(t.Context())
			require.Eventually(t, func() bool { return calls.Load() == 1 }, 5*time.Second, time.Millisecond)
			time.Sleep(20 * time.Millisecond)
			require.EqualValues(t, 1, calls.Load())
		})
	}
}

func builtInDefault(context.Context) string { return nativeDefaultPlaylistURL }

// The remote config only overrides the built-in default; anything unusable
// falls back to it, because a missing config must never leave the wall black.
func TestDefaultPlaylistResolverFallsBackToTheBuiltIn(t *testing.T) {
	remote := "https://feed.feralfile.com/api/v1/playlists/remote"
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"names a playlist", 200, `{"duration":3600000,"defaultPlaylistURL":" ` + remote + ` "}`, remote},
		{"not found", 404, `{"defaultPlaylistURL":"` + remote + `"}`, nativeDefaultPlaylistURL},
		{"names none", 200, `{"duration":3600000}`, nativeDefaultPlaylistURL},
		{"not https", 200, `{"defaultPlaylistURL":"http://feed.feralfile.com/x"}`, nativeDefaultPlaylistURL},
		{"not a URL", 200, `{"defaultPlaylistURL":"feed"}`, nativeDefaultPlaylistURL},
		{"broken JSON", 200, `{"defaultPlaylistURL":`, nativeDefaultPlaylistURL},
		{"oversized", 200, `{"pad":"` + strings.Repeat("x", maxDisplayConfigBytes) + `","defaultPlaylistURL":"` + remote + `"}`, nativeDefaultPlaylistURL},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()
			got := defaultPlaylistResolver(server.Client(), server.URL, zap.NewNop())(t.Context())
			require.Equal(t, tc.want, got)
		})
	}
}

func TestDefaultPlaylistResolverFallsBackWhenUnreachable(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	server.Close()
	require.Equal(t, nativeDefaultPlaylistURL, defaultPlaylistResolver(http.DefaultClient, server.URL, zap.NewNop())(t.Context()))
}

// A conditional default on a wall that already plays must not touch the
// network: the snapshot check comes before the remote read.
func TestConditionalDefaultReadsConfigOnlyWhenItWillPush(t *testing.T) {
	var reads atomic.Int32
	resolve := func(context.Context) string { reads.Add(1); return "https://feed.feralfile.com/remote" }
	player := &playercontrol.Native{Player: defaultPlaylistSnapshot{playlist: `{"items":[{"source":"https://example.org/a"}]}`}}
	router := &defaultRoute{}
	wireNativeDefault(player, router, resolve)
	_, err := player.Default(t.Context(), true)
	require.NoError(t, err)
	require.Zero(t, reads.Load())

	player = &playercontrol.Native{Player: defaultPlaylistSnapshot{playlist: `{"items":[]}`}}
	wireNativeDefault(player, router, resolve)
	_, err = player.Default(t.Context(), true)
	require.NoError(t, err)
	require.EqualValues(t, 1, reads.Load())
	require.Equal(t, "https://feed.feralfile.com/remote", router.commands[0].Arguments["playlistUrl"])
}
