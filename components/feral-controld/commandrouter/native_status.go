package commandrouter

import (
	"context"
	"encoding/json"

	"go.uber.org/zap"

	"github.com/feral-file/ffos-user/components/feral-controld/control"
	"github.com/feral-file/ffos-user/components/feral-controld/mediahealth"
	"github.com/feral-file/ffos-user/components/feral-controld/playerlink"
	"github.com/feral-file/ffos-user/components/feral-controld/playerresponse"
	"github.com/feral-file/ffos-user/components/feral-controld/status"
	"github.com/feral-file/ffos-user/components/feral-controld/statusform"
)

// Native status is constructed from typed host state, not forwarded from a
// document. Use the same presented-vs-selected mapping as periodic status.
// Trusted annotations enter only through controld's own sources. The legacy
// unfenced signature slot cannot attest a native occurrence and is not read.
//
// Status form (feral-file#3597 step 2): every reply carries playlistSummary,
// currentItem and currentItemHealth. The full form is otherwise today's reply,
// unchanged: `playlist` and `items` both, with real sources (ff-cli's
// `download --displayed` reads items[index].source). The summary form leaves
// out `items`, `mediaHealth` and `playlist`, and answers a SEALED request
// only: from a controller that opted in with setStatusForm, or when the full
// reply could not fit one sealed reply (statusform.MaxSealedReplyBodyBytes)
// and would never arrive. A plaintext reply has no device-side bound and is
// always the full form, as before.
func (h *handler) nativeStatusReply(ctx context.Context, state playerlink.Snapshot) (any, error) {
	reply, err := status.NativePlayerStatus(state)
	if err != nil {
		return controlFailure("invalid_response", "Native player state is invalid")
	}
	if h.overlaySource != nil {
		reply.Overlay = h.overlaySource()
	}
	if mode := h.currentSeriesPlaybackMode(); mode != nil {
		reply.DeviceSettings.SeriesPlayback = mode
	}
	if autoUpdate := h.currentAutoUpdate(); autoUpdate != nil {
		reply.DeviceSettings.AutoUpdate = autoUpdate
	}
	if key := reply.DeviceSettings.ShowingKey; key != nil && !playerresponse.IsCanonicalShowingKey(*key) {
		reply.DeviceSettings.ShowingKey = nil
	}
	// These internal observation fields are absent from native snapshots today.
	// Keep the egress boundary explicit if the mapper gains observations later.
	reply.Outcomes = nil
	reply.SkippedIndices = nil

	status.Summarize(reply, h.currentItemHealth(reply), status.HealthRevision(h.statusPoller))
	if h.summaryForm(ctx, reply) {
		reply = status.SummaryForm(reply)
	}
	return map[string]any{"message": reply}, nil
}

// currentItemHealth looks up the media verdict of the item at the reply's
// index only: the full list's verdicts are the poller's (and the pages'), not
// this reply's.
func (h *handler) currentItemHealth(reply *status.PlayerStatus) *mediahealth.ItemHealth {
	if reply.Items == nil || reply.Index == nil {
		return nil
	}
	i := *reply.Index
	if i < 0 || i >= len(*reply.Items) {
		return nil
	}
	health := h.itemHealthsAt(*reply.Items, nil, i, i+1)
	if len(health) != 1 {
		return nil
	}
	return &health[0]
}

// summaryForm reports whether this checkStatus reply goes out in the summary
// form: the request was sealed, and its controller opted in or the full
// reply cannot fit one sealed reply.
func (h *handler) summaryForm(ctx context.Context, reply *status.PlayerStatus) bool {
	principal, sealed := control.PrincipalFrom(ctx)
	if !sealed || reply.Items == nil {
		return false // plaintext keeps today's reply; nothing playing has nothing to leave out
	}
	if h.statusForms.Summary(principal.ControllerID) {
		return true
	}
	encoded, err := json.Marshal(reply)
	if err != nil || len(encoded) <= statusform.MaxSealedReplyBodyBytes {
		return false
	}
	h.logger.Info("checkStatus reply exceeds one sealed reply; answering in the summary form",
		zap.Int("bytes", len(encoded)), zap.Int("items", len(*reply.Items)))
	return true
}
