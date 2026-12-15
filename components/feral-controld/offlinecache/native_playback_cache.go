package offlinecache

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// KioskReplay is the seam commandrouter's displayPlaylist branch and
// playlist-refresher's periodic re-send share: the cache-rescue count and
// the one process-wide playback coordinator. The name is historical: the
// CDP Fetch-interception replay it once fronted is deleted, and the native
// host opens local bundles itself. An interface so those two packages can
// inject a gomock fake.
//
//go:generate mockgen -source=native_playback_cache.go -destination=../mocks/offlinecache_kioskreplay.go -package=mocks -mock_names=KioskReplay=MockOfflineCacheKioskReplay
type KioskReplay interface {
	// AttachOnReconnect is a leftover of the CDP replay session and does
	// nothing in the one implementation left.
	AttachOnReconnect(ctx context.Context) error
	// SyncPlaylist reports how many distinct sources of the playlist are
	// cached and replayable now. sources are raw item source URLs (the
	// cache identity — see SourceKey). Most callers only care about err,
	// but the cache-rescued all-dead display request (#310 review)
	// REQUIRES enabled >= 1: its only path to the screen is the cache, and
	// HasReplayableItem's answer can be stale or fail-open.
	SyncPlaylist(ctx context.Context, sources []string) (enabled int, err error)
	// LockPlayback/UnlockPlayback serialize a full "sync then send to the
	// player" sequence against every other such sequence. BOTH the
	// commandrouter's displayPlaylist path and playlist-refresher's
	// periodic pass run them independently, concurrently (the storm gate
	// admits multiple heavy displayPlaylist commands at once, and the
	// refresher ticks on its own goroutine).
	//
	// Callers must hold this lock across BOTH their sync and the
	// corresponding send (but NOT across slow DP-1 resolution — acquire it
	// only just before syncing). This is the single process-wide playback
	// coordinator: it lives here because KioskReplay is the one shared
	// dependency both the commandrouter handler and playlist-refresher
	// already inject, and neither depends on the other (see AGENTS.md's
	// service-boundary guidance). It is a plain non-reentrant mutex —
	// no caller acquires it twice on one goroutine (the displayPlaylist
	// failure/rejection resync runs from a deferred handler only AFTER
	// the send-path unlock, never nested inside it).
	LockPlayback()
	UnlockPlayback()
	// PlaybackGeneration returns a counter that advances every time an
	// AUTHORITATIVE display path (a displayPlaylist command or a
	// playlist-refresher pass) commits via MarkPlaybackChanged. It exists
	// to close a TOCTOU that LockPlayback alone cannot: the corrective
	// resync (commandrouter.resyncKioskReplayScopeToCurrentDisplay) must
	// read the player's current playlist OUTSIDE the lock, then apply
	// INSIDE the lock. Between those two steps a concurrent displayPlaylist
	// can switch playlists under the lock. The resync samples this
	// generation before its status read and re-checks it after acquiring
	// the lock — a change means a newer authoritative display already
	// committed, so the resync skips. The value is meaningful only for
	// equality across one resync's own before/after samples.
	//
	// Implemented lock-free (atomic) so it is safe to call both with and
	// without LockPlayback held (the resync does both), without
	// reentrancy.
	PlaybackGeneration() uint64
	// MarkPlaybackChanged advances PlaybackGeneration. Authoritative
	// display paths call it while holding LockPlayback, right after their
	// SyncPlaylist. The corrective resync deliberately does NOT call it: it
	// is a restore-to-truth action, not a new authoritative change.
	MarkPlaybackChanged()
}

// nativePlaybackCache is the one KioskReplay: the cast admission guard over
// the store, for per-occurrence native replay. It installs no browser
// interception and owns no playback state.
type nativePlaybackCache struct {
	store      Store
	mu         sync.Mutex
	generation atomic.Uint64
}

func NewNativePlaybackCache(store Store) KioskReplay                   { return &nativePlaybackCache{store: store} }
func (n *nativePlaybackCache) AttachOnReconnect(context.Context) error { return nil }
func (n *nativePlaybackCache) LockPlayback()                           { n.mu.Lock() }
func (n *nativePlaybackCache) UnlockPlayback()                         { n.mu.Unlock() }
func (n *nativePlaybackCache) PlaybackGeneration() uint64              { return n.generation.Load() }
func (n *nativePlaybackCache) MarkPlaybackChanged()                    { n.generation.Add(1) }
func (n *nativePlaybackCache) SyncPlaylist(ctx context.Context, sources []string) (int, error) {
	seen := map[string]bool{}
	count := 0
	for _, source := range sources {
		if err := ctx.Err(); err != nil {
			return count, err
		}
		if seen[source] {
			continue
		}
		if len(seen) >= maxRescueLookups {
			break
		}
		seen[source] = true
		record, err := n.store.LoadItem(SourceKey(source))
		if err != nil {
			continue
		}
		if record.freshForPlayback(time.Now()) && nativeReplayRecordReady(record) {
			count++
		}
	}
	return count, nil
}

func nativeReplayRecordReady(record *ItemRecord) bool {
	var entry *Resource
	for i := range record.Resources {
		r := &record.Resources[i]
		if r.EffectiveMethod() == "GET" && (r.URL == record.Item.Source || r.URL == record.Entry) {
			entry = r
			break
		}
	}
	if entry == nil || !entry.freshAt(time.Now()) {
		return false
	}
	mime := strings.ToLower(entry.ProbeContentType())
	if (strings.HasPrefix(mime, "image/") && !strings.HasPrefix(mime, "image/svg")) || strings.HasPrefix(mime, "video/") || strings.HasPrefix(mime, "audio/") {
		return true
	}
	for _, r := range record.Resources {
		// Unsupported writes are coverage misses. The player never replays them.
		if safeIdempotentMethods[r.EffectiveMethod()] && r.BrowserPolicyVersion != 2 {
			return false
		}
		if !r.freshAt(time.Now()) {
			return false
		}
	}
	return entry.BrowserPolicyVersion == 2
}
