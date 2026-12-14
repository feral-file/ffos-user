package main

import (
	"context"
	"sync"
	"time"

	"go.uber.org/zap"
)

const (
	// The CPU line is the long-standing one. The SoC firmware regulates Tctl
	// to its own limit, 90 C (read from its limit table on a bench unit,
	// BIOS BPRM05V12, and seen holding Tctl within 0.1 C of a lowered limit
	// under full load), so on a unit whose firmware works this never fires:
	// it is the fallback for firmware that does not hold its own limit.
	cpuHoldTemperature = 93.0
	cpuReleaseMargin   = 5.0

	// The memory module has no limiter of its own and the board's fan does
	// not follow it, so this hold is its only protection. Its limit is not a
	// constant here: it is the critical temperature the module's own sensor
	// reports. Release is 10 C below, not 5: the module cools about 1 C
	// every 5 s once playback stops, and a narrow band would put the artwork
	// back after a few seconds only to remove it again.
	dimmReleaseMargin = 10.0

	// A part must stay at its limit this long before the hold starts, so a
	// single odd sample cannot blank the screen.
	thermalHoldAfter = 10 * time.Second
)

// TempMetrics is sys-monitord's reading of one part, with the limit the
// part's own sensor reports (0 when it reports none).
type TempMetrics struct {
	CurrentTemperature  float64 `json:"current_temperature"`
	CriticalTemperature float64 `json:"critical_temperature"`
}

// partGuard is the hot/cool state of one part. It asks for a hold once the
// part has stayed at its limit for thermalHoldAfter, and keeps asking until
// the part is below limit minus releaseMargin.
type partGuard struct {
	name          string
	releaseMargin float64
	hotSince      time.Time
	holding       bool
}

// update takes one reading. ok false means there is no usable reading or no
// known limit, which counts as cool: the guard fails open. Holding on a part
// that cannot be read would blank the screen for as long as the sensor stays
// away, and the SoC firmware and the module's own margins still stand behind
// it. The cost is that a read failure during a hold ends the hold early; if
// the part is still hot, the hold returns thermalHoldAfter after the reading
// does.
func (g *partGuard) update(now time.Time, current, limit float64, ok bool, logger *zap.Logger) {
	switch {
	case !ok || current < limit-g.releaseMargin:
		if g.holding {
			logger.Info("Thermal: part cooled, hold no longer needed",
				zap.String("part", g.name), zap.Float64("temperature", current), zap.Bool("reading", ok))
		}
		g.holding = false
		g.hotSince = time.Time{}
	case current < limit:
		// Between release and limit: an active hold stays, but a part that
		// was only being timed starts over. The limit must be held without
		// a break for the hold to begin.
		if !g.holding {
			g.hotSince = time.Time{}
		}
	case g.holding:
	case g.hotSince.IsZero():
		g.hotSince = now
		logger.Warn("Thermal: part reached its limit, timing",
			zap.String("part", g.name), zap.Float64("temperature", current), zap.Float64("limit", limit))
	case now.Sub(g.hotSince) >= thermalHoldAfter:
		g.holding = true
		logger.Error("Thermal: part stayed at its limit, holding playback",
			zap.String("part", g.name), zap.Float64("temperature", current), zap.Float64("limit", limit))
	}
}

// ThermalHandler turns part temperatures into the player's thermal hold.
// The hold releases the artwork (the screen shows "Cooling down") and keeps
// the playlist, so playback resumes by itself. It is on while any part asks
// for it.
type ThermalHandler struct {
	mu      sync.Mutex
	logger  *zap.Logger
	protect func(context.Context, bool) error
	now     func() time.Time
	cpu     partGuard
	dimm    partGuard
	// clearPending is true until the player has confirmed that the hold is
	// off. It starts true because a watchdog that restarts during a hold
	// finds a player still holding, and nobody else would release it.
	clearPending bool
}

func NewThermalHandler(logger *zap.Logger, protect func(context.Context, bool) error) *ThermalHandler {
	return &ThermalHandler{
		logger:       logger,
		protect:      protect,
		now:          time.Now,
		cpu:          partGuard{name: "cpu", releaseMargin: cpuReleaseMargin},
		dimm:         partGuard{name: "dimm", releaseMargin: dimmReleaseMargin},
		clearPending: true,
	}
}

// check takes one sysmetrics sample. dimm is nil when sys-monitord has no
// reading of the module (or is an older build that does not send one).
func (h *ThermalHandler) check(ctx context.Context, cpuTemperature float64, dimm *TempMetrics) {
	h.mu.Lock()
	defer h.mu.Unlock()

	now := h.now()
	h.cpu.update(now, cpuTemperature, cpuHoldTemperature, true, h.logger)
	if dimm != nil && dimm.CriticalTemperature > 0 {
		h.dimm.update(now, dimm.CurrentTemperature, dimm.CriticalTemperature, true, h.logger)
	} else {
		h.dimm.update(now, 0, 0, false, h.logger)
	}

	if h.cpu.holding || h.dimm.holding {
		// Sent on every sample while hot, not only on the edge: a player
		// that restarts during the hold starts without it.
		h.clearPending = true
		if err := h.protect(ctx, true); err != nil {
			h.logger.Error("Thermal: could not apply hold", zap.Error(err))
		}
		return
	}
	if !h.clearPending {
		return
	}
	// Retried on every sample until the player confirms. Debug, because a
	// player that is not running yet has nothing to release and will start
	// without the hold.
	if err := h.protect(ctx, false); err != nil {
		h.logger.Debug("Thermal: could not clear hold yet", zap.Error(err))
		return
	}
	h.clearPending = false
}
