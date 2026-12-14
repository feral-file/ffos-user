package dp1

import (
	"context"
	"encoding/json"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"

	dp1playlist "github.com/display-protocol/dp1-go/playlist"
	"go.uber.org/zap"
)

// SeriesPlaybackMode is a seriesRegistry item's own stated intent, or a
// device's override of it: which of a series' editions a display request actually
// carries. Not part of DP-1 core (display-protocol/dp1#55 does not define
// it) and not a dp1-go field — read from the raw document bytes by
// readItemSeriesPlaybackModes, ahead of a proposal (feral-file/ffos-user#425).
type SeriesPlaybackMode string

const (
	// SeriesPlaybackFirst displays only the series' representative edition.
	SeriesPlaybackFirst SeriesPlaybackMode = "first"
	// SeriesPlaybackFull displays every edition the catalog returned.
	SeriesPlaybackFull SeriesPlaybackMode = "full"
	// SeriesPlaybackRandom picks one genuinely random edition at display time
	// for a multi_unique series (NarrowEditions); FF1 still has no
	// re-roll-per-loop behavior, so the pick is made once per display request, not once
	// per loop iteration — see NarrowEditions' doc.
	SeriesPlaybackRandom SeriesPlaybackMode = "random"
)

// ParseSeriesPlaybackMode validates s against the three modes above. Used
// both for a document's own per-item field and for a controller's
// setSeriesPlayback request, so an unrecognized string — a future mode this
// build does not know — is rejected the same way in both places rather than
// silently falling through to a default.
func ParseSeriesPlaybackMode(s string) (SeriesPlaybackMode, bool) {
	switch SeriesPlaybackMode(s) {
	case SeriesPlaybackFirst, SeriesPlaybackFull, SeriesPlaybackRandom:
		return SeriesPlaybackMode(s), true
	default:
		return "", false
	}
}

// ResolveSeriesPlaybackMode decides which mode a series item actually displays
// in. device is the owner's device-level setting (nil means "follow the
// document" — the nullable, absent-is-distinguishable-from-first state
// required by feral-file/ffos-user#425); document is the item's own stated
// seriesPlayback, read from the raw bytes by readItemSeriesPlaybackModes.
//
// device wins when set, exactly like the existing device-level duration
// override (dp1playlist.DisplayPrefs): a configured device setting is the
// viewer's explicit choice and takes priority over what the publisher asked
// for. When device is nil, the document's own stated mode is authoritative.
// When NEITHER states anything, the default is SeriesPlaybackFull — the
// behavior every series.go caller already has today (feral-file/ffos-user#421),
// so content published before this field existed keeps displaying exactly as it
// does now (owner decision, 2026-10-30).
func ResolveSeriesPlaybackMode(document, device *SeriesPlaybackMode) SeriesPlaybackMode {
	if device != nil {
		return *device
	}
	if document != nil {
		return *document
	}
	return SeriesPlaybackFull
}

// NarrowEditions returns the editions a display request in mode actually carries.
// full display requests every catalog edition; first always narrows to representative
// — the series item's OWN declared edition (dp1/series.go: "its own `source`
// is one representative edition"), not editions[0]. The catalog's ordering
// has no guarantee of matching what the document itself named as
// representative (feralfile-bot F1, 2026-10-30), so first must use
// representative directly rather than slicing the catalog's answer.
//
// random narrows to ONE genuinely randomly-picked edition out of the full
// editions slice (randomEdition) when artworkModel.hasDistinctEditions() —
// there is an actual choice to make — and otherwise falls back to
// representative exactly like first, since a single/multi series' editions
// are not distinguishable to begin with. This supersedes AC4 of
// feral-file/ffos-user#425 ("random has nothing to randomize AT CAST TIME,"
// because FF1 had no re-roll-per-loop behavior): a re-roll on every loop
// iteration is still out of reach without player-side changes, but a
// genuinely random PICK made once, at display/narrow time, is both possible and
// now wanted (owner decision, 2026-11-06). random is still stored and
// returned as its own value everywhere else — only this narrowing step acts
// on it.
//
// full is itself gated by artworkModel.hasDistinctEditions(): the full/first
// config only has a real choice to make for a `multi_unique` series, whose
// editions are genuinely different artworks. A `single` (1/1) series has
// only ever the one artwork, and a `multi` series' editions are identical
// copies of one artwork, so both narrow to the representative regardless of
// mode — displaying N identical copies under `full` shows nothing a viewer
// could tell apart from displaying one (owner decision, 2026-11-06). An empty
// or unrecognized artworkModel (the catalog did not state it) is NOT
// narrowed this way — see hasDistinctEditions' doc.
//
// The representative itself still carries the document's series marker
// (contract.seriesId, no tokenId) — it IS the series item, unmodified — so
// emitting it as-is would still satisfy isSeriesItem. clearSeriesMarker
// strips that marker from the copy returned here, never from representative
// itself, so a later re-entry into Process built from this output (a
// setSeriesPlayback re-display, a recently-played replay) is never re-read as
// an unresolved series (feralfile-bot F4, 2026-10-30).
func NarrowEditions(mode SeriesPlaybackMode, artworkModel SeriesArtworkModel, representative dp1playlist.PlaylistItem, editions []dp1playlist.PlaylistItem) []dp1playlist.PlaylistItem {
	switch {
	case mode == SeriesPlaybackFull && artworkModel.hasDistinctEditions():
		return editions
	case mode == SeriesPlaybackRandom && artworkModel.hasDistinctEditions() && len(editions) > 0:
		return []dp1playlist.PlaylistItem{clearSeriesMarker(randomEdition(editions))}
	default:
		return []dp1playlist.PlaylistItem{clearSeriesMarker(representative)}
	}
}

// randomEdition picks one edition out of editions uniformly at random.
// editions is never empty at this call site (NarrowEditions guards len(editions)
// > 0 before calling it).
//
// Randomness source: math/rand/v2's top-level N functions (rand.IntN here),
// which since Go 1.22 are backed by a process-global ChaCha8 source that
// self-seeds from the OS CSPRNG on first use — no explicit seeding needed,
// and safe for concurrent callers. This is a accept-time pick, not a
// cryptographic one, but there is no reason to prefer a weaker, manually
// seeded source over the runtime's own default.
func randomEdition(editions []dp1playlist.PlaylistItem) dp1playlist.PlaylistItem {
	//nolint:gosec // G404: this picks which artwork edition to display, not a security decision; math/rand/v2's self-seeded source is sufficient.
	return editions[rand.IntN(len(editions))]
}

// clearSeriesMarker returns a copy of item with its seriesRegistry series
// marker (contract.seriesId) cleared. Provenance and Contract are replaced
// wholesale rather than edited through their shared pointers, so the
// caller's own representative — kept inside ResolvedSeriesGroup for a later
// re-narrow under a different mode — is never mutated by this.
func clearSeriesMarker(item dp1playlist.PlaylistItem) dp1playlist.PlaylistItem {
	if item.Provenance == nil || item.Provenance.Contract == nil || item.Provenance.Contract.SeriesID == nil {
		return item
	}
	provenance := *item.Provenance
	contract := *item.Provenance.Contract
	contract.SeriesID = nil
	provenance.Contract = &contract
	item.Provenance = &provenance
	return item
}

// SeriesGroupKey identifies one series for grouping and caching purposes:
// contract chain + address + seriesId, NOT seriesId alone. A numeric seriesId
// is only unique within one contract — feralfile-bot's F1 evidence on
// ff-player#320 was exactly two different contracts sharing one numeric
// seriesId being collapsed together (AC8 of feral-file/ffos-user#425).
//
// ChainID is the network the document names (DP-1 v1.2.0 contract.chainId),
// "" when it names none. Chain is only a family: one address can hold a
// different contract on each EVM network, so two series that differ in
// chainId alone are two series (dp1#69). An absent chainId is never filled
// in with a default network; such a series keys on the family as before.
type SeriesGroupKey struct {
	Chain    string
	ChainID  string
	Address  string
	SeriesID dp1playlist.SeriesID
}

// seriesGroupKey builds item's group key from its provenance contract. ok is
// false when the item carries no seriesId at all (isSeriesItem already
// guarantees this for every item this package expands, but the helper stays
// total so a caller never has to re-check isSeriesItem first).
func seriesGroupKey(item dp1playlist.PlaylistItem) (SeriesGroupKey, bool) {
	if item.Provenance == nil || item.Provenance.Contract == nil {
		return SeriesGroupKey{}, false
	}
	contract := item.Provenance.Contract
	if contract.SeriesID == nil {
		return SeriesGroupKey{}, false
	}
	chainID, _ := contract.Network()
	return SeriesGroupKey{Chain: contract.Chain, ChainID: chainID, Address: contract.Address, SeriesID: *contract.SeriesID}, true
}

// unresolvedSeriesGroup wraps a series item the walk could not expand — the
// catalog is unreachable, holds nothing for it, or the budget is spent — as
// its own one-edition group, rather than a plain Item segment. A plain Item
// would carry the document's series marker (contract.seriesId) straight
// through Narrow untouched: harmless for a display request built fresh from a real
// document, but not for commandrouter's internal rebuild (recastForMode),
// which feeds Narrow's own output back into Process as a new dp1_call — a
// marker-carrying item there still satisfies isSeriesItem, so it is resolved
// a second time, and because that rebuild's JSON round trip has already
// dropped the document's un-typed seriesPlayback field, the second
// resolution silently defaults to full instead of the original mode
// (feralfile-bot F5, 2026-11-02).
//
// The marker is stripped HERE, unconditionally, rather than left to
// NarrowEditions' per-mode clearSeriesMarker call: this representative IS
// the one and only "edition" regardless of which mode it is later narrowed
// under (there is no catalog data to pick a different edition from), so
// full and first/random show identical content either way — unlike a
// GENUINELY resolved group, where full's whole point is to show editions
// the catalog returned, not the representative. Clearing only for
// first/random (the first attempt at this fix, feralfile-bot F1 pass 1 on
// this fix, 2026-11-02) left full's narrow still marker-carrying, which is
// the branch's own documented DEFAULT mode when neither the document nor
// the device states one — so a plan mixing this fallback with a genuinely
// resolved sibling (tracked because of that sibling) still re-triggered the
// synchronous catalog retry on every recast under the common case
// (feralfile-bot F1 pass 2 on this fix, 2026-11-02).
//
// Resolved is deliberately left false (the zero value): this group has no
// real catalog data behind it, only the one item it was given, and
// CastPlan.HasSeriesGroups must not count a LONE one of these as something
// worth tracking for a later re-display — see that method's doc.
func unresolvedSeriesGroup(item dp1playlist.PlaylistItem, documentMode *SeriesPlaybackMode) *ResolvedSeriesGroup {
	representative := clearSeriesMarker(item)
	group := &ResolvedSeriesGroup{
		Representative: representative,
		Editions:       []dp1playlist.PlaylistItem{representative},
		DocumentMode:   documentMode,
	}
	// seriesGroupKey reads Contract.SeriesID, which the cleared copy above
	// no longer has — it must run against the original, marker-carrying
	// item to still identify this group correctly.
	if key, ok := seriesGroupKey(item); ok {
		group.Key = key
	}
	return group
}

// ResolvedSeriesGroup is one series item's resolved expansion: its identity,
// the document's own stated mode (nil if absent or unrecognized), the series
// item itself (Representative — what first/random actually display, per
// NarrowEditions' doc), and the FULL edition set the catalog returned — kept
// un-narrowed so a later device setting change can re-narrow it
// (CastPlan.Narrow) without a second catalog round trip (AC5 of
// feral-file/ffos-user#425).
//
// Resolved is true only when the catalog actually answered for this series —
// false for unresolvedSeriesGroup's fallback, whose "editions" is just the
// one item itself. CastPlan.HasSeriesGroups reads this to decide whether a
// display request is worth caching for a later re-narrow; Narrow and NarrowEditions do
// not care and treat both the same way.
type ResolvedSeriesGroup struct {
	Key            SeriesGroupKey
	DocumentMode   *SeriesPlaybackMode
	Representative dp1playlist.PlaylistItem
	Editions       []dp1playlist.PlaylistItem
	Resolved       bool
	// ArtworkModel is the catalog's own `series.artworkModel` for this
	// group — empty for unresolvedSeriesGroup, which has no catalog answer
	// to read it from. NarrowEditions treats empty the same as an
	// unrecognized value: see SeriesArtworkModel.hasDistinctEditions.
	ArtworkModel SeriesArtworkModel
	// Answer is the catalog's raw editions answer behind this group, nil when
	// there is none. The offline-cache download stores it as it is.
	Answer json.RawMessage
	// fromCache marks editions read from the offline edition cache because
	// the catalog could not be asked.
	fromCache bool
}

// CastSegment is one position in a playlist as resolveSeriesCastPlan walked
// it: either an ordinary item carried through unchanged, or a series group
// kept unflattened. Exactly one of Item/Group is set.
type CastSegment struct {
	Item  *dp1playlist.PlaylistItem
	Group *ResolvedSeriesGroup
	// Deferred marks an item that is not on screen yet (or any more), carried
	// as published: unexpanded, and outside the cast item cap.
	Deferred bool
}

// CastPlan is what one display request resolved, in playlist order. Narrow rebuilds the
// actual item list to send for a given device setting; a plan with no
// series groups at all narrows to exactly the original items. maxItems is
// applied by Narrow itself, not while the plan is built: Segments carries
// every item the resolve walk saw, regardless of how many a given mode
// narrows to, so a later re-narrow under a DIFFERENT mode (full, after an
// earlier first) still has every trailing segment to work with (feralfile-
// bot F3, 2026-10-30). The zero value (maxItems 0) narrows unbounded.
type CastPlan struct {
	Segments []CastSegment
	maxItems int
	// host bounds the whole list, deferred items included (hostbudget.go).
	host *hostBudget
}

// WithCap returns the plan bounded to maxItems due items. resolveSeriesCastPlan
// sets the cap itself; this is for a test outside this package that builds a
// plan by hand and needs the capped shape.
func (p CastPlan) WithCap(maxItems int) CastPlan {
	p.maxItems = maxItems
	return p
}

// HasSeriesGroups reports whether this plan carries any GENUINELY RESOLVED
// series group — commandrouter's rememberSeriesCast reads this to decide
// whether a display request is worth caching for a later, network-free re-narrow
// (CastPlan.Narrow) when the device setting changes.
//
// An unresolved fallback (unresolvedSeriesGroup: Resolved false) does not
// count, even though it is a Group segment: it carries no real catalog data
// to re-narrow, so caching it buys nothing, and caching it was actively
// harmful (feralfile-bot F1 on this fix, 2026-11-02) — a display request with no OTHER
// resolved group would then be remembered as "tracked", so a later
// setSeriesPlayback call would re-enter recastForMode's rebuild-and-Process
// path instead of no-opping, and for the (default) full mode that rebuild's
// item still carries the series marker, re-triggering a synchronous catalog
// retry inside the command handler — exactly the blocking round trip the
// cache exists to avoid. A plan that mixes a resolved group with an
// unresolved one is unaffected: the resolved group alone makes it worth
// tracking, and the unresolved one's marker is already stripped at
// construction (unresolvedSeriesGroup), so Narrow/NarrowEditions never
// re-trigger a catalog call for it regardless of which mode it narrows
// under.
func (p CastPlan) HasSeriesGroups() bool {
	for _, seg := range p.Segments {
		if seg.Group != nil && seg.Group.Resolved {
			return true
		}
	}
	return false
}

// Narrow flattens the plan into the item list to actually display under device
// (the current device-level setting; nil means "follow each group's own
// document mode"). Every group resolves independently: two series in the
// same playlist can carry different document modes, and only an EXPLICIT
// device override applies identically to all of them.
//
// maxItems is applied HERE, not while the plan was built — see CastPlan's
// doc — so each flatten independently caps at the same result length a
// direct expansion would, whichever mode it narrows to.
func (p CastPlan) Narrow(device *SeriesPlaybackMode) []dp1playlist.PlaylistItem {
	parts := make([][]dp1playlist.PlaylistItem, len(p.Segments))
	for i, seg := range p.Segments {
		if seg.Item != nil {
			parts[i] = []dp1playlist.PlaylistItem{*seg.Item}
		} else {
			mode := ResolveSeriesPlaybackMode(seg.Group.DocumentMode, device)
			parts[i] = NarrowEditions(mode, seg.Group.ArtworkModel, seg.Group.Representative, seg.Group.Editions)
		}
	}
	return p.Assemble(parts)
}

// Assemble joins each segment's chosen items (parts[i] belongs to
// Segments[i]) into the list to send, applying the cast item cap (allot).
// Exported for playlist-refresher, which chooses random editions itself and
// must cap exactly as Narrow does.
func (p CastPlan) Assemble(parts [][]dp1playlist.PlaylistItem) []dp1playlist.PlaylistItem {
	counts := make([]int, min(len(parts), len(p.Segments)))
	for i := range counts {
		counts[i] = len(parts[i])
	}
	items := make([]dp1playlist.PlaylistItem, 0, len(p.Segments))
	for i, n := range p.allot(counts) {
		items = append(items, parts[i][:n]...)
	}
	return mapDeviceLocalSources(items) // catalog editions are an exit too (devicelocal.go)
}

// Quota is how many items each segment keeps when the plan is narrowed under
// device. A caller that walks the narrowed list by position needs it before
// the list exists: the cap can shorten a segment that others still follow.
func (p CastPlan) Quota(device *SeriesPlaybackMode) []int {
	counts := make([]int, len(p.Segments))
	for i, seg := range p.Segments {
		counts[i] = 1
		if seg.Group != nil {
			mode := ResolveSeriesPlaybackMode(seg.Group.DocumentMode, device)
			counts[i] = narrowedCount(mode, seg.Group.ArtworkModel, seg.Group.Editions)
		}
	}
	return p.allot(counts)
}

// allot applies the cast item cap and then the host's caps (fitHost) to
// counts[i], the size of Segments[i]. Only due segments count against the item
// cap; a deferred one is left out only when the host cannot hold the list, so a
// later day is never lost to an earlier day's size. The scheduled release takes the cap
// before the items without displayAt: if they could spend it all first, the
// release would leave the list and the player would show an older day.
func (p CastPlan) allot(counts []int) []int {
	kept := slices.Clone(counts)
	defer p.fitHost(counts, kept)
	if p.maxItems <= 0 {
		return kept
	}
	left := p.maxItems
	for _, scheduled := range []bool{true, false} {
		for i := range kept {
			if seg := p.Segments[i]; !seg.Deferred && seg.scheduled() == scheduled {
				kept[i] = min(kept[i], left)
				left -= kept[i]
			}
		}
	}
	return kept
}

// scheduled reports whether the segment's published item carries displayAt.
func (s CastSegment) scheduled() bool {
	if s.Item != nil {
		return s.Item.DisplayAt != nil
	}
	return s.Group.Representative.DisplayAt != nil
}

// RandomGroupPick is one SeriesPlaybackRandom group's resolved edition, as
// it actually ended up in a Narrow(device) call's own returned items —
// never re-derived by a second call to NarrowEditions/randomEdition, which
// would roll a DIFFERENT pick than the one already accepted and on screen.
// See RandomPicksFromNarrowed.
type RandomGroupPick struct {
	Key          SeriesGroupKey
	Source       string
	ArtworkModel SeriesArtworkModel
	// Seq is the display request's own monotonic acceptance order (commandrouter's
	// h.lastSeriesCast.seq at the moment this pick's display was accepted),
	// filled in by the caller after RandomPicksFromNarrowed returns — this
	// function has no display request-ordering concept of its own. playlist-refresher
	// compares it against whatever it already holds for the same Key
	// before overwriting, so two display requests of the same group that settle out
	// of order can never let the older one's push win over the newer
	// (run-reviewer consolidated F3 on feral-file/ffos-user#459's accept-time
	// push fix, 2026-11-16).
	Seq uint64
}

// narrowedCount reports how many items NarrowEditions(mode, artworkModel,
// _, editions) returns, without picking a random edition — RandomPicksFromNarrowed
// needs this to stay in lockstep with Narrow's own per-segment item count
// while walking an already-narrowed item list. Mirrors NarrowEditions' own
// two outcomes: full on a distinct-editions group returns every edition,
// and every other case (first, random, or full/random on a single/multi
// group) returns exactly one item (the representative or, for random, the
// one picked edition).
func narrowedCount(mode SeriesPlaybackMode, artworkModel SeriesArtworkModel, editions []dp1playlist.PlaylistItem) int {
	if mode == SeriesPlaybackFull && artworkModel.hasDistinctEditions() {
		return len(editions)
	}
	return 1
}

// RandomPicksFromNarrowed re-derives, from items a PRIOR p.Narrow(device)
// call already returned, the edition each SeriesPlaybackRandom
// distinct-editions group in p actually resolved to — the exact value a
// display is about to put, or already put, on screen. It does NOT call Narrow
// or NarrowEditions itself: randomEdition is genuinely random, so a second
// call would roll a different pick than the one items already carries, and
// the whole point here is to recover what WAS chosen, not choose again.
//
// items must be exactly p.Narrow(device)'s own return value for the SAME
// device — this walks p.Segments and items in the identical lockstep order
// Narrow built them in (via narrowedCount), so a mismatched items/device
// pair silently reads the wrong positions. Callers that already called
// Narrow (handler.go's display path, recastForMode) have both values on hand
// already; this just avoids a second, re-rolling pass over the same plan.
//
// Exists for feral-file/ffos-user#459, F6 reopened: playlist-refresher's
// own stable-pick memory only ever learns of a newer display's random choice
// by reading the live display on its next periodic tick — a read that is
// itself skipped whenever the group's PREVIOUSLY remembered pick is
// content-policy-withheld (narrowStable's rememberedWithheld guard,
// feralfile-bot F8, 2026-11-13), silently reverting a legitimate newer
// display's choice back to the withheld one. Pushing the pick this function
// recovers straight into that memory at display-acceptance time (see
// commandrouter's use of playlist-refresher's AcceptedPickRecorder) closes
// that gap at the source, rather than teaching the live-display check to
// tell the two cases apart.
func (p CastPlan) RandomPicksFromNarrowed(device *SeriesPlaybackMode, items []dp1playlist.PlaylistItem) []RandomGroupPick {
	var picks []RandomGroupPick
	idx := 0
	quota := p.Quota(device)
	for i, seg := range p.Segments {
		if idx >= len(items) {
			break
		}
		n := quota[i]
		if seg.Item != nil || n == 0 {
			idx += n
			continue
		}
		mode := ResolveSeriesPlaybackMode(seg.Group.DocumentMode, device)
		// seg.Group.Resolved excludes unresolvedSeriesGroup's catalog-
		// failure fallback (ArtworkModel left at its zero value "", which
		// hasDistinctEditions() treats as true BY DESIGN for the displaying
		// decision — see that method's own doc — but which is not a real
		// random choice: Editions is just [representative], one item,
		// behind no actual catalog data). Without this, a transient
		// catalog error on ANY later display of an already-resolved,
		// genuinely random group reported a "pick" for the representative
		// and, tagged with a newer Seq than the real remembered pick,
		// unconditionally overwrote it in playlist-refresher's memory —
		// corrupting the very pick this fix exists to protect, with no
		// setSeriesPlayback change involved at all (run-reviewer
		// consolidated F1 on pass 5 of this fix, 2026-11-16).
		if seg.Group.Resolved && mode == SeriesPlaybackRandom && seg.Group.ArtworkModel.hasDistinctEditions() && len(seg.Group.Editions) > 0 {
			picks = append(picks, RandomGroupPick{
				Key:          seg.Group.Key,
				Source:       items[idx].Source,
				ArtworkModel: seg.Group.ArtworkModel,
			})
		}
		idx += n
	}
	return picks
}

// Full flattens the plan the way expandSeriesItems already does for the
// offline-cache download path (feral-file/ffos-user#455, #453): every group
// contributes its FULL edition set, unconditionally — never narrowed by
// ArtworkModel.hasDistinctEditions() the way Narrow's default case would
// (which collapses a single/multi group to its representative alone). This
// is deliberate: offline caching must keep expanding every series in full,
// unaffected by seriesPlayback or device mode (docs/api-design.md,
// feral-file/ffos-user#446's own accepted scope) — only the DISPLAY/narrow
// decision (Narrow) is mode-aware, never what gets downloaded.
//
// The group's own Representative is appended too, when its Source is not
// already one of Editions' sources. NarrowEditions' default case (first, or
// any mode on a single/multi series) selects Representative verbatim — but
// the catalog's /editions answer only guarantees each edition's OWN source,
// never that the series item's own declared source appears among them
// (feralfile-bot F1, 2026-11-12). Without this, a later offline Narrow could
// select an item whose source was never queued for download, leaving nothing
// playable for a display request this exact scenario was meant to serve.
// unresolvedSeriesGroup already sets Editions to []{Representative}, so the
// source there always matches and nothing is appended twice.
//
// maxItems is applied exactly like Narrow applies it, for the same reason:
// a zero value (the offline-cache path's own uncapped contract) never
// truncates.
func (p CastPlan) Full() []dp1playlist.PlaylistItem {
	items := make([]dp1playlist.PlaylistItem, 0, len(p.Segments))
	for _, seg := range p.Segments {
		if seg.Item != nil {
			items = append(items, *seg.Item)
		} else {
			items = append(items, representativeFirst(seg.Group)...)
		}
		if p.maxItems > 0 && len(items) >= p.maxItems {
			return mapDeviceLocalSources(items[:p.maxItems])
		}
	}
	// Full is an exit as much as Narrow is, and the offline-cache download
	// path takes this one (commandrouter.resolveOfflineCachePlaylist). Every
	// path that builds a plan today hands it items already mapped, so this
	// changes nothing live — but the two flattens of one plan must not be
	// able to disagree about a work's identity, because the offline-cache
	// key is sha256 of the exact source string. Mapping is pure and
	// idempotent, so applying it here costs nothing (feral-file#3599).
	return mapDeviceLocalSources(items)
}

// representativeFirst is a group's whole edition set with the representative's
// source leading. The download queue is bounded by position, and the
// representative is both what `first` shows and what the player shows at a
// day's cutover before the editions arrive, so it must not be what is cut.
func representativeFirst(group *ResolvedSeriesGroup) []dp1playlist.PlaylistItem {
	source := group.Representative.Source
	out := make([]dp1playlist.PlaylistItem, 0, len(group.Editions)+1)
	for i, edition := range group.Editions {
		if edition.Source == source {
			out = append(out, edition)
			out = append(out, group.Editions[:i]...)
			return append(out, group.Editions[i+1:]...)
		}
	}
	out = append(out, clearSeriesMarker(group.Representative))
	return append(out, group.Editions...)
}

// rawPlaylistItem is the subset of one playlist item's own JSON this package
// reads independently of the typed dp1playlist.PlaylistItem decode —
// seriesPlayback is not a dp1-go field (see SeriesPlaybackMode's doc), so it
// is read from the raw bytes directly rather than through the typed struct.
type rawPlaylistItem struct {
	SeriesPlayback *string `json:"seriesPlayback"`
}

// readItemSeriesPlaybackModes reads each item's own seriesPlayback from raw
// — the EXACT bytes the playlist was decoded from — and returns one entry
// per item, nil where the field is absent, unreadable, or not one of the
// three recognized modes. The returned slice always has length n (the
// caller's parsed item count): short of that on a parse failure or a raw
// document that named fewer items, nil beyond n's end never happens.
//
// raw may be nil — an internally rebuilt re-display (setSeriesPlayback's
// re-narrow) has no wire form — in which case every item reads as absent,
// which is correct: there is no document distinct from what controld itself
// just resolved.
//
// Matching is by ARRAY INDEX between raw's `items` and the caller's already-
// parsed playlist.Items, which is only valid when raw is the very bytes that
// parse produced — true at both of this package's real-document call
// sites: commandrouter's static dp1_call branch (via the exported
// ResolveSeriesCastPlan, before any filtering) and ProcessPlaylistURLForCast
// (dp1.go), which passes fetchPlaylist's own raw bytes straight through with
// no filtering either (feral-file/ffos-user#452).
func (d *dp1) readItemSeriesPlaybackModes(raw json.RawMessage, n int) []*SeriesPlaybackMode {
	modes := make([]*SeriesPlaybackMode, n)
	if len(raw) == 0 {
		return modes
	}
	var envelope struct {
		Items []json.RawMessage `json:"items"`
	}
	// Exact member names only, as the typed decode reads them (see
	// stripCaseVariants): otherwise an unknown "itemſ" list or "SeriesPlayback"
	// member would set the mode of an item it does not belong to.
	if err := d.json.Unmarshal(stripCaseVariants(raw, reflect.TypeOf(envelope)), &envelope); err != nil {
		return modes
	}
	for i := 0; i < n && i < len(envelope.Items); i++ {
		var item rawPlaylistItem
		exact := stripCaseVariants(envelope.Items[i], reflect.TypeOf(item))
		if err := d.json.Unmarshal(exact, &item); err != nil || item.SeriesPlayback == nil {
			continue
		}
		if mode, ok := ParseSeriesPlaybackMode(*item.SeriesPlayback); ok {
			modes[i] = &mode
		}
	}
	return modes
}

// resolveSeriesCastPlan is expandSeriesItems's display-aware sibling: instead of
// flattening every series item into all its editions (always, regardless of
// intent — the #421 behavior this issue corrects), it keeps each series
// group's FULL edition set alongside the document's own stated mode, so the
// caller can narrow it per the resolved playback mode and cache the group for
// a later, network-free re-narrow.
//
// Bounded exactly as expandSeriesItems on the catalog side: the same walk
// budget (seriesExpansionBudget) and the same per-playlist catalog-call cap
// (maxSeriesPerPlaylist). maxItems is NOT applied here — the plan keeps
// every segment the walk saw regardless of how many items the initially
// resolved mode narrows to; it is applied by CastPlan.Narrow instead, once
// per flatten, so a later re-narrow under a wider mode is never missing the
// trailing segments an earlier, narrower flatten had no room for
// (feralfile-bot F3, 2026-10-30; see CastPlan's doc). A series this walk
// cannot expand — the catalog is unreachable, holds nothing for it, or the
// budget is spent — still displays exactly as expandSeriesItems would (its own
// representative, unflattened), but is wrapped as its own one-edition group
// (unresolvedSeriesGroup) rather than a plain item, so the document's mode
// survives into the cache and a later internal rebuild never re-resolves or
// re-fetches it (feralfile-bot F5, 2026-11-02; see unresolvedSeriesGroup's
// doc). deviceMode may be nil (follow the document).
func (d *dp1) resolveSeriesCastPlan(ctx context.Context, playlist Playlist, rawPlaylist json.RawMessage, deviceMode *SeriesPlaybackMode, maxItems int) CastPlan {
	due := d.due(playlist.Items)
	order := make([]int, 0, len(playlist.Items))
	dueSeries := false
	for i, item := range playlist.Items {
		if !due[i] {
			continue
		}
		order = append(order, i)
		dueSeries = dueSeries || isSeriesItem(item)
	}

	// maxItems is carried only when a series is actually due: Narrow treats a
	// zero maxItems as unbounded, and feeding it the series-expansion cap
	// would truncate an ordinary list longer than that cap, which never
	// expanded anything to bound (feralfile-bot F6, 2026-11-02).
	if !dueSeries {
		maxItems = 0
	}
	plan := d.expandPlan(ctx, playlist, rawPlaylist, order, deviceMode)
	d.keepReplayable(plan)
	plan.maxItems = maxItems
	d.boundByHost(&plan, playlist)
	return plan
}

// keepReplayable limits a display plan's cache-read series to what this device
// holds: the captured or inline editions, or the series item alone when only it
// is captured or inline. Otherwise full or random would replace a downloaded work with
// editions that were never fetched. A series with none of those keeps the
// whole answer — the catalog can be down while the artwork origins are not.
// The download plan is not narrowed: it is what fetches the missing ones.
func (d *dp1) keepReplayable(plan CastPlan) {
	for i, seg := range plan.Segments {
		group := seg.Group
		if group == nil || !group.fromCache {
			continue
		}
		var held []dp1playlist.PlaylistItem
		for _, edition := range group.Editions {
			if d.playsOffline(edition.Source) {
				held = append(held, edition)
			}
		}
		switch {
		case len(held) > 0:
			group.Editions = held
		case d.playsOffline(mapDeviceLocalSources([]dp1playlist.PlaylistItem{group.Representative})[0].Source):
			plan.Segments[i] = CastSegment{Group: unresolvedSeriesGroup(group.Representative, group.DocumentMode)}
		}
	}
}

// playsOffline reports whether source plays with no origin reachable. An
// inline source carries its own bytes: never captured, so the store reports it
// absent, yet it always plays.
func (d *dp1) playsOffline(source string) bool {
	return strings.HasPrefix(strings.ToLower(source), "data:") || d.editions.HasReplayableItem(source)
}

// ResolveSeriesDownloadPlan: see the DP1 interface.
func (d *dp1) ResolveSeriesDownloadPlan(ctx context.Context, playlist Playlist, rawPlaylist json.RawMessage, includePast bool) (CastPlan, []int) {
	order := downloadOrder(playlist.Items, d.now(), d.location(), includePast)
	return d.expandPlan(ctx, playlist, rawPlaylist, order, nil), order
}

// expandPlan builds the plan: the series items at the positions in order are
// expanded, spending the budget in that order; every other item is deferred.
// Segments stay in document order.
func (d *dp1) expandPlan(ctx context.Context, playlist Playlist, rawPlaylist json.RawMessage, order []int, deviceMode *SeriesPlaybackMode) CastPlan {
	segments := make([]CastSegment, len(playlist.Items))
	for i := range playlist.Items {
		item := playlist.Items[i]
		segments[i] = CastSegment{Item: &item, Deferred: true}
	}

	// Nothing to expand costs nothing: no deadline and no second parse.
	if !slices.ContainsFunc(order, func(i int) bool { return i >= 0 && i < len(playlist.Items) && isSeriesItem(playlist.Items[i]) }) {
		for _, i := range order {
			if i >= 0 && i < len(segments) {
				segments[i].Deferred = false
			}
		}
		return CastPlan{Segments: segments}
	}

	ctx, cancel := context.WithTimeout(ctx, seriesWalkBudget(ctx))
	defer cancel()

	documentModes := d.readItemSeriesPlaybackModes(rawPlaylist, len(playlist.Items))

	attempts := 0
	for _, i := range order {
		if i < 0 || i >= len(playlist.Items) {
			continue
		}
		item := playlist.Items[i]
		segments[i].Deferred = false
		if !isSeriesItem(item) {
			continue
		}
		unresolved := CastSegment{Group: unresolvedSeriesGroup(item, documentModes[i])}

		// A spent deadline still reaches the offline edition cache: the
		// catalog request fails at once and the cached answer is read.
		if attempts >= maxSeriesPerPlaylist || (ctx.Err() != nil && d.editions == nil) {
			d.logger.Warn("series item kept unexpanded; expansion budget spent",
				zap.String("playlist_id", playlist.ID),
				zap.String("item_slug", item.Slug),
				zap.Int("attempts", attempts),
				zap.Error(ctx.Err()))
			segments[i] = unresolved
			continue
		}
		attempts++
		editions, artworkModel, answer, fromCache, err := d.seriesEditions(ctx, playlist.ID, item)
		if err != nil || len(editions) == 0 {
			if err != nil {
				d.logger.Warn("series item kept unexpanded; its representative still plays",
					zap.String("playlist_id", playlist.ID),
					zap.String("item_slug", item.Slug),
					zap.Error(err))
			}
			segments[i] = unresolved
			continue
		}
		// Catalog editions are the one input here not already mapped to
		// their device-local onchfs source (playlist items are mapped on
		// fetch). Mapped once, at the plan, so every reader of the plan
		// sees one spelling: Narrow, the refresher's narrowStable (which
		// re-narrows the plan itself), and random-pick matching by source.
		inherited := mapDeviceLocalSources(inheritInstanceFields(item, editions))
		group := &ResolvedSeriesGroup{Representative: item, Editions: inherited, Resolved: true, ArtworkModel: artworkModel, DocumentMode: documentModes[i], Answer: answer, fromCache: fromCache}
		if key, ok := seriesGroupKey(item); ok {
			group.Key = key
		}
		segments[i] = CastSegment{Group: group}
		d.logger.Info("resolved a series for display",
			zap.String("playlist_id", playlist.ID),
			zap.String("item_slug", item.Slug),
			zap.Int("editions", len(inherited)),
			zap.String("mode", string(ResolveSeriesPlaybackMode(group.DocumentMode, deviceMode))))
	}
	return CastPlan{Segments: segments}
}

// ResolveSeriesCastPlan is resolveSeriesCastPlan, exported for the
// commandrouter package's static dp1_call branch — one of this package's
// two real-document call sites (the other is ProcessPlaylistURLForCast,
// which calls resolveSeriesCastPlan directly with fetchPlaylist's own raw
// bytes) with the raw document bytes a display request needs to read seriesPlayback
// from (see the DP1 interface doc).
func (d *dp1) ResolveSeriesCastPlan(ctx context.Context, playlist Playlist, rawPlaylist json.RawMessage, deviceMode *SeriesPlaybackMode, maxItems int) CastPlan {
	return d.resolveSeriesCastPlan(ctx, playlist, rawPlaylist, deviceMode, maxItems)
}
