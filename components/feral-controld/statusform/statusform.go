// Package statusform decides which form of the player status a controller
// receives (feral-file/feral-file#3597, step 2): today's full form, which
// carries every item of the playlist, or the summary form, which carries a
// playlist reference and the current item and leaves the list to the paged
// getPlaylistItems command.
//
// It holds two things and nothing else, so the poller (status), the sealing
// layer (controlgate) and the command router can all depend on it without
// depending on one another:
//
//   - Registry: the per-controller opt-in that setStatusForm writes and the
//     sealing paths read. In memory only, with an expiry, never persisted.
//   - Summary: the one projection from a full player_status body to the
//     summary form. Every place that sends the summary form derives it here,
//     so the two forms cannot drift apart.
//   - The byte bounds of the "cannot fit" rule, one per sealed shape.
package statusform

import (
	"bytes"
	"encoding/json"
	"sync"
	"time"
)

// Form names, as setStatusForm takes and returns them.
const (
	FormFull    = "full"
	FormSummary = "summary"
)

// TTL is how long a summary opt-in holds without being renewed.
//
// The expiry is what protects a downgraded app: an older build never sends
// setStatusForm, so once the opt-in its newer self made lapses, it is back on
// the full form it understands. An hour bounds that window; the app renews
// every 30 minutes while connected (the step 2 design), so a live session
// never lapses.
const TTL = time.Hour

// The "cannot fit" rule (spec §9.1) is applied per SEALED copy, against what
// that copy's carrier can hold, and never to a plaintext copy. A sealed copy
// whose full body would not fit one message goes out in the summary form,
// opted in or not: that copy is lost today (relay v2 refuses a message over
// relaywire.MaxMessageBytes, 4 MiB, on the device and in every client, and
// the push is not retried), so the summary loses nothing. Plaintext copies
// (legacy relayer "for old apps", the LAN WebSocket while the owner's switch
// is open, every copy on a legacy or locked device, plaintext checkStatus)
// have no device-side outbound bound and are left exactly as they are.
//
// The two sealed shapes inflate differently, so they have two bounds. Each
// keeps 16 KiB under its exact figure for the claims, the JOSE headers and
// the carriage object; control's TestStatusFormBoundsFitOneMessage and
// controlgate's TestSealedReplyAtBoundFitsOneMessage seal a real body at
// each bound and check the wire.

// MaxSealedNotificationBodyBytes bounds the full player_status body in one
// sealed notification. A notification is a JWE only (it is not signed, §9),
// so its body inflates by 4/3 (one base64): 4 MiB × 3/4 = 3 MiB.
const MaxSealedNotificationBodyBytes = 3*(4<<20)/4 - 16<<10

// MaxSealedReplyBodyBytes bounds the full checkStatus reply in one sealed
// reply. A reply is a JWS inside a JWE (§4), two base64 layers, 16/9:
// 4 MiB × 9/16 = 2.25 MiB, the derivation dp1.MaxInflatedInlineBytes uses
// for a sealed request.
const MaxSealedReplyBodyBytes = 9*(4<<20)/16 - 16<<10

// summaryDropped are the members the summary form leaves out of a full body:
// the item list, its index-aligned media health, and the playlist document.
// Everything else, including playlistSummary, currentItem and
// currentItemHealth (present in both forms), is kept as it is.
var summaryDropped = []string{"items", "mediaHealth", "playlist"}

// Summary projects a full player_status body (or checkStatus message) onto
// the summary form. It works on the JSON, not on a Go type, because the
// sealing layer sees bodies only as bytes; the poller and the command router
// use the same function so there is one definition of the form.
//
// A body that is not a JSON object (an error envelope encoded some other way,
// null) is returned unchanged, as is an object that has none of the dropped
// members: the summary of an error status is the error status.
func Summary(full json.RawMessage) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(full)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return full, nil
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &members); err != nil {
		return nil, err
	}
	changed := false
	for _, key := range summaryDropped {
		if _, ok := members[key]; ok {
			delete(members, key)
			changed = true
		}
	}
	if !changed {
		return full, nil
	}
	return json.Marshal(members)
}

// Registry is the per-controller summary opt-in. The zero value is not
// usable; build it with NewRegistry. A nil *Registry is valid and answers
// "full" for every controller, which is what a build that does not wire one
// (tests, a device without the control protocol) must do.
type Registry struct {
	mu     sync.Mutex
	now    func() time.Time
	expiry map[string]time.Time // ctl → when its summary opt-in lapses
}

// NewRegistry builds an empty registry. now is injected for tests; nil means
// time.Now.
func NewRegistry(now func() time.Time) *Registry {
	if now == nil {
		now = time.Now
	}
	return &Registry{now: now, expiry: make(map[string]time.Time)}
}

// Set records ctl's chosen form and returns how long it holds: TTL for the
// summary form, zero for the full form (which is the default and needs no
// entry). Expired entries are pruned here, so the map never holds more than
// the controllers that opted in within the last TTL.
func (r *Registry) Set(ctl, form string) time.Duration {
	if r == nil || ctl == "" {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	for c, until := range r.expiry {
		if !now.Before(until) {
			delete(r.expiry, c)
		}
	}
	if form != FormSummary {
		delete(r.expiry, ctl)
		return 0
	}
	r.expiry[ctl] = now.Add(TTL)
	return TTL
}

// Any reports whether any controller currently receives the summary form.
// The sealing layer asks it first so a device nobody opted in on pays
// nothing for the summary projection.
func (r *Registry) Any() bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	for _, until := range r.expiry {
		if now.Before(until) {
			return true
		}
	}
	return false
}

// Summary reports whether ctl currently receives the summary form.
func (r *Registry) Summary(ctl string) bool {
	if r == nil || ctl == "" {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	until, ok := r.expiry[ctl]
	return ok && r.now().Before(until)
}
