package dp1

import (
	"encoding/json"
	"slices"
	"strconv"
	"time"

	"github.com/display-protocol/dp1-go/displayat"
	dp1playlist "github.com/display-protocol/dp1-go/playlist"
)

// Select first, then expand (feral-file/ffos-user#558).
//
// A playlist is published unexpanded: one item per series. Which of those
// items are on screen is a `displayAt` question (DP-1 §3.5) and has to be
// answered on that unexpanded list, before a single edition is fetched.
// Expanding first and capping the result cut the list before the schedule
// ever saw it, so a Daily playlist with large series on other days played an
// old day. Every path that sends a playlist to the player therefore resolves
// through this selection: an item that is not due is carried through exactly
// as published, costs no catalog call and counts against no limit.

// DueItems reports, per item, whether DP-1 §3.5 puts it on screen at now:
// items without `displayAt`, plus the latest cohort already reached. loc
// resolves timezone-less values and must be the zone the native player is
// given its activation times in.
func DueItems(items []dp1playlist.PlaylistItem, now time.Time, loc *time.Location) []bool {
	// Index-keyed stand-ins, so the library's filtered answer maps back to
	// positions whatever the real items' ids are (they may repeat or be empty).
	keyed := make([]dp1playlist.PlaylistItem, len(items))
	for i, item := range items {
		keyed[i] = dp1playlist.PlaylistItem{ID: strconv.Itoa(i), DisplayAt: item.DisplayAt}
	}
	due := make([]bool, len(items))
	for _, item := range displayat.ComputeActiveSet(&dp1playlist.Playlist{Items: keyed}, now, loc) {
		if i, err := strconv.Atoi(item.ID); err == nil && i >= 0 && i < len(due) {
			due[i] = true
		}
	}
	return due
}

// EditionStore is the offline copy of the catalog's edition answers, read when
// the catalog cannot be asked. It holds the answer as the catalog sent it, so
// an offline resolve decodes the same bytes an online one did.
type EditionStore interface {
	CachedSeriesEditions(playlistID, itemID string) (json.RawMessage, error)
	// HasReplayableItem reports whether any of sources has a capture on disk.
	// An answer lists every edition of a series; a download holds only what
	// fit under its ceiling (keepReplayable).
	HasReplayableItem(sources ...string) bool
}

// SetEditionStore wires the offline edition cache. Set once before the first
// resolve; nil leaves the catalog as the only source.
func SetEditionStore(d DP1, store EditionStore) {
	if impl, ok := d.(*dp1); ok {
		impl.editions = store
	}
}

// SetScheduleClock replaces the clock and zone the due selection reads. Tests
// pin them; production keeps the defaults New installs.
func SetScheduleClock(d DP1, now func() time.Time, loc func() *time.Location) {
	if impl, ok := d.(*dp1); ok {
		impl.now, impl.location = now, loc
	}
}

func (d *dp1) due(items []dp1playlist.PlaylistItem) []bool {
	return DueItems(items, d.now(), d.location())
}

// downloadOrder is the order an offline download works through a playlist: the
// items on screen now in document order, then the upcoming ones soonest first.
// With includePast the already-shown days follow, newest first.
func downloadOrder(items []dp1playlist.PlaylistItem, now time.Time, loc *time.Location, includePast bool) []int {
	due := DueItems(items, now, loc)
	var order, upcoming, past []int
	at := make([]time.Time, len(items))
	for i, item := range items {
		if due[i] {
			order = append(order, i)
			continue
		}
		if item.DisplayAt != nil {
			at[i] = displayat.Parse(*item.DisplayAt, loc).Resolved
		}
		if at[i].After(now) {
			upcoming = append(upcoming, i)
		} else {
			past = append(past, i)
		}
	}
	slices.SortStableFunc(upcoming, func(a, b int) int { return at[a].Compare(at[b]) })
	order = append(order, upcoming...)
	if includePast {
		slices.SortStableFunc(past, func(a, b int) int { return at[b].Compare(at[a]) })
		order = append(order, past...)
	}
	return order
}

// HasScheduledSeries reports whether items carry both a schedule and a series:
// the one shape where a later cutover still has editions to fetch.
func HasScheduledSeries(items []dp1playlist.PlaylistItem) bool {
	if !hasSeriesItems(items) {
		return false
	}
	for _, item := range items {
		if item.DisplayAt != nil {
			return true
		}
	}
	return false
}
