package dp1

import (
	"encoding/json"
	"slices"

	dp1playlist "github.com/display-protocol/dp1-go/playlist"
)

// hostHeadroomBytes is kept free for what is added to a playlist after the
// resolve (an offline capsule's ffCapsuleId, for one).
const hostHeadroomBytes = 16 << 10

// HostLimits reads the player's caps on one playlist: its item count and its
// size as compact JSON.
type HostLimits func() (items, bytes int)

// SetHostLimits wires the player's caps into the resolver. Set once before the
// first resolve; without it a cast is not bounded by the host.
func SetHostLimits(d DP1, limits HostLimits) {
	if impl, ok := d.(*dp1); ok {
		impl.hostLimits = limits
	}
}

// hostBudget is the room one cast has on the player, read once so every flatten
// of the plan keeps the same items. A plan held past its resolve reads it again
// (Rebound).
type hostBudget struct {
	read         HostLimits
	envelope     int
	items, bytes int
	// order is the positions by how soon they are on screen (downloadOrder):
	// what is left out first is what the player would reach last.
	order []int
}

// boundByHost bounds a series playlist's plan by what the player admits. The
// player refuses a whole document over either cap, and expanding today's series
// can push a playlist that fits as published over them. A playlist with no
// series is sent as published and left to the player, as before.
func (d *dp1) boundByHost(plan *CastPlan, playlist Playlist) {
	if d.hostLimits == nil || !hasSeriesItems(playlist.Items) {
		return
	}
	envelope := playlist
	envelope.Items = []dp1playlist.PlaylistItem{}
	raw, err := json.Marshal(envelope)
	if err != nil {
		return
	}
	plan.host = &hostBudget{
		read:     d.hostLimits,
		envelope: len(raw),
		order:    downloadOrder(playlist.Items, d.now(), d.location(), true),
	}
	*plan = plan.Rebound()
}

// Rebound returns the plan bounded by the player's caps as they are now. They
// change when the player reconnects, so a cached plan calls this before it is
// flattened again.
func (p CastPlan) Rebound() CastPlan {
	if p.host == nil {
		return p
	}
	host := *p.host
	items, bytes := host.read()
	if items <= 0 || bytes <= 0 {
		return p
	}
	host.items, host.bytes = items, bytes-host.envelope-hostHeadroomBytes
	p.host = &host
	return p
}

// fitHost lowers kept[i] until the whole list fits the host. Every position
// gets one item before any gets a second, so no day is lost to another day's
// editions: due positions first (the scheduled release before the rest), then
// upcoming, then past. The room left goes to the due series' further editions.
// counts is the uncapped size of each segment: it, and never the editions a
// caller picked, decides what is measured, so Quota and Assemble agree.
func (p CastPlan) fitHost(counts, kept []int) {
	if p.host == nil || p.host.items <= 0 {
		return
	}
	var due, later []int
	for _, scheduled := range []bool{true, false} {
		for _, i := range p.host.order {
			if i < len(kept) && !p.Segments[i].Deferred && p.Segments[i].scheduled() == scheduled {
				due = append(due, i)
			}
		}
	}
	for _, i := range p.host.order {
		if i < len(kept) && p.Segments[i].Deferred {
			later = append(later, i)
		}
	}

	items, bytes := p.host.items, p.host.bytes
	taken := make([]int, len(kept))
	take := func(i int) bool {
		if taken[i] >= kept[i] || items == 0 {
			return false
		}
		size := p.Segments[i].size(counts[i], taken[i])
		if size > bytes {
			return false
		}
		items, bytes = items-1, bytes-size
		taken[i]++
		return true
	}
	// A cap too small for anything on screen (or, with nothing due, anything at
	// all) bounds nothing: an empty list would be answered as accepted, while
	// the player refusing the list keeps what it is showing.
	first := due
	if len(first) == 0 {
		first = later
	}
	for _, i := range append(due, later...) {
		take(i)
	}
	if !slices.ContainsFunc(first, func(i int) bool { return taken[i] > 0 }) {
		return
	}
	for _, i := range due {
		for taken[i] > 0 && take(i) {
		}
	}
	copy(kept, taken)
}

// size is the bytes the j-th item of a segment adds to the document, its comma
// included. A segment showing one of several editions is measured at the
// largest, whichever is picked.
func (s CastSegment) size(count, j int) int {
	if s.Item != nil {
		return itemSize(*s.Item)
	}
	if count > 1 && j < len(s.Group.Editions) {
		return itemSize(s.Group.Editions[j])
	}
	largest := itemSize(s.Group.Representative)
	for _, edition := range s.Group.Editions {
		largest = max(largest, itemSize(edition))
	}
	return largest
}

// itemSize over-counts rather than under-counts: encoding/json escapes <, > and
// & where the player's own serialization does not.
func itemSize(item dp1playlist.PlaylistItem) int {
	raw, err := json.Marshal(mapDeviceLocalSources([]dp1playlist.PlaylistItem{item})[0])
	if err != nil {
		return 0
	}
	return len(raw) + 1
}
