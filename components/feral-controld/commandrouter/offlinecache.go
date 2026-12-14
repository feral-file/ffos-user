package commandrouter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"

	"github.com/display-protocol/dp1-go/extension/contentrating"
	dp1playlist "github.com/display-protocol/dp1-go/playlist"
	"go.uber.org/zap"

	"github.com/feral-file/ffos-user/components/feral-controld/commands"
	"github.com/feral-file/ffos-user/components/feral-controld/dp1"
	"github.com/feral-file/ffos-user/components/feral-controld/offlinecache"
	"github.com/feral-file/ffos-user/components/feral-controld/status"
)

// offlineCacheCommands is deliberately separate from deviceCtlCommands: these
// are controld-owned, pre-CDP commands (same precedent as mint pairing in
// handler.go) and must never be forwarded to window.handleCDPRequest.
var offlineCacheCommands = map[commands.Type]bool{
	commands.CMD_DOWNLOAD_PLAYLIST_ITEM:    true,
	commands.CMD_DOWNLOAD_PLAYLIST:         true,
	commands.CMD_CLEAR_PLAYLIST_ITEM_CACHE: true,
	commands.CMD_CLEAR_PLAYLIST_CACHE:      true,
	commands.CMD_GET_OFFLINE_CACHE_STATUS:  true,
}

func isOfflineCacheCommand(t commands.Type) bool {
	return offlineCacheCommands[t]
}

// handleOfflineCacheCommand dispatches one of the 5 offline-cache commands.
// Every branch returns (result, nil) with an explicit ok/error body rather
// than a Go error — matching the mint-pairing precedent in handler.go and
// the explicit RPC ok/error shape docs/controld-inbound-controller-messages.md
// mandates for new commands (ok, error.code, retryable, echoed by the
// mediator via messageID).
func (h *handler) handleOfflineCacheCommand(ctx context.Context, command commands.Command) (interface{}, error) {
	if h.offlineCache == nil {
		return disabledResponse("offline caching is not enabled"), nil
	}

	commandType, args := command.Type, command.Arguments
	// The wire bytes of an inline playlist, when the request carried one.
	rawInline, _ := command.RawArgument("dp1_call")

	switch commandType {
	case commands.CMD_DOWNLOAD_PLAYLIST_ITEM:
		if _, displayed := args[displayedSelectorArg]; displayed {
			return h.handleDownloadDisplayedItem(ctx, args)
		}
		return h.handleDownloadPlaylistItem(ctx, args, rawInline)
	case commands.CMD_DOWNLOAD_PLAYLIST:
		return h.handleDownloadPlaylist(ctx, args, rawInline)
	case commands.CMD_CLEAR_PLAYLIST_ITEM_CACHE:
		return h.handleClearPlaylistItemCache(ctx, args)
	case commands.CMD_CLEAR_PLAYLIST_CACHE:
		return h.handleClearPlaylistCache(ctx, args)
	case commands.CMD_GET_OFFLINE_CACHE_STATUS:
		return h.handleGetOfflineCacheStatus(args)
	default:
		// Unreachable: isOfflineCacheCommand only returns true for the
		// cases above.
		return nil, fmt.Errorf("offline cache: unhandled command %s", commandType)
	}
}

func (h *handler) handleDownloadPlaylistItem(ctx context.Context, args map[string]any, rawInline json.RawMessage) (interface{}, error) {
	// The item is selected by its source URL — the cache identity (see
	// offlinecache.SourceKey) — never by the DP-1 item id, which the DP-1
	// core schema makes optional and defines as a random UUID v4, so a
	// conforming playlist may omit or change it freely.
	source, ok := stringArg(args["source"])
	if !ok {
		return errorResponse("invalid_request", "source is required", false), nil
	}
	// An app may hold a device-local work (onchfs, web3) by its raw URI; the
	// device keys it by its device-local source (dp1/devicelocal.go).
	source = dp1.DeviceLocalSource(source)

	// Sampled BEFORE the resolve, which is the whole point. The resolve
	// is a network call that can block for seconds, and until it returns
	// we do not know the playlist ID — so the per-playlist generation
	// sampled below is necessarily sampled AFTER it, by which time a
	// clear that landed DURING the resolve has already been folded into
	// the value and its equality check passes. This barrier is what makes
	// that window visible: see Service.ClearBarrier.
	barrier := h.offlineCache.ClearBarrier()

	// The resolve carries no item ceiling, for either command: this one
	// enqueues exactly ONE item, selected by an exact-match scan whose cost
	// does not grow with the list, and the bulk sibling bounds its own
	// queueing at the service instead (see resolveOfflineCachePlaylist). The
	// resolve also decides what the save below persists, and ClearPlaylist
	// enumerates the member sources to clear FROM that record, so a truncated
	// resolve here would orphan every item past the cut.
	resolved, err := h.resolveOfflineCachePlaylist(ctx, args, rawInline, true)
	if err != nil {
		return errorResponse("resolve_failed", err.Error(), true), nil
	}

	playlist := resolved.playlist

	// A clearPlaylistCache or clearPlaylistItemCache that completed while
	// we were resolving already reported success to its own caller.
	// Continuing would re-queue the item and re-save the playlist record,
	// resurrecting exactly what that clear removed. Retryable: re-issuing
	// after the clear has settled behaves normally, which is how the
	// enqueue-window twin (ErrClearedDuringDownload) is already reported.
	sourceURL, _ := stringArg(args["playlistUrl"])
	key := offlinecache.PlaylistRecordKey(playlist.ID, sourceURL, playlist.Items)
	if h.offlineCache.ClearedSinceBarrier(key, barrier, source) {
		return errorResponse("busy",
			"a clear for this playlist or item landed while it was being resolved, so nothing was queued", true), nil
	}

	item, found := findPlaylistItemBySource(&dp1.Playlist{Playlist: dp1playlist.Playlist{Items: resolved.items}}, source)
	if !found {
		return errorResponse("not_found", "source not found in playlist", false), nil
	}
	source = item.Source // a device-local item's label may differ from the caller's raw URI

	// Only a playlistUrl-resolved download has a URL to index the playlist
	// BY; an inline dp1_call has none (same as DownloadPlaylist, which
	// passes "" here too). That is a statement about the URL index alone
	// — the playlist BODY must be persisted either way, which is why the
	// save below is unconditional while sourceURL may be empty.
	//
	// Persisting for an inline playlist is not about the
	// displayPlaylist-by-URL fallback (there is no URL, so there is no
	// fallback). It is what makes the download reversible: ClearPlaylist
	// loads the playlist record BY ID to enumerate the member sources it
	// has to clear, so with no record saved it fails ErrPlaylistNotFound
	// and the cached items are orphaned — clearable only one-by-one by
	// source. DownloadPlaylist has always saved unconditionally, so
	// gating this one made whether a playlist could later be cleared
	// depend on whether it was downloaded whole or item-by-item.
	//
	// Sample the playlist's clear-generation BEFORE the download so a
	// ClearPlaylist racing this whole download+save sequence is honored
	// (the write is skipped) rather than silently resurrecting the
	// cleared record — see Service.CurrentPlaylistClearGeneration's doc.
	// Sampled here (just after resolve, before DownloadItem) for the same
	// reason DownloadPlaylist samples right after it has the playlist
	// body: it is the earliest point the playlist ID is known.
	clearGen := h.offlineCache.CurrentPlaylistClearGeneration(key)

	// ErrItemInlineNotQueued is an OUTCOME, not a failure: the item's
	// bytes are inline in the playlist body, so it is already offline and
	// nothing was queued. It must still fall through to the index step
	// below — indexing is what persists that body, so it matters MORE for
	// an inline item than for a downloaded one, not less.
	// An item the playlist body does not list is a series edition, a member
	// only through the edition cache: its record is required, and written
	// before anything is queued. The service owns that sequence so a clear
	// cannot land between the two unnoticed. A listed item is found through
	// the body.
	_, listed := findPlaylistItemBySource(playlist, source)
	var downloadErr error
	if listed {
		downloadErr = h.offlineCache.DownloadItem(ctx, item)
	} else {
		downloadErr = h.offlineCache.DownloadEdition(ctx, item, resolved.raw, sourceURL, resolved.editions, barrier)
	}

	status := "queued"
	inline := false
	switch {
	case downloadErr == nil:
	case errors.Is(downloadErr, offlinecache.ErrItemInlineNotQueued):
		// Reported distinctly so a client does not wait for a progress
		// notification that will never arrive.
		status = "not_queued_inline"
		inline = true
	case errors.Is(downloadErr, offlinecache.ErrPlaylistSaveClearedRace):
		return errorResponse("busy", downloadErr.Error(), true), nil
	case errors.Is(downloadErr, offlinecache.ErrEditionNotRecorded):
		h.logger.Warn("offline cache: failed to record a series edition",
			zap.String("playlist_url", sourceURL), zap.Error(downloadErr))
		return errorResponse("internal", downloadErr.Error(), true), nil
	default:
		return offlineCacheErrorResponse(downloadErr), nil
	}

	if !listed {
		return map[string]any{"ok": true, "status": status, "source": source}, nil
	}

	// For a listed item the order is the reverse. Best-effort, and deliberately
	// after the queue above already succeeded: persist the resolved playlist, and — when the request
	// carried a playlistUrl — index it by that URL for the SAME
	// displayPlaylist-by-URL offline fallback DownloadPlaylist's
	// sourceURL already provides; see
	// Service.IndexPlaylistForOfflineDisplay's doc for why a single-item
	// download would otherwise leave that URL with no offline fallback at
	// all, even though this one item is now genuinely cached. Runs on the
	// ErrItemInlineNotQueued path too: an inline item needs no download
	// precisely BECAUSE its bytes live in this body, so dropping the body
	// is the one case where skipping the save loses the actual content.
	// Best-effort for a QUEUED item, and that asymmetry is the point: its
	// bytes are being fetched and stored independently, so losing the
	// playlist record degrades the by-URL fallback and nothing else.
	//
	// For the INLINE outcome it is not best-effort, because this save is
	// the only thing that happens at all. Nothing was downloaded — the
	// bytes exist solely inside this playlist body — so reporting
	// ok:true after the save failed would tell a client the item is
	// cached offline when in fact nothing was written anywhere.
	// A failed edition cache alone still saved the body, so an inline item is kept.
	if err := h.indexResolvedPlaylistForOfflineDisplay(resolved, sourceURL, clearGen); err != nil && inline &&
		!errors.Is(err, offlinecache.ErrPlaylistEditionsNotSaved) {
		// ErrPlaylistSaveClearedRace is a skipped write, not a broken
		// one: a ClearPlaylist landed inside the sample->save window and
		// won. Reported as retryable "busy" to match how the QUEUED path
		// already surfaces the identical race (ErrClearedDuringDownload),
		// because the inline path never reaches enqueue and so has no
		// other clear detection at all. Answering ok:true here would
		// claim an offline copy that was deliberately not written.
		if errors.Is(err, offlinecache.ErrPlaylistSaveClearedRace) {
			return errorResponse("busy", err.Error(), true), nil
		}
		return errorResponse("internal", "inline item not persisted: "+err.Error(), true), nil
	}

	return map[string]any{"ok": true, "status": status, "source": source}, nil
}

// indexResolvedPlaylistForOfflineDisplay persists the playlist and its
// edition answers and, when sourceURL is non-empty, indexes it by that URL. It
// still logs its own failures — every caller wants them in the journal — but
// also RETURNS them, because one caller (the inline outcome) cannot treat this
// as best-effort: see downloadPlaylistItem.
func (h *handler) indexResolvedPlaylistForOfflineDisplay(resolved *offlineDownload, sourceURL string, clearGen uint64) error {
	if err := h.offlineCache.IndexPlaylistForOfflineDisplay(resolved.raw, sourceURL, clearGen, resolved.editions); err != nil {
		h.logger.Warn("offline cache: failed to index playlist for offline display fallback",
			zap.String("playlist_url", sourceURL), zap.Error(err))
		return err
	}
	return nil
}

func (h *handler) handleDownloadPlaylist(ctx context.Context, args map[string]any, rawInline json.RawMessage) (interface{}, error) {
	// Sampled before the resolve, for the reason spelled out in
	// handleDownloadPlaylistItem: DownloadPlaylist samples its own clear
	// epochs once it HAS the body, which is necessarily after this
	// network-bound resolve, so a clear landing during the resolve is
	// already folded into those samples and cannot be detected by them.
	barrier := h.offlineCache.ClearBarrier()

	resolved, err := h.resolveOfflineCachePlaylist(ctx, args, rawInline, false)
	if err != nil {
		return errorResponse("resolve_failed", err.Error(), true), nil
	}
	playlist := resolved.playlist

	// Every member source, not just the playlist id: clearPlaylistCache
	// and clearPlaylistItemCache are both undone by proceeding here, and
	// the per-item epochs classifyPlaylistItems samples are taken after
	// the resolve too, so they cannot see a clear that landed during it.
	//
	// Rejecting the WHOLE command when any single member was cleared is
	// deliberately coarser than skipping that member. The alternative
	// invents partial-success semantics for a command whose contract is a
	// single queued/total answer, to save a client one retry that
	// succeeds immediately once the clear settles.
	sources := make([]string, 0, len(playlist.Items)+len(resolved.items))
	for _, item := range playlist.Items {
		sources = append(sources, item.Source)
	}
	listed := make(map[string]bool, len(sources))
	for _, source := range sources {
		listed[source] = true
	}
	for _, item := range resolved.items {
		if !listed[item.Source] {
			listed[item.Source] = true
			sources = append(sources, item.Source)
		}
	}
	downloadURL, _ := stringArg(args["playlistUrl"])
	key := offlinecache.PlaylistRecordKey(playlist.ID, downloadURL, playlist.Items)
	if h.offlineCache.ClearedSinceBarrier(key, barrier, sources...) {
		return errorResponse("busy",
			"a clear for this playlist or one of its items landed while it was being resolved, so nothing was queued", true), nil
	}

	// sourceURL, when the download was requested by playlistUrl rather
	// than an inline dp1_call, lets Service index this playlist so a
	// later displayPlaylist-by-URL for the same URL can still find and
	// replay it from cache if live DP-1 resolution fails (e.g. no
	// network) — see handler.go's displayPlaylist branch and
	// Service.CachedPlaylistForURL. "" (inline download) means no such
	// fallback is possible for this playlist, same as before this field
	// existed.
	sourceURL := downloadURL

	// The item ceiling bounds the QUEUE, which is in date order, never the
	// saved record (see resolveOfflineCachePlaylist's doc).
	queued, total, err := h.offlineCache.DownloadPlaylist(ctx, resolved.raw, sourceURL, dp1.MAX_PLAYLIST_ITEMS_LIMIT, resolved.editions, resolved.items)
	if err != nil {
		return offlineCacheErrorResponse(err), nil
	}
	return map[string]any{"ok": true, "status": "queued", "total": total, "queuedCount": queued}, nil
}

func (h *handler) handleClearPlaylistItemCache(ctx context.Context, args map[string]any) (interface{}, error) {
	source, ok := stringArg(args["source"])
	if !ok {
		return errorResponse("invalid_request", "source is required", false), nil
	}
	// Bounded here as well as at download admission: this path never goes
	// through DownloadItem, so the admission bound does not cover it, and
	// the ok response below echoes the source back. Non-retryable — a
	// resend of the same oversized value cannot succeed — and the
	// rejection deliberately reports only the length, never the value,
	// since echoing it is the thing being prevented.
	if err := offlinecache.CheckSourceKeyLength(source); err != nil {
		return errorResponse("invalid_request", err.Error(), false), nil
	}
	// An app may hold a device-local work by its raw URI. The device keys it
	// by its device-local source, and for onchfs that source carries a chain
	// label taken from the item's provenance (dp1/devicelocal.go), so each
	// form it can be stored under is tried and the first that exists is
	// cleared (PR #461 review F7). A web3 work has exactly one form, because
	// its URL carries its chain. Any other source is its own only variant.
	variants := dp1.DeviceLocalSourceVariants(source)
	if len(variants) == 0 {
		variants = []string{source}
	}
	var err error
	for _, variant := range variants {
		if err = h.offlineCache.ClearItem(variant); !errors.Is(err, offlinecache.ErrItemNotFound) {
			source = variant
			break
		}
	}
	if err != nil {
		return offlineCacheErrorResponse(err), nil
	}
	h.resyncKioskReplayScopeToCurrentDisplay(ctx)
	return map[string]any{"ok": true, "source": source}, nil
}

func (h *handler) handleClearPlaylistCache(ctx context.Context, args map[string]any) (interface{}, error) {
	playlistID, ok := stringArg(args["playlistId"])
	if !ok {
		return errorResponse("invalid_request", "playlistId is required", false), nil
	}
	// Same reflection shape as the source key next door, and bounded for
	// the same reason: this id is echoed in the ok body and embedded in
	// every error along ClearPlaylist -> LoadPlaylist -> safeID. An
	// oversized one fails ReadFile with ENAMETOOLONG rather than
	// IsNotExist, so without this the whole submitted string comes back
	// in the error message.
	if err := offlinecache.CheckSourceKeyLength(playlistID); err != nil {
		return errorResponse("invalid_request", err.Error(), false), nil
	}
	if err := h.offlineCache.ClearPlaylist(playlistID); err != nil {
		return offlineCacheErrorResponse(err), nil
	}
	h.resyncKioskReplayScopeToCurrentDisplay(ctx)
	return map[string]any{"ok": true, "playlistId": playlistID}, nil
}

// resyncKioskReplayScopeToCurrentDisplay re-syncs replay's live Fetch-
// interception scope with whatever the player actually reports itself as
// currently displaying (via a live FetchPlayerStatus call, not any
// locally-held state). It has two call sites, each reacting to a
// different way replay's scope can drift from reality:
//
//   - handleClearPlaylistItemCache/handleClearPlaylistCache, immediately
//     after a successful clear. Without this, ClearItem/ClearPlaylist only
//     touch the store (see their docs) — if the item just cleared is the
//     one currently displayed, replayer's in-memory resources map keeps
//     stale entries pointing at now-deleted blobs until the next
//     displayPlaylist command or playlist-refresher's periodic pass (up to
//     refresher.PLAYLIST_REFRESH_INTERVAL later), during which every
//     request for it is a miss instead of either serving correctly or
//     falling back to the network cleanly.
//   - Process's CMD_DISPLAY_PLAYLIST branch, when the display command
//     itself fails (CDP send error) or is rejected (player replies
//     ok:false). That branch calls SyncPlaylist for the NEW playlist
//     before asking CDP to display it (see that call site's own doc for
//     why), so a failure there leaves replay's scope pointed at a
//     playlist the player never actually switched to while the kiosk is
//     still genuinely showing the old one. Re-querying and re-syncing to
//     whatever the player reports right now is what reverts that
//     mistakenly-applied new scope back to the truth.
//
// Both are best-effort and fire-and-forget: a resync failure here must
// never turn an already-decided outcome (a successful clear, or an
// already-failed/rejected display command) into something reported
// differently to the caller, and a failure here just leaves scope stale
// until the next periodic playlist-refresher pass — the same bounded-
// staleness trade-off already accepted for the clear-time case. Mirrors
// the same FetchPlayerStatus->resolve->SyncPlaylist shape playlist-
// refresher's own processPlayingPlaylist independently implements for its
// own input (polled player status) — commandrouter and playlist-refresher
// intentionally do not depend on each other (see AGENTS.md's
// service-boundary guidance), so this is kept as its own small instance
// of that shape rather than reaching across the package boundary for it.
func (h *handler) resyncKioskReplayScopeToCurrentDisplay(ctx context.Context) {
	if h.kioskReplay == nil || h.statusPoller == nil {
		return
	}
	// Sample the authoritative-display generation BEFORE reading the
	// kiosk's current playlist below: that read (FetchPlayerStatus +
	// resolveDisplayedPlaylist) is network-bound and runs OUTSIDE the
	// playback lock, so a concurrent displayPlaylist can switch the kiosk
	// to a different playlist while it is in flight. After acquiring the
	// lock we re-check this generation and bail if it advanced, so this
	// corrective resync can never install a stale playlist's scope over a
	// newer authoritative one — see KioskReplay.PlaybackGeneration's doc.
	//
	// The sample itself is taken UNDER the playback lock, and that
	// matters as much as the ordering. A displayPlaylist whose sync+send
	// critical section is in flight right now did its store reads
	// (SyncPlaylist -> scopeFor/EnableForPlaylist) before this clear
	// deleted the records and blobs it references, and it publishes its
	// generation bump only inside that same section. Sampling without the
	// lock could read the pre-bump generation, then observe the bump at
	// the re-check below and defer to that scope — a scope built from
	// PRE-clear store reads, leaving replay pointed at just-deleted blobs
	// until the next refresher pass. Waiting for the lock serializes this
	// sample after every install whose reads could predate the clear
	// (every installer holds the lock across its store reads — see
	// LockPlayback's caller contract), so a generation advance observed
	// at the re-check can only come from an install whose store reads
	// happened after the clear; deferring to that one is correct.
	h.kioskReplay.LockPlayback()
	genBeforeResolve := h.kioskReplay.PlaybackGeneration()
	h.kioskReplay.UnlockPlayback()

	playerStatus, err := h.statusPoller.FetchPlayerStatus(ctx)
	if err != nil {
		h.logger.Warn("offline cache: failed to fetch player status to resync replay scope after clear", zap.Error(err))
		return
	}
	if playerStatus == nil || playerStatus.Command != string(commands.CMD_DISPLAY_PLAYLIST) {
		return
	}

	playlist, err := h.resolveDisplayedPlaylist(ctx, playerStatus)
	if err != nil {
		h.logger.Warn("offline cache: failed to resolve currently displayed playlist to resync replay scope after clear", zap.Error(err))
		return
	}
	if playlist == nil {
		return
	}

	// This resync never sends the player a playlist — it only re-points
	// interception at what is already on screen — so the scope comes from the
	// items the player reported, not from the resolve above. See
	// playlistForReplayScope.
	scoped := playlistForReplayScope(playerStatus, playlist)
	sources := make([]string, 0, len(scoped.Items))
	for _, item := range scoped.Items {
		sources = append(sources, item.Source)
	}
	// Serialize this scope resync against any concurrent displayPlaylist
	// sync+send (see KioskReplay.LockPlayback's doc). Acquired only around
	// the SyncPlaylist call, not the FetchPlayerStatus/resolve above,
	// which is network-bound and does not touch scope. This never nests
	// inside the displayPlaylist send-path lock: the display-failure
	// caller releases that lock (its deferred unlock runs first, LIFO)
	// before this deferred resync runs.
	h.kioskReplay.LockPlayback()
	defer h.kioskReplay.UnlockPlayback()
	// An authoritative displayPlaylist/refresher pass committed a new
	// scope between our pre-resolve sample and here: its scope is fresher
	// and matches what is actually on screen now, so applying our stale
	// snapshot would be the exact "install A's scope over B" regression
	// this guard exists to prevent (see KioskReplay.PlaybackGeneration).
	if h.kioskReplay.PlaybackGeneration() != genBeforeResolve {
		return
	}
	if _, syncErr := h.kioskReplay.SyncPlaylist(ctx, sources); syncErr != nil {
		h.logger.Warn("offline cache: failed to sync kiosk replay scope after clear", zap.Error(syncErr))
	}
}

// playlistForReplayScope returns the playlist whose items offline-replay
// scope must be derived from, for a pass that sends the player NOTHING.
//
// Interception is keyed on the URLs the kiosk actually fetches, so the scope
// has to describe what the PLAYER holds — not what the daemon would resolve
// the same status to now. Whenever player status carries a concrete item list
// (a static inline playlist: the filtered active set the player was sent),
// that list IS what it holds, and re-resolving it can only diverge from the
// screen: a seriesRegistry item display request while the catalog was unreachable keeps
// its representative, so a later pass whose expansion succeeds would scope
// replay to editions that were never displayed and never cached. SyncPlaylist
// then finds nothing cached and disables replay outright (see
// offlinecache.applyScope), while the cached representative is still on the
// wall (feralfile-bot #421 F7).
//
// A URL status carries no item list at all, and a dynamic one carries queries
// rather than resolved items, so there the resolved playlist is the only
// answer available — and it is also the one the player was given.
//
// Independent copy of playlist-refresher's own, for the same reason
// resolveDisplayedPlaylist is duplicated here rather than shared: the two
// packages deliberately do not depend on each other (see AGENTS.md's
// service-boundary guidance). Keep the two in sync.
func playlistForReplayScope(playerStatus *status.PlayerStatus, resolved *dp1.Playlist) *dp1.Playlist {
	if playerStatus != nil && playerStatus.Playlist != nil && !playerStatus.Playlist.HasDynamicContent() {
		return playerStatus.Playlist
	}
	return resolved
}

// resolveDisplayedPlaylist mirrors playlist-refresher's own
// playerStatus.PlaylistURL/Playlist resolution (see
// refresher.processPlayingPlaylist). A nil, nil return means the player
// status carried neither a URL nor an inline playlist (as opposed to an
// error resolving one it did carry), which the caller treats as "nothing
// to resync."
//
// The PlaylistURL branch falls back to loadCachedPlaylistForURL on live
// DP-1 failure, the same way Process's CMD_DISPLAY_PLAYLIST branch does
// (handler.go) — a device that is offline and already displaying a
// playlist via that same fallback would otherwise never resync replay
// scope after a clear, since resolving the currently-displayed playlist
// here would fail every time with no cache alternative.
func (h *handler) resolveDisplayedPlaylist(ctx context.Context, playerStatus *status.PlayerStatus) (*dp1.Playlist, error) {
	switch {
	case playerStatus.PlaylistURL != nil:
		url := *playerStatus.PlaylistURL
		playlist, err := h.dp1.ProcessPlaylistURL(ctx, url, false)
		if err != nil {
			cachedPlaylist, _, cacheErr := h.loadCachedPlaylistForURL(ctx, url)
			if cacheErr != nil {
				return nil, err
			}
			return cachedPlaylist, nil
		}
		return playlist, nil
	case playerStatus.Playlist != nil:
		if !playerStatus.Playlist.HasDynamicContent() {
			// Defensive, not load-bearing: every CMD_DISPLAY_PLAYLIST path
			// now expands a series before it reaches the player, so
			// playerStatus.Playlist should already carry editions — but
			// this is a no-op (hasSeriesItems short-circuits) whenever
			// that holds, and correct if it ever doesn't. Short-deadlined
			// for that reason — see dp1.DefensiveSeriesExpansionTimeout.
			expandCtx, cancel := context.WithTimeout(ctx, dp1.DefensiveSeriesExpansionTimeout)
			defer cancel()
			expanded := h.dp1.ExpandSeriesItems(expandCtx, *playerStatus.Playlist, 0)
			return &expanded, nil
		}
		return h.dp1.ProcessDynamicPlaylist(ctx, *playerStatus.Playlist, false)
	default:
		return nil, nil
	}
}

func (h *handler) handleGetOfflineCacheStatus(args map[string]any) (interface{}, error) {
	req, errResponse := parseStatusRequest(args)
	if errResponse != nil {
		return errResponse, nil
	}

	snapshot, err := h.offlineCache.Status(req)
	if err != nil {
		return offlineCacheErrorResponse(err), nil
	}

	// Built field by field rather than by marshaling the snapshot so the
	// optional parts stay absent instead of serializing as null: totals/
	// diskUsed/diskLimit are first-page-only (see StatusSnapshot's doc),
	// and a client on the last page must not see an empty nextCursor it
	// might follow.
	response := map[string]any{
		"ok":    true,
		"items": snapshot.Items,
	}
	if snapshot.Totals != nil {
		response["totals"] = snapshot.Totals
	}
	if snapshot.DiskUsedBytes != nil {
		response["diskUsed"] = *snapshot.DiskUsedBytes
	}
	// Absent means "no eviction ceiling", which is why it must not
	// degrade to 0 here any more than it does on the snapshot.
	if snapshot.DiskLimitBytes != nil {
		response["diskLimit"] = *snapshot.DiskLimitBytes
	}
	if snapshot.NextCursor != "" {
		response["nextCursor"] = snapshot.NextCursor
		response["truncated"] = snapshot.Truncated
	}
	return response, nil
}

// parseStatusRequest validates the getOfflineCacheStatus arguments,
// returning either the parsed request or a ready-to-send invalid_request
// body (never both).
//
// This one command is validated strictly, unlike the lenient arg helpers
// the older commands share, because every one of its inputs decides how
// much work the daemon does and how large the response gets: a
// misspelled sources (say a bare string instead of an array) used to
// fall through to "report on EVERY item", turning a client-side typo
// into a full-store scan on a device that also has a kiosk browser to
// keep alive. Failing closed with a non-retryable error is the cheaper
// outcome for both sides.
func parseStatusRequest(args map[string]any) (offlinecache.StatusRequest, map[string]any) {
	var req offlinecache.StatusRequest

	// The pre-source-keying filter key, rejected explicitly rather than
	// ignored. This command treats an absent filter as "report on every
	// known item", so silently dropping an unrecognized itemIds would
	// widen a stale client's two-item query into a whole-store scan —
	// precisely the "a client-side typo becomes a full-store scan on a
	// device that also has a kiosk browser to keep alive" hazard this
	// function's strict validation exists to prevent (see its doc). The
	// rename made itemIds exactly such a typo, so it needs a name-level
	// guard, not just a type-level one.
	//
	// Deliberately narrow: only this one known-legacy key is rejected,
	// never "any unrecognized key", so genuinely additive future fields
	// stay safe to introduce (docs/api-design.md's rule 1).
	if _, present := args["itemIds"]; present {
		return req, errorResponse("invalid_request",
			"itemIds is no longer supported; use sources (item source URLs) — see docs/controld-inbound-controller-messages.md", false)
	}

	if raw, present := args["sources"]; present && raw != nil {
		sources, ok := stringSliceArg(raw)
		if !ok {
			return req, errorResponse("invalid_request", "sources must be an array of non-empty strings", false)
		}
		if len(sources) > offlinecache.MaxStatusSources {
			return req, errorResponse("invalid_request",
				fmt.Sprintf("sources accepts at most %d sources per request", offlinecache.MaxStatusSources), false)
		}
		// Per-source bound on top of the count bound above: the count
		// alone leaves the aggregate unbounded, and an unknown source is
		// echoed straight back as a not_cached entry, so without this a
		// caller can reflect MaxStatusSources oversized values out of one
		// request. Reported by INDEX and length, never by value.
		for i, src := range sources {
			if err := offlinecache.CheckSourceKeyLength(src); err != nil {
				return req, errorResponse("invalid_request",
					fmt.Sprintf("sources[%d]: %s", i, err.Error()), false)
			}
		}
		req.Sources = sources
	}

	if raw, present := args["limit"]; present && raw != nil {
		limit, ok := intArg(raw)
		if !ok || limit < 0 {
			return req, errorResponse("invalid_request", "limit must be a non-negative integer", false)
		}
		// A limit above the cap is clamped rather than rejected: the
		// response still says what happened (nextCursor/truncated), and
		// a caller asking for "everything" should get the first page,
		// not an error.
		req.Limit = limit
	}

	if raw, present := args["cursor"]; present && raw != nil {
		cursor, ok := raw.(string)
		if !ok || cursor == "" {
			return req, errorResponse("invalid_request", "cursor must be a non-empty string", false)
		}
		req.Cursor = cursor
	}

	if raw, present := args["totalsOnly"]; present && raw != nil {
		totalsOnly, ok := raw.(bool)
		if !ok {
			return req, errorResponse("invalid_request", "totalsOnly must be a boolean", false)
		}
		req.TotalsOnly = totalsOnly
	}

	// totals describe the whole set; a cursor asks for part of it. Asking
	// for both is a client bug, and answering it either way (totals of
	// the whole set on a partial page, or a partial total) would hide
	// that bug behind a plausible-looking number.
	if req.TotalsOnly && req.Cursor != "" {
		return req, errorResponse("invalid_request", "totalsOnly cannot be combined with cursor", false)
	}

	return req, nil
}

// offlineDownload is one resolved download request: the two things the offline
// cache stores (the published playlist and the catalog's edition answers) and
// the expansion that says what to fetch.
type offlineDownload struct {
	// playlist is the published document, series unexpanded; raw is its bytes
	// and the record that gets saved. A dynamic playlist has no published item
	// list, so its record is the query's answer, still unexpanded.
	playlist *dp1.Playlist
	raw      json.RawMessage
	// editions is the catalog's answer per series item id.
	editions map[string]json.RawMessage
	// items is every edition and ordinary item resolved, in download priority
	// order.
	items []dp1playlist.PlaylistItem
}

// downloadQueue flattens an ordered plan into the download priority: first one
// work for every position (an item, or a series' representative), then the
// remaining editions, both in plan order. The queue is cut at a ceiling, and
// without this one large series would take the whole budget and leave a later
// day, or a second series of the same day, with nothing to play offline.
//
// Every edition is queued whatever the series playback mode, which only decides
// what is displayed (docs/api-design.md).
func downloadQueue(ordered dp1.CastPlan) []dp1playlist.PlaylistItem {
	queue := make([]dp1playlist.PlaylistItem, 0, len(ordered.Segments))
	var rest []dp1playlist.PlaylistItem
	for _, seg := range ordered.Segments {
		// Full leads each series with its representative.
		items := dp1.CastPlan{Segments: []dp1.CastSegment{seg}}.Full()
		if len(items) == 0 {
			continue
		}
		queue = append(queue, items[0])
		rest = append(rest, items[1:]...)
	}
	return append(queue, rest...)
}

// resolveOfflineCachePlaylist resolves a download request. Unlike a display it
// reaches past the due items: upcoming days (and, for a single-item download,
// past ones, so any listed source can be named) are expanded too, so the
// device can cross a cutover offline (feral-file/ffos-user#558).
//
// The queueing ceiling is applied by Service.DownloadPlaylist (maxQueued), not
// here: the saved record is what ClearPlaylist enumerates, so it stays whole.
func (h *handler) resolveOfflineCachePlaylist(ctx context.Context, args map[string]any, rawInline json.RawMessage, includePast bool) (*offlineDownload, error) {
	var playlist *dp1.Playlist
	var raw json.RawMessage
	switch {
	case args["playlistUrl"] != nil:
		url, ok := args["playlistUrl"].(string)
		if !ok || url == "" {
			return nil, fmt.Errorf("playlistUrl is not a string or empty")
		}
		fetched, fetchedRaw, err := h.dp1.FetchPlaylist(ctx, url)
		if err != nil {
			return nil, err
		}
		playlist, raw = fetched, fetchedRaw

	case args["dp1_call"] != nil:
		playlistMap, ok := args["dp1_call"].(map[string]interface{})
		if !ok {
			return nil, fmt.Errorf("playlist is not a map")
		}
		playlistBytes, err := h.inlinePlaylistBytes(rawInline, playlistMap)
		if err != nil {
			return nil, err
		}
		if err := dp1.CheckInlineCast(h.logger, "dp1_call", playlistBytes); err != nil {
			return nil, err
		}
		if err := h.json.Unmarshal(playlistBytes, &playlist); err != nil {
			return nil, fmt.Errorf("failed to unmarshal playlist: %w", err)
		}
		raw = playlistBytes

	default:
		return nil, fmt.Errorf("request must include playlistUrl or dp1_call")
	}

	// A dynamic item has no document bytes of its own to read a
	// seriesPlayback from.
	rawForModes := raw
	if playlist.HasDynamicContent() {
		hydrated, err := h.dp1.HydrateDynamicPlaylist(ctx, *playlist)
		if err != nil {
			return nil, err
		}
		encoded, err := h.json.Marshal(hydrated)
		if err != nil {
			return nil, fmt.Errorf("failed to encode resolved playlist: %w", err)
		}
		playlist, raw, rawForModes = hydrated, encoded, nil
	}

	plan, order := h.dp1.ResolveSeriesDownloadPlan(ctx, *playlist, rawForModes, includePast)
	resolved := &offlineDownload{playlist: playlist, raw: raw}
	ordered := dp1.CastPlan{Segments: make([]dp1.CastSegment, 0, len(order))}
	for _, i := range order {
		seg := plan.Segments[i]
		ordered.Segments = append(ordered.Segments, seg)
		if seg.Group != nil && len(seg.Group.Answer) > 0 {
			if resolved.editions == nil {
				resolved.editions = make(map[string]json.RawMessage)
			}
			resolved.editions[playlist.Items[i].ID] = seg.Group.Answer
		}
	}
	resolved.items = downloadQueue(ordered)
	return resolved, nil
}

// inlinePlaylistBytes returns the bytes an inline `dp1_call` is validated,
// decoded and verified on. Display and download must share it, or one refuses
// a document the other accepts.
//
// raw is the caller's own token, kept verbatim by the ingress decoders
// (Command.RawArgument), and it wins: a signer covered exactly those bytes,
// and a member named twice survives only there — decoding into a map keeps
// the last one, so the schema gate would never see the repeat.
//
// The re-marshal fallback is only for commands built in-process (OOM recovery,
// recast, the refresher, tests), which never had a wire form. It is lossy in a
// way a verifier feels: encoding/json HTML-escapes `&`/`<`/`>`, six bytes
// each, which can inflate the document past sigverify.MaxDocumentBytes and
// report an honest document as invalid. (Its float64 rounding of large
// integers is absorbed by JCS, see commands.Command.RawArguments.)
func (h *handler) inlinePlaylistBytes(raw json.RawMessage, playlist map[string]interface{}) ([]byte, error) {
	if len(raw) > 0 {
		return raw, nil
	}
	b, err := h.json.Marshal(playlist)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal playlist: %w", err)
	}
	return b, nil
}

// loadCachedPlaylistForURL is the displayPlaylist-by-URL offline fallback: the
// published playlist last saved for url, resolved by the SAME resolver a live
// display uses — due items selected, their series expanded from the edition
// cache when the catalog cannot be asked, the device's series-playback
// override applied, then the cast item cap (feral-file/ffos-user#558). The
// returned plan is what rememberSeriesCast needs.
//
// The returned playlist carries NO signature verdict (the reply and
// player_status omit signatureStatus: "not verified").
//
// A record saved by an earlier build holds an already-expanded list; it
// resolves as the ordinary items it now consists of, until downloaded again.
//
// Returns an error whenever there is nothing to fall back to, so the caller
// can report the original live resolution error instead.
func (h *handler) loadCachedPlaylistForURL(ctx context.Context, url string) (*dp1.Playlist, dp1.CastPlan, error) {
	if h.offlineCache == nil {
		return nil, dp1.CastPlan{}, fmt.Errorf("offline cache: disabled, no cached fallback for %s", url)
	}
	raw, err := h.offlineCache.CachedPlaylistForURL(url)
	if err != nil {
		return nil, dp1.CastPlan{}, fmt.Errorf("offline cache: no cached playlist for %s: %w", url, err)
	}
	if err := contentrating.ValidatePlaylistFragment(raw); err != nil {
		return nil, dp1.CastPlan{}, fmt.Errorf("playlistInvalid: offline cache content rating for %s: %w", url, err)
	}
	if err := dp1.CheckPlayable(h.logger, "offline cache", raw); err != nil {
		return nil, dp1.CastPlan{}, fmt.Errorf("offline cache: cached playlist for %s: %w", url, err)
	}
	var playlist *dp1.Playlist
	if err := h.json.Unmarshal(raw, &playlist); err != nil {
		return nil, dp1.CastPlan{}, fmt.Errorf("offline cache: parse cached playlist for %s: %w", url, err)
	}
	if h.verifySignatures {
		playlist.BindCachedOriginal(raw)
	}
	mode := h.currentSeriesPlaybackMode()
	plan := h.dp1.ResolveSeriesCastPlan(ctx, *playlist, raw, mode, dp1.CAST_PLAYLIST_ITEMS_LIMIT)
	playlist.Items = plan.Narrow(mode)
	return playlist, plan, nil
}

// findPlaylistItemBySource matches by exact (byte-for-byte) source string
// — the same no-normalization rule the cache key itself uses (see
// offlinecache.SourceKey). Duplicate sources in one playlist are the same
// cache entry, so returning the first match is correct.
func findPlaylistItemBySource(playlist *dp1.Playlist, source string) (dp1playlist.PlaylistItem, bool) {
	if playlist == nil {
		return dp1playlist.PlaylistItem{}, false
	}
	for _, item := range playlist.Items {
		if item.Source == source {
			return item, true
		}
	}
	// An onchfs item carries the chain label its provenance gave it, which a
	// caller holding the raw onchfs:// URI cannot know (PR #461 review F7);
	// a web3 item may be held by a URI that omitted its chain id.
	for _, item := range playlist.Items {
		if dp1.SameDeviceLocalWork(item.Source, source) {
			return item, true
		}
	}
	return dp1playlist.PlaylistItem{}, false
}

func stringArg(v any) (string, bool) {
	s, ok := v.(string)
	if !ok || s == "" {
		return "", false
	}
	return s, true
}

// stringSliceArg reports ok=false for anything that is not a JSON array
// of non-empty strings, rather than silently yielding the entries it
// could make sense of — see parseStatusRequest's doc for why this one
// argument is worth failing closed on.
func stringSliceArg(v any) ([]string, bool) {
	raw, ok := v.([]interface{})
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		s, ok := item.(string)
		if !ok || s == "" {
			return nil, false
		}
		out = append(out, s)
	}
	return out, true
}

// maxIntArgValue is an overflow guard, not a policy limit: the callers'
// own bounds (MaxStatusItems, MaxStatusSources) are far below it, and
// anything above it could not be converted to int meaningfully anyway.
const maxIntArgValue = 1 << 20

// intArg accepts the shapes an integer field can arrive in: float64
// (what encoding/json produces for every JSON number by default) and the
// native ints a Go caller passes directly. A non-integral or
// out-of-range number is rejected rather than truncated.
func intArg(v any) (int, bool) {
	switch n := v.(type) {
	case float64:
		if n != math.Trunc(n) || n < -maxIntArgValue || n > maxIntArgValue {
			return 0, false
		}
		return int(n), true
	case int:
		return n, true
	case int64:
		if n < -maxIntArgValue || n > maxIntArgValue {
			return 0, false
		}
		return int(n), true
	default:
		return 0, false
	}
}

func disabledResponse(message string) map[string]any {
	return errorResponse("disabled", message, false)
}

func errorResponse(code, message string, retryable bool) map[string]any {
	return map[string]any{
		"ok": false,
		"error": map[string]any{
			"code":      code,
			"message":   message,
			"retryable": retryable,
		},
	}
}

// offlineCacheErrorResponse classifies a Service error into an RPC error
// body. ErrUnsupportedMediaClass is the one case a mobile-app client should
// treat as non-retryable (live/HLS streaming sources cannot be cached offline);
// everything else (disk/store/network) is surfaced as retryable.
func offlineCacheErrorResponse(err error) map[string]any {
	if errors.Is(err, offlinecache.ErrServiceNotStarted) {
		// Same "disabled" shape h.offlineCache == nil already returns
		// above: a client cannot resolve this by retrying the command,
		// only by the daemon restarting (or the underlying startup
		// failure — e.g. an unreadable store root — being fixed).
		return disabledResponse(err.Error())
	}
	if errors.Is(err, offlinecache.ErrUnsupportedMediaClass) {
		return errorResponse("unsupported_media", err.Error(), false)
	}
	// Both are PERMANENT properties of the request, not of the daemon:
	// resending the same oversized URL, or the same source pointing at a
	// reserved address, can never succeed. Falling through to the
	// retryable offline_cache_error default below would have a
	// conforming controller retry forever — and would contradict both
	// the wire doc's definition of offline_cache_error (a store, disk or
	// network failure) and the non-retryable invalid_request the clear
	// and status handlers already return for the identical condition.
	if errors.Is(err, offlinecache.ErrSourceTooLong) {
		return errorResponse("invalid_request", err.Error(), false)
	}
	if errors.Is(err, offlinecache.ErrUnsafeSource) {
		return errorResponse("invalid_request", err.Error(), false)
	}
	if errors.Is(err, offlinecache.ErrItemNotFound) || errors.Is(err, offlinecache.ErrPlaylistNotFound) {
		return errorResponse("not_found", err.Error(), false)
	}
	if errors.Is(err, offlinecache.ErrItemBusy) {
		// Retryable: the clear will succeed once the in-flight capture
		// finishes (a few seconds to captureWindowMs at most) — see
		// ErrItemBusy's doc.
		return errorResponse("busy", err.Error(), true)
	}
	if errors.Is(err, offlinecache.ErrClearedDuringDownload) {
		// Retryable, and the same "busy" shape as the two below: a
		// clear landed mid-request, so nothing was queued, but
		// re-issuing the download once that clear has settled queues
		// normally. Reported as an error rather than the flat
		// status:"queued" this branch used to fall through to — see
		// ErrClearedDuringDownload's doc for why claiming success here
		// stranded the client's progress UI on an item no worker would
		// ever pick up.
		return errorResponse("busy", err.Error(), true)
	}
	if errors.Is(err, offlinecache.ErrQueueFull) {
		// Retryable: the backlog drains as the single capture worker
		// works through it — see ErrQueueFull's doc. Same "busy" shape
		// as ErrItemBusy above (a condition that resolves on its own
		// given time, not one the caller can fix by changing the
		// request), just a different underlying cause.
		return errorResponse("busy", err.Error(), true)
	}
	return errorResponse("offline_cache_error", err.Error(), true)
}
