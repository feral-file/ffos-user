package dp1

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"reflect"
	"time"

	"github.com/display-protocol/dp1-go/extension/contentrating"
	dp1playlist "github.com/display-protocol/dp1-go/playlist"
	"go.uber.org/zap"

	"github.com/feral-file/ffos-user/components/feral-controld/wrapper"
)

type interactiveSeriesKey struct{}

// WithInteractiveSeriesResolution bounds optional catalog expansion on a phone
// cast. A timeout retains each published representative; periodic refresh still
// gets its normal budget to resolve full editions later.
func WithInteractiveSeriesResolution(ctx context.Context) context.Context {
	return context.WithValue(ctx, interactiveSeriesKey{}, true)
}
func seriesWalkBudget(ctx context.Context) time.Duration {
	if interactive, _ := ctx.Value(interactiveSeriesKey{}).(bool); interactive {
		return 2 * time.Second
	}
	return seriesExpansionBudget
}

// contentRatingRank orders a rating by how LITTLE the device's content policy
// admits it, so "stricter" is one comparison instead of a special case per
// label. It mirrors contentpolicy.Policy.Allows and must be changed with it:
//
//   - `mature` is the only label Allows hides outright, so it ranks highest.
//   - `general` is never withheld, so it ranks lowest.
//   - anything else — a label from a newer spec revision — is UNRATED to this
//     build (contentpolicy.isRated), which the operator's blockUnratedCurated
//     gate withholds on curated content. Stricter than `general`, looser than
//     `mature`, so it sits between them.
//
// An ABSENT rating is deliberately not ranked here: it means the edition
// states nothing of its own, which is inheritance rather than a comparison,
// and its caller handles it as such.
func contentRatingRank(r contentrating.Rating) int {
	switch r {
	case contentrating.RatingMature:
		return 2
	case contentrating.RatingGeneral:
		return 0
	default:
		return 1
	}
}

// A seriesRegistry item is a series, not an edition: core 1.1.0 §6's
// whole-series form, `contract.seriesId` with no `tokenId` (Sean,
// 2026-10-27). Its own `source` is one representative edition, so a player
// that knows nothing about series still shows the work.
//
// The editions come from the art catalog, which is the component that reads
// the series registry: `contract.seriesId` names an entry in the
// SeriesRegistry contract (feral-file/ff-evm-contracts), the contract holds
// that series' `tokenDataURI`, and the catalog resolves the two into items
// (Sang, 2026-10-28). This daemon asks the catalog rather than the chain
// index for three reasons:
//
//   - The index was keyed on the item's slug, as its `release_vendor_slug`.
//     A slug is editorial, not an identity: a series the index did not carry
//     under that slug had no editions at all, and nothing in DP-1 says a
//     slug means anything to a chain index.
//   - The catalog answers with DP-1 items that have already inherited from
//     the series item — duration, license, display, the manifest's artists —
//     so there is nothing to rebuild here. The index answered with tokens,
//     which had to be reshaped.
//   - One revision id per series comes back with them, so a client can tell
//     when the set moved without re-reading it.
//
// Every series is expanded, whatever playback mode the item asks for. The
// player narrows a full expansion back to the representative when the
// viewer's device setting says `first`, and narrowing needs no network —
// so the override is free in both directions, exactly as the device-level
// duration override is.
const (
	// The catalog this daemon reads editions from. A series item carries no
	// endpoint of its own (unlike a dynamicQuery, where it arrives inside
	// the signed document), so the default is named here and still passes
	// validateCatalogEndpoint.
	catalogBaseURL = "https://catalog.feralfile.io"

	// Editions fetched per request, and the ceiling on one series. A series
	// of 9,048 editions exists in the catalog; expanding it whole would
	// swamp a playlist whose other items are single works, so it is capped
	// at the same ceiling a dynamic playlist already respects.
	//
	// This is deliberately BELOW what the catalog would serve — its own page
	// maximum is 500 (SERIES_EDITIONS_PAGE_MAX in art-catalog-service's
	// read.ts) — because the binding limit here is the playlist's, not the
	// route's: a single series must not be able to fill more of a playlist
	// than a whole dynamic answer may. Raising this to 500 would let one
	// series carry nearly twice MAX_PLAYLIST_ITEMS_LIMIT.
	seriesPageLimit = MAX_PLAYLIST_ITEMS_LIMIT

	// The most series items one playlist is allowed to spend a catalog call
	// on. Derived rather than chosen: a conforming playlist holds at most
	// MAX_PLAYLIST_ITEMS_LIMIT items and every expansion contributes at least
	// one, so beyond this point no further call can change a conforming
	// result — while an unbounded loop costs one sequential fetch, at the
	// shared client's 30s timeout, for every series item a caller cares to
	// put in the document.
	maxSeriesPerPlaylist = MAX_PLAYLIST_ITEMS_LIMIT

	// The wall clock ONE expansion walk may spend, which maxSeriesPerPlaylist
	// does not bound: it bounds how many round trips the walk may buy, not
	// how long they take, and against a catalog that is reachable but SLOW
	// those are very different numbers — 255 attempts at the shared client's
	// timeout is ~2.1 hours inside a single synchronous call.
	//
	// Every caller is synchronous, and playlist-refresher's is its one
	// `select` loop: the same loop that services the 5-minute refresh tick,
	// ForceRefresh (cache-clear, download-complete and reconnect resyncs),
	// startup escalation and shutdown. A walk that runs for hours starves all
	// of them, and nothing memoizes the slow answer, so the next tick pays
	// again (run-reviewer round 5, F2).
	//
	// Budgeted as one HTTP timeout for the WHOLE walk, so an expansion can
	// never cost more wall clock than the single fetch its caller already
	// may. The deadline is only observed between attempts — the shared client
	// takes no context, so a request already issued still runs to its own
	// timeout — which makes the real worst case this budget plus one such
	// request. A walk cut short keeps each remaining series' representative,
	// the same shape an unreachable catalog already leaves behind.
	seriesExpansionBudget = wrapper.HTTPClientTimeout

	// What the three DEFENSIVE ExpandSeriesItems call sites allow instead:
	// playlist-refresher's processPlayingPlaylist static-inline branch and
	// both resolveDisplayedPlaylist static branches. Each re-derives "what is
	// currently displayed" from player status, where every display path has
	// already expanded, so expansion there is a no-op whenever the invariant
	// holds (hasSeriesItems short-circuits) and these sites did no network
	// work at all before this branch. They are not worth the budget above:
	// the loop they run on must keep servicing its tick and ForceRefresh, and
	// a series that does not expand in this window simply keeps the
	// representative the player is already showing.
	DefensiveSeriesExpansionTimeout = 5 * time.Second
)

// CATALOG_HOSTS is the allowlist validateCatalogEndpoint checks the base URL
// against, for the same reason FF_INDEXER_HOSTS exists: the answer decides
// what the screen plays, so the set of servers that may give it is closed.
// Both names front the same service and the same /api/v1 shape — production
// and the Development deployment the app also points at — so the one request
// buildCatalogEditionsURL builds is valid against either.
var CATALOG_HOSTS = map[string]bool{
	"catalog.feralfile.io":                                true,
	"art-catalog-service.bitmark-development.workers.dev": true,
}

// SeriesArtworkModel is which of Feral File's three series shapes an item
// resolved to, as the catalog's own `seriesArtworkModel` (art-catalog-
// service's series-editions.ts) already decided it from every edition: a
// `single` 1/1, a `multi` whose editions are identical copies of one work,
// or a `multi_unique` whose editions genuinely differ. DP-1 names none of
// these — it is Feral File's own distinction, read verbatim from the
// catalog's answer rather than re-derived here.
//
// This is what NarrowEditions uses to decide whether `full`/`first` has
// anything to choose between: a `single` or `multi` series has only ever
// one artwork to show, so the config narrows to it regardless of the
// resolved mode (see NarrowEditions). Only a `multi_unique` series — whose
// editions are actually different artworks — makes `full` vs `first` a real
// choice.
type SeriesArtworkModel string

const (
	SeriesArtworkModelSingle      SeriesArtworkModel = "single"
	SeriesArtworkModelMulti       SeriesArtworkModel = "multi"
	SeriesArtworkModelMultiUnique SeriesArtworkModel = "multi_unique"
)

// hasDistinctEditions reports whether m's editions can legitimately differ
// from one another, i.e. whether `full` vs `first` is a real choice rather
// than two names for the same one artwork.
//
// An unrecognized or empty value — the catalog not stating the field at all
// (a deployment older than this field, or a defensive/unresolved expansion
// that never asked the catalog) — defaults to true: that is the behavior
// this package already had before SeriesArtworkModel existed, so content the
// catalog cannot yet tell us about keeps displaying exactly as it does today
// rather than silently collapsing to one edition.
func (m SeriesArtworkModel) hasDistinctEditions() bool {
	switch m {
	case SeriesArtworkModelSingle, SeriesArtworkModelMulti:
		return false
	default:
		return true
	}
}

// HasDistinctEditions is hasDistinctEditions, exported for callers outside
// this package that must gate their own narrowing against the exact same
// rule NarrowEditions enforces internally — playlist-refresher's narrowStable
// (feralfile-bot F5 on feral-file/ffos-user#459, 2026-11-12): without this
// seam, a single/multi group's random-pick memoization had no way to tell
// "nothing distinct to roll" apart from a real multi_unique choice, and could
// cache a non-representative edition for a group NarrowEditions itself would
// always collapse to the representative.
func (m SeriesArtworkModel) HasDistinctEditions() bool {
	return m.hasDistinctEditions()
}

// catalogEditions is the catalog's answer. `items` is the editions and
// `total` says how many exist, which is how a truncated expansion knows it
// was truncated. `series.artworkModel` is read too, for NarrowEditions'
// full/first-eligibility check (see SeriesArtworkModel) — but only that one
// field of the `series` block.
//
// The rest of the answer's `series` block (the identity the catalog resolved
// `contract.seriesId` to) is deliberately NOT read, and artworkModel is
// never stamped onto the editions themselves. Doing either would let
// ff-player group the run — and its grouping default is what makes that
// harmful; see the note on seriesEditions.
type catalogEditions struct {
	Total int `json:"total"`
	// Raw, so each edition is judged by the schema as the catalog sent it and
	// one that fails does not take the others with it.
	Items  []json.RawMessage `json:"items"`
	Series struct {
		ArtworkModel SeriesArtworkModel `json:"artworkModel"`
	} `json:"series"`
}

// expandSeriesItems replaces every seriesRegistry item in playlist.Items
// with the editions the catalog returns for it.
//
// An item the catalog cannot answer for is left exactly as it is: a series
// that fails to expand still plays its representative edition, which is the
// one outcome a screen must never lose. maxItems bounds the whole playlist,
// 0 meaning unbounded; the catalog calls the walk will make are bounded
// separately by maxSeriesPerPlaylist, which 0 does not lift.
func (d *dp1) expandSeriesItems(ctx context.Context, playlist Playlist, maxItems int) Playlist {
	expanded := d.expandSeriesEditions(ctx, playlist, maxItems)
	expanded.Items = mapDeviceLocalSources(expanded.Items) // editions are an exit too (devicelocal.go)
	return expanded
}

func (d *dp1) expandSeriesEditions(ctx context.Context, playlist Playlist, maxItems int) Playlist {
	if !hasSeriesItems(playlist.Items) {
		return playlist
	}

	// Checked only between attempts, on the budget branch below, together
	// with the caller's own cancellation. WithTimeout keeps whichever
	// deadline is earlier, so a caller that already bounds itself more
	// tightly still wins — see seriesExpansionBudget for why the walk needs
	// one of its own at all.
	ctx, cancel := context.WithTimeout(ctx, seriesExpansionBudget)
	defer cancel()

	expanded := make([]dp1playlist.PlaylistItem, 0, len(playlist.Items))
	attempts := 0
	due := d.due(playlist.Items)
	for i, item := range playlist.Items {
		switch {
		// Not on screen now: carried as published, never fetched, and outside
		// maxItems (selection.go).
		case !due[i]:
			expanded = append(expanded, item)
			continue

		case !isSeriesItem(item):
			expanded = append(expanded, item)

		// Bounded independently of maxItems, which bounds the RESULT and is
		// 0 — unbounded — on four of this method's six call sites, among them
		// CMD_DOWNLOAD_PLAYLIST's, which a LAN caller reaches with no pairing
		// under the shipped control.enabled=false default. Each series item
		// costs one sequential catalog round trip, so without a budget of its
		// own a document carrying N series items buys N of them, at the
		// shared HTTP client's 30s timeout each (run-reviewer round 2, F1).
		//
		// The context is checked on the same branch so a caller whose
		// deadline has passed stops paying for a result nobody is waiting
		// for. An already-issued request still runs to its own timeout: the
		// shared client takes no context, and threading one through it
		// reaches well past this expansion.
		//
		// Either way a series keeps its representative, which is exactly what
		// an unreachable catalog leaves behind — no new degraded shape.
		case attempts >= maxSeriesPerPlaylist || (ctx.Err() != nil && d.editions == nil):
			d.logger.Warn("series item kept unexpanded; expansion budget spent",
				zap.String("playlist_id", playlist.ID),
				zap.String("item_slug", item.Slug),
				zap.Int("attempts", attempts),
				zap.Error(ctx.Err()))
			expanded = append(expanded, item)

		default:
			attempts++
			if editions, _, _, _, err := d.seriesEditions(ctx, playlist.ID, item); err == nil && len(editions) > 0 {
				d.logger.Info("expanded a series into its editions",
					zap.String("playlist_id", playlist.ID),
					zap.String("item_slug", item.Slug),
					zap.Int("editions", len(editions)))
				expanded = append(expanded, inheritInstanceFields(item, editions)...)
			} else {
				if err != nil {
					d.logger.Warn("series item kept unexpanded; its representative still plays",
						zap.String("playlist_id", playlist.ID),
						zap.String("item_slug", item.Slug),
						zap.Error(err))
				}
				expanded = append(expanded, item)
			}
		}

		// Checked after every append, not only a successful expansion's:
		// a plain item or a kept-unexpanded representative can cross
		// maxItems just as a batch of editions can, and the display path
		// that passes a non-zero cap here must never hand the player
		// more than it asked for regardless of which branch grew the
		// slice (see CAST_PLAYLIST_ITEMS_LIMIT at the call site).
		if maxItems > 0 && len(expanded) >= maxItems {
			expanded = expanded[:maxItems]
			break
		}
	}

	playlist.Items = expanded
	return playlist
}

// ExpandSeriesItems is expandSeriesItems, exported for a caller outside this
// package that already holds a decoded, static playlist it did not get from
// ProcessPlaylistURL/ProcessDynamicPlaylist — the non-display variants; the
// *ForCast variants narrow via resolveSeriesCastPlan instead and need no
// separate call. See the DP1 interface doc.
func (d *dp1) ExpandSeriesItems(ctx context.Context, playlist Playlist, maxItems int) Playlist {
	return d.expandSeriesItems(ctx, playlist, maxItems)
}

// inheritInstanceFields copies the series item's playlist-instance fields onto
// the editions that replace it.
//
// The catalog merges each edition with its OWN copy of the series item, which
// is not necessarily the item in the document being played: a dp1_call payload,
// or a display request of a playlist edited after the catalog ingested it, can carry a
// schedule or a rating the catalog's copy never had. Everything else an edition
// needs is already merged catalog-side (duration, license, display, repro, the
// manifest's artists), so only the fields that belong to THIS playlist instance
// are propagated here.
//
// Three consumers read these fields after expansion, which is why losing them
// is not cosmetic:
//
//   - the accept-time preflight's scheduled-playlist scan (commandrouter/handler.go):
//     a series whose editions carry no displayAt is read as unscheduled, so the
//     dead-link probe runs against a premiere whose sources are legitimately
//     not up yet and REJECTS the display request outright.
//   - the displayAt scheduler (playlistschedule): no displayAt on any item is
//     the "nothing scheduled" branch, which clears the Daily timer and plays a
//     scheduled series immediately.
//   - the content policy filter (contentpolicy.FilterLocked): a `mature` series
//     expanding into unrated editions stops tripping the mature refusal, which
//     is the PERMISSIVE direction — the one failure here that must not be left
//     to a follow-up.
//
// The series item's own stated value wins over whatever the catalog supplied:
// the item in hand is the playlist instance being played. A field the series
// item does not state is left exactly as the edition had it. Values are copied
// per edition rather than shared, so a later edit that mutates one edition's
// schedule cannot reach its siblings.
//
// The schedule is the item in hand's outright, because an edition cannot
// meaningfully state one: a `displayAt` is curation, made about an item's
// place in a playlist, not about the work, and it has no safe direction to
// fail in — so it is reset before being re-applied, for the reason given at
// the assignment below.
//
// A rating is NOT the item in hand's outright, and that is the one asymmetry
// here. It only ever moves an edition toward being withheld, never toward
// being shown: the item in hand fills a rating the edition does not state and
// may tighten one it does, but an edition the catalog rated more strictly
// keeps its own. Both directions of loosening are the same defect —
//
//   - clearing a rating: a `mature` series whose editions came back unrated
//     has to stay mature even if the rating reached the catalog and not this
//     copy, which is why nothing here ever sets ContentRating back to nil;
//   - overwriting a stricter one: a `general` series can legitimately contain
//     a single `mature` edition, and the catalog's merger preserves that
//     (EDITION_OWN_FIELDS). Copying the series item's `general` over it
//     downgraded the edition and the default policy then ADMITTED it —
//     a mature work shown on a device configured to hide mature content
//     (feralfile-bot F5, 2026-10-29).
//
// contentRatingRank is what makes "stricter" a comparison rather than a
// special case for `mature`, so the sibling shapes go the same way: an
// edition carrying a label this build does not know is UNRATED to
// contentpolicy and withheld by the operator's blockUnratedCurated gate, so
// a series item's `general` must not overwrite that either.
//
// The playback settings the catalog also inherited — `duration`, `license`,
// `display`, `override` — are deliberately NOT propagated: they stand exactly
// as the catalog merged them.
//
// Re-basing them would need an answer to "did this edition state this value,
// or inherit it from the catalog's copy of the series item", and nothing in
// the /editions answer says — it carries merged items and no field origin.
// Guessing the origin from how many editions share a value, which this file
// did between 98bf3057 and the review of ab7283d8, reads a normal curation
// pattern backwards: a series whose editions mostly carry the same deliberate
// override looks exactly like a set that all inherited one, so every one of
// them is overwritten with the series item's value (feralfile-bot F4,
// 2026-10-29: series duration 5, editions stating 20/20/5, expanded to
// 5/5/5 — playback silently shortened). Frequency cannot establish
// inheritance for any number of editions, so the guess is removed rather than
// narrowed.
//
// What that costs is the opposite direction, and it is the staleness this
// whole path already degrades to elsewhere: a series item edited after the
// catalog ingested it plays its editions on the catalog's older playback
// settings until the next ingest. Closing it for real needs the catalog to
// state which fields each edition stated for itself — a cross-repo change,
// recorded under `Out of scope` on ffos-user#421.
func inheritInstanceFields(item dp1playlist.PlaylistItem, editions []dp1playlist.PlaylistItem) []dp1playlist.PlaylistItem {
	for i := range editions {
		// Cleared before being re-applied, unlike the two rating fields
		// below. The catalog answers from a snapshot of the series item taken
		// at its last ingest, so a schedule a curator has since removed can
		// still come back on every edition — and `displayAt` has no safe
		// direction to fail in: a stale timestamp both makes the display request
		// preflight treat an unscheduled playlist as scheduled (skipping the
		// dead-link probe) and arms a Daily timer that delays a display request the
		// document in hand no longer delays. So the item in hand decides
		// whether there is a schedule at all, not merely which one.
		editions[i].DisplayAt = nil
		if item.DisplayAt != nil {
			at := *item.DisplayAt
			editions[i].DisplayAt = &at
		}
		// Applied unless the edition's own rating is STRICTER than the
		// series item's — see this function's doc. ">=" rather than ">"
		// keeps the item in hand authoritative everywhere the comparison is
		// not a loosening (equal ratings included); only a strictly stricter
		// edition rating survives the series item's.
		applyItemRating := item.ContentRating != nil &&
			(editions[i].ContentRating == nil ||
				contentRatingRank(*item.ContentRating) >= contentRatingRank(*editions[i].ContentRating))
		if applyItemRating {
			rating := *item.ContentRating
			editions[i].ContentRating = &rating
		}
		// Reasons justify a rating, so they travel with the rating that was
		// applied — cleared first and then re-applied, exactly as DisplayAt
		// is above, rather than written only when the item states some.
		// Anything less leaves a reason describing a rating the edition does
		// not carry, and DP-1's content-rating extension does not require the
		// two fields to be stated together, so both halves are reachable
		// (run-reviewer round 5, F1):
		//
		//   - item rating applied, item states no reasons: without the clear,
		//     the edition keeps the reasons it wrote for the rating this just
		//     overwrote.
		//   - item states reasons but no rating: the edition's own rating
		//     survives, so the item's reasons justify a label the series
		//     never stated. Propagating them was intentional and is now
		//     dropped — there is no rating of the item's to justify.
		if applyItemRating {
			editions[i].ContentReasons = nil
			if item.ContentReasons != nil {
				reasons := make([]string, len(*item.ContentReasons))
				copy(reasons, *item.ContentReasons)
				editions[i].ContentReasons = &reasons
			}
		}
	}
	return editions
}

// seriesEditions asks the catalog for one series' editions.
//
// UNRESOLVED, and deliberately left alone by the review round of 2026-10-29
// (feral-file/ffos-user#421): what a `first` device override does with an
// expanded series.
//
// The editions this returns may already carry a shared
// `provenance.contract.seriesId`. The daemon does not add it — it reads only
// `total` and `items` from the answer and never copies the series item's own
// id onto them — but the catalog passes each edition's OWN provenance through
// wholesale (`EDITION_OWN_FIELDS` in art-catalog-service's series-editions.ts),
// so an edition whose on-chain provenance names its series arrives labeled and
// nothing here strips it.
//
// That matters because ff-player#320 groups a run by exactly that key and then
// resolves the run's mode from the DEVICE override alone — expansion has
// already discarded the item's own intent — and that override is null ("auto")
// on any device a controller has not configured, which `coerceSeriesPlayback`
// reads as `first`. So a labeled run can collapse to a single edition on a
// default device, which is not what this branch set out to deliver.
//
// Three directions were considered and none is taken here: stamping the id on
// (tried and reverted — it creates the collapse where editions arrive
// unlabeled), stripping it off (rejected for now — it removes a true
// provenance field to steer another component's default), and carrying the
// publisher's `seriesPlayback` across the boundary (impossible today — no
// dp1-go release has the field). The
// likeliest real fix is in the player's own default for an expanded run.
// Pinned by TestDP1_AnEditionsOwnSeriesIDSurvivesExpansion.
//
// The catalog's raw answer is returned too: it is what the offline edition
// cache stores, and what that cache hands back here when the catalog cannot
// be asked. fromCache says the answer came from that cache.
func (d *dp1) seriesEditions(ctx context.Context, playlistID string, item dp1playlist.PlaylistItem) (_ []dp1playlist.PlaylistItem, _ SeriesArtworkModel, _ json.RawMessage, fromCache bool, _ error) {
	if playlistID == "" || item.ID == "" {
		return nil, "", nil, false, fmt.Errorf("series item has no playlist id and item id to resolve editions by")
	}

	body, err := d.fetchSeriesEditions(ctx, playlistID, item.ID)
	var answer catalogEditions
	if err == nil {
		err = d.json.Unmarshal(body, &answer)
	}
	if err != nil && d.editions != nil {
		cached, cacheErr := d.editions.CachedSeriesEditions(playlistID, item.ID)
		if cacheErr == nil {
			answer = catalogEditions{}
			if cacheErr = d.json.Unmarshal(cached, &answer); cacheErr == nil {
				d.logger.Info("series editions read from the offline cache",
					zap.String("playlist_id", playlistID), zap.String("item_slug", item.Slug),
					zap.NamedError("catalog_error", err))
				body, err, fromCache = cached, nil, true
			}
		}
	}
	if err != nil {
		return nil, "", nil, false, err
	}

	// The catalog has already merged each edition with its series item, so
	// its items go straight into the playlist. Only the cap is applied here:
	// one request asks for seriesPageLimit, and a series larger than that is
	// played in part rather than not at all.
	raws := answer.Items
	if len(raws) > seriesPageLimit {
		raws = raws[:seriesPageLimit]
	}
	// Dropping every edition leaves the series item's representative playing,
	// the same shape as a catalog that answered with none.
	editions := d.conformingEditions(playlistID, item, raws)
	if answer.Total > len(raws) {
		d.logger.Info("series expanded in part",
			zap.String("playlist_id", playlistID),
			zap.String("item_slug", item.Slug),
			zap.Int("editions", len(editions)),
			zap.Int("total", answer.Total))
	}
	return editions, answer.Series.ArtworkModel, body, fromCache, nil
}

// fetchSeriesEditions is the catalog round trip behind seriesEditions.
func (d *dp1) fetchSeriesEditions(ctx context.Context, playlistID, itemID string) (json.RawMessage, error) {
	endpoint, err := buildCatalogEditionsURL(catalogBaseURL, playlistID, itemID, seriesPageLimit)
	if err != nil {
		return nil, err
	}

	resp, err := d.httpClient.GetContext(ctx, endpoint)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("fetch series editions failed: %s", resp.Status)
	}

	return d.io.ReadAll(resp.Body)
}

// conformingEditions decodes the editions that conform to the schema.
func (d *dp1) conformingEditions(playlistID string, series dp1playlist.PlaylistItem, raws []json.RawMessage) []dp1playlist.PlaylistItem {
	editions := make([]dp1playlist.PlaylistItem, 0, len(raws))
	for i, raw := range raws {
		var edition dp1playlist.PlaylistItem
		err := checkItem(raw)
		if err == nil {
			err = d.json.Unmarshal(stripCaseVariants(raw, reflect.TypeOf(edition)), &edition)
		}
		if err != nil {
			d.logger.Warn("dropping a series edition that does not conform to the schema",
				zap.String("playlist_id", playlistID), zap.String("item_slug", series.Slug),
				zap.Int("edition_index", i), zap.Error(err))
			continue
		}
		editions = append(editions, edition)
	}
	return editions
}

// buildCatalogEditionsURL is the catalog's editions route for one series
// item, validated before it is called.
func buildCatalogEditionsURL(base, playlistID, itemID string, limit int) (string, error) {
	if err := validateCatalogEndpoint(base); err != nil {
		return "", err
	}
	return fmt.Sprintf("%s/api/v1/playlists/%s/items/%s/editions?limit=%d",
		base, url.PathEscape(playlistID), url.PathEscape(itemID), limit), nil
}

// validateCatalogEndpoint validates that base is a catalog this daemon may
// read — see CATALOG_HOSTS for why the host set is closed. Matched on Host
// (so any port is rejected as a different host), never on a suffix: a suffix
// match would accept "catalog.feralfile.io.attacker.example". The scheme is
// checked as well, because the answer decides what the device displays and
// cleartext would let anyone on the path rewrite it.
func validateCatalogEndpoint(base string) error {
	parsed, err := url.Parse(base)
	if err != nil {
		return err
	}
	if parsed.Scheme != "https" {
		return fmt.Errorf("invalid catalog scheme %q (https required): %s", parsed.Scheme, base)
	}
	if !CATALOG_HOSTS[parsed.Host] {
		return fmt.Errorf("invalid catalog endpoint: %s", base)
	}
	return nil
}

// isSeriesItem reports whether item names a series rather than one edition.
//
// `seriesRegistry` provenance has TWO forms in core 1.1.0 §6 and only one of
// them is a series: `contract.seriesId` with no `tokenId` is the whole series,
// while the same type WITH a `tokenId` names one specific edition of it.
// Reading the type alone treated that second form as a series, so a playlist
// of explicitly-named editions spent one catalog round trip per item — each
// answered `item-not-a-series` — and serialized that many network waits in
// front of playback for nothing (feralfile-bot F2, 2026-10-29).
//
// This is deliberately the same predicate the catalog resolves a series by
// (`isSeriesItem` in art-catalog-service's series-editions.ts). The two must
// agree: asking for the editions of something the catalog does not consider a
// series can only ever fail. That is also why a missing `seriesId` is not a
// series here — there is nothing for the catalog to resolve — even though the
// route is addressed by the playlist and item ids rather than by that id.
func isSeriesItem(item dp1playlist.PlaylistItem) bool {
	if item.Provenance == nil || item.Provenance.Type != dp1playlist.ProvenanceSeriesRegistry {
		return false
	}
	contract := item.Provenance.Contract
	return contract != nil && contract.SeriesID != nil && contract.TokenID == ""
}

func hasSeriesItems(items []dp1playlist.PlaylistItem) bool {
	for _, item := range items {
		if isSeriesItem(item) {
			return true
		}
	}
	return false
}
