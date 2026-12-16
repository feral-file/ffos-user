package commandrouter

import (
	"context"
	"maps"
	"time"

	dp1playlist "github.com/display-protocol/dp1-go/playlist"
	"go.uber.org/zap"

	"github.com/feral-file/ffos-user/components/feral-controld/commands"
)

// A display request whose opening work is still being read onto the disk is
// held here rather than sent to the player.
//
// Why: the player cannot serve a device-local source that has no record yet.
// It navigates to the `.invalid` host, fails, spends its three retries in a few
// seconds and stays failed; a large ipfs or ar work takes minutes to read, so
// every first display of one failed and the second "worked" only because the
// read had finished by then. The player has no "not ready yet" answer for a
// source, so readiness is decided before it is told about the work.
//
// Present-when-ready rather than streaming while verifying: the store publishes
// only complete, verified records, and both renderers read files from it, not a
// growing stream. Streaming would need the player to read partial files and a
// block-ordered writer; it is the way to shorten the wait, not done here.
//
// What must stay true: a held request never replaces something newer. It is
// dropped when another display request arrives (displaySeq) or the player's
// generation moves (stop, a cast from elsewhere, a scheduled playlist).
const (
	deferredOverlayOwner = "offline_cache"
	deferredPollInterval = 2 * time.Second
)

// deferredReplayKey marks the re-entry of a held request, so it is sent on
// whatever the read's outcome was instead of being held again.
type deferredReplayKey struct{}

// supersedeDeferred drops any held display request and clears its overlay.
func (h *handler) supersedeDeferred(ctx context.Context) {
	h.deferredMu.Lock()
	defer h.deferredMu.Unlock()
	h.displaySeq++
	if h.deferredHeld {
		h.deferredHeld = false
		h.setDownloadingOverlay(ctx, "hidden", "")
	}
}

// deferDisplay holds the display request when its opening work is still being
// read, and reports whether it did. original is the request as received.
func (h *handler) deferDisplay(ctx context.Context, original commands.Command, opening dp1playlist.PlaylistItem) bool {
	if h.nativeControls == nil || h.onchfs == nil || ctx.Value(deferredReplayKey{}) != nil {
		return false
	}
	wait, pending := h.onchfs.Pending(opening.Source)
	if !pending {
		return false
	}
	before, err := h.nativeControls.Snapshot(ctx)
	if err != nil {
		return false
	}
	h.deferredMu.Lock()
	seq := h.displaySeq
	h.deferredHeld = true
	h.setDownloadingOverlay(ctx, "downloading", opening.Title)
	h.deferredMu.Unlock()

	// The request outlives its caller; its values (the controller) still apply.
	replayCtx := context.WithValue(context.WithoutCancel(ctx), deferredReplayKey{}, true)
	go h.finishDeferred(replayCtx, original, wait, seq, before.Generation)
	return true
}

func (h *handler) finishDeferred(ctx context.Context, command commands.Command, wait func() error, seq, generation uint64) {
	done := make(chan error, 1)
	go func() { done <- wait() }()
	ticker := time.NewTicker(deferredPollInterval)
	defer ticker.Stop()

	var readErr error
	for finished := false; !finished; {
		select {
		case readErr = <-done:
			finished = true
		case <-ticker.C:
		}
		h.deferredMu.Lock()
		if h.displaySeq != seq {
			h.deferredMu.Unlock()
			return
		}
		now, err := h.nativeControls.Snapshot(ctx)
		moved := err == nil && now.Generation != generation
		if moved || finished {
			h.deferredHeld = false
			h.setDownloadingOverlay(ctx, "hidden", "")
		}
		h.deferredMu.Unlock()
		if moved {
			return
		}
	}
	if readErr != nil {
		h.logger.Warn("displayPlaylist: the opening work could not be read; not sent to the player", zap.Error(readErr))
		if err := h.nativeControls.Call(ctx, "display.rejected", map[string]any{}, nil, nil); err != nil {
			h.logger.Warn("Player could not show the display rejection", zap.Error(err))
		}
		return
	}
	command.Arguments = maps.Clone(command.Arguments)
	if _, err := h.Process(ctx, command); err != nil {
		h.logger.Warn("displayPlaylist: the held request failed once its work was ready", zap.Error(err))
	}
}

func (h *handler) setDownloadingOverlay(ctx context.Context, state, title string) {
	params := map[string]any{"owner": deferredOverlayOwner, "state": state}
	if title != "" {
		params["fields"] = map[string]any{"reason": truncateTitle(title)}
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	if err := h.nativeControls.Call(ctx, "overlay.set", params, nil, nil); err != nil {
		h.logger.Warn("Player could not change the downloading overlay", zap.String("state", state), zap.Error(err))
	}
}

// truncateTitle keeps a title inside the player's overlay text limit.
func truncateTitle(title string) string {
	if r := []rune(title); len(r) > 200 {
		return string(r[:200])
	}
	return title
}

// ClearDownloadingOverlay removes an overlay a previous process left behind:
// the player keeps it across a controld restart and nothing else would.
func ClearDownloadingOverlay(ctx context.Context, player NativeControlPlayer) error {
	return player.Call(ctx, "overlay.set", map[string]any{"owner": deferredOverlayOwner, "state": "hidden"}, nil, nil)
}
