package main

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	dp1playlist "github.com/display-protocol/dp1-go/playlist"
	"go.uber.org/zap"

	"github.com/feral-file/ffos-user/components/feral-controld/offlinecache"
	"github.com/feral-file/ffos-user/components/feral-controld/playerlink"
)

const liveCaptureItemTimeout = 30 * time.Second

// livePlayerCapturer implements offlinecache.LiveSoftwareObserver by loading
// each uncached HTML/JS work directly in feral-display via offlineCapture.set
// (ephemeral in-memory slot under the "Downloading for offline display"
// overlay) and waiting for feral-display's liveObserved snapshot (feral-file#3658).
type livePlayerCapturer struct {
	player  *playerlink.Client
	timeout time.Duration
	logger  *zap.Logger

	mu             sync.Mutex
	lastOccurrence string
}

func newLivePlayerCapturer(player *playerlink.Client, logger *zap.Logger) *livePlayerCapturer {
	if logger == nil {
		logger = zap.NewNop()
	}
	return &livePlayerCapturer{
		player:  player,
		timeout: liveCaptureItemTimeout,
		logger:  logger,
	}
}

type offlineCaptureResult struct {
	Outcome    string `json:"outcome"`
	Occurrence string `json:"occurrence"`
	Generation uint64 `json:"generation"`
	Revision   uint64 `json:"revision"`
}

func (l *livePlayerCapturer) ObserveSoftwareItem(
	ctx context.Context,
	item dp1playlist.PlaylistItem,
	current, total int,
) (string, []offlinecache.ObservedResource, error) {
	if l == nil || l.player == nil {
		return "", nil, fmt.Errorf("offline cache: live player unavailable")
	}
	if current < 1 {
		current = 1
	}
	if total < current {
		total = current
	}
	itemCtx, cancel := context.WithTimeout(ctx, l.timeout)
	defer cancel()

	itemPayload := map[string]any{"source": item.Source}
	if item.ID != "" {
		itemPayload["id"] = item.ID
	}
	if item.Title != "" {
		itemPayload["title"] = item.Title
	}
	if item.Display != nil {
		itemPayload["display"] = item.Display
	}

	params := map[string]any{
		"item":    itemPayload,
		"current": current,
		"total":   total,
	}
	l.mu.Lock()
	prevOcc := l.lastOccurrence
	if current == 1 {
		l.lastOccurrence = ""
		prevOcc = ""
	}
	l.mu.Unlock()
	if current > 1 && prevOcc != "" {
		params["afterOccurrence"] = prevOcc
	}

	var startRes offlineCaptureResult
	if err := l.player.Call(itemCtx, "offlineCapture.set", params, &startRes, nil); err != nil {
		var remoteErr *playerlink.RemoteError
		if errors.As(err, &remoteErr) && remoteErr.Code == "capture_preempted" {
			l.mu.Lock()
			l.lastOccurrence = ""
			l.mu.Unlock()
			return "", nil, offlinecache.ErrLiveCapturePreempted
		}
		return "", nil, fmt.Errorf("offline cache: start live player capture: %w", err)
	}
	if startRes.Occurrence == "" {
		return "", nil, fmt.Errorf("offline cache: live player capture returned empty occurrence")
	}
	l.mu.Lock()
	l.lastOccurrence = startRes.Occurrence
	l.mu.Unlock()

	watchCtx, watchCancel := context.WithCancel(itemCtx)
	defer watchCancel()

	var (
		mu        sync.Mutex
		done      bool
		entry     string
		resources []offlinecache.ObservedResource
		capErr    error
	)
	finish := func(e string, res []offlinecache.ObservedResource, err error) {
		mu.Lock()
		if done {
			mu.Unlock()
			return
		}
		done = true
		entry, resources, capErr = e, res, err
		mu.Unlock()
		watchCancel()
	}

	watchErr := l.player.Watch(watchCtx, func(delivery playerlink.SnapshotDelivery) {
		snap := delivery.Snapshot
		if snap.LiveObserved != nil && snap.LiveObserved.Occurrence == startRes.Occurrence {
			lo := snap.LiveObserved
			if lo.Incomplete || len(lo.Resources) == 0 {
				finish("", nil, fmt.Errorf("offline cache: live player capture incomplete for %s", item.Source))
				return
			}
			out := make([]offlinecache.ObservedResource, len(lo.Resources))
			for i, r := range lo.Resources {
				out[i] = offlinecache.ObservedResource{
					URL:        r.URL,
					Method:     r.Method,
					Status:     r.Status,
					RedirectTo: r.RedirectTo,
					MimeType:   r.MimeType,
					Headers:    r.Headers,
				}
			}
			finish(lo.Entry, out, nil)
			return
		}
		if snap.Protection != nil && snap.Protection.Thermal {
			finish("", nil, fmt.Errorf("offline cache: thermal hold interrupted capture"))
			return
		}
		if snap.ConnectivityKnown && !snap.Online {
			finish("", nil, fmt.Errorf("offline cache: device went offline during capture"))
			return
		}
		if snap.Selected == nil || snap.Selected.ID != startRes.Occurrence {
			finish("", nil, offlinecache.ErrLiveCapturePreempted)
			return
		}
		if snap.Selected.Stage == "failed" {
			finish("", nil, fmt.Errorf("offline cache: live player capture failed: %s", snap.Selected.Error))
			return
		}
	})

	mu.Lock()
	defer mu.Unlock()
	if done {
		if errors.Is(capErr, offlinecache.ErrLiveCapturePreempted) {
			l.mu.Lock()
			l.lastOccurrence = ""
			l.mu.Unlock()
		}
		return entry, resources, capErr
	}
	if ctx.Err() != nil {
		return "", nil, ctx.Err()
	}
	if itemCtx.Err() != nil {
		return "", nil, fmt.Errorf("offline cache: live player capture timed out for %s", item.Source)
	}
	if watchErr != nil {
		return "", nil, fmt.Errorf("offline cache: watch live player capture: %w", watchErr)
	}
	return "", nil, fmt.Errorf("offline cache: live player capture ended unexpectedly for %s", item.Source)
}

func (l *livePlayerCapturer) FinishBatch(ctx context.Context) {
	if l == nil || l.player == nil {
		return
	}
	l.mu.Lock()
	l.lastOccurrence = ""
	l.mu.Unlock()
	if err := l.player.Call(ctx, "offlineCapture.set", map[string]any{"stop": true}, nil, nil); err != nil {
		l.logger.Debug("offline cache: stop live player capture returned error", zap.Error(err))
	}
}
