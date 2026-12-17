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
// held here rather than sent to the player, so the previous work stays on the
// screen until the new one can be shown. Nothing is drawn over it.
//
// Why: the player cannot serve a device-local source that has no record yet.
// It navigates to the `.invalid` host, fails, spends its three retries in a few
// seconds and stays failed; a large ipfs or ar work takes minutes to read, so
// every first display of one failed. The player has no "not ready yet" answer
// for a source, so readiness is decided before it is told about the work.
//
// A player with artworkStream.v1 is sent an ipfs video or GIF once its start
// is on disk, and reads the rest as it arrives (offlinecache.ServeStreams).
//
// What must stay true: a held request never replaces something newer. It is
// dropped by a newer display or disconnect request (displaySeq) and by the
// player being stopped. The player's generation is NOT that signal: it also
// moves when the previous playlist advances to its next work, which happens
// many times during a long read. Background re-sends of the previous playlist
// (refresher, scheduler) reach the player without passing through Process, so
// they neither drop the held request nor need to.
const deferredPollInterval = 2 * time.Second

// deferredReplayKey marks the re-entry of a held request with the displaySeq it
// was held under, so it is sent on whatever the read's outcome was instead of
// being held again.
type deferredReplayKey struct{}

// supersedeDeferred drops any held display request.
func (h *handler) supersedeDeferred() { h.displaySeq.Add(1) }

// deferDisplay holds the display request when its opening work is still being
// read, and reports whether the caller must stop here. original is the request
// as received.
func (h *handler) deferDisplay(ctx context.Context, original commands.Command, opening dp1playlist.PlaylistItem) bool {
	if seq, replay := ctx.Value(deferredReplayKey{}).(uint64); replay {
		// A newer request arrived while this one was being prepared again.
		return h.displaySeq.Load() != seq
	}
	if h.nativeControls == nil || h.onchfs == nil {
		return false
	}
	before, err := h.nativeControls.Snapshot(ctx)
	if err != nil {
		return false
	}
	// A player that can read a work while it is read is sent it as soon as
	// it can start; any other one only when the whole work is on disk.
	wait, pending := h.onchfs.Pending(opening.Source, before.ArtworkStreamV1)
	if !pending {
		return false
	}
	seq := h.displaySeq.Load()
	// The request outlives its caller; its values (the controller) still apply.
	replayCtx := context.WithValue(context.WithoutCancel(ctx), deferredReplayKey{}, seq)
	go h.finishDeferred(replayCtx, original, wait, seq, before.Stopped)
	return true
}

func (h *handler) finishDeferred(ctx context.Context, command commands.Command, wait func() error, seq uint64, wasStopped bool) {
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
		if h.displaySeq.Load() != seq {
			return
		}
		// Polled, not only read at the end: a stop followed by another start
		// during the read must still drop the request.
		if now, err := h.nativeControls.Snapshot(ctx); err == nil {
			if now.Stopped && !wasStopped {
				return
			}
			wasStopped = now.Stopped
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
