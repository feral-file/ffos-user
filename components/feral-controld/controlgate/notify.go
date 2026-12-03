package controlgate

import (
	"context"
	"encoding/json"
	"time"

	"go.uber.org/zap"

	"github.com/feral-file/ffos-user/components/feral-controld/control"
	"github.com/feral-file/ffos-user/components/feral-controld/relayer"
	"github.com/feral-file/ffos-user/components/feral-controld/statusform"
	"github.com/feral-file/ffos-user/components/feral-controld/ws"
)

// Publisher sends sealed notifications on both channels (§9): the relayer
// notification channel (when connected) and every LAN notification WebSocket.
type Publisher struct {
	relayer relayer.Relayer
	ws      ws.WS
	logger  *zap.Logger
	v2      *RelayV2
}

// NewPublisher builds a publisher over the RAW (unwrapped) handles.
func NewPublisher(r relayer.Relayer, w ws.WS, logger *zap.Logger) *Publisher {
	return &Publisher{relayer: r, ws: w, logger: logger}
}

// SetRelayV2 adds the independent targeted carrier before serving.
func (p *Publisher) SetRelayV2(v2 *RelayV2) { p.v2 = v2 }

// publishTimeout bounds the relayer sends of one admission's notifications.
const publishTimeout = 10 * time.Second

// PublishAdmission sends the notifications an admission produced: the
// relayer gets the authority's sealed copies, the LAN WebSocket a separately
// sealed copy of each (§9: one seal, and one seq, per channel; review L1).
//
// The sends deliberately do not use the requester's context. A relay that
// routes by a source carried in the context (the v2 device session replies
// to the peer a request came from) would otherwise deliver the owners'
// approval requests to the requester instead of the owners.
func (p *Publisher) PublishAdmission(_ context.Context, auth *control.Authority, adm *control.Admission) {
	if p.v2 != nil {
		// Queued per peer: never waits on a v2 peer's acknowledgement.
		for _, n := range adm.Notices {
			p.v2.Notify(n.Type, n.Body, n.Ctl)
		}
	}
	if p.relayer != nil && p.relayer.IsConnected() {
		ctx, cancel := context.WithTimeout(context.Background(), publishTimeout)
		defer cancel()
		for _, s := range adm.Notifications {
			if wire, err := s.Wire(); err == nil {
				if err := p.relayer.Send(ctx, json.RawMessage(wire)); err != nil {
					p.logger.Warn("Failed to send sealed notification via relayer", zap.Error(err))
				}
			}
		}
	}
	if p.ws == nil {
		return
	}
	for _, n := range adm.Notices {
		s, err := auth.Seal(n.Ctl, n.Type, n.Body)
		if err != nil {
			continue
		}
		if wire, err := s.Wire(); err == nil {
			if err := p.ws.SendAll(json.RawMessage(wire)); err != nil {
				p.logger.Warn("Failed to send sealed notification via websocket", zap.Error(err))
			}
		}
	}
}

// notification extracts the type and message of a notification envelope as
// the producers build it (status poller and offline cache: a map; mint
// pairing: relayer.Response). ok is false for anything else (RPC replies).
type notificationMeta struct {
	Type               string          `json:"type"`
	NotificationType   string          `json:"notification_type"`
	Message            json.RawMessage `json:"message"`
	MessageID          string          `json:"messageID"`
	PersistRecordCount int             `json:"persist_record_count"`
}

func notification(data any) (notificationMeta, bool) {
	b, err := json.Marshal(data)
	if err != nil {
		return notificationMeta{}, false
	}
	var n notificationMeta
	if json.Unmarshal(b, &n) != nil || n.Type != "notification" || n.NotificationType == "" {
		return notificationMeta{}, false
	}
	return n, true
}

// channelPlan says, for the current state, whether plaintext still goes out
// on a channel and whether sealed copies go out on it (§9 table). A locked
// device cannot seal (no readable grants), so it keeps today's plaintext.
//
// On an owned device the LAN WebSocket carries plaintext only while the
// owner's switch is open, and then only the status types: they tell a LAN
// peer what the LAN-open set (feral-file#3551) already lets it read with
// getDeviceStatus and friends. Mint pairing and approval requests stay
// sealed-only; they are the owner's business.
func channelPlan(st control.State, relayerChannel, lanOpen bool, typ string) (plaintext, sealed bool) {
	switch st {
	case control.StateEnrolled:
		if relayerChannel {
			return true, true // relayer keeps plaintext for old apps
		}
		return lanOpen && lanPlaintextTypes[typ], true
	default: // legacy, locked
		return true, false
	}
}

// lanPlaintextTypes are the notification types an owned device with its LAN
// switch open still sends in plaintext on the LAN WebSocket.
var lanPlaintextTypes = map[string]bool{
	string(relayer.NOTIFICATION_TYPE_DEVICE_STATUS):        true,
	string(relayer.NOTIFICATION_TYPE_PLAYER_STATUS):        true,
	string(relayer.NOTIFICATION_TYPE_DDC_STATUS):           true,
	string(relayer.NOTIFICATION_TYPE_OFFLINE_CACHE_STATUS): true,
}

// SealingRelayer wraps the relayer handle given to notification producers.
// RPC replies and every non-notification pass through untouched.
type SealingRelayer struct {
	relayer.Relayer
	// NotifyV2 hands a notification to the v2 relay: type, message and
	// whether it is a snapshot type (persist_record_count > 0). It must not
	// block (RelayV2.Publish queues) and reports whether a copy was queued
	// for at least one owner binding.
	NotifyV2    func(string, json.RawMessage, bool) bool
	V2Connected func() bool
	// Forms is the player_status opt-in (setStatusForm): an opted-in
	// controller's sealed copy carries the summary form. nil seals the body
	// as published for everyone.
	Forms  *statusform.Registry
	auth   *control.Authority
	logger *zap.Logger
}

// WrapRelayer returns r wrapped for notification sealing.
func WrapRelayer(r relayer.Relayer, auth *control.Authority, logger *zap.Logger) *SealingRelayer {
	return &SealingRelayer{Relayer: r, auth: auth, logger: logger}
}

// IsConnected keeps notification producers active when either transport works.
func (s *SealingRelayer) IsConnected() bool {
	return s.Relayer.IsConnected() || (s.V2Connected != nil && s.V2Connected())
}

// Send applies the §9 plan to notifications. For mint_pairing_* the result
// is nil once EITHER carrier took it: a copy queued to an owner on v2 or a
// legacy send that succeeded (§9). Mint pairing answers the browser
// approval_unavailable on an error, so with the legacy relayer down or
// retired an owner bound on v2 must still count as reached.
func (s *SealingRelayer) Send(ctx context.Context, data any) error {
	n, ok := notification(data)
	if !ok {
		return s.Relayer.Send(ctx, data)
	}
	queuedV2 := false
	if s.NotifyV2 != nil {
		queuedV2 = s.NotifyV2(n.NotificationType, n.Message, n.PersistRecordCount > 0)
	}
	mint := isMintPairing(n.NotificationType) && queuedV2
	if !s.Relayer.IsConnected() {
		// Only v2 is up: skip the legacy sends (and the relayer's warning
		// for each); the producer keeps its legacy dedupe state and resends
		// once the relayer reconnects.
		if mint {
			return nil
		}
		return relayer.ErrNotConnected
	}
	plain, sealed := channelPlan(s.auth.State(), true, false, n.NotificationType)
	var firstErr error
	if plain {
		firstErr = s.Relayer.Send(ctx, data)
	}
	if sealed {
		for _, w := range sealAll(s.auth, n, s.Forms, s.logger) {
			if err := s.Relayer.Send(ctx, w); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	if mint {
		return nil
	}
	return firstErr
}

// SealingWS wraps the WebSocket handle given to notification producers.
type SealingWS struct {
	ws.WS
	// Forms: as SealingRelayer.Forms.
	Forms  *statusform.Registry
	auth   *control.Authority
	logger *zap.Logger
}

// WrapWS returns w wrapped for notification sealing.
func WrapWS(w ws.WS, auth *control.Authority, logger *zap.Logger) *SealingWS {
	return &SealingWS{WS: w, auth: auth, logger: logger}
}

// SendAll applies the §9 plan to notifications broadcast on the LAN WS.
func (s *SealingWS) SendAll(message any) error {
	n, ok := notification(message)
	if !ok {
		return s.WS.SendAll(message)
	}
	plain, sealed := channelPlan(s.auth.State(), false, s.auth.LANOpen(), n.NotificationType)
	var firstErr error
	if plain {
		firstErr = s.WS.SendAll(message)
	}
	if sealed {
		for _, w := range sealAll(s.auth, n, s.Forms, s.logger) {
			if err := s.WS.SendAll(w); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

func sealAll(auth *control.Authority, n notificationMeta, forms *statusform.Registry, logger *zap.Logger) []json.RawMessage {
	msg := n.Message
	if len(msg) == 0 {
		msg = json.RawMessage("null")
	}
	sealed, err := auth.SealEach(n.NotificationType, bodyChooser(forms, n.NotificationType, msg))
	if err != nil {
		logger.Warn("Failed to seal notification", zap.String("notification_type", n.NotificationType), zap.Error(err))
		return nil
	}
	out := make([]json.RawMessage, 0, len(sealed))
	for _, s := range sealed {
		// Sealed copies are never persisted (§9): every copy shares the one
		// relayer type "sealed", and the relayer keeps the newest N rows per
		// type, so stored rows would be whichever controller's copy came
		// last. A reconnecting controller refetches state by envelope.
		if w, err := s.WireWith(0, n.MessageID); err == nil {
			out = append(out, w)
		}
	}
	return out
}
