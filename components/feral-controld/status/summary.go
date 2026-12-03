package status

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"strings"
	"sync"

	dp1playlist "github.com/display-protocol/dp1-go/playlist"

	"github.com/feral-file/ffos-user/components/feral-controld/mediahealth"
)

// PlaylistSummary identifies the playlist a player status describes without
// carrying its items (feral-file/feral-file#3597, step 2). It is present in
// both status forms; in the summary form it stands in for `items`.
type PlaylistSummary struct {
	// ID is the playlist document's id, empty when it has none.
	ID string `json:"id"`
	// ItemCount is the length of the list the device reports (after content
	// policy, series expansion and any device-side narrowing), which is the
	// list getPlaylistItems pages through.
	ItemCount int `json:"itemCount"`
	// ItemsDigest identifies that ordered list, sources included; see
	// ItemsDigest. It keys getPlaylistItems.
	ItemsDigest string `json:"itemsDigest"`
	// ItemIdsDigest identifies the same works in the same order, ignoring a
	// source that changed under a stable id; see ItemIdsDigest.
	ItemIdsDigest string `json:"itemIdsDigest"`
	// HealthRevision changes whenever a page of getPlaylistItems would read
	// differently: any item's media health, or any member of any item (a
	// title refreshed under the same id and source included). A controller
	// re-reads the pages it is showing when it changes. Compare it for
	// equality only: it is held in memory and restarts with the daemon (a
	// controller sees the new run as a new `ep` on its sealed notifications).
	HealthRevision uint64 `json:"healthRevision"`
}

// ItemsDigest identifies an ordered item list: base64url without padding of
// the SHA-256 of, for each item in order, its id (empty when it has none), a
// newline, its source, and a newline.
//
// It is computed from the list with the real `source`, before the status
// blanks it, so a controller can compute the same value from the document it
// sent and compare one string instead of every item. Two lists with the same
// digest are the same list in the same order. A list the device filtered,
// expanded or reordered gets a different digest, which is the answer
// today's item-by-item comparison gives.
//
// WIRE CONTRACT: ff-app (and any other controller) reproduces this byte for
// byte; status/testdata/items-digest-vectors.json pins it. The newline
// framing is unambiguous for real lists: a DP-1 item id (a UUID) and a source
// URL are not expected to contain a raw newline. Nothing enforces that, but
// a collision needs a list crafted to collide, and costs only that
// controller's own view of whether its list is the one on screen; the
// digest authorizes nothing.
func ItemsDigest(items []dp1playlist.PlaylistItem) string {
	h := sha256.New()
	for i := range items {
		_, _ = io.WriteString(h, items[i].ID)
		_, _ = io.WriteString(h, "\n")
		_, _ = io.WriteString(h, items[i].Source)
		_, _ = io.WriteString(h, "\n")
	}
	return base64.RawURLEncoding.EncodeToString(h.Sum(nil))
}

// ItemIdsDigest identifies "the same works in the same order": base64url
// without padding of the SHA-256 of, for each item in order, `i:<id>` LF
// when its id, trimmed, is not empty, and `s:<source>` LF otherwise.
//
// Why a second digest: ItemsDigest covers every source, and a signed source
// URL legitimately rotates its token between pushes (a playlist refresh can
// re-fetch the same works with new tokens). A controller that asks "is this
// still the list I was showing, the jump I queued still valid?" compares by
// id, as ff-app's samePlayingDocument does: a trimmed, non-blank id against
// the same; with no id on either side, the source. ItemsDigest still keys
// getPlaylistItems, where the exact list matters.
//
// The `i:`/`s:` prefix keeps an id-less item from matching an item whose id
// happens to equal its source. Same newline framing caveat as ItemsDigest.
//
// WIRE CONTRACT: reproduced byte for byte by controllers; pinned by
// status/testdata/items-digest-vectors.json.
func ItemIdsDigest(items []dp1playlist.PlaylistItem) string {
	h := sha256.New()
	for i := range items {
		if id := strings.TrimSpace(items[i].ID); id != "" {
			_, _ = io.WriteString(h, "i:")
			_, _ = io.WriteString(h, id)
		} else {
			_, _ = io.WriteString(h, "s:")
			_, _ = io.WriteString(h, items[i].Source)
		}
		_, _ = io.WriteString(h, "\n")
	}
	return base64.RawURLEncoding.EncodeToString(h.Sum(nil))
}

// Summarize fills the members both status forms carry: PlaylistSummary,
// CurrentItem and CurrentItemHealth. It must run while ps.Items still holds
// the real sources (before lightweightPlayerStatus blanks them), because the
// digest covers them.
//
// The three fields are controld-owned, like SignatureStatus: whatever the
// reply carried is replaced. Nothing playing (no item list) leaves
// PlaylistSummary nil, which encodes as `null`.
func Summarize(ps *PlayerStatus, currentHealth *mediahealth.ItemHealth, healthRevision uint64) {
	ps.PlaylistSummary = nil
	ps.CurrentItem = nil
	ps.CurrentItemHealth = nil
	if ps.Items == nil {
		return
	}
	items := *ps.Items
	summary := &PlaylistSummary{ItemCount: len(items), ItemsDigest: ItemsDigest(items), ItemIdsDigest: ItemIdsDigest(items), HealthRevision: healthRevision}
	if ps.Playlist != nil {
		summary.ID = ps.Playlist.ID
	}
	ps.PlaylistSummary = summary
	if ps.Index == nil || *ps.Index < 0 || *ps.Index >= len(items) {
		return
	}
	current := items[*ps.Index]
	current.Source = "" // same egress rule as every status item
	ps.CurrentItem = &current
	if currentHealth != nil {
		h := *currentHealth
		ps.CurrentItemHealth = &h
	}
}

// SummaryForm returns a copy of a full status in the summary form: the same
// body without the item list, its index-aligned media health and the
// playlist document. The copy is shallow; ps is not modified.
//
// LOCKSTEP: statusform.Summary is the same projection over JSON, used by the
// sealing layer; TestSummaryForm_MatchesStatusformSummary pins the two
// together.
func SummaryForm(ps *PlayerStatus) *PlayerStatus {
	if ps == nil {
		return nil
	}
	out := *ps
	out.Items = nil
	out.MediaHealth = nil
	out.Playlist = nil
	return &out
}

// healthRevision is the counter behind PlaylistSummary.HealthRevision. The
// poller observes every round's list and health, and the counter rises when
// either differs from the last round's. checkStatus and getPlaylistItems read
// it and never bump it, so the value a page carries is the one the pushes
// carry: a controller re-reads its pages when the pushed value changes.
//
// "The list" is every member of every item, not the two identity digests: a
// playlist refresh can change a title or an artist under the same ids and
// sources, which changes what getPlaylistItems returns and neither digest.
// In the summary form nothing else in the body would change then, so without
// this the controller would not even receive a push.
type healthRevision struct {
	mu   sync.Mutex
	rev  uint64
	last [sha256.Size]byte
}

// observe records one round's list and health and returns the current
// revision.
func (r *healthRevision) observe(items []dp1playlist.PlaylistItem, health []mediahealth.ItemHealth) uint64 {
	h := sha256.New()
	// Both are plain data; an encoding failure cannot happen. If it did,
	// bumping is the safe answer: a spurious re-read costs a page, a missed
	// one shows a stale row.
	err := json.NewEncoder(h).Encode(items)
	_, _ = h.Write([]byte{0})
	if healthErr := json.NewEncoder(h).Encode(health); healthErr != nil {
		err = healthErr
	}
	var key [sha256.Size]byte
	copy(key[:], h.Sum(nil))

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.rev == 0 || key != r.last || err != nil {
		r.rev++
		r.last = key
	}
	return r.rev
}

func (r *healthRevision) current() uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.rev
}

// HealthRevision returns the poller's current media-health revision, for the
// command router's checkStatus and getPlaylistItems replies. Package-level
// and type-asserted, like SetItemHealthSource, so the Poller interface and
// its mocks stay untouched; any other Poller answers 0.
func HealthRevision(p Poller) uint64 {
	if concrete, ok := p.(*poller); ok {
		return concrete.healthRevision.current()
	}
	return 0
}
