package commandrouter

import (
	"context"
	"encoding/json"

	dp1playlist "github.com/display-protocol/dp1-go/playlist"

	"github.com/feral-file/ffos-user/components/feral-controld/commands"
	"github.com/feral-file/ffos-user/components/feral-controld/control"
	"github.com/feral-file/ffos-user/components/feral-controld/mediahealth"
	"github.com/feral-file/ffos-user/components/feral-controld/status"
	"github.com/feral-file/ffos-user/components/feral-controld/statusform"
)

// Player status without the full item list (feral-file/feral-file#3597,
// step 2; spec docs/ff1-control-v1.md §9, §11).
//
//   - setStatusForm: a sealed controller opts in (or out) of the summary form
//     of its player_status copies and checkStatus replies. The opt-in lives
//     in statusform.Registry, which the sealing layer reads.
//   - getPlaylistItems: the item list the summary form leaves out, in pages,
//     keyed by the list's itemsDigest so a page from another list is never
//     mixed in.
//
// Both answer the same JSON shape as getMediaHealth: a top-level object with
// `ok`, never a Go error for a request problem, so a controller can branch
// on `error`.
//
// Neither is in servedDuringFactoryReset, on purpose: once a reset is
// staged the screen shows the reset narration, not a playlist, and nothing a
// controller would page through is meaningful (getMediaHealth stays served
// for diagnosis; a page of items is not diagnosis).

// ItemHealthSource is the per-item media verdict lookup
// (mediahealth.Service.ItemHealths): one entry per item, in order, or nil
// when the store cannot be read. A func rather than a method on MediaHealth
// so that interface's fakes stay as they are.
type ItemHealthSource func(items []dp1playlist.PlaylistItem, skipped []int) []mediahealth.ItemHealth

// SetStatusForms wires the player_status opt-in registry and the item-health
// lookup onto h (the raw handler, before NewGate wraps it, like
// SetMediaHealth). Without a registry setStatusForm answers `unavailable`;
// without a health lookup replies omit health.
func SetStatusForms(h Handler, forms *statusform.Registry, health ItemHealthSource) {
	if concrete, ok := h.(*handler); ok {
		concrete.statusForms = forms
		concrete.itemHealths = health
	}
}

// Page bounds for getPlaylistItems. A reply may hold fewer entries than asked
// (the byte bound, or the end of the list); the caller continues from
// offset + len(items).
const (
	// playlistItemsPageMax bounds `form:"items"`. An item is a few hundred
	// bytes, or up to 64 KiB with an inline manifest, so the byte bound below
	// is what usually stops a page of large items.
	playlistItemsPageMax = 100
	// playlistItemsPageBytes bounds the encoded items of one page, so one
	// sealed reply stays a handful of relay chunks.
	playlistItemsPageBytes = 256 << 10
	// playlistIDsPageMax bounds `form:"ids"`, for the comparisons that need
	// every id (an id is a UUID, about 40 bytes encoded).
	playlistIDsPageMax = 5000
	// itemsDigestLen is the length of status.ItemsDigest: 32 bytes,
	// base64url without padding.
	itemsDigestLen = 43
)

// handleSetStatusForm answers setStatusForm: exactly
// {"playerStatus":"summary"|"full"} from a sealed request. The form belongs
// to the controller that sent it (its ctl), so a plaintext request, which
// has none, is refused rather than applied to everyone.
func (h *handler) handleSetStatusForm(ctx context.Context, command commands.Command) (any, error) {
	form, ok := command.Arguments["playerStatus"].(string)
	if len(command.Arguments) != 1 || !ok || (form != statusform.FormSummary && form != statusform.FormFull) {
		return statusFormFailure("invalid_request", "setStatusForm takes exactly {playerStatus: \"summary\" | \"full\"}"), nil
	}
	principal, sealed := control.PrincipalFrom(ctx)
	if !sealed || principal.ControllerID == "" {
		return statusFormFailure("sealed_request_required", "setStatusForm applies to the controller that sends it; send it sealed"), nil
	}
	if h.statusForms == nil {
		return statusFormFailure("unavailable", "status forms are not available on this device"), nil
	}
	ttl := h.statusForms.Set(principal.ControllerID, form)
	reply := map[string]any{"ok": true, "playerStatus": form}
	if form == statusform.FormSummary {
		reply["ttlSeconds"] = int(ttl.Seconds())
	}
	return reply, nil
}

func statusFormFailure(code, message string) map[string]any {
	return map[string]any{"ok": false, "error": code, "message": message}
}

// playlistItemsQuery is a parsed getPlaylistItems request.
type playlistItemsQuery struct {
	digest string
	offset int
	limit  int
	ids    bool
}

// parsePlaylistItemsQuery accepts exactly {itemsDigest, offset?, limit?,
// form?} with in-range values. Strict for the reason getMediaHealth is: the
// storm gate dedupes query-class commands on type + arguments, so the
// argument space must stay bounded.
func parsePlaylistItemsQuery(args map[string]any) (playlistItemsQuery, bool) {
	q := playlistItemsQuery{}
	limit := -1
	for key, raw := range args {
		switch key {
		case "itemsDigest":
			s, ok := raw.(string)
			if !ok || len(s) != itemsDigestLen {
				return q, false
			}
			q.digest = s
		case "offset", "limit":
			f, ok := raw.(float64)
			if !ok || f != float64(int(f)) || f < 0 {
				return q, false
			}
			if key == "offset" {
				q.offset = int(f)
			} else {
				limit = int(f)
			}
		case "form":
			switch raw {
			case "items":
			case "ids":
				q.ids = true
			default:
				return q, false
			}
		default:
			return q, false
		}
	}
	if q.digest == "" {
		return q, false
	}
	pageMax := playlistItemsPageMax
	if q.ids {
		pageMax = playlistIDsPageMax
	}
	switch {
	case limit == -1:
		q.limit = pageMax
	case limit < 1 || limit > pageMax:
		return q, false
	default:
		q.limit = limit
	}
	return q, true
}

// handleGetPlaylistItems answers getPlaylistItems with one page of the list
// the player is showing, read from the same player status the poller maps
// (so its digest and its items are the ones player_status describes), with
// `source` blanked as on every status item.
//
// A digest that is not the current list's answers `stale_playlist` with the
// current digest and count (null and 0 when nothing is playing): the caller
// drops its pages and starts again from the new summary.
func (h *handler) handleGetPlaylistItems(ctx context.Context, command commands.Command) (any, error) {
	query, ok := parsePlaylistItemsQuery(command.Arguments)
	if !ok {
		return statusFormFailure("invalid_request", "getPlaylistItems takes {itemsDigest, offset?, limit?, form?: \"items\" | \"ids\"} with in-range values"), nil
	}
	if h.statusPoller == nil {
		return statusFormFailure("unavailable", "player status is not available"), nil
	}
	playerStatus, err := h.statusPoller.FetchPlayerStatus(ctx)
	if err != nil {
		return nil, err
	}
	if playerStatus == nil || playerStatus.Items == nil {
		return map[string]any{"ok": false, "error": "stale_playlist", "itemsDigest": nil, "itemIdsDigest": nil, "itemCount": 0}, nil
	}
	items := *playerStatus.Items
	digest := status.ItemsDigest(items)
	// Both digests on every answer, so a caller holding pages for a list whose
	// sources rotated (same itemIdsDigest, new itemsDigest) can tell that from
	// a different list.
	idsDigest := status.ItemIdsDigest(items)
	if digest != query.digest {
		return map[string]any{"ok": false, "error": "stale_playlist", "itemsDigest": digest, "itemIdsDigest": idsDigest, "itemCount": len(items)}, nil
	}

	start := min(query.offset, len(items))
	end := min(start+query.limit, len(items))
	reply := map[string]any{"ok": true, "itemsDigest": digest, "itemIdsDigest": idsDigest, "itemCount": len(items), "offset": start}
	if query.ids {
		ids := make([]*string, 0, end-start)
		for i := start; i < end; i++ {
			if id := items[i].ID; id != "" {
				ids = append(ids, &id)
			} else {
				ids = append(ids, nil)
			}
		}
		reply["ids"] = ids
		return reply, nil
	}

	page := make([]dp1playlist.PlaylistItem, 0, end-start)
	size := 0
	for i := start; i < end; i++ {
		item := items[i]
		item.Source = ""
		encoded, err := json.Marshal(item)
		if err != nil {
			return nil, err
		}
		// Always at least one entry, so a caller advancing by len(items)
		// makes progress; the player bounds one item at 64 KiB.
		if len(page) > 0 && size+len(encoded) > playlistItemsPageBytes {
			break
		}
		size += len(encoded)
		page = append(page, item)
	}
	reply["items"] = page
	reply["healthRevision"] = status.HealthRevision(h.statusPoller)
	// The verdicts are looked up by the real sources, so from items, not
	// from page (whose sources are blanked).
	if health := h.itemHealthsAt(items, playerStatus.SkippedIndices, start, start+len(page)); health != nil {
		reply["mediaHealth"] = health
	}
	return reply, nil
}

// itemHealthsAt returns the media verdicts of items[start:end], index-aligned
// with that range, or nil when no lookup is wired or it fails. skipped holds
// absolute indices, so it is shifted into the range's own.
func (h *handler) itemHealthsAt(items []dp1playlist.PlaylistItem, skipped []int, start, end int) []mediahealth.ItemHealth {
	if h.itemHealths == nil || start >= end {
		return nil
	}
	var shifted []int
	for _, i := range skipped {
		if i >= start && i < end {
			shifted = append(shifted, i-start)
		}
	}
	health := h.itemHealths(items[start:end], shifted)
	if len(health) != end-start {
		return nil
	}
	return health
}
