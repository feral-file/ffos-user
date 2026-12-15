// Package playlistschedule filters DP-1 playlists by displayAt and advances
// them on a timer. Controld owns this path so the player can keep playing a
// normal (already filtered) playlist with no scheduling awareness.
package playlistschedule

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"time"

	"github.com/display-protocol/dp1-go/displayat"
	dp1playlist "github.com/display-protocol/dp1-go/playlist"
	"go.uber.org/zap"

	"github.com/feral-file/ffos-user/components/feral-controld/commands"
	"github.com/feral-file/ffos-user/components/feral-controld/dp1"
	"github.com/feral-file/ffos-user/components/feral-controld/playercontrol"
	"github.com/feral-file/ffos-user/components/feral-controld/playerresponse"
	"github.com/feral-file/ffos-user/components/feral-controld/sleepschedule"
	"github.com/feral-file/ffos-user/components/feral-controld/wrapper"
)

const displayAtMaxTick = 60 * time.Second

// pushRetryBaseDelay/pushRetryMaxDelay bound the backoff used to resend a
// cutover push that CDP rejected or failed to deliver. Capped at
// displayAtMaxTick's granularity so a broken link cannot be hammered, while
// still guaranteeing the cutover is retried instead of sticking silently.
const (
	pushRetryBaseDelay   = 5 * time.Second
	pushRetryMaxDelay    = 60 * time.Second
	pushRetryMaxAttempts = 5
)

// errStopped marks a push dropped because the scheduler is shutting down. It
// must stay distinguishable from a genuine push failure: a stopped push must
// never arm a retry, or Stop would spawn the very goroutine it is retiring.
var errStopped = errors.New("playlist scheduler stopped")

//go:generate mockgen -source=scheduler.go -destination=../mocks/playlistschedule.go -package=mocks -mock_names=Scheduler=MockPlaylistScheduler

// Scheduler caches the full displayAt playlist, exposes the active set for
// the player, and re-pushes when the next displayAt threshold is crossed.
type Scheduler interface {
	// Prepare caches a displayAt playlist and returns the active set for the
	// player. Playlists without item-level displayAt clear any prior schedule
	// and are returned unchanged.
	Prepare(playlist *dp1.Playlist) *dp1.Playlist
	// PrepareWithSource is Prepare plus the original refreshable source identity.
	// URL display requests must keep playlistUrl on scheduler-owned pushes so the player
	// status remains refreshable and restart validation can tie persisted cache
	// ownership back to a stable source.
	PrepareWithSource(playlist *dp1.Playlist, source Source) *dp1.Playlist
	// RecomputeNow re-filters the cached playlist and force-displays it to the
	// player (now_display, not refresh). Used on timer fire, wake, CDP
	// reconnect, and after a transient network refresh failure that still has
	// a usable cache. Force-display is required so a displayAt cutover is not
	// deferred until the current artwork finishes its duration. No-op when
	// nothing is cached, or when a restart-restored source has not yet been
	// refetched into an in-memory playlist.
	RecomputeNow(ctx context.Context)
	// ResumePersisted arms timers and force-displays from the in-memory full
	// playlist. It is used only after the refresher has reconstructed scheduler
	// state from a fetched source or after a transient refresh failure while a
	// non-pending in-memory cache already exists.
	ResumePersisted(ctx context.Context)
	// RestoredPending reports whether a durable source was loaded at startup
	// and still needs to be fetched into an in-memory full playlist before
	// normal recompute paths may use it.
	RestoredPending() bool
	// SourceMatches reports whether the current scheduler cache belongs to the
	// supplied refreshable source. Callers use it before falling back to cached
	// displayAt state after a transient refresh failure.
	SourceMatches(source Source) bool
	// Source returns the refreshable identity owned by the scheduler. While it
	// is non-zero, refreshers must resolve this source instead of trusting the
	// player's filtered (and potentially stale) status. It also lets startup
	// reconstruct a persisted schedule before the player has crossed its first
	// displayAt boundary.
	Source() Source
	// Clear drops the cached displayAt playlist and cancels the transition
	// timer under the player-push lock so an in-flight RecomputeNow cannot
	// start a new push after the clear.
	Clear()
	// ClearThenWithPlayerPush clears the cache and runs fn while still holding
	// the player-push lock. Use it only when a caller can prove the paired
	// player write replaces scheduler-owned playback. If fn returns false, the
	// previous cache is restored before releasing the lock because the player
	// did not accept the transition.
	ClearThenWithPlayerPush(fn func() bool)
	// WithPlayerPush serializes CDP playlist updates against timer/wake
	// recomputes. Display request and refresh paths must wrap their displayPlaylist CDP
	// send so a stale RecomputeNow cannot overwrite a newer display request mid-flight.
	WithPlayerPush(fn func())
	// SetPushObserver registers fn to run around every scheduler-owned push
	// (timer cutover, wake, CDP reconnect, retry), under the player-push
	// lock so it is ordered against display request/refresh sends: once with
	// PushStarting just before the CDP send, and once with PushAccepted
	// after a reply the player accepted (never after a rejection). The one
	// consumer today is signature verification's active-verdict slot: it
	// invalidates at PushStarting — the player may be showing the new
	// cohort from the moment the send lands — and promotes the parked
	// verdict at PushAccepted, the only point at which controld learns the
	// cohort actually reached the screen (feral-file/ffos-user#307). Set
	// once at wiring time before any push; nil is a no-op.
	SetPushObserver(fn func(PushPhase))
	// SetInlineDynamicSource retains the last inline dynamic playlist a display request
	// accepted, WITH its signature verdict, or clears it with nil. A
	// non-displayAt display request makes PrepareWithSource drop the scheduler source,
	// and player status serializes without the verdict (dp1.Playlist.
	// Verification is json:"-"), so without this a refresh would lose the
	// original verdict in its diagnostics (feral-file/ffos-user#307). Survives
	// the non-displayAt source clear precisely because it is a separate slot.
	SetInlineDynamicSource(playlist *dp1.Playlist)
	// InlineDynamicSource returns the retained verified inline dynamic
	// document (a clone, verdict intact), or nil. The refresher prefers it
	// over the player-status copy when the on-screen playlist id matches.
	InlineDynamicSource() *dp1.Playlist
	// SetRefreshSource retains the full refreshable source identity (URL or
	// inline dynamic) behind the playlist with playlistID, independent of
	// displayAt scheduling. A separate slot from source for the same reason
	// inlineDynamic is one: PrepareWithSource only persists source into the
	// scheduler's own field for a scheduled result (see its doc), so a
	// recastForMode re-display of an UNSCHEDULED series — which reaches the
	// player as a static dp1_call with no playlistUrl/dynamicQuery of its
	// own (see recastForMode's doc) — would otherwise leave the refresher
	// with no trace of the original source at all (feralfile-bot F1 on PR
	// #454, 2026-11-10 14:15). A later display with a different id simply
	// overwrites the one slot; call with a zero Source to clear it.
	SetRefreshSource(playlistID string, source Source)
	// RefreshSource returns the source last retained by SetRefreshSource if
	// playlistID matches, else the zero Source. The id check keeps a
	// retained source from a since-superseded display request (a different playlist,
	// or default playback) from being reused for whatever is actually on
	// screen now.
	RefreshSource(playlistID string) Source
	// AuthorityToken changes whenever scheduler-owned playlist authority
	// changes. Refreshers snapshot it before slow URL/dynamic resolution and
	// re-check under WithPlayerPush so stale refresh results cannot overwrite a
	// newer scheduler-owned display request.
	AuthorityToken() uint64
	// Commit persists the scheduler state currently accepted by the player.
	// Display request paths call it only after CDP returns ok so durable restart recovery
	// never leads the player-visible playlist.
	Commit()
	Snapshot() Snapshot
	Restore(Snapshot)
	// HasCache reports whether a displayAt playlist is currently cached.
	HasCache() bool
	// SetProjector installs the content-policy projection applied to every
	// scheduler-owned push. Optional; nil leaves pushes unprojected.
	SetProjector(Projector)
	// SetHintSource installs the media-health hint source for cutover pushes.
	SetHintSource(fn HintSource)
	// Stop latches shutdown and is not reversible: afterwards no recompute pass
	// writes to the player and no new transition timer or push retry is armed.
	// It returns without waiting for a CDP send that is already in flight; see
	// the scheduler's stopped field for that trade-off.
	Stop()
}

// Projector re-applies the device's CURRENT content policy to a scheduler-owned
// active set just before it is displayed, returning the admitted items and whether
// the projection came out empty.
//
// It exists because a cutover is the one display request the command router does not
// mediate: the router filters a playlist once, at accept time, and the scheduler
// then replays cohorts of that cached document at each displayAt boundary. A
// policy tightened after the display request would otherwise never reach those later
// cohorts, so a work blocked at 23:59 would still appear at midnight.
//
// It MUST NOT take the content-policy store lock: the router holds that lock
// for the whole displayPlaylist call, including WithPlayerPush, so taking it
// from a push would invert the lock order against pushMu. Read the store's
// lock-free Snapshot instead.
type Projector func(playlist *dp1.Playlist, contentContext string) (projected *dp1.Playlist, empty bool)

type Snapshot struct {
	full            *dp1.Playlist
	lastActive      []dp1playlist.PlaylistItem
	restoredPending bool
	source          Source
}

// LocationFunc returns the device-local timezone used to resolve timezone-less
// displayAt values. Injected so tests can pin a zone without depending on
// /etc/localtime.
type LocationFunc func() *time.Location

type scheduler struct {
	mu sync.Mutex
	// pushMu serializes player playlist CDP writes from RecomputeNow against
	// display request/refresh sends wrapped in WithPlayerPush. Cache mutations under mu
	// stay unlocked during CDP so Prepare latency is not gated on Chromium.
	pushMu sync.Mutex

	ctx    context.Context
	player playercontrol.Sender
	clock  wrapper.Clock
	locFn  LocationFunc
	logger *zap.Logger
	store  Store

	// full is the last displayAt playlist (complete item list). The player
	// only ever receives the filtered active set derived from this cache.
	full *dp1.Playlist
	// lastActive tracks the active set last sent or about to be sent by the
	// owning display path. Bounded timer rechecks use it to absorb wall-clock jumps
	// without force-displaying the same playlist every minute.
	lastActive []dp1playlist.PlaylistItem
	// generation increments on every Prepare/clear so a RecomputeNow that
	// snapshotted an older cache can drop its push after a newer display request wins.
	generation uint64
	// restoredPending marks a durable source loaded at startup but not yet
	// refreshed into a full in-memory playlist. CDP reconnect/wake/timer paths
	// must not push until the refresher fetches the source and prepares a fresh
	// playlist.
	restoredPending bool
	// pushObserver, when set (SetPushObserver), runs around each
	// scheduler-owned push, inside push and therefore under pushMu. Written
	// once before any push; read without a lock on the push path, same
	// single-writer contract as status.poller's observers.
	pushObserver func(PushPhase)
	// inlineDynamic is the retained verified inline dynamic source (see
	// SetInlineDynamicSource). Guarded by mu; a separate slot from source so
	// it outlives the non-displayAt source clear.
	inlineDynamic *dp1.Playlist
	// refreshSourceID/refreshSource: see SetRefreshSource's doc. Guarded by
	// mu; a separate slot from source for the same reason inlineDynamic is.
	refreshSourceID string
	refreshSource   Source
	// source tracks the refreshable identity for scheduler-owned pushes. The
	// full cached playlist supplies future items; source keeps player status
	// tied to the controller/refresher URL that can be re-resolved later.
	source Source

	// cancelTimer cancels the in-flight next-displayAt wait. Controld must not
	// keep a stale timer after a new display request or after Stop — otherwise a late fire
	// would push an obsolete active set over the current playlist.
	cancelTimer context.CancelFunc

	// pushRetryCancel cancels an in-flight cutover-push retry wait. This is
	// independent of cancelTimer: armTimerLocked only arms for a *future*
	// displayAt boundary, so once the last boundary in the cache has already
	// passed there is nothing left for it to re-arm if the cutover push then
	// fails or is rejected. pushRetry exists specifically to resend that
	// already-due cutover instead of leaving the player stuck on the
	// pre-boundary active set until an unrelated wake/reconnect/Prepare.
	pushRetryCancel context.CancelFunc
	// pushRetryAttempt counts consecutive failed/rejected cutover pushes since
	// the last success, Prepare, Clear, or Restore. Drives capped exponential
	// backoff and a bounded attempt ceiling.
	pushRetryAttempt int

	// projector re-applies the current content policy to every scheduler-owned
	// push. Read under mu, called outside it (see Projector).
	projector  Projector
	hintSource HintSource

	// stopped latches at Stop and gates player writes during shutdown.
	// Canceling the timer contexts is not enough on its own: a timer or retry
	// goroutine that already returned from SleepContext observes no context
	// afterwards, so it must re-read this flag under mu — both at the top of
	// recompute and again immediately before the CDP send.
	//
	// Upheld: once Stop has latched, no further recompute pass writes to the
	// player, no new timer or retry goroutine is armed, and a goroutine parked
	// on pushMu drops its push on wake instead of sending.
	//
	// Deliberately NOT upheld: a push that already passed the pre-send gate may
	// still begin its CDP send concurrently with Stop. Linearizing "Stop
	// returned" against "send started" would require holding a lock across
	// cdp.Send (bounded at 15s) while main.go force-exits after
	// SHUTDOWN_TIMEOUT (2s) — blocking Stop there would convert one slow player
	// write into a failed shutdown. That racing push is a correct cutover
	// computed from a valid cache, so letting it land is the cheaper trade.
	stopped bool
}

// New builds a scheduler. locFn may be nil; LocalTimezone is used in that case.
func New(
	ctx context.Context,
	player playercontrol.Sender,
	clock wrapper.Clock,
	locFn LocationFunc,
	logger *zap.Logger,
) Scheduler {
	return NewWithStore(ctx, player, clock, locFn, nil, logger)
}

// NewWithStore builds a scheduler that restores the last refreshable scheduled
// source from durable state. Used by production so a controld-only restart can
// refetch URL/dynamic displayAt schedules before future cutovers resume.
func NewWithStore(
	ctx context.Context,
	player playercontrol.Sender,
	clock wrapper.Clock,
	locFn LocationFunc,
	store Store,
	logger *zap.Logger,
) Scheduler {
	if locFn == nil {
		locFn = sleepschedule.LocalTimezone
	}
	s := &scheduler{
		ctx:    ctx,
		player: player,
		clock:  clock,
		locFn:  locFn,
		logger: logger,
		store:  store,
	}
	if s.hostOwnsSchedule() {
		s.restoreStaticRefreshSource()
	} else {
		s.restorePersisted()
	}
	return s
}

func (s *scheduler) hostOwnsSchedule() bool {
	owner, ok := s.player.(interface{ OwnsSchedule() bool })
	return ok && owner.OwnsSchedule()
}
func (s *scheduler) HasCache() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.full != nil
}

func (s *scheduler) SetProjector(p Projector) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.projector = p
}

// HintSource returns the displayPlaylist `mediaHealth` argument for the
// items about to be pushed (feral-file/ffos-user#392), or nil for none. The
// scheduler's cutover pushes build their own command, so they carry the
// hint the same way commandrouter's display requests do; the value is opaque here.
type HintSource func(items []dp1playlist.PlaylistItem) interface{}

// SetHintSource installs the media-health hint source. Set once at wiring
// time; nil sends no hints.
func (s *scheduler) SetHintSource(fn HintSource) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hintSource = fn
}

func (s *scheduler) RestoredPending() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.restoredPending
}

func (s *scheduler) SourceMatches(source Source) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.source.Matches(source)
}

func (s *scheduler) Source() Source {
	s.mu.Lock()
	defer s.mu.Unlock()
	return snapshotSource(s.source)
}

func (s *scheduler) WithPlayerPush(fn func()) {
	s.pushMu.Lock()
	defer s.pushMu.Unlock()
	fn()
}

func (s *scheduler) AuthorityToken() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.generation
}

func (s *scheduler) Commit() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.persistLocked()
}

func (s *scheduler) Clear() {
	s.pushMu.Lock()
	defer s.pushMu.Unlock()
	s.mu.Lock()
	s.clearLocked()
	s.mu.Unlock()
}

// ClearThenWithPlayerPush clears under pushMu then runs fn before releasing,
// so a paired replacement CDP send cannot race an in-flight RecomputeNow push.
func (s *scheduler) ClearThenWithPlayerPush(fn func() bool) {
	s.pushMu.Lock()
	defer s.pushMu.Unlock()
	s.mu.Lock()
	snapshot := s.snapshotLocked()
	s.clearLocked()
	s.mu.Unlock()
	if !fn() {
		s.mu.Lock()
		s.restoreLocked(snapshot)
		s.mu.Unlock()
		return
	}
	s.Commit()
}

func (s *scheduler) Snapshot() Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snapshotLocked()
}

func (s *scheduler) Restore(snapshot Snapshot) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.restoreLocked(snapshot)
}

func (s *scheduler) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopped = true
	s.cancelTimerLocked()
	s.cancelPushRetryLocked()
}

func (s *scheduler) Prepare(playlist *dp1.Playlist) *dp1.Playlist {
	return s.PrepareWithSource(playlist, Source{})
}

func (s *scheduler) PrepareWithSource(playlist *dp1.Playlist, source Source) *dp1.Playlist {
	if playlist == nil {
		return nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	for _, item := range playlist.Items {
		if item.DisplayAt != nil && !displayat.Parse(*item.DisplayAt, s.locFn()).IsValid() {
			// Do not let an invalid scheduling value quietly remove an item from
			// playback. Returning nil makes the display request/refresh fail before CDP sees
			// a filtered (possibly empty) playlist.
			s.logger.Warn("Rejecting playlist with invalid displayAt",
				zap.String("itemID", item.ID), zap.String("displayAt", *item.DisplayAt))
			return nil
		}
	}

	if s.hostOwnsSchedule() {
		s.clearLocked()
		return playlist
	}

	if !HasDisplayAtSchedule(playlist) {
		// A non-scheduled display request must cancel any prior Daily timer; otherwise the
		// previous playlist's next displayAt would overwrite the new display request.
		s.clearLocked()
		return playlist
	}

	s.generation++
	s.full = clonePlaylist(playlist)
	s.source = source
	s.restoredPending = false
	// A newly prepared schedule starts with a clean retry slate: a pending
	// retry from the previous schedule's failed cutover must not fire against
	// this one, and this display request must not inherit the previous schedule's
	// backoff/give-up state.
	s.cancelPushRetryLocked()
	s.pushRetryAttempt = 0
	active := s.activeLocked()
	s.lastActive = cloneItems(active.Items)
	s.armTimerLocked()

	s.logger.Info("Prepared displayAt active set",
		zap.Int("fullItems", len(playlist.Items)),
		zap.Int("activeItems", len(active.Items)))
	return active
}

func (s *scheduler) RecomputeNow(ctx context.Context) {
	s.recompute(ctx, true)
}

func (s *scheduler) ResumePersisted(ctx context.Context) {
	if s.resumePersisted(ctx) {
		// A transient source outage must not restart the current artwork just
		// because the cached active set is unchanged. Timers, wakes, and CDP
		// reconnects still use RecomputeNow's force-display semantics.
		s.recompute(ctx, false)
	}
}

func (s *scheduler) resumePersisted(ctx context.Context) bool {
	s.mu.Lock()
	if s.full == nil {
		s.mu.Unlock()
		return false
	}
	if s.restoredPending {
		s.restoredPending = false
		s.generation++
		s.armTimerLocked()
	}
	s.mu.Unlock()

	return true
}

func (s *scheduler) recompute(ctx context.Context, force bool) {
	if s.hostOwnsSchedule() {
		return
	}
	// Hold pushMu for the whole read+push loop so a cast/refresh
	// WithPlayerPush cannot interleave mid-update. If Prepare bumps generation
	// during CDP Send, loop once more and push the newer active set before
	// releasing — avoiding a stale playlist stuck on screen.
	s.pushMu.Lock()
	defer s.pushMu.Unlock()

	for {
		s.mu.Lock()
		if s.stopped || s.full == nil || s.restoredPending {
			s.mu.Unlock()
			return
		}
		gen := s.generation
		active := s.activeLocked()
		source := snapshotSource(s.source)
		projector := s.projector
		s.armTimerLocked()
		if len(active.Items) == 0 {
			// The player rejects an empty displayPlaylist. Keep the complete
			// schedule and its timer so the first future cohort can take over,
			// but never turn an empty active set into a retry storm.
			s.lastActive = cloneItems(active.Items)
			s.mu.Unlock()
			s.logger.Debug("Skipping empty displayAt active set")
			return
		}
		last := cloneItems(s.lastActive)
		s.mu.Unlock()

		// Compare what would actually be SENT, not the raw active set. The
		// projection is what the player receives, and a policy tightened since
		// the last push changes it while leaving the active set byte-identical —
		// so comparing the raw set here skipped the very push that removes a
		// newly blocked item, and the work stayed on screen until an unrelated
		// cohort change. Matters most on the cached fallback after a resolution
		// failure, where this early return is the only thing between a policy
		// change and the wall.
		//
		// push() re-projects under its own read; doing it twice is pure and
		// cheap, and keeps the send path's projection in one place.
		sent := active.Items
		if projector != nil {
			if projected, empty := projector(active, source.ContentContext); projected != nil {
				sent = projected.Items
				if empty {
					sent = nil
				}
			}
		}
		if !force && reflect.DeepEqual(sent, last) {
			return
		}

		if err := s.push(ctx, active, source); err != nil {
			if errors.Is(err, errStopped) {
				s.logger.Debug("Dropped displayAt push: scheduler stopped")
				return
			}
			s.logger.Warn("Failed to push recomputed displayAt playlist", zap.Error(err))
			s.mu.Lock()
			s.armPushRetryLocked()
			s.mu.Unlock()
			return
		}
		s.mu.Lock()
		// Records what was SENT (the projection), which is what the next pass
		// compares against — see the comparison above.
		s.lastActive = cloneItems(sent)
		// A successful push clears any retry armed by a prior failure so it
		// cannot resend a now-superseded active set later.
		s.pushRetryAttempt = 0
		s.cancelPushRetryLocked()
		s.mu.Unlock()
		s.logger.Info("Pushed recomputed displayAt active set",
			zap.Int("activeItems", len(active.Items)))

		s.mu.Lock()
		changed := gen != s.generation
		s.mu.Unlock()
		if !changed {
			return
		}
		s.logger.Debug("displayAt cache changed during push; pushing again")
	}
}

func (s *scheduler) clearLocked() {
	s.cancelTimerLocked()
	s.cancelPushRetryLocked()
	s.pushRetryAttempt = 0
	s.generation++
	s.full = nil
	s.lastActive = nil
	s.restoredPending = false
	s.source = Source{}
}

func (s *scheduler) cancelTimerLocked() {
	if s.cancelTimer != nil {
		s.cancelTimer()
		s.cancelTimer = nil
	}
}

func (s *scheduler) cancelPushRetryLocked() {
	if s.pushRetryCancel != nil {
		s.pushRetryCancel()
		s.pushRetryCancel = nil
	}
}

func (s *scheduler) snapshotLocked() Snapshot {
	return Snapshot{
		full:            clonePlaylist(s.full),
		lastActive:      cloneItems(s.lastActive),
		restoredPending: s.restoredPending,
		source:          snapshotSource(s.source),
	}
}

// projectedItemsLocked returns the items a push of active would actually send:
// the content-policy projection when one is installed, the raw items otherwise.
// It is what lastActive records, so it is what any comparison against
// lastActive has to use.
//
// The projector takes no store lock (it reads a lock-free snapshot — see
// Projector), so calling it under mu is safe.
func (s *scheduler) projectedItemsLocked(active *dp1.Playlist) []dp1playlist.PlaylistItem {
	if s.projector == nil || active == nil {
		if active == nil {
			return nil
		}
		return active.Items
	}
	projected, empty := s.projector(active, s.source.ContentContext)
	if empty {
		return nil
	}
	if projected == nil {
		return active.Items
	}
	return projected.Items
}

func (s *scheduler) restoreLocked(snapshot Snapshot) {
	if s.cancelTimer != nil {
		s.cancelTimer()
		s.cancelTimer = nil
	}
	s.cancelPushRetryLocked()
	s.pushRetryAttempt = 0
	s.full = clonePlaylist(snapshot.full)
	s.lastActive = cloneItems(snapshot.lastActive)
	s.restoredPending = snapshot.restoredPending
	s.source = snapshotSource(snapshot.source)
	s.generation++
	if s.full != nil && !s.restoredPending {
		s.armTimerLocked()
		// snapshot.lastActive is the last push CONFIRMED accepted by the player,
		// not necessarily what is due right now: a losing display request/refresh can
		// restore a schedule whose own cutover push had failed and was mid-retry
		// at snapshot time (that retry was just canceled above by
		// cancelPushRetryLocked). armTimerLocked alone cannot recover that
		// cutover once the schedule's last boundary has already passed relative
		// to the current clock — it only arms for a *future* boundary. Re-arm the
		// push retry whenever the restored cache's active set, computed as of
		// now, has not actually reached the player, so the outstanding cutover
		// keeps resending instead of silently sticking on stale playback.
		//
		// Compare what would be SENT, not the raw cached set: recompute records
		// lastActive as the PROJECTION (see its comparison), so after a policy
		// tighten hides an item still present in the cached document the two can
		// never match again. That mismatch made every Restore — every failed
		// display request, every rejected refresh — arm a retry that force-displays the same
		// cohort seconds later and restarted the artwork, indefinitely.
		if active := s.activeLocked(); len(active.Items) > 0 {
			if sent := s.projectedItemsLocked(active); len(sent) > 0 && !reflect.DeepEqual(sent, s.lastActive) {
				s.armPushRetryLocked()
			}
		}
	}
	if s.restoredPending && s.full == nil && !s.source.IsZero() {
		s.persistSourceLocked()
		return
	}
	s.persistLocked()
}

func (s *scheduler) restorePersisted() {
	if s.store == nil {
		return
	}
	source, err := s.store.Load()
	if err != nil {
		s.logger.Warn("Failed to load persisted displayAt source", zap.Error(err))
		return
	}
	if source == nil || source.IsZero() {
		return
	}
	// A stored inline dynamic document is a document this device would play
	// again, written possibly by a build that did not check it.
	if source.DynamicPlaylist != nil {
		// What was saved is the source, not the document as cast:
		// cloneSourcePlaylist drops the items (restore resolves them again),
		// so the file holds `"items": null`. Judge it with an empty list,
		// which the schema gate takes only beside a dynamic query.
		doc := *source.DynamicPlaylist
		if doc.HasDynamicContent() && doc.Items == nil {
			doc.Items = []dp1playlist.PlaylistItem{}
		}
		raw, err := json.Marshal(&doc)
		if err == nil {
			// Only an inline cast is persisted as a document.
			err = dp1.CheckInlineCast(s.logger, "persisted displayAt source", raw)
		}
		if err != nil {
			s.logger.Warn("Dropping the persisted displayAt source", zap.Error(err))
			return
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.source = snapshotSource(*source)
	s.restoredPending = true
	s.logger.Info("Restored persisted displayAt source")
}

func (s *scheduler) persistLocked() {
	// Under a host-owned schedule there is no cache here to persist, and the
	// store belongs to SetRefreshSource alone: a Commit after a refresh must
	// not wipe the inline document it keeps.
	if s.store == nil || s.hostOwnsSchedule() {
		return
	}
	var err error
	if s.full == nil {
		err = s.store.Clear()
	} else {
		err = s.store.Save(snapshotSource(s.source))
	}
	if err != nil {
		s.logger.Warn("Failed to persist displayAt playlist cache", zap.Error(err))
	}
}

func (s *scheduler) persistSourceLocked() {
	if s.store == nil {
		return
	}
	if err := s.store.Save(snapshotSource(s.source)); err != nil {
		s.logger.Warn("Failed to persist displayAt source cache", zap.Error(err))
	}
}

func (s *scheduler) activeLocked() *dp1.Playlist {
	now := s.clock.Now()
	loc := s.locFn()
	items := computeActiveSet(&s.full.Playlist, now, loc)
	out := clonePlaylist(s.full)
	out.Items = items
	return out
}

// armTimerLocked schedules one wake for the next future displayAt. The wait uses
// a cancelable child context so Prepare/Stop can replace or drop it without
// leaving a goroutine that still pushes after the playlist changed.
func (s *scheduler) armTimerLocked() {
	if s.cancelTimer != nil {
		s.cancelTimer()
		s.cancelTimer = nil
	}
	// Shutdown must not re-arm: recompute arms before it pushes, so a recompute
	// racing Stop could otherwise leave a live goroutine behind Stop's cancel.
	if s.stopped || s.full == nil {
		return
	}

	now := s.clock.Now()
	next := nextDisplayAt(&s.full.Playlist, now, s.locFn())
	if next == nil {
		s.logger.Debug("No future displayAt; holding current active set")
		return
	}

	wait := next.Sub(now)
	if wait < 0 {
		wait = 0
	}
	if wait > displayAtMaxTick {
		wait = displayAtMaxTick
	}

	timerCtx, cancel := context.WithCancel(s.ctx)
	s.cancelTimer = cancel
	fireAt := *next

	s.logger.Info("Armed displayAt transition timer",
		zap.Time("nextDisplayAt", fireAt),
		zap.Duration("wait", wait))

	go s.waitAndFire(timerCtx, wait)
}

func (s *scheduler) waitAndFire(timerCtx context.Context, wait time.Duration) {
	if err := s.clock.SleepContext(timerCtx, wait); err != nil {
		return
	}
	// Recompute from cache (not from the player): the player only holds the
	// previous active set, so archive/future items must come from s.full.
	s.recompute(s.ctx, false)
}

// armPushRetryLocked schedules a resend of the cutover push after it failed
// or was rejected by the player. This must exist separately from
// armTimerLocked: that function only arms a wait for a *future* displayAt
// boundary, so once the schedule's last boundary has already passed (the
// exact moment a cutover push is being attempted), armTimerLocked installs no
// timer at all. Without an independent retry, a failed final-boundary push
// would leave the player on the pre-cutover active set until an unrelated
// wake, CDP reconnect, or new Prepare happened to trigger a recompute.
// Bounded exponential backoff avoids hammering CDP while it or the player is
// unhealthy; giving up after pushRetryMaxAttempts still leaves those other
// triggers as a backstop.
func (s *scheduler) armPushRetryLocked() {
	s.cancelPushRetryLocked()
	if s.stopped {
		return
	}
	s.pushRetryAttempt++
	if s.pushRetryAttempt > pushRetryMaxAttempts {
		s.logger.Error("Giving up on displayAt cutover push retry; relying on next wake/reconnect/display request",
			zap.Int("attempts", s.pushRetryAttempt-1))
		return
	}

	wait := pushRetryBaseDelay << (s.pushRetryAttempt - 1)
	if wait <= 0 || wait > pushRetryMaxDelay {
		wait = pushRetryMaxDelay
	}

	timerCtx, cancel := context.WithCancel(s.ctx)
	s.pushRetryCancel = cancel

	s.logger.Warn("Scheduling displayAt cutover push retry",
		zap.Int("attempt", s.pushRetryAttempt), zap.Duration("wait", wait))

	go s.waitAndRetryPush(timerCtx, wait)
}

// waitAndRetryPush fires the retry after wait elapses. Like waitAndFire, it
// recomputes against s.ctx (the scheduler's own lifetime), not whatever ctx
// happened to trigger the failed push — that caller may have already
// returned (e.g. a request-scoped RecomputeNow), and this retry can fire long
// after that call completed.
func (s *scheduler) waitAndRetryPush(timerCtx context.Context, wait time.Duration) {
	if err := s.clock.SleepContext(timerCtx, wait); err != nil {
		return // canceled: success, Prepare, Clear, Restore, or Stop already handled it
	}
	s.recompute(s.ctx, true) // force: resend even if the active set looks unchanged from lastActive
}

func (s *scheduler) push(ctx context.Context, playlist *dp1.Playlist, source Source) error {
	if s.player == nil {
		return fmt.Errorf("cdp not configured")
	}
	if !s.player.Ready(ctx) {
		return fmt.Errorf("cdp not connected")
	}

	// Re-apply the CURRENT content policy. The router filtered this document
	// once, when it was displayed; a policy tightened since then reaches these later
	// cohorts only here (see Projector).
	//
	// An EMPTY projection is a retirement, not a no-op. Silently dropping it
	// left the blocked frame on screen — the owner disables mature content,
	// setContentPolicy reports success, and the work keeps playing because the
	// only cohort that could replace it is the one the policy just emptied.
	// The empty list therefore goes out marked as a retirement
	// (commands.MarkRetirement), the player's signal to retire the current item
	// and black the display rather than an ordinary display request it would
	// reject.
	retireBlockedCurrent := false
	s.mu.Lock()
	projector := s.projector
	s.mu.Unlock()
	if projector != nil {
		projected, empty := projector(playlist, source.ContentContext)
		if projected != nil {
			playlist = projected
		}
		if empty {
			retireBlockedCurrent = true
			s.logger.Info("displayAt cutover is fully blocked by the content policy; retiring the current frame")
		}
	}

	// Force-display via now_display, not a refresh. Player refreshPlaylist
	// defers when the current item is absent from the new list (typical
	// displayAt day/slot swap), which would miss the wall-clock threshold.
	// URL/dynamic playlist-refresher keeps refresh:true on its own path. The
	// one exception is a retirement below: it needs refresh:true and never
	// defers.
	command := commands.Command{
		Type:     commands.CMD_DISPLAY_PLAYLIST,
		Original: playlist.Original,
		Arguments: map[string]interface{}{
			"intent": map[string]interface{}{
				"action": "now_display",
			},
			"dp1_call": playlist,
		},
	}
	// contentContext is optional and its only valid present values are
	// "curated" and "personal". A schedule persisted before this field existed
	// decodes with an empty string, so it must be OMITTED rather than sent as
	// "": an upgraded device would otherwise push an invalid value on its first
	// cutover and the timer's whole wall-clock swap would be rejected.
	if retireBlockedCurrent {
		commands.MarkRetirement(command.Arguments)
	}
	if source.ContentContext != "" {
		command.Arguments["contentContext"] = source.ContentContext
	}
	if source.PlaylistURL != "" {
		command.Arguments["playlistUrl"] = source.PlaylistURL
	}
	s.mu.Lock()
	hintSource := s.hintSource
	s.mu.Unlock()
	if hintSource != nil && playlist != nil {
		if hints := hintSource(playlist.Items); hints != nil {
			command.Arguments["mediaHealth"] = hints
		}
	}

	// Last gate before the write leaves controld. A timer or retry goroutine
	// may have been released from SleepContext just before Stop latched, in
	// which case it must not reach the player.
	s.mu.Lock()
	stopped := s.stopped
	s.mu.Unlock()
	if stopped {
		return errStopped
	}

	if s.pushObserver != nil {
		s.pushObserver(PushStarting)
	}
	result, err := s.player.Send(ctx, command)
	if err != nil {
		return fmt.Errorf("send displayAt playlist to CDP: %w", err)
	}
	if !playerresponse.OK(result) {
		return fmt.Errorf("player rejected displayAt playlist")
	}
	if s.pushObserver != nil {
		s.pushObserver(PushAccepted)
	}
	return nil
}

// PushPhase is the moment a push observer is invoked at (see
// Scheduler.SetPushObserver).
type PushPhase int

const (
	// PushStarting: the CDP send is about to go out; the player may show the
	// new cohort from this moment on.
	PushStarting PushPhase = iota
	// PushAccepted: the player accepted the push.
	PushAccepted
)

func (s *scheduler) SetPushObserver(fn func(PushPhase)) {
	s.pushObserver = fn
}

func (s *scheduler) SetInlineDynamicSource(playlist *dp1.Playlist) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.inlineDynamic = clonePlaylist(playlist)
}

func (s *scheduler) InlineDynamicSource() *dp1.Playlist {
	s.mu.Lock()
	defer s.mu.Unlock()
	return clonePlaylist(s.inlineDynamic)
}

func (s *scheduler) SetRefreshSource(playlistID string, source Source) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refreshSourceID = playlistID
	s.refreshSource = snapshotSource(source)
	// Under a host-owned schedule the store holds the one source nothing else
	// can rebuild after a restart: an inline cast's unexpanded document. A
	// URL or dynamic cast is recovered from player status.
	if s.store == nil || !s.hostOwnsSchedule() {
		return
	}
	var err error
	if len(source.StaticDocument) > 0 {
		err = s.store.Save(snapshotSource(source))
	} else {
		err = s.store.Clear()
	}
	if err != nil {
		s.logger.Warn("Failed to persist the inline schedule source", zap.Error(err))
	}
}

// restoreStaticRefreshSource reloads what SetRefreshSource persisted, so an
// inline scheduled series cast still expands its later days after a restart.
func (s *scheduler) restoreStaticRefreshSource() {
	if s.store == nil {
		return
	}
	source, err := s.store.Load()
	if err != nil {
		s.logger.Warn("Failed to load the persisted inline schedule source", zap.Error(err))
		return
	}
	if source == nil || len(source.StaticDocument) == 0 {
		return
	}
	// Written possibly by a build that did not check it; this device would
	// play it again.
	if err := dp1.CheckInlineCast(s.logger, "persisted inline schedule source", source.StaticDocument); err != nil {
		s.logger.Warn("Dropping the persisted inline schedule source", zap.Error(err))
		return
	}
	var playlist dp1.Playlist
	if err := json.Unmarshal(source.StaticDocument, &playlist); err != nil {
		s.logger.Warn("Dropping the persisted inline schedule source", zap.Error(err))
		return
	}
	s.refreshSourceID = playlist.ID
	s.refreshSource = snapshotSource(*source)
}

func (s *scheduler) RefreshSource(playlistID string) Source {
	s.mu.Lock()
	defer s.mu.Unlock()
	if playlistID == "" || s.refreshSourceID != playlistID {
		return Source{}
	}
	return snapshotSource(s.refreshSource)
}

// HasDisplayAtSchedule reports whether a playlist carries at least one timed
// item. Item-level displayAt is the scheduling contract.
func HasDisplayAtSchedule(p *dp1.Playlist) bool {
	if p == nil {
		return false
	}
	for _, item := range p.Items {
		if item.DisplayAt != nil {
			return true
		}
	}
	return false
}

func computeActiveSet(p *dp1playlist.Playlist, now time.Time, loc *time.Location) []dp1playlist.PlaylistItem {
	return displayat.ComputeActiveSet(p, now, loc)
}

func nextDisplayAt(p *dp1playlist.Playlist, now time.Time, loc *time.Location) *time.Time {
	return displayat.NextDisplayAt(p, now, loc)
}

func clonePlaylist(p *dp1.Playlist) *dp1.Playlist {
	if p == nil {
		return nil
	}
	out := *p
	if p.Items != nil {
		out.Items = append([]dp1playlist.PlaylistItem(nil), p.Items...)
	}
	if p.DynamicQueries != nil {
		out.DynamicQueries = append([]dp1.LegacyDynamicQuery(nil), p.DynamicQueries...)
	}
	return &out
}

func cloneItems(items []dp1playlist.PlaylistItem) []dp1playlist.PlaylistItem {
	if items == nil {
		return nil
	}
	return append(make([]dp1playlist.PlaylistItem, 0, len(items)), items...)
}
