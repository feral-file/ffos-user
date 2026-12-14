package status

import (
	"context"
	//nolint:gosec
	"crypto/md5"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	dp1playlist "github.com/display-protocol/dp1-go/playlist"

	"go.uber.org/zap"

	"github.com/feral-file/ffos-user/components/feral-controld/ddc"
	"github.com/feral-file/ffos-user/components/feral-controld/dp1"
	"github.com/feral-file/ffos-user/components/feral-controld/drm"
	"github.com/feral-file/ffos-user/components/feral-controld/mediahealth"
	"github.com/feral-file/ffos-user/components/feral-controld/playerresponse"
	"github.com/feral-file/ffos-user/components/feral-controld/relayer"
	"github.com/feral-file/ffos-user/components/feral-controld/wrapper"
	"github.com/feral-file/ffos-user/components/feral-controld/ws"
)

const POLL_INTERVAL = 5 * time.Second

type LoopMode string

const (
	LoopModeNone     LoopMode = "none"
	LoopModePlaylist LoopMode = "playlist"
	LoopModeOne      LoopMode = "one"
)

type PlayerStatus struct {
	Runtime        *RuntimeStatus              `json:"runtime,omitempty"`
	Command        string                      `json:"castCommand,omitempty"`
	PlaylistURL    *string                     `json:"playlistURL,omitempty"`
	Playlist       *dp1.Playlist               `json:"playlist,omitempty"`
	ContentContext string                      `json:"contentContext,omitempty"`
	Index          *int                        `json:"index"`
	RenderStatus   *int                        `json:"renderStatus,omitempty"`
	IsPaused       *bool                       `json:"isPaused,omitempty"`
	Items          *[]dp1playlist.PlaylistItem `json:"items,omitempty"`
	Ok             bool                        `json:"ok,omitempty"`
	Error          *string                     `json:"error,omitempty"`
	DeviceSettings *PlayerDeviceSettings       `json:"deviceSettings,omitempty"`
	LoopMode       *LoopMode                   `json:"loopMode,omitempty"`
	Shuffle        *bool                       `json:"shuffle,omitempty"`
	// SignatureStatus is controld-owned (the player never sends it): the DP-1
	// signature verdict of the playlist currently on screen, "valid",
	// "invalid", or "unsigned" (feral-file/ffos-user#307). Attached by
	// pollPlayerStatus from the verification lookup when the reply's
	// playlist id or URL matches the last command controld verified; omitted
	// when it cannot be matched (player-fetched default playlist, a command
	// from before this process started, verification disabled). A stable
	// string that only changes on a command, so it does not defeat the
	// notification dedupe hash.
	SignatureStatus *string `json:"signatureStatus,omitempty"`
	// Stamp echoes window.__ffosDocStamp back from CheckDeviceStatusReply — the
	// playersession generation carrier (design doc §2.1 source 3), riding this
	// EXISTING checkStatus round-trip rather than a second evaluate. Old
	// players omit it entirely (nil): callers must treat an absent stamp as
	// "source unavailable", never as a mismatch.
	Stamp *string `json:"stamp,omitempty"`
	// Overlay is controld-owned, same contract as SignatureStatus: the
	// player never sends it, so a reply that carries one is dropped and the
	// field is set only from annotateOverlay below (issue #381). Whatever
	// feral-controld's shared overlay.Controller currently has on the
	// player screen — mint pairing's pairing code / "request received" /
	// "creating token", or setupui's narration (the claim QR among other
	// states) — is a CDP evaluation painted over this same player page, not
	// a navigation, so nothing else on this reply (Command, Playlist,
	// RenderStatus, displayURL on the sibling DeviceStatusResponse, ...)
	// ever reflects it; this is the one field that does. One field, not one
	// per owner: the controller's whole contract is that exactly one
	// overlay owns the screen at a time, so one field reporting it is the
	// honest shape — a caller that only cares about one Owner/State
	// combination reads past the rest, the same way it already ignores any
	// other field it does not need. Nil (omitted) when nothing is showing.
	Overlay *Overlay `json:"overlay,omitempty"`
	// Outcomes is the player's per-item play-outcome ring under the
	// mediaHealth v1 contract (feral-file/ffos-user#392): failures and
	// successes, drained by the playback observer into the device's media
	// observation store. Absent on a player without the contract. Stripped
	// from the player_status notification by lightweightPlayerStatus — the
	// digested per-item verdicts (MediaHealth below) are what controllers
	// get.
	Outcomes *mediahealth.Outcomes `json:"outcomes,omitempty"`
	// SkippedIndices is the player's own report, under the same contract,
	// of the item indices it is currently resolving past because of a
	// hint — the one fact only the player knows (which hint map it
	// holds). Absent on a player without the contract. Stripped from the
	// notification like Outcomes; it reaches controllers digested, as
	// MediaHealth[i].skipped.
	SkippedIndices []int `json:"skippedIndices,omitempty"`
	// MediaHealth is controld-owned, same contract as SignatureStatus and
	// Overlay (the player never sends it; whatever arrived is dropped): one
	// entry per element of Items, in the same order, with this device's
	// media verdict for that item (`ok`, `broken` with category and reason,
	// `suspect`, or `unknown`). Set only from the item-health source wired by
	// main; omitted when none is wired or the lookup fails.
	MediaHealth []mediahealth.ItemHealth `json:"mediaHealth,omitempty"`

	// PlaylistSummary, CurrentItem and CurrentItemHealth are controld-owned
	// (set by Summarize, whatever the reply carried is dropped) and appear in
	// BOTH status forms (feral-file/feral-file#3597, step 2): released apps
	// ignore them, and the summary form (SummaryForm) is this body without
	// Items, MediaHealth and Playlist. PlaylistSummary has no omitempty on
	// purpose: `null` is the documented "nothing is playing".
	PlaylistSummary   *PlaylistSummary          `json:"playlistSummary"`
	CurrentItem       *dp1playlist.PlaylistItem `json:"currentItem,omitempty"`
	CurrentItemHealth *mediahealth.ItemHealth   `json:"currentItemHealth,omitempty"`
}

// PlayerDeviceSettings is PlayerStatus.DeviceSettings' shape: a mix of
// player-reported display/composition state and controld-owned device-level
// overrides. Named (rather than left as the inline anonymous struct it used
// to be) so annotateSeriesPlayback below can allocate a fresh one when a
// reply carries none of these fields at all, without duplicating the field
// list.
type PlayerDeviceSettings struct {
	// Composition is the player's committed showing after DP-1 merging
	// and ephemeral Control Center writes, not persisted machine defaults.
	// Keep margin's DP-1 number (pixels) or string (CSS) representation.
	// ShowingKey is a random player-generated UUID, never a source URL.
	ShowingKey          *string         `json:"showingKey,omitempty"`
	CompositionRevision *uint64         `json:"compositionRevision,omitempty"`
	Margin              json.RawMessage `json:"margin,omitempty"`
	Background          *string         `json:"background,omitempty"`
	Scaling             *string         `json:"scaling,omitempty"`
	// Framing is the saved device preference (artwork, fit, fill), separate
	// from effective Scaling. Absence keeps unsupported players identifiable.
	Framing     *string `json:"framing,omitempty"`
	Orientation *string `json:"orientation,omitempty"`
	// Device-level default playlist item duration in seconds, set via the
	// updateDefaultDuration display command. Absent means "auto" (no
	// override). Must round-trip here or this typed re-marshal drops it
	// from player_status notifications before controllers can read it.
	DefaultDuration *float64 `json:"defaultDuration,omitempty"`
	// Device-level tombstone (museum label) state: "on", "off", or
	// "timed". Absent means the player never had one set and falls back
	// to "timed". Same round-trip requirement as DefaultDuration — ff-app
	// reads it to show the tombstone control's current selection.
	Tombstone *string `json:"tombstone,omitempty"`
	// SeriesPlayback is controld-owned, same drop-then-set contract as
	// Overlay/SignatureStatus below: the player never sends this (it has no
	// concept of a series-level device override), so a reply that carries
	// one is dropped and the field is set only from annotateSeriesPlayback
	// from the commandrouter-owned seriesplayback.Store. nil means no device
	// override is set (the series' own document/catalog default applies) —
	// ff-app reads this the same way it reads Tombstone/DefaultDuration, to
	// show the series-playback control's current selection.
	SeriesPlayback *dp1.SeriesPlaybackMode `json:"seriesPlayback,omitempty"`
	// AutoUpdate is controld-owned (feral-file#3657): default true when the
	// firmware supports setAutoUpdate, omitted on older firmware.
	AutoUpdate *bool `json:"autoUpdate,omitempty"`
}

// OverlayOwner identifies which subsystem's overlay.Painter currently owns
// the player screen — the controller-internal Kind prefix
// ("mint:"/"setup:"), spelled out for the wire.
type OverlayOwner string

const (
	// OverlayOwnerMint is mintpairing's browser-pairing overlay.
	OverlayOwnerMint OverlayOwner = "mint"
	// OverlayOwnerSetup is setupui's narration overlay (the claim QR among
	// its other states).
	OverlayOwnerSetup OverlayOwner = "setup"
)

// Overlay is PlayerStatus.Overlay's shape (issue #381): whatever overlay is
// currently on the player, from whichever owner painted it.
type Overlay struct {
	// Owner is which Kind prefix (and therefore which Painter) currently
	// owns the screen.
	Owner OverlayOwner `json:"owner"`
	// State is the overlay's Kind, trimmed of its owner prefix: for
	// Owner == "mint", "pairing_code" | "request_received" |
	// "creating_token"; for Owner == "setup", whichever setupui narration
	// state is currently painted (for example "claim_qr", "scanning",
	// "joining", "updating", "finalizing" — see setupui's own state
	// constants; this field reports whatever setupui reports, not a
	// curated subset). Never "hidden" for either owner: a hidden overlay
	// is reported by the whole Overlay object being absent, not by a
	// State value.
	State string `json:"state"`
	// ChannelID, PairingCode, ExpiresAt are mint-pairing-specific and set
	// only when Owner == "mint" — setupui's narration carries no
	// equivalent identifiers. PairingCode/ExpiresAt are further gated to
	// State == "pairing_code": once a browser has joined
	// (request_received/creating_token) there is no code left on screen
	// to go stale. The app needs ExpiresAt to tell a still-valid displayed
	// code from one that has silently expired.
	ChannelID   string     `json:"channelId,omitempty"`
	PairingCode string     `json:"pairingCode,omitempty"`
	ExpiresAt   *time.Time `json:"expiresAt,omitempty"`
}

// BuildMintOverlay converts a mintpairing.Service.OverlayStatus() snapshot
// into this field's wire shape with Owner "mint", or nil when nothing is
// showing (issue #381). Takes the snapshot's fields rather than the
// mintpairing type itself so this package does not gain a dependency on
// mintpairing: shared by the poller's pushed player_status
// (SetOverlaySource's wiring) and the commandrouter's direct checkStatus
// reply annotation, so both surfaces derive the wire shape from one
// conversion and can never disagree on what "showing" maps to. The
// Owner-"setup" case needs no equivalent builder — it has no conditional
// sub-fields, so CombineOverlaySources below constructs it inline.
func BuildMintOverlay(showing bool, state, channelID, pairingCode string, expiresAt time.Time) *Overlay {
	if !showing {
		return nil
	}
	out := &Overlay{Owner: OverlayOwnerMint, State: state, ChannelID: channelID}
	// PairingCode/ExpiresAt are only ever set together by
	// mintpairing.OverlayStatus (State == "pairing_code"); mirror that
	// pairing here rather than re-deriving it from State.
	if pairingCode != "" {
		out.PairingCode = pairingCode
		if !expiresAt.IsZero() {
			e := expiresAt
			out.ExpiresAt = &e
		}
	}
	return out
}

// CombineOverlaySources builds the one function both status surfaces ask for
// "whatever overlay is on the player" (issue #381): the poller's pushed
// player_status (Poller.SetOverlaySource) and the commandrouter's direct
// checkStatus reply, which bypasses the poller entirely. The composition root
// wires the SAME returned closure into both, so the two can never disagree
// about what is on screen.
//
// Precedence is mint-then-setup, and it is an ordering, not an arbitration:
// the shared overlay.Controller already guarantees at most one owner holds
// the screen, so at most one of these two sources can report something. The
// order therefore only decides which is consulted first, and mint goes first
// because its snapshot carries the richer fields (channelId/pairingCode/
// expiresAt) — reversing it would not change any reachable answer, but it
// would make the cheaper probe the one that runs on every poll.
//
// mint returns the already-converted mint overlay (BuildMintOverlay's result)
// rather than the mintpairing snapshot, so this package keeps no dependency
// on mintpairing; setup is setupui.Service.CurrentNarrationState's shape,
// whose false means "nothing of setupui's is on the screen" — note that it is
// a RESOLVED-display answer, not the pushed intent, which is what makes nil
// here mean the viewer is looking at artwork. Either source may be nil (an
// unwired build), read as "nothing showing", mirroring the nil-safe
// single-writer contract of the poller's other sources.
func CombineOverlaySources(mint func() *Overlay, setup func() (string, bool)) func() *Overlay {
	return func() *Overlay {
		if mint != nil {
			if o := mint(); o != nil {
				return o
			}
		}
		if setup != nil {
			if state, ok := setup(); ok {
				return &Overlay{Owner: OverlayOwnerSetup, State: state}
			}
		}
		return nil
	}
}

//go:generate mockgen -source=status.go -destination=../mocks/status.go -package=mocks -mock_names=Poller=MockStatusPoller

type Poller interface {
	Start(ctx context.Context)
	Stop()
	ForceRefresh()
	FetchPlayerStatus(ctx context.Context) (*PlayerStatus, error)
	SuppressPlayerNotifications(suppress bool)
	// SetStampObserver registers the callback invoked with each round's
	// observed document stamp (design doc §2.1 source 3: playersession bumps
	// its generation on a mismatch against what IT last stamped). Called on
	// every successful checkStatus round-trip. present reports whether the
	// connected player carried a stamp field AT ALL: false (an old player
	// that omits it entirely) must never be treated as a mismatch —
	// playersession.Session.ObserveStatusStamp reads present to distinguish
	// "source unavailable" from "the player's document has no stamp", which
	// is itself a genuine mismatch once a baseline exists. Set once at wiring
	// time, before Start; nil is safe (no-op) and is what a build without a
	// session leaves it as.
	SetStampObserver(fn func(stamp string, present bool))
	// SetVerificationLookup registers the function pollPlayerStatus asks for
	// the on-screen playlist's signature verdict (see
	// PlayerStatus.SignatureStatus). Called with the reply's playlist id and
	// URL (either may be empty); a false return omits the field. Same
	// set-once-before-Start, single-writer contract as SetStampObserver;
	// nil is safe (no-op) and is what a build with verification disabled
	// leaves it as.
	SetVerificationLookup(fn func(id, url string) (string, bool))
	// SetOverlaySource registers the function pollPlayerStatus asks for
	// whatever overlay is currently on screen, from whichever owner (see
	// PlayerStatus.Overlay, issue #381). Called on every successful
	// checkStatus round-trip, mirroring SetVerificationLookup's contract
	// exactly: set once at wiring time before Start, single writer,
	// nil-safe (no-op, which is what an unwired build leaves it as).
	SetOverlaySource(fn func() *Overlay)
	// SetSeriesPlaybackSource registers the function pollPlayerStatus asks
	// for the current device-level series-playback override (see
	// PlayerDeviceSettings.SeriesPlayback). Called on every successful
	// checkStatus round-trip, mirroring SetOverlaySource's contract exactly:
	// set once at wiring time before Start, single writer, nil-safe (no-op,
	// which is what an unwired build leaves it as).
	SetSeriesPlaybackSource(fn func() *dp1.SeriesPlaybackMode)
}

// poller publishes native player and device status through existing controller transports.
type poller struct {
	sync.RWMutex
	player       PlayerStatusSource
	relayer      relayer.Relayer
	ws           ws.WS
	deviceStatus DeviceStatus
	panelDDC     ddc.PanelDDC
	logger       *zap.Logger
	stopChan     chan struct{}
	refreshChan  chan struct{}
	json         wrapper.JSON

	// Store last status hashes per channel to avoid duplicate notifications.
	// Relayer and websocket are tracked separately so relayer can catch up after reconnect.
	lastRelayerStatusHashes map[relayer.NotificationType]string
	lastWSStatusHashes      map[relayer.NotificationType]string

	// When true, pollPlayerStatus will still fetch but not send notifications.
	// Used during OOM recovery to prevent persisting stale player state.
	suppressPlayerNotifications bool

	// Track playback state transitions for duration accumulation.
	lastPlaybackSampleAt      time.Time
	lastIsPlaying             bool
	playbackSampleInitialized bool

	// displayConnected reports whether a physical display is attached (DRM
	// connector status). Consulted before each DDC poll: with no display,
	// ddcutil can never succeed, and every 5s round would spawn three ddcutil
	// subprocesses and log an info+warn+error triplet — a permanent log flood
	// on headless devices. Field (not a direct call) so tests can stub it.
	displayConnected func() bool

	// Only accessed by the poll goroutine. A new runtime needs a fresh push.
	lastRuntimeInstance string

	// stampObserver, when set (SetStampObserver), is notified with every
	// successfully-fetched round's document stamp and whether the field was
	// present at all. Written once at wiring time before Start; read without
	// a lock on the polling goroutine, same single-writer contract as
	// displayConnected.
	stampObserver    func(stamp string, present bool)
	playbackObserver func(*PlayerStatus)

	// verificationLookup, when set (SetVerificationLookup), resolves the
	// on-screen playlist's signature verdict. Same single-writer contract as
	// stampObserver.
	verificationLookup       func(id, url string) (string, bool)
	nativeVerificationLookup func(instance string, generation uint64, id, url string) (string, bool)

	// overlaySource, when set (SetOverlaySource), resolves whatever overlay
	// is currently on screen, from whichever owner (issue #381). Same
	// single-writer contract as stampObserver/verificationLookup.
	overlaySource func() *Overlay

	// itemHealthSource, when set (SetItemHealthSource), resolves the
	// per-item media verdicts for the player's item list
	// (PlayerStatus.MediaHealth). Same single-writer contract as the
	// fields above; nil omits the field.
	itemHealthSource func(items []dp1playlist.PlaylistItem, skipped []int) []mediahealth.ItemHealth
	// seriesPlaybackSource, when set (SetSeriesPlaybackSource), resolves the
	// current device-level series-playback override. Same single-writer
	// contract as overlaySource.
	seriesPlaybackSource func() *dp1.SeriesPlaybackMode
	autoUpdateSource     func() *bool

	// healthRevision backs PlaylistSummary.HealthRevision: observed once per
	// round on the poll goroutine, read by the command router through
	// HealthRevision. It has its own lock.
	healthRevision healthRevision
}

func NewPoller(
	player PlayerStatusSource,
	r relayer.Relayer,
	ws ws.WS,
	ds DeviceStatus,
	panelDDC ddc.PanelDDC,
	json wrapper.JSON,
	logger *zap.Logger,
) Poller {
	return &poller{
		player:                  player,
		relayer:                 r,
		ws:                      ws,
		deviceStatus:            ds,
		panelDDC:                panelDDC,
		logger:                  logger,
		json:                    json,
		stopChan:                make(chan struct{}),
		refreshChan:             make(chan struct{}, 10), // Buffered channel to prevent blocking
		lastRelayerStatusHashes: make(map[relayer.NotificationType]string),
		lastWSStatusHashes:      make(map[relayer.NotificationType]string),
		displayConnected:        func() bool { return drm.DisplayConnected(drm.DefaultSysfsRoot) },
	}
}

// computeStatusHash computes a fast MD5 hash of the status data for comparison.
// It hashes hashView(data), not the payload itself: see hashView.
func (s *poller) computeStatusHash(data interface{}) (string, error) {
	jsonData, err := json.Marshal(hashView(data))
	if err != nil {
		return "", err
	}

	//nolint:gosec
	hash := md5.Sum(jsonData)
	return fmt.Sprintf("%x", hash), nil
}

// shouldSendByHash checks whether a given channel should receive the notification.
func (s *poller) shouldSendByHash(lastHashes map[relayer.NotificationType]string, notificationType relayer.NotificationType, currentHash string) bool {
	s.RLock()
	lastHash, exists := lastHashes[notificationType]
	s.RUnlock()

	if !exists || lastHash != currentHash {
		return true
	}

	return false
}

func (s *poller) updateStatusHash(lastHashes map[relayer.NotificationType]string, notificationType relayer.NotificationType, currentHash string) {
	s.Lock()
	lastHashes[notificationType] = currentHash
	s.Unlock()
}

func (s *poller) Start(ctx context.Context) {
	s.logger.Info("Starting status polling (player and device)")

	// Ticker for player and device status (every POLL_INTERVAL, currently 5s —
	// see the constant; this comment previously said 10s, which was stale)
	statusTicker := time.NewTicker(POLL_INTERVAL)
	defer statusTicker.Stop()

	// Poll immediately on start
	s.pollRound(ctx)

	for {
		select {
		case <-ctx.Done():
			s.logger.Info("Status polling stopped due to context cancellation")
			return
		case <-s.stopChan:
			s.logger.Info("Status polling stopped")
			return
		case <-statusTicker.C:
			s.pollRound(ctx)
		case <-s.refreshChan:
			s.logger.Info("Force refreshing player status")
			s.pollRound(ctx)
		}
	}
}

// pollRound has no dependency on a browser document, page URL or CDP target.
func (s *poller) pollRound(ctx context.Context) {
	s.pollPlayerStatus(ctx)
	s.pollDeviceStatus(ctx)
	s.pollDDCStatus(ctx)
}

func (s *poller) Stop() {
	s.logger.Info("Stopping status polling")
	close(s.stopChan)
}

// SetStampObserver registers the document-stamp observer. See the Poller
// interface doc.
func (s *poller) SetStampObserver(fn func(stamp string, present bool)) {
	s.stampObserver = fn
}

// SetPlaybackObserver installs an observe-only hook before Start. The callback
// runs on the poller and must copy any retained data without doing I/O.
func SetPlaybackObserver(p Poller, fn func(*PlayerStatus)) {
	if concrete, ok := p.(*poller); ok {
		concrete.playbackObserver = fn
	}
}

// SetItemHealthSource installs the per-item media-verdict lookup
// (PlayerStatus.MediaHealth) before Start. Package-level and type-asserted,
// like SetPlaybackObserver, so the Poller interface and its mocks stay
// untouched. The callback runs on the poller with the reply's item list and
// the player's own skipped indices, and returns one entry per item or nil
// (omit the field).
func SetItemHealthSource(p Poller, fn func(items []dp1playlist.PlaylistItem, skipped []int) []mediahealth.ItemHealth) {
	if concrete, ok := p.(*poller); ok {
		concrete.itemHealthSource = fn
	}
}

func (s *poller) SetVerificationLookup(fn func(id, url string) (string, bool)) {
	s.verificationLookup = fn
}

// SetNativeVerificationLookup binds trust to the host instance and presented
// generation. A playlist ID or URL alone cannot distinguish two casts.
func SetNativeVerificationLookup(p Poller, fn func(string, uint64, string, string) (string, bool)) {
	if s, ok := p.(*poller); ok {
		s.nativeVerificationLookup = fn
	}
}

func (s *poller) SetOverlaySource(fn func() *Overlay) {
	s.overlaySource = fn
}

func (s *poller) SetSeriesPlaybackSource(fn func() *dp1.SeriesPlaybackMode) {
	s.seriesPlaybackSource = fn
}

// SetAutoUpdateSource installs the device-level automatic-updates getter
// (feral-file#3657). Package-level helper like SetItemHealthSource so Poller's
// interface and mocks stay unchanged.
func SetAutoUpdateSource(p Poller, fn func() *bool) {
	if target, ok := p.(*poller); ok {
		target.autoUpdateSource = fn
	}
}

func (s *poller) SuppressPlayerNotifications(suppress bool) {
	s.Lock()
	s.suppressPlayerNotifications = suppress
	s.Unlock()
	s.logger.Info("Player notification suppression changed", zap.Bool("suppress", suppress))
}

// ForceRefresh triggers an immediate status poll
func (s *poller) ForceRefresh() {
	select {
	case s.refreshChan <- struct{}{}:
		// Successfully queued refresh
	default:
		// Channel is full, skip this refresh request
		s.logger.Info("Refresh channel full, skipping force refresh")
	}
}

func (s *poller) pollPlayerStatus(ctx context.Context) {
	// Invalidate a prior snapshot on every unavailable/error path as well.
	observed := false
	defer func() {
		if !observed && s.playbackObserver != nil {
			s.playbackObserver(nil)
		}
	}()

	now := time.Now()

	playerStatus, err := s.FetchPlayerStatus(ctx)
	if err != nil {
		s.updateArtPlaybackMetrics(false, now)
		s.logger.Error("Failed to get native player status", zap.Error(err))

		// Preserve the external error envelope; a failed read is never an empty cast.
		errorMessage := map[string]interface{}{
			"ok":    false,
			"error": err.Error(),
		}
		s.sendNotification(ctx, relayer.NOTIFICATION_TYPE_PLAYER_STATUS, errorMessage)
		return
	}

	// Handle nil playerStatus (CDP returned nil result when player is not playing in case showing QR code)
	if s.playbackObserver != nil {
		s.playbackObserver(playerStatus)
		observed = true
	}
	if playerStatus == nil {
		s.updateArtPlaybackMetrics(false, now)
		return
	}

	if playerStatus.Runtime != nil && playerStatus.Runtime.Instance != s.lastRuntimeInstance {
		clear(s.lastRelayerStatusHashes)
		clear(s.lastWSStatusHashes)
		s.lastRuntimeInstance = playerStatus.Runtime.Instance
	}

	// Report the observed stamp regardless of notification suppression below:
	// generation tracking is not a player-facing notification, and an
	// OOM-recovery-suppressed round still reflects a real document. present
	// carries the nil/""-vs-absent distinction through untouched — Stamp==nil
	// means the connected player omitted the field entirely (old player,
	// source unavailable); Stamp!=nil (even pointing at "") means a new
	// player answered and the observer must classify it as a real value.
	if s.stampObserver != nil {
		stamp := ""
		present := playerStatus.Stamp != nil
		if present {
			stamp = *playerStatus.Stamp
		}
		s.stampObserver(stamp, present)
	}

	s.updateArtPlaybackMetrics(isArtworkPlaying(playerStatus), now)

	s.RLock()
	suppressed := s.suppressPlayerNotifications
	s.RUnlock()
	if suppressed {
		return
	}

	// Annotate BEFORE lightweightPlayerStatus blanks Playlist: the lookup
	// keys are the reply's playlist id and URL, and id lives on that struct.
	s.annotateSignatureStatus(playerStatus)
	s.annotateOverlay(playerStatus)
	s.annotateMediaHealth(playerStatus)
	s.annotateSeriesPlayback(playerStatus)
	s.annotateAutoUpdate(playerStatus)
	// After annotateMediaHealth (it reads the health) and before
	// lightweightPlayerStatus (the digest covers the real sources).
	s.annotatePlaylistSummary(playerStatus)

	lightweightPlayerStatus := s.lightweightPlayerStatus(playerStatus)

	// Always the full form. Which form each controller's sealed copy carries
	// (its opt-in, or a full body too large for its carrier) is decided per
	// copy in controlgate; plaintext copies carry this body as is
	// (statusform, spec §9.1).
	s.sendNotification(ctx, relayer.NOTIFICATION_TYPE_PLAYER_STATUS, lightweightPlayerStatus)
}

// annotatePlaylistSummary fills the members both status forms carry
// (Summarize) and advances the page revision from this round's list (every
// member of every item) and health.
func (s *poller) annotatePlaylistSummary(playerStatus *PlayerStatus) {
	if playerStatus.Items == nil {
		Summarize(playerStatus, nil, s.healthRevision.current())
		return
	}
	revision := s.healthRevision.observe(*playerStatus.Items, playerStatus.MediaHealth)
	var current *mediahealth.ItemHealth
	if i := playerStatus.Index; i != nil && *i >= 0 && *i < len(playerStatus.MediaHealth) {
		current = &playerStatus.MediaHealth[*i]
	}
	Summarize(playerStatus, current, revision)
}

// annotateSignatureStatus fills PlayerStatus.SignatureStatus from the
// verification lookup, or leaves it nil (omitted) when nothing is wired or
// the on-screen playlist is not the one controld last verified. A miss is
// deliberately silent: reporting a verdict for a playlist controld did not
// verify would be worse than reporting none.
func (s *poller) annotateSignatureStatus(playerStatus *PlayerStatus) {
	// The reply was decoded straight into PlayerStatus, so a player (or a
	// spoofed reply) could have supplied this field. It is controld-owned:
	// drop whatever arrived and set it only from the lookup below.
	playerStatus.SignatureStatus = nil
	id, url := "", ""
	if playerStatus.Playlist != nil {
		id = playerStatus.Playlist.ID
	}
	if playerStatus.PlaylistURL != nil {
		url = *playerStatus.PlaylistURL
	}
	if runtime := playerStatus.Runtime; runtime != nil {
		if s.nativeVerificationLookup != nil && runtime.Presented != nil {
			if verdict, ok := s.nativeVerificationLookup(runtime.Instance, runtime.Presented.Generation, id, url); ok {
				playerStatus.SignatureStatus = &verdict
			}
		}
		return
	}
	if s.verificationLookup == nil {
		return
	}
	if status, ok := s.verificationLookup(id, url); ok {
		playerStatus.SignatureStatus = &status
	}
}

// annotateOverlay fills PlayerStatus.Overlay from the overlay source, or
// leaves it nil (omitted) when nothing is wired or nothing is showing
// (issue #381). Same drop-then-set contract as annotateSignatureStatus: the
// reply was decoded straight into PlayerStatus, so a player (or a spoofed
// reply) could have supplied this field too — it is controld-owned, and
// whatever overlay is current is the one thing on this page the player's
// own checkStatus reply never describes (a CDP evaluation painted over the
// page, not a navigation it would report).
func (s *poller) annotateOverlay(playerStatus *PlayerStatus) {
	playerStatus.Overlay = nil
	if s.overlaySource == nil {
		return
	}
	playerStatus.Overlay = s.overlaySource()
}

// annotateMediaHealth fills PlayerStatus.MediaHealth from the item-health
// source, index-aligned with Items, or leaves it nil (omitted) when nothing
// is wired, there is no item list, or the lookup answers a list of another
// length (a misaligned annotation would label the wrong work). Same
// drop-then-set contract as annotateSignatureStatus: the field is
// controld-owned and whatever the reply carried is discarded.
func (s *poller) annotateMediaHealth(playerStatus *PlayerStatus) {
	playerStatus.MediaHealth = nil
	if s.itemHealthSource == nil || playerStatus.Items == nil || len(*playerStatus.Items) == 0 {
		return
	}
	health := s.itemHealthSource(*playerStatus.Items, playerStatus.SkippedIndices)
	if len(health) != len(*playerStatus.Items) {
		return
	}
	playerStatus.MediaHealth = health
}

// annotateSeriesPlayback fills PlayerStatus.DeviceSettings.SeriesPlayback
// from the series-playback source, or leaves it nil (omitted) when nothing
// is wired or no device override is set. Same drop-then-set contract as
// annotateOverlay: the reply was decoded straight into PlayerStatus, so a
// player (or a spoofed reply) could have supplied this field too, even
// though the player has no actual concept of it — it is controld-owned.
//
// DeviceSettings itself may be nil if the reply carried none of its other
// fields either; a non-nil override must not be dropped just because this
// round's reply happened to omit everything else under deviceSettings, so a
// PlayerDeviceSettings is allocated here rather than skipped.
func (s *poller) annotateSeriesPlayback(playerStatus *PlayerStatus) {
	if playerStatus.DeviceSettings != nil {
		playerStatus.DeviceSettings.SeriesPlayback = nil
	}
	if s.seriesPlaybackSource == nil {
		return
	}
	mode := s.seriesPlaybackSource()
	if mode == nil {
		return
	}
	if playerStatus.DeviceSettings == nil {
		playerStatus.DeviceSettings = &PlayerDeviceSettings{}
	}
	playerStatus.DeviceSettings.SeriesPlayback = mode
}

func (s *poller) annotateAutoUpdate(playerStatus *PlayerStatus) {
	if playerStatus.DeviceSettings != nil {
		playerStatus.DeviceSettings.AutoUpdate = nil
	}
	if s.autoUpdateSource == nil {
		return
	}
	enabled := s.autoUpdateSource()
	if enabled == nil {
		return
	}
	if playerStatus.DeviceSettings == nil {
		playerStatus.DeviceSettings = &PlayerDeviceSettings{}
	}
	playerStatus.DeviceSettings.AutoUpdate = enabled
}

func (s *poller) sendNotification(ctx context.Context, notificationType relayer.NotificationType, message interface{}) {
	if message == nil {
		s.logger.Debug("Notification message is nil, skipping notification",
			zap.String("notification_type", string(notificationType)))
		return
	}

	currentHash, err := s.computeStatusHash(message)
	forceSend := err != nil
	if forceSend {
		// If hash cannot be computed, attempt to send anyway.
		s.logger.Warn("Failed to compute status hash, sending notification without dedupe",
			zap.String("notification_type", string(notificationType)),
			zap.Error(err))
	}

	relayerConnected := s.relayer.IsConnected()

	data := map[string]interface{}{
		"type":                 "notification",
		"notification_type":    string(notificationType),
		"message":              message,
		"persist_record_count": 1,
	}

	// Send the notification via relayer only when connected.
	if relayerConnected {
		if forceSend || s.shouldSendByHash(s.lastRelayerStatusHashes, notificationType, currentHash) {
			if err := s.relayer.Send(ctx, data); err != nil {
				// The handle reports connected while only the v2 relay is
				// up; the legacy send then just finds no socket, every
				// round, and is retried once it reconnects.
				logSendFailure := s.logger.Error
				if errors.Is(err, relayer.ErrNotConnected) {
					logSendFailure = s.logger.Debug
				}
				logSendFailure("Failed to send notification via relayer",
					zap.String("notification_type", string(notificationType)),
					zap.Error(err),
				)
			} else {
				s.updateStatusHash(s.lastRelayerStatusHashes, notificationType, currentHash)
			}
		}
	}

	// Send the data via websocket
	if forceSend || s.shouldSendByHash(s.lastWSStatusHashes, notificationType, currentHash) {
		if err := s.ws.SendAll(data); err != nil {
			s.logger.Error("Failed to send notification via websocket",
				zap.String("notification_type", string(notificationType)),
				zap.Error(err),
			)
		} else {
			s.updateStatusHash(s.lastWSStatusHashes, notificationType, currentHash)
		}
	}
}

func (s *poller) FetchPlayerStatus(ctx context.Context) (*PlayerStatus, error) {
	return s.player.FetchPlayerStatus(ctx)
}

// lightweightPlayerStatus creates a lightweight player status by removing the large fields (Playlist) from the player status
// For all items, remove the source field from the item
//
// The filter drops what a controller cannot USE, which is not the same as
// dropping whatever is large — the two only coincide for Playlist, whose items
// this payload already carries. In particular an item's inlineManifest
// (playlists extension §3.6) is deliberately kept even though it can be the
// largest field here: the ref-manifest spec recommends a ceiling of 64 KB per
// manifest (core/v1.1.0/ref-manifest.md §8), against an item that is otherwise
// a few hundred bytes.
//
// It is kept because it carries the artwork's ARTIST names, which no other
// field on player_status supplies — item.title survives this filter, artists
// have no item-level counterpart at all. (The manifest's own title is also
// usually the richer one, carrying e.g. the year, which is why ff-player's
// tombstone prefers it; but that is a nicety, the artist line is the part that
// simply disappears.) Trimming the manifest to shrink the payload would take
// that away silently, leaving controllers no way to name who made the work.
//
// Source, by contrast, is blanked precisely because it is dead weight on this
// wire: it is the cache identity and the URL Chromium loads, not something a
// status consumer acts on.
func (s *poller) lightweightPlayerStatus(playerStatus *PlayerStatus) *PlayerStatus {
	items := make([]dp1playlist.PlaylistItem, 0)
	if playerStatus.Items != nil {
		items = make([]dp1playlist.PlaylistItem, 0, len(*playerStatus.Items))
		for _, item := range *playerStatus.Items {
			itemCopy := item
			itemCopy.Source = ""
			items = append(items, itemCopy)
		}
	}

	playerStatus.Items = &items
	playerStatus.Playlist = &dp1.Playlist{}
	// An independently updated daemon may still hear the older source-bearing
	// showing key. Only canonical UUIDs may cross either notification channel.
	if settings := playerStatus.DeviceSettings; settings != nil && settings.ShowingKey != nil {
		if !playerresponse.IsCanonicalShowingKey(*settings.ShowingKey) {
			settings.ShowingKey = nil
		}
	}
	// Stamp is the playersession generation carrier (§2.1 source 3), an
	// internal implementation detail of this daemon — it must not leak onto
	// the relayer-facing player_status payload.
	playerStatus.Stamp = nil
	// The raw outcome ring carries item sources and is an input to the media
	// observation store, not a controller surface: MediaHealth (set by
	// annotateMediaHealth) is the digested, source-free form that ships.
	playerStatus.Outcomes = nil
	playerStatus.SkippedIndices = nil
	return playerStatus
}

func (s *poller) pollDeviceStatus(ctx context.Context) {
	// Check if relayer is connected before polling
	if !s.relayer.IsConnected() {
		return
	}

	// Get device status using the shared function
	deviceStatus, err := s.deviceStatus.GetStatus(ctx)
	if err != nil {
		s.logger.Error("Failed to get device status", zap.Error(err))
		return
	}

	s.sendNotification(ctx, relayer.NOTIFICATION_TYPE_DEVICE_STATUS, deviceStatus)
}

// ddcPollTimeout bounds how long a single DDC status collection may run.
// CollectStatus shells out to ddcutil (detect + getvcp, each with a retry
// path), so worst-case is ~4 subprocess invocations over I2C. 15 seconds is
// generous for healthy hardware but short enough to prevent a bad I2C/DDC path
// from blocking the main poll loop indefinitely.
const ddcPollTimeout = 15 * time.Second

func (s *poller) pollDDCStatus(ctx context.Context) {
	if !s.relayer.IsConnected() {
		return
	}

	// Refresh the tracker's display fingerprint every round, BEFORE the
	// no-display gate below can skip out. ShouldPoll's side effect is the
	// poller's only per-tick fingerprint observation; if it only ran while a
	// display is connected, an unplugged/powered-off period would be invisible
	// to the tracker (the poller stops looking exactly while the topology is
	// different), and verdicts latched around power-off (unsupported,
	// recovery-futile) would survive an off→on cycle whose end state
	// fingerprints identically to the start. Observing the "off" topology
	// resets the tracker, so the monitor's return starts a fresh display
	// generation — which also re-arms Generation()-keyed consumers like the
	// sleep panel leg's retry cap.
	shouldPoll := s.panelDDC != nil && s.panelDDC.ShouldPoll()

	// Headless: no DRM connector is connected, so ddcutil cannot find a display
	// and CollectStatus would fail (with recovery retries) every round. Skip the
	// poll; plugging a monitor in flips the connector to "connected" via HPD and
	// the next 5s round resumes polling. Cloud-initiated DDC commands still go
	// through the executor and report their own errors, so this only quiets the
	// background poll. A nil check keeps hand-constructed pollers (tests) safe.
	//
	// Both skip paths still push a one-shot "panel unreadable" DDC status (the
	// hash dedup in sendNotification collapses repeats): consumers that cached
	// the last real panel status (e.g. a brightness slider in the app) would
	// otherwise show stale values forever, because pre-gate code kept emitting
	// an Errors-carrying status when the panel became unreadable.
	if s.displayConnected != nil && !s.displayConnected() {
		s.sendNotification(ctx, relayer.NOTIFICATION_TYPE_DDC_STATUS, ddcStatusNoDisplay())
		return
	}

	// The availability tracker judged the display DDC/CI-incapable; it
	// re-probes on display changes and on a slow interval. Not a fault — stay
	// quiet instead of logging every 5s round.
	if !shouldPoll {
		s.sendNotification(ctx, relayer.NOTIFICATION_TYPE_DDC_STATUS, ddcStatusUnsupported())
		return
	}

	ddcCtx, cancel := context.WithTimeout(ctx, ddcPollTimeout)
	defer cancel()

	ddcStatus, err := s.panelDDC.CollectStatus(ddcCtx)
	if err != nil {
		s.logger.Error("Failed to get DDC panel status", zap.Error(err))
		return
	}

	// A failed reprobe of a panel the tracker still judges unavailable must
	// push the SAME steady "unsupported" payload the skip path above pushes,
	// not the raw per-field ddcutil errors. Otherwise the two payloads
	// alternate in the per-type hash dedup (skip rounds send one, reprobe
	// rounds the other) and BOTH go to the relayer every reprobe cycle,
	// forever, while a monitor is merely powered off. ShouldPoll is false
	// right after a failed reprobe (the failure re-armed the next window) and
	// true after a successful one, so real status flows the moment the panel
	// answers again — and first-time failures of a not-yet-demoted panel still
	// surface their real error fields.
	if !s.panelDDC.ShouldPoll() {
		s.sendNotification(ctx, relayer.NOTIFICATION_TYPE_DDC_STATUS, ddcStatusUnsupported())
		return
	}

	s.sendNotification(ctx, relayer.NOTIFICATION_TYPE_DDC_STATUS, ddcStatus)
}

// ddcStatusNoDisplay / ddcStatusUnsupported are the poll-skip notifications:
// same DdcPanelStatus shape (Errors map) the pre-tracker code produced when
// ddcutil could not read the panel, so wire consumers need no new handling.
// Fresh values per call — sendNotification marshals asynchronously to two
// channels and must never share mutable state.
func ddcStatusNoDisplay() *ddc.DdcPanelStatus {
	return &ddc.DdcPanelStatus{Errors: map[string]string{"panel": "no display connected"}}
}

func ddcStatusUnsupported() *ddc.DdcPanelStatus {
	return &ddc.DdcPanelStatus{Errors: map[string]string{"panel": "display does not support DDC/CI"}}
}

// hashView is what the send-on-change hash compares for one notification
// payload. A player status leaves out runtime.media, which the payload still
// carries.
//
// Why (feral-file#3597 part E): the native host's media block holds sample
// times and frame counters, so it differs on every 5 s poll and defeated the
// hash, turning a send-on-change push into one full status (every item) per
// poll. Each push occupies the relay v2 per-peer send slot that a command
// reply also needs, which is what delayed the phone's replies. No controller
// reads runtime (ff-app, ff-cli and the Play SDK ignore it), so a status
// whose only change is media need not go out; the next real change carries
// the current media with it. Anything that must still reach a controller on
// its own must not live in runtime.media.
//
// LOCKSTEP: controlgate.RelayV2.Publish's snapshot dedupe compares the same
// view (controlgate.playerStatusChangeView); change both together.
func hashView(data interface{}) interface{} {
	ps, ok := data.(*PlayerStatus)
	if !ok || ps == nil || ps.Runtime == nil || ps.Runtime.Media == nil {
		return data
	}
	runtime := *ps.Runtime
	runtime.Media = nil
	view := *ps
	view.Runtime = &runtime
	return &view
}
