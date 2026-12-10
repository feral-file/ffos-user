package commandrouter

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"go.uber.org/zap"
	"golang.org/x/sync/semaphore"
	"golang.org/x/sync/singleflight"

	"github.com/feral-file/ffos-user/components/feral-controld/commands"
	"github.com/feral-file/ffos-user/components/feral-controld/control"
)

// Policy describes how the storm gate protects a single command type.
type Policy struct {
	// Group is the limiter key. Command types that share a non-empty Group
	// share one token bucket (e.g. all input gestures share an "input" budget).
	// When empty, the command type string is used as its own key.
	Group string
	// Rate is the sustained token-bucket refill rate in tokens per second.
	// A value <= 0 disables rate limiting for this policy.
	Rate float64
	// Burst is the token-bucket capacity (max commands accepted in a spike).
	Burst int
	// Weight is the cost charged against the global concurrency budget while
	// the command is in flight. Heavier commands reserve more of the budget.
	Weight int64
	// Dedupe collapses identical in-flight commands (same type + arguments)
	// into a single execution whose result is shared. Suitable for idempotent
	// commands such as displaying a playlist or polling status.
	Dedupe bool
}

// GateConfig configures the command storm gate.
type GateConfig struct {
	// Enabled toggles the whole gate. When false, NewGate returns the inner
	// handler unchanged.
	Enabled bool
	// MaxConcurrent is the global concurrency budget shared by all commands
	// (sum of in-flight Policy.Weight). A value <= 0 disables the concurrency
	// guard.
	MaxConcurrent int64
	// Policies maps a command type to its policy. Types absent from the map use
	// Default.
	Policies map[commands.Type]Policy
	// Default applies to command types with no explicit policy.
	Default Policy

	// now is an injectable clock for deterministic tests; nil means time.Now.
	now func() time.Time
}

// inputGroup is the shared limiter key for high-frequency pointer/keyboard
// gestures: a legitimate drag emits many events, so they share one generous
// budget rather than each type being throttled in isolation.
const inputGroup = "input"

// DefaultGateConfig returns a tuned, ready-to-use configuration. It is safe with
// zero external configuration and errs toward never blocking legitimate use
// while capping floods of high-cost or disruptive commands.
func DefaultGateConfig() GateConfig {
	disruptive := Policy{Rate: 0.2, Burst: 2, Weight: 1, Dedupe: true} // ~1 per 5s
	heavy := Policy{Rate: 1, Burst: 3, Weight: 4, Dedupe: true}        // display requests / uploads
	query := Policy{Rate: 5, Burst: 10, Weight: 1, Dedupe: true}       // status polls
	input := Policy{Group: inputGroup, Rate: 50, Burst: 100, Weight: 1}
	// slowWrite covers state-changing writes that shell out and are physically
	// disruptive (DDC brightness/contrast/power), so they get a heavier weight
	// than a cheap query but are not throttled as hard as a reboot.
	slowWrite := Policy{Rate: 2, Burst: 5, Weight: 2}
	// userAction covers latency-sensitive, user-initiated power toggles. They
	// must not reject normal repeated taps, and the executor already coalesces
	// sleep/wake bursts to the latest state, so the gate only needs a loose
	// flood cap here rather than the disruptive 1-per-5s limit.
	userAction := Policy{Rate: 2, Burst: 5, Weight: 1}

	policies := map[commands.Type]Policy{
		// Disruptive / system-level: tightly limited, deduped.
		commands.CMD_REBOOT:             disruptive,
		commands.CMD_SHUTDOWN:           disruptive,
		commands.CMD_FACTORY_RESET:      disruptive,
		commands.CMD_UPDATE_TO_LATEST:   disruptive,
		commands.CMD_SET_SLEEP_SCHEDULE: disruptive,
		commands.CMD_SET_SLEEP_MODE:     disruptive,
		// setDeviceName is a persisted eMMC write PLUS a full mDNS Stop+Start
		// re-registration (goodbye multicast, socket rebind, probe/announce
		// cycle) on every accepted change, reachable from the unauthenticated
		// LAN hub. The mediator's unchanged-name early return is defeated by
		// simply alternating two names, so without a policy the Default
		// budget (10/s) lets a LAN caller sustain multicast churn and flash
		// write amplification. Same tier as setSleepSchedule, the closest
		// persisted-write analog; renaming is a rare deliberate act, so
		// ~1-per-5s cannot reject legitimate use.
		commands.CMD_SET_DEVICE_NAME: disruptive,
		// setContentPolicy is a persisted .state write (fsync'd file + parent
		// dir) plus a CDP round trip taken under the policy-store lock, and it
		// is reachable from the unauthenticated LAN hub. Same persisted-write
		// tier as setSleepSchedule and setDeviceName; changing the audience
		// setting is a rare deliberate act, so ~1-per-5s cannot reject
		// legitimate use. handleContentPolicy additionally skips the durable
		// write when the requested values already match, so a repeated
		// identical set costs no flash write at all.
		commands.CMD_SET_CONTENT_POLICY: disruptive,

		// setSeriesPlayback persists a small .state write (same durable-file
		// pattern as setContentPolicy, no CDP round trip) but, when a series
		// is currently on screen, synchronously re-enters the
		// CMD_DISPLAY_PLAYLIST path to re-narrow it under the new setting —
		// the same accept-time preflight/resolution cost that path's own heavy
		// tier exists for (see CMD_DISPLAY_PLAYLIST below), so this command
		// shares that tier's rate and weight. Dedupe is OFF unlike the rest
		// of heavy (feralfile-bot F8, PR #426): the gate's dedupe key is
		// type+arguments, so a later call requesting the SAME mode as an
		// earlier call that is still in flight gets silently joined to it
		// instead of running — and never reaches applySeriesPlayback's own
		// persist. Between the two, a THIRD call with a different mode can
		// land and overwrite the store, after which the joined call's
		// response still reports the first (now stale) mode as saved,
		// while persistence and the screen both hold the other one. Every
		// other heavy command is a request to (re)do the same display request/upload,
		// where coalescing truly-concurrent duplicates is safe and intended
		// (see the gate's own Dedupe doc); setSeriesPlayback is a setter
		// whose later identical-looking call must still take effect
		// independently. Flood protection is unaffected: the handler's own
		// seriesRecastCoalescer (seriesplayback.go) already bounds the real
		// re-display count to at most two per burst regardless of how many
		// setSeriesPlayback calls the gate admits.
		commands.CMD_SET_SERIES_PLAYBACK: {Rate: heavy.Rate, Burst: heavy.Burst, Weight: heavy.Weight, Dedupe: false},
		commands.CMD_SET_AUTO_UPDATE:     {Rate: heavy.Rate, Burst: heavy.Burst, Weight: heavy.Weight, Dedupe: false},

		// User-initiated power toggles: loosely capped (executor coalesces).
		commands.CMD_SLEEP_NOW: userAction,
		commands.CMD_WAKE_NOW:  userAction,

		// Heavy: the externally reachable display path and other costly work.
		commands.CMD_DISPLAY_PLAYLIST:         heavy,
		commands.CMD_DISPLAY_CAPSULE:          {Rate: heavy.Rate, Burst: heavy.Burst, Weight: heavy.Weight},
		commands.CMD_DISPLAY_DEFAULT_PLAYLIST: heavy,
		commands.CMD_REFRESH_ARTWORK:          heavy,
		commands.CMD_PLAY_RECENTLY_PLAYED:     heavy,
		commands.CMD_UPLOAD_LOGS:              heavy,
		commands.CMD_SSH_ACCESS:               heavy,
		commands.CMD_CLEAR_DISPLAY_CACHE:      disruptive,

		// runNetworkDiagnostics holds its dispatch slot for up to ~25 s of
		// live probe work and is reachable from the unauthenticated LAN hub,
		// so the Default budget (10/s) would let a LAN caller stack minutes
		// of probe load on an already-sick network. Disruptive-tier rate plus
		// Dedupe: identical in-flight requests share ONE ladder run (the
		// ladder is one-run-at-a-time anyway — queueing waiters behind its
		// mutex would only pin dispatch slots to produce near-identical
		// answers).
		commands.CMD_RUN_NETWORK_DIAGNOSTICS: {Rate: 0.2, Burst: 2, Weight: 2, Dedupe: true},

		// Slow, disruptive panel writes (DDC, incl. power): moderate + heavier.
		commands.CMD_DDC_PANEL_CONTROL: slowWrite,
		// Screen rotation is a relative step (each command advances one
		// orientation), so reaching a target legitimately takes up to 3 rapid
		// taps — the disruptive 1-per-5s budget rejected the third tap with a
		// 429 (hardware repro 2026-07-22 over the LAN hub). It shells out to
		// wlr-randr like the other slow panel writes, so it shares their
		// budget. It must NOT dedupe: concurrent byte-identical {clockwise}
		// commands are distinct user taps, and coalescing them silently drops
		// a rotation. The devicectl executor's rotationMu serializes the
		// overlapping steps instead, so each admitted tap advances exactly
		// one orientation.
		commands.CMD_SCREEN_ROTATION: slowWrite,

		// Offline-cache downloads: heavy, like displayPlaylist. Both do DP1
		// resolution and downloadPlaylist additionally enqueues into
		// offlinecache.Service's jobQueue — bounded (defaultMaxQueueLen,
		// 4096) but only as a backlog safety valve, not a throttle a
		// realistic burst is expected to hit — so a storm here is cheap
		// to send but expensive to work through; heavy's dedupe
		// also collapses a duplicate download request for the same
		// playlist/item into the one already in flight rather than
		// re-enqueuing (DownloadItem/DownloadPlaylist are themselves
		// idempotent against an already-queued/downloading item, but
		// dedupe avoids paying for a second Classify call to discover that).
		commands.CMD_DOWNLOAD_PLAYLIST_ITEM: heavy,
		commands.CMD_DOWNLOAD_PLAYLIST:      heavy,

		// Offline-cache clears: disk I/O (delete + store-wide GC sweep) on
		// every call, so classified the same as the other disruptive panel
		// write above rather than left at the generous Default.
		commands.CMD_CLEAR_PLAYLIST_ITEM_CACHE: slowWrite,
		commands.CMD_CLEAR_PLAYLIST_CACHE:      slowWrite,

		// Cheap queries: deduped so a poll storm collapses to one execution.
		commands.CMD_DEVICE_STATUS:            query,
		commands.CMD_PROFILE:                  query,
		commands.CMD_DDC_PANEL_STATUS:         query,
		commands.CMD_GET_OFFLINE_CACHE_STATUS: query,
		commands.CMD_GET_RECENTLY_PLAYED:      query,
		// getContentPolicy holds the content-policy store lock across a CDP
		// round trip, so at the unlisted Default (10/s, burst 20, no dedupe) an
		// unauthenticated LAN caller could park every global concurrency slot
		// on policy reads while the player is slow. Dedupe is what makes the
		// query tier bite here, and dedupe keys on type+arguments — which is
		// why handleContentPolicy now REJECTS a non-empty get request instead
		// of ignoring it: otherwise a caller mints unlimited distinct keys
		// ({"a":1}, {"a":2}, ...) that each miss the dedupe and take a slot.
		commands.CMD_GET_CONTENT_POLICY: query,
		// getSeriesPlayback only reads the local store under its own lock —
		// no CDP round trip — but is still deduped at the query tier for the
		// same unlisted-Default concurrency-slot reason as getContentPolicy.
		commands.CMD_GET_SERIES_PLAYBACK: query,
		commands.CMD_GET_AUTO_UPDATE:     query,
		// getMediaHealth reads the local store plus one serialized CDP
		// checkStatus round trip for the item list, so it is deduped at the
		// query tier like getRecentlyPlayed; the handler rejects a non-empty
		// request for the same dedupe-key reason.
		commands.CMD_GET_MEDIA_HEALTH: query,
		// getPlaylistItems reads one player snapshot (the whole document on a
		// version 1 player) and the store for one page, so it is a query like
		// getMediaHealth; its request is parsed strictly for the same
		// dedupe-key reason. setStatusForm is an in-memory write with no I/O
		// and stays at the Default budget.
		commands.CMD_GET_PLAYLIST_ITEMS: query,

		// High-frequency input events: shared generous budget.
		commands.CMD_KEYBOARD_EVENT:             input,
		commands.CMD_MOUSE_DRAG_EVENT:           input,
		commands.CMD_MOUSE_TAP_EVENT:            input,
		commands.CMD_MOUSE_DOUBLE_TAP_EVENT:     input,
		commands.CMD_MOUSE_LONG_PRESS_EVENT:     input,
		commands.CMD_MOUSE_CLICK_AND_DRAG_EVENT: input,
		commands.CMD_ZOOM_GESTURE:               input,
	}

	return GateConfig{
		Enabled:       true,
		MaxConcurrent: 16,
		Policies:      policies,
		// Anything unlisted (toggles, volume, panel control, connect, pairing):
		// generous but bounded.
		Default: Policy{Rate: 10, Burst: 20, Weight: 1},
	}
}

// gate is a Handler decorator that enforces command-storm protection on the
// shared command path, covering both the LAN hub and relayer ingress.
type gate struct {
	inner    Handler
	cfg      GateConfig
	limiters *limiterSet
	sem      *semaphore.Weighted
	// maxConcurrent mirrors cfg.MaxConcurrent (the semaphore size) so admit can
	// clamp a command's weight to the budget. Only meaningful when sem != nil.
	maxConcurrent int64
	flight        singleflight.Group
	logger        *zap.Logger
}

// NewGate wraps inner with command-storm protection. When cfg.Enabled is false
// it returns inner unchanged.
func NewGate(inner Handler, cfg GateConfig, logger *zap.Logger) Handler {
	if !cfg.Enabled {
		return inner
	}
	var sem *semaphore.Weighted
	if cfg.MaxConcurrent > 0 {
		sem = semaphore.NewWeighted(cfg.MaxConcurrent)
	}
	return &gate{
		inner:         inner,
		cfg:           cfg,
		limiters:      newLimiterSet(cfg.now),
		sem:           sem,
		maxConcurrent: cfg.MaxConcurrent,
		logger:        logger,
	}
}

// defaultLimiterKey is the shared token-bucket key for every command type that
// falls through to GateConfig.Default. Keying an unclassified type by its own
// name would hand each attacker-chosen command string (unknown-1, unknown-2,
// ...) a fresh burst budget AND allocate a token bucket per name without bound,
// defeating storm protection for arbitrary CDP-forwarded names. A single fixed
// key shares the default budget across all of them and caps limiter state at
// one bucket. The leading NUL keeps it distinct from any real command type or
// Group, which are printable identifiers.
const defaultLimiterKey = "\x00default"

// policyFor returns the policy and limiter key for a command type. Classified
// types (present in cfg.Policies) key by their Group or their own name — a
// fixed, bounded set. Unclassified types all share defaultLimiterKey so the
// default budget is genuinely shared and limiter state stays bounded.
func (g *gate) policyFor(t commands.Type) (Policy, string) {
	p, ok := g.cfg.Policies[t]
	if !ok {
		p = g.cfg.Default
		key := p.Group
		if key == "" {
			key = defaultLimiterKey
		}
		return p, key
	}
	key := p.Group
	if key == "" {
		key = string(t)
	}
	return p, key
}

func (g *gate) Process(ctx context.Context, command commands.Command) (interface{}, error) {
	// Empty-type commands are a no-op in the inner handler; pass straight
	// through so the gate adds no surprising behavior.
	if command.Type == "" {
		return g.inner.Process(ctx, command)
	}

	p, key := g.policyFor(command.Type)
	principal, hasPrincipal := control.PrincipalFrom(ctx)
	if principal.Role == control.RoleDisplay && command.Type == commands.CMD_DEVICE_STATUS {
		// All browser grants share one budget separate from controller status.
		key = "\x00display-status"
	}

	// Deduped commands collapse identical in-flight requests into one
	// execution. Only the leader consumes rate/concurrency budget; followers
	// share its result. Doing this before the rate check means a burst of
	// identical display requests costs a single token rather than being rejected.
	//
	// Followers share the leader's outcome, including its error: if the leader
	// is rate-limited every follower sees RateLimitedError, and if the leader's
	// underlying execution fails transiently (e.g. a display request backend error) the
	// coalesced followers see that same failure rather than re-running. This is
	// intended — only truly concurrent, byte-identical commands coalesce, the
	// failure is legible to every caller, and any caller may simply retry.
	if p.Dedupe {
		flightKey := key + "\x00" + argsHash(command.Arguments)
		// An envelope-admitted command dedupes only with the SAME controller's
		// identical in-flight command (feral-file#3551 F4): sharing one
		// execution across principals would hand one controller a result
		// produced on another's authority. Plaintext keeps today's key.
		if hasPrincipal {
			flightKey = "ctl\x00" + principal.ControllerID + "\x00" + flightKey
		}
		res, err, _ := g.flight.Do(flightKey, func() (interface{}, error) {
			return g.admit(ctx, command, p, key)
		})
		return res, err
	}

	return g.admit(ctx, command, p, key)
}

// admit applies the rate-limit and concurrency guards, then runs the command.
func (g *gate) admit(ctx context.Context, command commands.Command, p Policy, key string) (interface{}, error) {
	if !g.limiters.allow(key, p) {
		g.logger.Warn("Command rejected: rate limit exceeded",
			zap.String("command", command.Type.String()),
			zap.String("limiterKey", key),
		)
		return nil, &RateLimitedError{Command: command.Type, Reason: "rate limit exceeded"}
	}

	if g.sem != nil {
		weight := p.Weight
		if weight < 1 {
			weight = 1
		}
		// Clamp the weight to the total budget. A configured MaxConcurrent
		// smaller than a policy's Weight (e.g. a hand-tuned maxConcurrent of
		// 1-3 against the default heavy Weight of 4) would otherwise make
		// TryAcquire(weight) fail forever — even on a fully idle device —
		// silently bricking that command type. Capping means a heavy command
		// instead reserves the whole budget while in flight: throttled against
		// other work, but never permanently rejected. maxConcurrent is >= 1
		// here because sem is only non-nil when MaxConcurrent > 0.
		if weight > g.maxConcurrent {
			weight = g.maxConcurrent
		}
		if !g.sem.TryAcquire(weight) {
			g.logger.Warn("Command rejected: concurrency budget exhausted",
				zap.String("command", command.Type.String()),
				zap.Int64("weight", weight),
			)
			return nil, &RateLimitedError{Command: command.Type, Reason: "concurrency budget exhausted"}
		}
		defer g.sem.Release(weight)
	}

	return g.inner.Process(ctx, command)
}

// argsHash returns a stable hash of command arguments for dedupe keying.
// json.Marshal emits map keys in sorted order, so identical argument maps hash
// identically regardless of Go's randomized map iteration order. Arguments that
// cannot be marshaled fall back to an empty hash, which simply means such
// commands dedupe by type alone — a safe conservative behavior.
func argsHash(args map[string]any) string {
	if len(args) == 0 {
		return ""
	}
	encoded, err := json.Marshal(args)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}
