package commandrouter

import (
	"errors"

	"go.uber.org/zap"

	"github.com/feral-file/ffos-user/components/feral-controld/autoupdate"
	"github.com/feral-file/ffos-user/components/feral-controld/commands"
)

// SetAutoUpdate attaches the device-level automatic-updates store to h
// (feral-file#3657). Follows SetSeriesPlayback's pattern so Handler's own
// interface and mocks stay unchanged.
func SetAutoUpdate(h Handler, store *autoupdate.Store, logger *zap.Logger) {
	setter, ok := h.(interface{ setAutoUpdate(*autoupdate.Store) })
	if !ok {
		if logger != nil {
			logger.Warn("Command handler does not support automatic-update setting")
		}
		return
	}
	setter.setAutoUpdate(store)
}

func (h *handler) setAutoUpdate(store *autoupdate.Store) { h.autoUpdate = store }

// AutoUpdateSource exposes h's device-level automatic-updates getter for
// status.Poller so passive player_status carries deviceSettings.autoUpdate.
func AutoUpdateSource(h Handler) (func() *bool, bool) {
	target, ok := h.(*handler)
	if !ok {
		return nil, false
	}
	return target.currentAutoUpdate, true
}

func (h *handler) currentAutoUpdate() *bool {
	if h.autoUpdate == nil {
		return nil
	}
	v := h.autoUpdate.Snapshot()
	return &v
}

func autoUpdateFailure(code string) map[string]interface{} {
	return map[string]interface{}{
		"ok":    false,
		"error": code,
	}
}

func parseAutoUpdateRequest(args map[string]interface{}) (bool, bool) {
	if len(args) != 1 {
		return false, false
	}
	raw, exists := args["autoUpdate"]
	if !exists {
		return false, false
	}
	enabled, ok := raw.(bool)
	return enabled, ok
}

func (h *handler) handleAutoUpdate(command commands.Command) (interface{}, error) {
	if h.autoUpdate == nil {
		return autoUpdateFailure("autoUpdateUnavailable"), nil
	}
	if command.Type == commands.CMD_SET_AUTO_UPDATE {
		enabled, ok := parseAutoUpdateRequest(command.Arguments)
		if !ok {
			return autoUpdateFailure("invalidRequest"), nil
		}
		h.autoUpdate.Lock()
		err := h.autoUpdate.SetLocked(enabled)
		if errors.Is(err, autoupdate.ErrDurabilityUncertain) {
			if confirmErr := h.autoUpdate.ConfirmDurableLocked(); confirmErr != nil {
				h.autoUpdate.Unlock()
				h.logger.Error("auto-update setting written but its directory entry could not be made durable; reporting unavailable",
					zap.Error(err), zap.NamedError("confirm", confirmErr))
				return autoUpdateFailure("autoUpdateUnavailable"), nil
			}
			err = nil
		}
		h.autoUpdate.Unlock()
		if err != nil {
			h.logger.Error("failed to persist auto-update setting", zap.Error(err))
			return autoUpdateFailure("autoUpdateUnavailable"), nil
		}
		return map[string]interface{}{"ok": true, "autoUpdate": enabled}, nil
	}

	if len(command.Arguments) != 0 {
		return autoUpdateFailure("invalidRequest"), nil
	}
	h.autoUpdate.Lock()
	defer h.autoUpdate.Unlock()
	if !h.autoUpdate.DurableLocked() {
		return autoUpdateFailure("autoUpdateUnavailable"), nil
	}
	return map[string]interface{}{"ok": true, "autoUpdate": h.autoUpdate.CurrentLocked()}, nil
}
