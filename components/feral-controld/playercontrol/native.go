package playercontrol

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/display-protocol/dp1-go/displayat"
	"go.uber.org/zap"

	"github.com/feral-file/ffos-user/components/feral-controld/sleepschedule"

	"github.com/feral-file/ffos-user/components/feral-controld/commands"
	"github.com/feral-file/ffos-user/components/feral-controld/playerlink"
)

// Sender is the internal external-command adapter used after controld admission.
// Its wire-facing implementation emits only typed native protocol operations.
type Sender interface {
	Send(context.Context, commands.Command) (interface{}, error)
	Ready(context.Context) bool
}

type Player interface {
	Snapshot(context.Context) (playerlink.Snapshot, error)
	Call(context.Context, string, any, any, *playerlink.Preconditions) error
}

type Native struct {
	GatewayOverride func(string, string) (string, bool)
	// LocalSource names the source a work is loaded from when the device
	// reads it itself by content address; the item's own source stays as
	// the app, downloads and status know it.
	LocalSource func(string) (string, bool)
	Player      Player
	Logger      *zap.Logger
	Default     func(context.Context, bool) (interface{}, error)
}

type fenceKey struct{}

func WithFence(ctx context.Context, fence *playerlink.Preconditions) context.Context {
	return context.WithValue(ctx, fenceKey{}, fence)
}
func (h *Native) Fence(ctx context.Context) (*playerlink.Preconditions, error) {
	s, err := h.Player.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	if err = s.Validate(); err != nil {
		return nil, err
	}
	return s.Preconditions(), nil
}
func (h *Native) OwnsSchedule() bool { return true }

func (h *Native) Ready(ctx context.Context) bool {
	if h.Player == nil {
		return false
	}
	state, err := h.Player.Snapshot(ctx)
	return err == nil && state.Validate() == nil
}
func controlFailure(code, message string) (interface{}, error) {
	return map[string]any{"message": map[string]any{"ok": false, "code": code, "error": message}}, nil
}

// displayRefusal shapes the host's answer to a display request for
// controllers, which tell "the device said no" from "the device could not be
// reached" by the error key alone (the web player's contract, still what
// phones in the field parse):
//
//   - no error key: the device refused this playlist; nothing to retry.
//   - error "contentBlocked": every work is excluded by the content policy.
//   - any other error text: treated as a transport failure, offered a retry.
//
// So only the host's verdicts on the document itself take the first two
// shapes. Every other code (stale fences, deadlines, unavailable) keeps the
// retryable shape, because a retry can succeed. The host's prose stays in the
// journal: it is the only place that says which rule the playlist broke.
func (h *Native) displayRefusal(remote *playerlink.RemoteError) (interface{}, error) {
	switch remote.Code {
	case "content_blocked":
		return map[string]any{"message": map[string]any{"ok": false, "code": remote.Code, "error": "contentBlocked"}}, nil
	case "playlist_invalid":
		if h.Logger != nil {
			h.Logger.Warn("Native player refused the playlist", zap.String("code", remote.Code), zap.String("reason", remote.Message))
		}
		return map[string]any{"message": map[string]any{"ok": false, "code": remote.Code}}, nil
	}
	return controlFailure(remote.Code, remote.Message)
}

// Send is the external-command translation boundary. The host sees
// only typed playback operations; neither controller names nor JavaScript cross
// the socket. Resolution and admission have already run in Process.
func (h *Native) Send(ctx context.Context, command commands.Command) (interface{}, error) {
	if h.Player == nil {
		return controlFailure("unavailable", "Native player is unavailable")
	}
	if command.Type == commands.CMD_DISPLAY_DEFAULT_PLAYLIST {
		if h.Default == nil {
			return controlFailure("unavailable", "Default playback source is unavailable")
		}
		only, _ := command.Arguments["onlyIfNoPlaylist"].(bool)
		return h.Default(ctx, only)
	}
	if command.Type == commands.CMD_GET_CONTENT_POLICY {
		var policy json.RawMessage
		if err := h.Player.Call(ctx, "policy.get", map[string]any{}, &policy, nil); err != nil {
			return controlFailure("unavailable", "Native policy is unavailable")
		}
		var values map[string]any
		if err := json.Unmarshal(policy, &values); err != nil {
			return controlFailure("invalid_response", "Invalid policy response")
		}
		return map[string]any{"message": map[string]any{"ok": true, "active": true, "contentPolicy": values}}, nil
	}
	state, err := h.Player.Snapshot(ctx)
	if err != nil || state.Validate() != nil {
		return controlFailure("unavailable", "Native player state is unavailable; no command was sent")
	}
	method, params, err := castOperationWithRoutes(command, h.GatewayOverride, h.LocalSource)
	if err != nil {
		return controlFailure("invalid_params", err.Error())
	}
	// A conditional (onlyIfNoPlaylist) fallback must yield to any playback the
	// user asked for while it was fetching. The host no-ops it over a selected
	// playlist but still answers "applied", so the router would record the
	// fallback's verdict, replay scope and refresh source over the cast on
	// screen; over a timed cast still waiting for activation, or a pending
	// scheduled cast, the host's replace would cancel it outright. The router
	// calls Send under its player-push lock, after the fallback's own fetch, so
	// this snapshot includes any cast that landed during that fetch. Refuse here
	// so the router restores instead of committing.
	if only, _ := params["onlyIfNoPlaylist"].(bool); only && method == "playback.replace" && state.HoldsPlayback() {
		return controlFailure("playlist_present", "A playlist is already selected; fallback playback skipped")
	}
	fence := state.Preconditions()
	if prior, ok := ctx.Value(fenceKey{}).(*playerlink.Preconditions); ok && prior != nil {
		fence = prior
	}
	if command.OfflineCapsuleID != "" {
		required := *fence
		required.RequiredCapability = "offlineCapsule.v1"
		fence = &required
	}
	var receipt playerlink.Receipt
	if err = h.Player.Call(ctx, method, params, &receipt, fence); err != nil {
		var remote *playerlink.RemoteError
		if errors.As(err, &remote) {
			if command.Type == commands.CMD_DISPLAY_PLAYLIST {
				return h.displayRefusal(remote)
			}
			return controlFailure(remote.Code, remote.Message)
		}
		if h.Logger != nil {
			h.Logger.Warn("Native cast outcome unknown", zap.Error(err))
		}
		return controlFailure("outcome_unknown", "Native command result is unknown; reconcile status before retrying")
	}
	if receipt.Outcome != "accepted" && receipt.Outcome != "applied" {
		return controlFailure("outcome_unknown", "Native player returned an invalid receipt")
	}
	if command.Type == commands.CMD_SET_CONTENT_POLICY {
		return map[string]any{"message": map[string]any{"ok": true, "active": true, "contentPolicy": command.Arguments["contentPolicy"]}}, nil
	}
	return map[string]any{"message": map[string]any{
		"ok": true, "outcome": receipt.Outcome,
		"runtime": map[string]any{"instance": state.Instance, "generation": receipt.Generation, "revision": receipt.Revision, "occurrence": receipt.Occurrence},
	}}, nil
}

func castOperation(command commands.Command) (string, map[string]any, error) {
	return castOperationWithRoutes(command, nil, nil)
}

func castOperationWithRoutes(command commands.Command, lookup func(string, string) (string, bool), local func(string) (string, bool)) (string, map[string]any, error) {
	args := command.Arguments
	switch command.Type {
	case commands.CMD_SET_CONTENT_POLICY:
		data, err := json.Marshal(args["contentPolicy"])
		if err != nil {
			return "", nil, err
		}
		var values map[string]any
		if err = json.Unmarshal(data, &values); err != nil || values == nil {
			return "", nil, fmt.Errorf("invalid content policy")
		}
		return "policy.set", values, nil
	case "mintPairingDisplay":
		fields := map[string]any{}
		for key, value := range args {
			if key != "state" {
				fields[key] = value
			}
		}
		return "overlay.set", map[string]any{"owner": "pairing", "state": args["state"], "fields": fields}, nil

	case "disconnect":
		return "playback.stop", map[string]any{}, nil
	case commands.CMD_SET_SLEEP_MODE:
		return "playback.sleep", map[string]any{"sleeping": args["sleepMode"]}, nil
	case commands.CMD_DISPLAY_PLAYLIST:
		data, err := json.Marshal(args["dp1_call"])
		if err != nil {
			return "", nil, err
		}
		var playlist map[string]any
		if err = json.Unmarshal(data, &playlist); err != nil || playlist == nil {
			return "", nil, fmt.Errorf("playlistInvalid")
		}
		contentContext, _ := args["contentContext"].(string)
		if contentContext == "" {
			contentContext = "curated"
		}
		params := map[string]any{"playlist": playlist, "context": contentContext}
		times := []any{}
		timed := false
		items, _ := playlist["items"].([]any)
		for _, raw := range items {
			item, _ := raw.(map[string]any)
			// Only this device may say where a work is loaded from: a
			// sender's value could name another work's files.
			delete(item, "ffLocalSource")
			delete(item, "ffWorkV1")
			delete(item, "ffObservedGateway")
			delete(item, "ffCapsuleId")
			if command.OfflineCapsuleID != "" {
				item["ffCapsuleId"] = command.OfflineCapsuleID
			}
			source, _ := item["source"].(string)
			if local != nil && command.OfflineCapsuleID == "" {
				if target, ok := local(source); ok {
					item["ffLocalSource"] = target
				}
			}
			if _, held := item["ffLocalSource"]; !held && source != "" && lookup != nil {
				if target, ok := lookup(source, ""); ok {
					item["ffObservedGateway"] = target
				}
			}
			if value, exists := item["displayAt"]; exists && value != nil {
				text, ok := value.(string)
				if !ok {
					return "", nil, fmt.Errorf("invalid displayAt")
				}
				parsed := displayat.Parse(text, sleepschedule.LocalTimezone())
				if !parsed.IsValid() {
					return "", nil, fmt.Errorf("invalid displayAt")
				}
				times = append(times, parsed.Resolved.UnixMilli())
				timed = true
			} else {
				times = append(times, nil)
			}
		}
		if timed {
			params["activationTimes"] = times
		}
		if start, ok := args["startItem"].(map[string]any); ok {
			found := false
			for _, key := range []string{"id", "source"} {
				wanted, _ := start[key].(string)
				if wanted == "" {
					continue
				}
				for i, raw := range items {
					item, _ := raw.(map[string]any)
					if item[key] == wanted {
						params["index"] = i
						found = true
						break
					}
				}
				if found {
					break
				}
			}
		}

		delete(playlist, "ffPlanV1")
		attachPlaybackPlan(params, playlist, command.Original)
		if refresh, _ := args["refresh"].(bool); refresh {
			delete(params, "playlist")
			delete(params, "index")
			params["items"] = playlist["items"]
			if retire, exists := args["retireBlockedCurrent"]; exists {
				params["retireBlockedCurrent"] = retire
			}
			return "playback.update", params, nil
		}
		intent, _ := args["intent"].(map[string]any)
		action, _ := intent["action"].(string)
		switch action {
		case "", "now_display":
			if only, ok := args["onlyIfNoPlaylist"].(bool); ok {
				params["onlyIfNoPlaylist"] = only
			}
			if url, ok := args["playlistUrl"].(string); ok {
				params["playlistUrl"] = url
			}
			return "playback.replace", params, nil
		case "display_at_boot":
			params["boot"] = true
			if url, ok := args["playlistUrl"].(string); ok {
				params["playlistUrl"] = url
			}
			return "playback.replace", params, nil
		case "schedule_play":
			at, ok := intent["schedule_time"].(string)
			if !ok {
				return "", nil, fmt.Errorf("schedule_time must be an RFC3339 timestamp")
			}
			parsed, err := time.Parse(time.RFC3339Nano, at)
			if err != nil {
				return "", nil, fmt.Errorf("invalid schedule_time")
			}
			params["atMs"] = parsed.UnixMilli()
			if url, ok := args["playlistUrl"].(string); ok {
				params["playlistUrl"] = url
			}
			return "schedule.set", params, nil
		default:
			return "", nil, fmt.Errorf("unsupported playback intent %q", action)
		}
	default:
		return "", nil, fmt.Errorf("unsupported player command %q", command.Type)
	}
}
