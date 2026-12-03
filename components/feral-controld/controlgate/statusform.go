package controlgate

import (
	"bytes"
	"encoding/json"

	"github.com/feral-file/ffos-user/components/feral-controld/statusform"
)

// The player_status form is chosen here, per controller, when a copy is
// sealed (feral-file/feral-file#3597 step 2, spec §9.1). The producer (status
// poller) publishes one full body. A controller's sealed copy carries
// statusform.Summary of it when that controller opted in with setStatusForm,
// or when the full body is too large for one sealed notification
// (statusform.MaxSealedNotificationBodyBytes: that copy could not be
// delivered at all). Every other sealed copy, and every plaintext copy, gets
// the body as published: plaintext has no device-side bound, and a released
// app reading it must keep today's full list.
//
// Choosing at seal time, rather than having the producer publish two bodies,
// keeps the three sealing paths (legacy relayer and LAN WebSocket through
// Authority.SealEach, relay v2 through deliverLocked, including the snapshot
// a new binding is sent) on one rule with no second producer path.

// needsSummary reports whether some copy of a notification may carry the
// summary form: it is a player_status, and someone opted in or the body is
// too large for a sealed copy. Only then is the projection computed.
func needsSummary(forms *statusform.Registry, typ string, full json.RawMessage) bool {
	return typ == playerStatusType && (len(full) > statusform.MaxSealedNotificationBodyBytes || forms.Any())
}

// summaryFor is the summary of full, or full itself when it cannot be
// projected: a body the projection cannot parse is sent as published, which
// is today's behavior, never worse.
func summaryFor(full json.RawMessage) json.RawMessage {
	summary, err := statusform.Summary(full)
	if err != nil {
		return full
	}
	return summary
}

// summaryForCtl reports whether ctl's sealed copy of full carries the
// summary form.
func summaryForCtl(forms *statusform.Registry, ctl string, full json.RawMessage) bool {
	return len(full) > statusform.MaxSealedNotificationBodyBytes || forms.Summary(ctl)
}

// bodyChooser returns, for one notification, the body each controller's
// sealed copy carries. The summary is computed once, before any seal:
// SealEach calls the chooser under the authority's lock.
func bodyChooser(forms *statusform.Registry, typ string, full json.RawMessage) func(ctl string) any {
	if !needsSummary(forms, typ, full) {
		return func(string) any { return full }
	}
	summary := summaryFor(full)
	return func(ctl string) any {
		if summaryForCtl(forms, ctl, full) {
			return summary
		}
		return full
	}
}

// summaryMemo keeps the summary of the last player_status relay v2
// published, keyed by that body. Relay v2 seals per binding, one controller
// at a time (a publish, and later each new binding's snapshot replay), so
// Publish computes the summary once, before taking RelayV2.mu, and every
// seal reads it here. Guarded by RelayV2.mu.
type summaryMemo struct {
	full, summary json.RawMessage
}

func (m *summaryMemo) set(full, summary json.RawMessage) {
	m.full, m.summary = append(json.RawMessage(nil), full...), summary
}

// bodyFor returns the body ctl's sealed copy carries.
func (m *summaryMemo) bodyFor(forms *statusform.Registry, ctl, typ string, body any) any {
	full, ok := body.(json.RawMessage)
	if !ok || typ != playerStatusType || !summaryForCtl(forms, ctl, full) {
		return body
	}
	if m.full == nil || !bytes.Equal(m.full, full) {
		// Not the body Publish primed (a controller opted in after the last
		// publish and a new binding replays the snapshot): computed here,
		// under the lock, once per body.
		m.set(full, summaryFor(full))
	}
	return m.summary
}
