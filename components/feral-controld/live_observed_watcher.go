package main

import (
	"context"
	"time"

	"go.uber.org/zap"

	"github.com/feral-file/ffos-user/components/feral-controld/offlinecache"
	"github.com/feral-file/ffos-user/components/feral-controld/playerlink"
)

// watchLiveObservedSoftware observes feral-display snapshots and forwards each
// online web artwork's settled resource list to offlinecache once per
// occurrence (feral-file#3635).
func watchLiveObservedSoftware(
	ctx context.Context,
	player *playerlink.Client,
	observe func(string, string, []offlinecache.ObservedResource) bool,
	logger *zap.Logger,
) {
	if player == nil || observe == nil {
		return
	}
	delay := time.Second
	var lastOccurrence string
	for ctx.Err() == nil {
		started := time.Now()
		err := player.Watch(ctx, func(delivery playerlink.SnapshotDelivery) {
			lo := delivery.Snapshot.LiveObserved
			if lo == nil || lo.Occurrence == "" || lo.Occurrence == lastOccurrence || lo.Source == "" {
				return
			}
			// Explicit Keep downloads drive feral-display under the offline_cache
			// overlay and consume their own liveObserved directly.
			if delivery.Snapshot.Overlay != nil && delivery.Snapshot.Overlay.Owner == "offline_cache" {
				lastOccurrence = lo.Occurrence
				return
			}
			// Never promote an incomplete live observation (pending request at
			// hard deadline, failed dependency, or payload cap overflow) into a
			// complete offline fallback.
			if lo.Incomplete || len(lo.Resources) == 0 {
				lastOccurrence = lo.Occurrence
				return
			}
			resources := make([]offlinecache.ObservedResource, len(lo.Resources))
			for i, r := range lo.Resources {
				resources[i] = offlinecache.ObservedResource{
					URL:        r.URL,
					Method:     r.Method,
					Status:     r.Status,
					RedirectTo: r.RedirectTo,
					MimeType:   r.MimeType,
					Headers:    r.Headers,
				}
			}
			if observe(lo.Source, lo.Entry, resources) {
				lastOccurrence = lo.Occurrence
			}
		})
		if ctx.Err() != nil {
			return
		}
		if logger != nil {
			logger.Info("Live-observed software watcher disconnected", zap.Error(err))
		}
		if time.Since(started) >= time.Minute {
			delay = time.Second
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		delay = min(delay*2, 30*time.Second)
	}
}
