package controlgate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/feral-file/ffos-user/components/feral-controld/commandrouter"
	"github.com/feral-file/ffos-user/components/feral-controld/commands"
	"github.com/feral-file/ffos-user/components/feral-controld/control"
	"github.com/feral-file/ffos-user/components/feral-controld/relayer"
	"github.com/feral-file/ffos-user/components/feral-controld/statusform"
)

// v2 binding limits (§9).
const (
	// v2PeersPerCtl caps the connections one controller is bound to; a new
	// binding evicts the least recently bound one.
	v2PeersPerCtl = 2
	// v2QueueDepth bounds the notifications waiting for one peer. A full
	// queue drops: notifications are lossy and a controller refetches state
	// by envelope.
	v2QueueDepth = 16
	// v2SendTimeout bounds one queued send, so a peer that never acknowledges
	// holds up its own queue only.
	v2SendTimeout = 10 * time.Second
)

// v2Peer is the routing handle of one relay source (relayer.Peer).
type v2Peer interface {
	Live() bool
	// Send carries notifications; SendReply carries the answer to the peer's
	// request and goes ahead of notifications queued for it
	// (relayer.Peer.SendReply).
	Send(context.Context, []byte) error
	SendReply(context.Context, []byte) error
}

// v2Binding is one peer→ctl binding and the queue that feeds it.
type v2Binding struct {
	peer   v2Peer
	ctl    string
	tick   uint64 // last bind, for eviction
	queue  chan []byte
	cancel context.CancelFunc
	// pending is set on a new binding until the reply to the request that
	// made it has gone out: its queue is held (a client pins the peer from
	// that reply and would drop anything earlier) and it is then sent the
	// current status snapshots first.
	pending bool
	release chan struct{}
}

// RelayV2 connects an opaque carrier to the existing authority. Bindings are
// created only by Gate after admission; presence never confers authority.
type RelayV2 struct {
	gate   *Gate
	logger *zap.Logger
	source func(context.Context) (v2Peer, bool)

	// mu also orders every seal and enqueue, so the seq of the copies one
	// binding receives follows the order the notifications were produced.
	mu       sync.Mutex
	bindings map[v2Peer]*v2Binding
	tick     uint64
	// latest is the newest body of each snapshot (persisted) notification
	// type that went out on v2: v2's own dedupe, and what a new binding is
	// sent. It is separate from the status poller's per-channel hashes.
	latest map[string]json.RawMessage

	// forms is the player_status opt-in (SetStatusForms); summaries memoises
	// the summary of the last body an opted-in controller was sent. Both are
	// read under mu, in deliverLocked.
	forms     *statusform.Registry
	summaries summaryMemo

	// showCode is the precheck of the one plaintext request the v2 policy
	// admits (SetShowCodeHook). nil refuses it.
	showCode ShowCodeHook
}

// ShowCodeHook decides a policy-admitted "show your code" request before it
// runs (devicectl's RelayShowCode). Exactly one result is set:
//   - code: refuse with this public error code;
//   - reply: answer with it and run nothing;
//   - done: run the command, then call done.
type ShowCodeHook func() (reply any, done func(), code string)

// SetShowCodeHook wires the precheck. Call before serving. Without it the
// request is refused: the policy alone never runs a command on v2, because
// the policy cannot see whether the device is claimed, what is on screen, or
// how many runs this boot has already spent.
func (r *RelayV2) SetShowCodeHook(fn ShowCodeHook) { r.showCode = fn }

// SetStatusForms wires the player_status opt-in (feral-file#3597 step 2):
// an opted-in controller's sealed copies carry the summary form. Call before
// serving; without it every controller gets the body as published.
func (r *RelayV2) SetStatusForms(forms *statusform.Registry) { r.forms = forms }

// NewRelayV2 installs the transport binding hook on a dedicated v2 gate.
func NewRelayV2(gate *Gate) *RelayV2 {
	r := &RelayV2{
		gate:     gate,
		logger:   gate.logger,
		bindings: make(map[v2Peer]*v2Binding),
		latest:   make(map[string]json.RawMessage),
		source: func(ctx context.Context) (v2Peer, bool) {
			p, ok := relayer.SourcePeer(ctx)
			return p, ok
		},
	}
	gate.onAdmitted = r.admitted
	return r
}

// Watch makes another gate's admissions (the LAN and legacy relayer routes)
// retire v2 bindings: a revocation or reactivation counts from every route
// (§9). Call before serving.
func (r *RelayV2) Watch(g *Gate) { g.onAdmitted = r.grantsChanged }

func (r *RelayV2) grantsChanged(_ context.Context, adm *control.Admission) {
	for _, ctl := range adm.RevokedCtls {
		r.unbindCtl(ctl)
	}
	for _, ctl := range adm.ReactivatedCtls {
		r.unbindCtl(ctl)
	}
}

// admitted binds the requesting peer to the principal of every envelope whose
// replay window accepted a fresh ctr: commands the caller executes and those
// the authority answers itself (list, approve, revoke, registerController, an
// approved enroll). The authority sets Principal only when it conferred
// authority, so an authenticated refusal (permission_denied, access_revoked)
// binds nothing even though it spent its ctr, and neither does a replay. An
// internal_error reply means the window write did not commit. A self-revoke
// binds nothing, so the peer keeps any binding it had.
func (r *RelayV2) admitted(ctx context.Context, adm *control.Admission) {
	ctl := adm.Principal.ControllerID
	if ctl != "" && adm.Code != control.CodeInternalError && !slices.Contains(adm.RevokedCtls, ctl) {
		r.bind(ctx, ctl)
	}
	r.grantsChanged(ctx, adm)
}

func (r *RelayV2) bind(ctx context.Context, ctl string) {
	peer, ok := r.source(ctx)
	if !ok {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	// Both rechecked under mu: a revocation committed on another route
	// after this request was admitted unbinds under mu too, so either it
	// sees this binding or this sees the inactive grant.
	if !peer.Live() || !r.gate.auth.GrantActive(ctl) {
		return
	}
	r.pruneLocked()
	r.tick++
	if b := r.bindings[peer]; b != nil {
		if b.ctl == ctl {
			b.tick = r.tick
			return
		}
		// One connection carries one controller's notifications.
		r.dropLocked(b)
	}
	for {
		var oldest *v2Binding
		n := 0
		for _, b := range r.bindings {
			if b.ctl != ctl {
				continue
			}
			n++
			if oldest == nil || b.tick < oldest.tick {
				oldest = b
			}
		}
		if n < v2PeersPerCtl {
			break
		}
		r.dropLocked(oldest)
	}
	// The binding outlives the request that made it: its sender stops when
	// the binding is dropped, never when the request ends.
	bctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	b := &v2Binding{peer: peer, ctl: ctl, tick: r.tick, queue: make(chan []byte, v2QueueDepth),
		cancel: cancel, pending: true, release: make(chan struct{})}
	r.bindings[peer] = b
	go r.drain(bctx, b)
}

// drain sends one binding's queue, once released, until the binding is dropped.
func (r *RelayV2) drain(bctx context.Context, b *v2Binding) {
	select {
	case <-bctx.Done():
		return
	case <-b.release:
	}
	for {
		select {
		case <-bctx.Done():
			return
		case wire := <-b.queue:
			ctx, cancel := context.WithTimeout(bctx, v2SendTimeout)
			err := b.peer.Send(ctx, wire)
			cancel()
			if err != nil {
				r.logger.Debug("V2 notification not delivered", zap.Error(err))
			}
		}
	}
}

// enqueue reports whether the binding's queue accepted the copy.
func (r *RelayV2) enqueue(b *v2Binding, wire []byte) bool {
	select {
	case b.queue <- wire:
		return true
	default:
		r.logger.Info("V2 notification queue full; dropping notification")
		return false
	}
}

// dropLocked retires a binding and stops its sender.
func (r *RelayV2) dropLocked(b *v2Binding) {
	if r.bindings[b.peer] == b {
		delete(r.bindings, b.peer)
	}
	b.cancel()
}

func (r *RelayV2) pruneLocked() {
	for _, b := range r.bindings {
		if !b.peer.Live() {
			r.dropLocked(b)
		}
	}
}

// unbindCtl drops every binding of ctl.
func (r *RelayV2) unbindCtl(ctl string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, b := range r.bindings {
		if b.ctl == ctl {
			r.dropLocked(b)
		}
	}
}

// Handle admits every v2 request through RouteRelayV2. It never dispatches legacy
// system messages or public-profile shortcuts, and the only plaintext command
// it runs is the one of plaintext below.
func (r *RelayV2) Handle(ctx context.Context, payload relayer.Payload) error {
	peer, ok := r.source(ctx)
	// §10: a frame with no command is never answered, and nothing without a
	// messageID has a caller to answer.
	if !ok || payload.MessageID == "" || payload.Message.Command == nil {
		return nil
	}
	// §13: on v2 the client picks the messageID, so "system" is no
	// relayer-originated frame and MUST be a no-op: not run, not answered.
	if payload.MessageID == relayer.MESSAGE_ID_SYSTEM {
		return nil
	}
	// After the reply (deferred calls run after the Send below), so a client
	// that pins the peer from its first verified reply drops nothing.
	defer r.releaseAfterReply(peer)
	var result any
	switch {
	case *payload.Message.Command != control.CmdEnvelope:
		result = r.plaintext(ctx, payload)
	case payload.Message.Ambiguous:
		result = json.RawMessage(control.PublicErrorBody(control.CodeBadEnvelope))
	default:
		wire, err := r.gate.HandleEnvelope(ctx, payload.Message.RawRequest, control.Origin{Route: control.RouteRelayV2, Known: true})
		if err != nil {
			result = json.RawMessage(err.Body())
		} else {
			result = wire
		}
	}
	body, err := json.Marshal(relayer.Response{Type: "RPC", MessageID: payload.MessageID, Message: result})
	if err != nil {
		return err
	}
	return peer.SendReply(ctx, body)
}

// plaintext answers a non-envelope v2 request. §7.2: all of them are refused
// with the code of the current state (or invalid_message for an ambiguous
// message), except the one request that asks an ownerless device to show its
// first-owner code, which runs behind the executor's precheck.
//
// The reply is in clear and unauthenticated, like the request: a controller
// must not read it as proof of anything (any peer on the channel can forge
// it). It exists so an honest sender is not left waiting.
func (r *RelayV2) plaintext(ctx context.Context, payload relayer.Payload) json.RawMessage {
	refuse := func(code string) json.RawMessage { return control.PublicErrorBody(code) }
	d, cmd := r.gate.Plaintext(control.RouteRelayV2, commands.Command{
		Type:         commands.Type(*payload.Message.Command),
		RawArguments: payload.Message.RawRequest,
		Ambiguous:    payload.Message.Ambiguous,
	})
	if !d.Allow {
		return refuse(d.Code)
	}
	if r.showCode == nil {
		return refuse(control.CodeEnrollmentRequired)
	}
	reply, done, code := r.showCode()
	if code != "" {
		return refuse(code)
	}
	if done != nil {
		defer done()
		var err error
		if reply, err = r.gate.handler.Process(commands.FromController(ctx), cmd); err != nil {
			r.logger.Warn("V2 show-code request failed", zap.Error(err))
			if commandrouter.IsRateLimited(err) {
				return refuse(control.CodeRateLimited)
			}
			return refuse(control.CodeCommandFailed)
		}
	}
	body, err := json.Marshal(reply)
	if err != nil {
		return refuse(control.CodeCommandFailed)
	}
	return body
}

// releaseAfterReply releases a new binding's queue after its reply, first
// queueing the current status snapshots for it (§9).
func (r *RelayV2) releaseAfterReply(peer v2Peer) {
	r.mu.Lock()
	defer r.mu.Unlock()
	b := r.bindings[peer]
	if b == nil || !b.pending {
		return
	}
	b.pending = false
	types := make([]string, 0, len(r.latest))
	for typ := range r.latest {
		types = append(types, typ)
	}
	sort.Strings(types)
	// Front of the queue: anything queued meanwhile is newer.
	held := make([][]byte, 0, len(b.queue))
	for len(b.queue) > 0 {
		held = append(held, <-b.queue)
	}
	for _, typ := range types {
		if _, keep := r.deliverLocked(b.ctl, typ, r.latest[typ], []*v2Binding{b}, false); !keep {
			break
		}
	}
	for _, wire := range held {
		r.enqueue(b, wire)
	}
	close(b.release)
}

// Publish is the notification producers' path (SealingRelayer). A snapshot
// type (one the legacy relayer persists: the status types) is deduplicated
// against what v2 last sent and kept for bindings made later; a pending
// binding gets it with its snapshot instead. mint_pairing_* goes to owner
// bindings only and is never a snapshot, whatever the producer's
// persist_record_count says (§9): kept in latest, a decided request would
// replay to every later binding. It reports whether a copy was queued for
// at least one owner binding (queued, not acknowledged).
func (r *RelayV2) Publish(typ string, body json.RawMessage, snapshot bool) bool {
	ownerOnly := isMintPairing(typ)
	snapshot = snapshot && !ownerOnly
	if len(body) == 0 {
		body = json.RawMessage("null")
	}
	// The summary projection parses a body of up to several MiB; do it before
	// taking mu, which every v2 send and binding waits on. r.forms is set
	// before serving and has its own lock.
	var summary json.RawMessage
	if needsSummary(r.forms, typ, body) {
		summary = summaryFor(body)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if summary != nil {
		r.summaries.set(body, summary)
	}
	if snapshot {
		prev, seen := r.latest[typ]
		// Kept as the newest body either way, so a later binding's snapshot
		// carries current values even when this one is not sent.
		r.latest[typ] = append(json.RawMessage(nil), body...)
		if seen && sameSnapshot(typ, prev, body) {
			return false
		}
	}
	return r.notifyLocked(typ, body, "", snapshot, ownerOnly) > 0
}

func isMintPairing(typ string) bool { return strings.HasPrefix(typ, "mint_pairing_") }

// Notify seals once per bound controller and queues the copy for each of its
// live peers; it never waits on a peer. Authority.Seal rechecks current grant
// activity, including expiry and revocation on open sockets.
func (r *RelayV2) Notify(typ string, body any, onlyController string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.notifyLocked(typ, body, onlyController, false, false)
}

// notifyLocked returns how many controllers a copy was queued for.
func (r *RelayV2) notifyLocked(typ string, body any, onlyController string, skipPending, ownerOnly bool) int {
	r.pruneLocked()
	byCtl := make(map[string][]*v2Binding)
	for _, b := range r.bindings {
		if (onlyController == "" || b.ctl == onlyController) && (!skipPending || !b.pending) {
			byCtl[b.ctl] = append(byCtl[b.ctl], b)
		}
	}
	queued := 0
	for ctl, bs := range byCtl {
		if q, _ := r.deliverLocked(ctl, typ, body, bs, ownerOnly); q {
			queued++
		}
	}
	return queued
}

// deliverLocked seals one copy for ctl and queues it for bs. queued reports
// whether at least one of their queues accepted it (a full queue drops, and
// a dropped copy was never delivered); keep is false when ctl's bindings were dropped because
// its grant is no longer active (§9: a later reactivation needs a fresh
// request). A transient seal failure keeps them, and so does an owner-only
// notification reaching a non-owner binding, which is skipped silently.
func (r *RelayV2) deliverLocked(ctl, typ string, body any, bs []*v2Binding, ownerOnly bool) (queued, keep bool) {
	seal := r.gate.auth.Seal
	if ownerOnly {
		seal = r.gate.auth.SealOwner
	}
	sealed, err := seal(ctl, typ, r.summaries.bodyFor(r.forms, ctl, typ, body))
	if err == nil {
		var wire []byte
		if wire, err = sealed.Wire(); err == nil {
			for _, b := range bs {
				queued = r.enqueue(b, wire) || queued
			}
			return queued, true
		}
	}
	if errors.Is(err, control.ErrNotOwner) {
		return false, true
	}
	if !r.gate.auth.GrantActive(ctl) {
		for _, b := range bs {
			r.dropLocked(b)
		}
		return false, false
	}
	r.logger.Warn("Failed to seal v2 notification", zap.String("notification_type", typ), zap.Error(err))
	return false, true
}

// Disconnected retires routing state immediately; grants remain authority-owned.
func (r *RelayV2) Disconnected(peer relayer.Peer) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if b := r.bindings[peer]; b != nil {
		r.dropLocked(b)
	}
}

// playerStatusType is the player status notification type
// (relayer.NOTIFICATION_TYPE_PLAYER_STATUS), the one snapshot type whose
// change view differs from its bytes.
const playerStatusType = string(relayer.NOTIFICATION_TYPE_PLAYER_STATUS)

// sameSnapshot reports whether body need not be sent after prev. Bytes equal
// is always the same; for a player status, a difference only in
// runtime.media is too.
//
// LOCKSTEP: status.hashView leaves out the same member from the poller's
// send-on-change hash; see its comment for why (feral-file#3597 part E).
// The poller's hash does not cover v2 on its own: while only relay v2 is up,
// SealingRelayer.Send reports ErrNotConnected for the legacy leg, the poller
// never records its relayer hash, and every poll reaches Publish. This
// comparison is then the only thing between a media-only change and a push.
func sameSnapshot(typ string, prev, body json.RawMessage) bool {
	if bytes.Equal(prev, body) {
		return true
	}
	if typ != playerStatusType {
		return false
	}
	a, okA := playerStatusChangeView(prev)
	b, okB := playerStatusChangeView(body)
	return okA && okB && bytes.Equal(a, b)
}

// playerStatusChangeView is body with runtime.media removed, re-encoded so
// two views compare by bytes. Only the comparison uses it; the body sent is
// never this. ok is false for a body that is not an object, which then
// compares by its bytes alone.
func playerStatusChangeView(body json.RawMessage) ([]byte, bool) {
	var top map[string]json.RawMessage
	if json.Unmarshal(body, &top) != nil || top == nil {
		return nil, false
	}
	if rawRuntime, ok := top["runtime"]; ok {
		var runtime map[string]json.RawMessage
		if json.Unmarshal(rawRuntime, &runtime) == nil && runtime != nil {
			delete(runtime, "media")
			encoded, err := json.Marshal(runtime)
			if err != nil {
				return nil, false
			}
			top["runtime"] = encoded
		}
	}
	// encoding/json writes map keys sorted, so equal members encode equally.
	view, err := json.Marshal(top)
	return view, err == nil
}
