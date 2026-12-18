package config

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	constants "github.com/feral-file/ffos-user/components/feral-controld/constant"

	"github.com/feral-file/ffos-user/components/feral-controld/logger"
	"github.com/feral-file/ffos-user/components/feral-controld/wrapper"
)

// macRegex validates MAC address format (XX:XX:XX:XX:XX:XX where X is hex digit)
var macRegex = regexp.MustCompile(`^([0-9a-fA-F]{2}:){5}[0-9a-fA-F]{2}$`)

// RelayV2Config is optional and never replaces legacy relayer configuration.
type RelayV2Config struct {
	Endpoint string `json:"endpoint"`
}

type RelayerConfig struct {
	Endpoint string `json:"endpoint"`
	APIKey   string `json:"apiKey"`
}

type MintPairingConfig struct {
	Enabled                bool   `json:"enabled"`
	BrokerBaseURL          string `json:"brokerBaseURL"`
	IdleTTLSeconds         int    `json:"idleTTLSeconds"`
	PollIntervalMillis     int    `json:"pollIntervalMillis"`
	ApprovalTimeoutSeconds int    `json:"approvalTimeoutSeconds"`
}

// CommandStormConfig tunes device-side command-storm protection in the command
// router. All fields are optional; an absent section keeps the built-in
// defaults, which are safe with zero configuration.
type CommandStormConfig struct {
	// Disabled turns the storm gate off entirely. Default (false) keeps it on.
	Disabled bool `json:"disabled"`
	// MaxConcurrent overrides the global in-flight command budget when > 0.
	// Source-preflight parsing has a separate process-wide weighted admission
	// budget and does not alter this command budget.
	MaxConcurrent int64 `json:"maxConcurrent"`
}

// SourceProbeConfig is the RETIRED "sourceProbe" block of the former
// accept-time preflight (#304), kept only so a fielded controld.json that sets
// `sourceProbe.disabled` keeps its meaning: MediaHealthTuning reads it as
// `mediaHealth.disabled` (the preflight is now the media-health pass) and
// warns. Do not add fields; new tuning goes on MediaHealthConfig.
type SourceProbeConfig struct {
	Disabled bool `json:"disabled"`
}

// MediaHealthConfig tunes the device-side media observation store and its
// L0 probe (feral-file/ffos-user#392, docs/media-health.md). Carried as RAW
// bytes on Config and decoded permissively by MediaHealthTuning, for the
// same reason as ContentPolicy: the block is optional and a hand-edited
// typo must never crash-loop this recovery-critical daemon.
type MediaHealthConfig struct {
	// Disabled turns the whole feature off: no store, no accept-time pass (display requests
	// are forwarded unprobed, the pre-#304 behavior), no hints, no lookahead,
	// no per-item status. The remedy if a verdict rule ever systematically
	// misjudges an origin class on the fleet — a config edit, not a rollback.
	Disabled bool `json:"disabled"`
	// KnownBadPageMarkers are case-insensitive substrings that identify a
	// gateway error page served with HTTP 200 (the indexer's
	// known_bad_page_markers). Operator-editable: a new gateway quirk is an
	// edit, not a release.
	KnownBadPageMarkers []string `json:"knownBadPageMarkers,omitempty"`
	// ProbeMaxBytes is the L0 window (default 32 KiB, the indexer's).
	ProbeMaxBytes int `json:"probeMaxBytes,omitempty"`
	// Lookahead: a negative value disables the during-play lookahead and
	// the background sweep. (It once sized the lookahead's window; the
	// lookahead now walks the whole wall, so a positive value is accepted
	// and ignored.)
	Lookahead int `json:"lookahead,omitempty"`
	// CastItems is how many sources, in play order, the accept-time pass
	// probes before leaving the rest to the lookahead (default 24); 0
	// keeps the default. CastConcurrency is that pass's worker pool
	// (default 4). Both are operator tuning for an origin that still
	// rate-limits the defaults; the per-host cap (2 in flight) is fixed.
	CastItems       int `json:"castItems,omitempty"`
	CastConcurrency int `json:"castConcurrency,omitempty"`
	// KioskObserverDisabled turns off the passive kiosk navigation
	// observer (the daemon's own CDP session reporting each artwork
	// frame's HTTP status to the store). The kill switch for the one
	// media-health piece that holds a socket to the kiosk.
	KioskObserverDisabled bool `json:"kioskObserverDisabled,omitempty"`
	// IPFSGateways / ArweaveGateways are the ordered fallback gateways for
	// content-addressed sources (defaults mediahealth.DefaultIPFSGateways /
	// DefaultArweaveGateways): after the source's own gateway answers
	// 404/410, they are tried one by one, at most two, with the kiosk's
	// own request shape (no Range), and the first that serves is the one
	// the kiosk loads the work through. https origins only; an operator
	// switches them without a release — but only to a gateway seen to
	// serve a WHOLE large file from a device (ar-io.dev meters them).
	IPFSGateways    []string `json:"ipfsGateways,omitempty"`
	ArweaveGateways []string `json:"arweaveGateways,omitempty"`
	// L1 is the nightly render probe (docs/media-health.md §6): an
	// experiment, absent or enabled=false means it never runs.
	L1 *MediaHealthL1Config `json:"l1,omitempty"`
	// WallCapture judges the wall's own frame as play evidence for an HTML
	// work (docs/media-health.md, "Wall capture"): an experiment that
	// screenshots the live kiosk, so absent or enabled=false means it never
	// runs. It classifies with the l1 block's fingerprints and threshold.
	WallCapture *MediaHealthWallCaptureConfig `json:"wallCapture,omitempty"`
	// RenderConclusive lets a corroborated render negative — a blank or
	// known-bad frame from the nightly render or the wall, agreed by an
	// earlier night, another play or the other source — conclude broken:
	// skipped, and counted toward rejecting an all-broken display. Off (the
	// default) keeps every render negative suspect, advisory. Turn it on
	// only once the office fixture shows no false blanks among its healthy
	// works: a false blank hides real art.
	RenderConclusive bool `json:"renderConclusive,omitempty"`
	// Malformed records that the block did not decode; every field then
	// reads as its default.
	Malformed bool `json:"-"`
}

// MediaHealthL1Config tunes the nightly render probe. Its verdicts are
// reported to the app as `suspect` and never skip or reject anything, so
// every knob here is about cost and sensitivity, never about playback.
type MediaHealthL1Config struct {
	// Enabled turns the probe on. Off by default: it renders untrusted
	// pages in the headless browser while the panel sleeps.
	Enabled bool `json:"enabled"`
	// MaxPerNight caps renders per local calendar day (default 200).
	MaxPerNight int `json:"maxPerNight,omitempty"`
	// MinAsleepSeconds is how long the panel must have been confirmed
	// asleep before the first render (default 120; negative = none); a
	// wake restarts it, so a short manual nap never starts the headless
	// browser.
	MinAsleepSeconds int `json:"minAsleepSeconds,omitempty"`
	// BlankVarianceThreshold is the per-channel variance below which a
	// frame is blank (default 0.0001, measured on the wall's own frames —
	// a decade under the indexer's 0.001, which called dark art blank);
	// values outside (0, 0.25) keep the default.
	BlankVarianceThreshold float64 `json:"blankVarianceThreshold,omitempty"`
	// SettleMs / ConfirmSettleMs are the wait after navigation before the
	// capture, for a first render and for the confirmation render of a
	// blank (defaults 30000 / 45000: the headless browser paints on the
	// CPU, so it gets longer than the indexer's GPU-backed 15000 / 30000).
	SettleMs        int `json:"settleMs,omitempty"`
	ConfirmSettleMs int `json:"confirmSettleMs,omitempty"`
	// KnownBad lists fingerprints of renders that paint fine but are not
	// the artwork (gateway error pages, placeholders): a frame within
	// maxDistance (Hamming, 0-64; keep it small, 4-8) of one is suspect
	// immediately. An entry that does not parse is logged and dropped.
	KnownBad []MediaHealthFingerprint `json:"knownBad,omitempty"`
}

// MediaHealthWallCaptureConfig tunes the capture of the wall.
type MediaHealthWallCaptureConfig struct {
	// Enabled turns it on. Off by default: it screenshots the live kiosk.
	Enabled bool `json:"enabled"`
	// SettleMs is how long a work has been on screen before the capture
	// (default 15000; the kiosk renders on its GPU, so it needs less than
	// the nightly headless render's 30000).
	SettleMs int `json:"settleMs,omitempty"`
	// MaxEdge bounds the captured frame's longer edge in pixels (default
	// 1024, the nightly render's viewport).
	MaxEdge int `json:"maxEdge,omitempty"`
}

// MediaHealthFingerprint is one known-bad render: a 64-bit pHash as hex
// (with or without 0x), a tolerance, and a label for the record.
type MediaHealthFingerprint struct {
	PHash       string `json:"phash"`
	MaxDistance int    `json:"maxDistance"`
	Label       string `json:"label"`
}

// MediaHealthTuning decodes the mediaHealth block, folding in the retired
// sourceProbe.disabled switch. Absent means enabled with defaults.
func (c *Config) MediaHealthTuning(logger *zap.Logger) MediaHealthConfig {
	var t MediaHealthConfig
	if len(c.MediaHealth) > 0 {
		if err := json.Unmarshal(c.MediaHealth, &t); err != nil {
			// The kill switch survives a typo elsewhere in the block: an
			// operator who wrote {"disabled":true,"castItems":"8"} asked
			// for the feature off, and a malformed sibling must not turn it
			// back on. Same rule as OnchfsTuning.
			var sw struct {
				Disabled bool `json:"disabled"`
			}
			disabled := json.Unmarshal(c.MediaHealth, &sw) == nil && sw.Disabled
			if logger != nil {
				logger.Warn("mediaHealth config block malformed; using defaults",
					zap.Bool("disabled", disabled), zap.Error(err), zap.String("raw", string(c.MediaHealth)))
			}
			t = MediaHealthConfig{Malformed: true, Disabled: disabled}
		}
	}
	if c.SourceProbe != nil && c.SourceProbe.Disabled {
		if logger != nil {
			logger.Warn("sourceProbe.disabled is retired; read as mediaHealth.disabled")
		}
		t.Disabled = true
	}
	return t
}

// SignatureVerificationConfig tunes DP-1 playlist signature verification on
// the displayPlaylist path (feral-file/ffos-user#307). Follows
// SourceProbeConfig's optional-section + Disabled opt-out convention, and for
// the same reason: today the verdict is report-only, but the planned
// per-device strict mode (a later phase) will turn an always-accept command
// into one that can REFUSE the device's primary function, on the word of a
// verifier (dp1-go + JCS canonicalization) whose accepted residual is a
// document class that canonicalizes differently on the device than on the
// signer. Shipping the switch with the verifier means that residual, if it
// materializes on the fleet, is a config edit rather than a package rollback
// — and even report-only, a systematically false "invalid" on the fleet is
// worth being able to silence.
type SignatureVerificationConfig struct {
	// Disabled skips verification entirely: no verdict is computed and the
	// signatureStatus fields are omitted from every reply and notification
	// (indistinguishable from old firmware). Default (false) keeps
	// verification on.
	Disabled bool `json:"disabled"`
}

// OfflineCacheConfig tunes the offlinecache package (see
// components/feral-controld/offlinecache and docs/offline-artwork-capture.md).
// All fields besides Enabled are optional; zero/empty values fall back to
// offlinecache.OptionsFromConfig's built-in defaults, which are safe with
// zero configuration beyond Enabled=true. The feature defaults OFF: it
// spawns a second Chromium process and opens a second CDP connection to
// the kiosk (see offlinecache.KioskReplay's doc on that risk), so it must
// be explicitly opted into per the plan's "Open risks".
type OfflineCacheConfig struct {
	// Automatic playback warms fresh media without an explicit download.
	AutomaticPlaybackDisabled bool  `json:"automaticPlaybackDisabled,omitempty"`
	MaxDiskPercent            int   `json:"maxDiskPercent,omitempty"`
	MinFreeDiskBytes          int64 `json:"minFreeDiskBytes,omitempty"`
	Enabled                   bool  `json:"enabled"`
	// RootDir is the on-disk store root (blobs/items/playlists).
	RootDir string `json:"rootDir,omitempty"`
	// MaxDiskBytes, when positive, additionally caps the percentage budget.
	// An absent/non-positive value keeps the percentage and free-space limits.
	MaxDiskBytes int64 `json:"maxDiskBytes,omitempty"`
	// CaptureWindowMs bounds how long one capture observes network
	// activity before finalizing; <=0 uses the capturer's own default.
	CaptureWindowMs int `json:"captureWindowMs,omitempty"`
	// HeadlessBinaryPath/HeadlessUserDataDir/HeadlessDebugPort configure
	// the browser runtime and DevTools endpoint for offline capture and L1.
	// The nightly probe runs feral-display with a fresh profile per render.
	HeadlessBinaryPath          string `json:"headlessBinaryPath,omitempty"`
	HeadlessUserDataDir         string `json:"headlessUserDataDir,omitempty"`
	HeadlessDebugPort           int    `json:"headlessDebugPort,omitempty"`
	HeadlessIdleTeardownSeconds int    `json:"headlessIdleTeardownSeconds,omitempty"`
	// StaticServerAddr and MissPolicy configured the CDP replay path
	// (loopback blob server, miss handling), which is deleted. Both are
	// still accepted so an existing controld.json keeps parsing, and
	// ignored.
	StaticServerAddr string `json:"staticServerAddr,omitempty"`
	MissPolicy       string `json:"missPolicy,omitempty"`
	// ResourceGate tunes the resource-aware admission gate in front of the
	// capture worker (offlinecache/admission.go). An absent section keeps
	// the gate ON with built-in defaults — it exists to protect the kiosk
	// Chromium from capture-induced memory/thermal pressure, so like the
	// storm gate it must not require configuration to be effective.
	ResourceGate *OfflineCacheResourceGateConfig `json:"resourceGate,omitempty"`
	// HeadlessLimits caps the headless capture Chromium's CPU and memory
	// via a transient systemd scope (offlinecache/downloader.go's
	// HeadlessLimits). An absent section keeps the cap ON with built-in
	// defaults, for the same protect-by-default reason as ResourceGate.
	HeadlessLimits *OfflineCacheHeadlessLimitsConfig `json:"headlessLimits,omitempty"`
}

// OfflineCacheHeadlessLimitsConfig tunes the resource cap applied to the
// headless capture Chromium. Non-positive/absent values fall back to the
// offlinecache.DefaultHeadless* constants; Disabled removes the cap
// entirely (plain spawn). The cap degrades to a plain spawn on its own
// when transient systemd scopes are unavailable, so misconfiguration can
// slow captures but never block them.
type OfflineCacheHeadlessLimitsConfig struct {
	Disabled bool `json:"disabled"`
	// CPUQuotaPercent caps total CPU cycles (systemd CPUQuota; 100 = one
	// full CPU).
	CPUQuotaPercent int `json:"cpuQuotaPercent,omitempty"`
	// AllowedCPUs pins the capture Chromium to a CPU subset (systemd
	// AllowedCPUs syntax, e.g. "0-3"), bounding worst-case package power
	// draw. Default: the first quarter of the machine's logical CPUs.
	AllowedCPUs string `json:"allowedCpus,omitempty"`
	// MemoryMaxBytes is the cgroup memory ceiling; exceeding it OOM-kills
	// the capture Chromium (the job fails cleanly), not the kiosk.
	MemoryMaxBytes int64 `json:"memoryMaxBytes,omitempty"`
}

// OfflineCacheResourceGateConfig tunes when the offline cache defers
// starting downloads because the device is under resource pressure. All
// thresholds are optional; non-positive/absent values fall back to the
// offlinecache.Default* admission constants (which are anchored below the
// watchdog's and firmware's own protection thresholds — see
// offlinecache/admission.go). Follows CommandStormConfig's optional-
// pointer-section + Disabled opt-out convention.
type OfflineCacheResourceGateConfig struct {
	// Disabled turns the admission gate off entirely (downloads start
	// unconditionally, the pre-gate behavior). Default (false) keeps it on.
	Disabled bool `json:"disabled"`
	// Software* gate items captured via the headless Chromium; Media*
	// gate browser-free direct downloads. Values are used-memory percent
	// and CPU °C above which new downloads of that class defer.
	SoftwareMaxMemoryPercent float64 `json:"softwareMaxMemoryPercent,omitempty"`
	SoftwareMaxCPUTempC      float64 `json:"softwareMaxCpuTempC,omitempty"`
	MediaMaxMemoryPercent    float64 `json:"mediaMaxMemoryPercent,omitempty"`
	MediaMaxCPUTempC         float64 `json:"mediaMaxCpuTempC,omitempty"`
	// MemorySafetyCeilingPercent is the projected-usage line a software
	// capture's worst case must stay under. The effective software memory
	// threshold is the stricter of SoftwareMaxMemoryPercent and
	// (this ceiling - headlessLimits.memoryMaxBytes as a percentage of
	// this device's RAM), which is what keeps the gate and the headless
	// cap aligned on any RAM size — see offlinecache's
	// AdmissionPolicy.SoftwareReserveBytes.
	MemorySafetyCeilingPercent float64 `json:"memorySafetyCeilingPercent,omitempty"`
	// MetricsStaleAfterSeconds bounds how old the last sysmetrics sample
	// may be before the gate fails open (admits unconditionally).
	MetricsStaleAfterSeconds int `json:"metricsStaleAfterSeconds,omitempty"`
	// MaxDeferSeconds is ACCEPTED BUT INERT. Deferral no longer has a
	// deadline for any class: a download waits for the device to recover
	// instead of failing on a timer, and leaves the queue only by being
	// processed or by an explicit clear (see dequeueAdmitted in
	// offlinecache/service.go). Setting it logs a warning rather than
	// being silently ignored; the field is kept so an existing config
	// still parses and so that warning has something to name.
	MaxDeferSeconds int `json:"maxDeferSeconds,omitempty"`
}

// NetlogConfig tunes the WAN-outage flight recorder
// (components/feral-controld/netlog, docs/wan-outage-observability.md).
// Follows the optional-pointer-section + Disabled convention: an absent
// section keeps the recorder ON with built-in defaults — it exists to
// diagnose devices nobody can reach, so it must not require configuration
// to be effective. The one exception is SelfUploadAPIKey: the stage-2a
// automatic upload stays OFF until an operator provisions the support-logs
// API key, because the device ships with no credential for that API (the
// uploadLogs command receives its key from the controller per call).
type NetlogConfig struct {
	// Disabled turns the recorder (ring + ladder + lastOutage) off entirely.
	Disabled bool `json:"disabled"`
	// Dir overrides the ring location (default netlog.DefaultDir). A
	// relocated ring still rides uploadLogs bundles: the wiring hands the
	// effective directory to the log uploader (SetNetlogRingDir).
	Dir string `json:"dir,omitempty"`
	// MaxTotalBytes overrides the ring's hard total size cap (default
	// 8 MiB; values below netlog.MinTotalBytes are raised to it with a warn —
	// segments must hold the largest record). The cap must stay far below
	// uploadLogs' 128 MB bundle budget.
	MaxTotalBytes int64 `json:"maxTotalBytes,omitempty"`
	// SelfUploadAPIKey is the support-logs API key the reconnect-stability
	// self-upload authenticates with. Empty = self-upload disabled (the
	// recorder still records; uploadLogs still bundles the ring on demand).
	SelfUploadAPIKey string `json:"selfUploadApiKey,omitempty"`
}

// Configuration for all components
type Config struct {
	RelayV2           *RelayV2Config     `json:"relayV2,omitempty"`
	RelayerConfig     *RelayerConfig     `json:"relayer"`
	MintPairingConfig *MintPairingConfig `json:"mintPairing"`
	// LogStreaming is decoded permissively because telemetry is optional and
	// must never crash-loop this recovery-critical daemon. Read it only via
	// LogStreamingConfig.
	LogStreaming json.RawMessage `json:"logStreaming,omitempty"`
	// EnableHub gates the LAN hub. It is a pointer so an absent key can default
	// ON: the hub is the BLE-replacement recovery channel, so it must run
	// unless an operator explicitly sets "enableHub": false. Read via
	// HubEnabled(), never directly.
	EnableHub    *bool               `json:"enableHub"`
	CommandStorm *CommandStormConfig `json:"commandStorm,omitempty"`
	SourceProbe  *SourceProbeConfig  `json:"sourceProbe,omitempty"`
	// MediaHealth is decoded permissively by MediaHealthTuning(); see
	// MediaHealthConfig.
	MediaHealth  json.RawMessage     `json:"mediaHealth,omitempty"`
	OfflineCache *OfflineCacheConfig `json:"offlineCache,omitempty"`
	Netlog       *NetlogConfig       `json:"netlog,omitempty"`
	// ContentPolicy carries the operator-only unrated-archive audit gate as RAW
	// bytes, decoded permissively by ContentPolicyTuning() — same treatment,
	// and the same reason, as GatewayUserAgent and Provisioning below. As a
	// typed struct, one hand-edited typo that is still valid JSON
	// (`{"blockUnratedCurated": "true"}`) failed the top-level unmarshal, which
	// made config.Load fail, which is FATAL under Restart=always: an unbounded
	// crash loop that takes the LAN hub, captive portal, provisioning and
	// claiming down with it, over one optional block.
	ContentPolicy json.RawMessage `json:"contentPolicy,omitempty"`
	// SignatureVerification is nil-safe: an absent section keeps
	// verification on. Read via SignatureVerificationEnabled().
	SignatureVerification *SignatureVerificationConfig `json:"signatureVerification,omitempty"`
	// GatewayUserAgent scopes the kiosk User-Agent rewrite (see the
	// uarewrite package), carried as RAW bytes and decoded permissively by
	// GatewayUserAgentTuning() — same treatment, and the same reason, as
	// Provisioning below.
	//
	// Absent means ON with built-in defaults, unlike OfflineCache above:
	// this is a fix for artworks that otherwise never render, not an opt-in
	// feature, so a device that was never reconfigured must still get it.
	//
	// RawMessage is load-bearing, not a style choice. As a typed struct,
	// valid JSON carrying one wrong-typed value — `{"hosts": "ipfs.io"}`
	// instead of `["ipfs.io"]` — failed the top-level unmarshal, which made
	// config.Load fail, which is FATAL. Under Restart=always that is an
	// unbounded crash loop (the unit sets StartLimitIntervalSec=0 precisely
	// so it never latches dead), and it takes the LAN hub, captive portal,
	// provisioning, and claiming down with it — every remote recovery
	// surface at once, over a typo in an optional block whose whole purpose
	// is to be hand-edited when a new hostile gateway appears.
	GatewayUserAgent json.RawMessage `json:"gatewayUserAgent,omitempty"`

	// Onchfs tunes how the device reads onchfs works from chain (the nodes
	// per chain, the request timeout, a kill switch). Raw bytes decoded by
	// OnchfsTuning(), for the same reason as GatewayUserAgent: a typo in
	// a hand-edited optional block must never fail config.Load.
	Onchfs json.RawMessage `json:"onchfs,omitempty"`

	// Web3 tunes how the device reads ERC-4804 `web3://` works (the nodes
	// per chain, the request timeout, a kill switch). Raw bytes decoded by
	// Web3Tuning(), for the same reason as Onchfs above.
	Web3 json.RawMessage `json:"web3,omitempty"`
	// Arweave tunes how the device reads `ar://` works (the nodes asked and
	// the request timeout). Decoded by ArweaveTuning(), by the same
	// salvage-not-reject rule as Web3 above.
	Arweave json.RawMessage `json:"arweave,omitempty"`
	// IPFS tunes how the device reads `ipfs://` works (the gateways asked).
	// Decoded by IPFSTuning(), by the same rule as Arweave above.
	IPFS json.RawMessage `json:"ipfs,omitempty"`

	// Provisioning carries the escape-policy tuning block
	// (docs/network-recovery-ux.md §4.1/§4.2) as RAW bytes, decoded
	// permissively by ProvisioningTuning(). RawMessage on purpose: config.Load
	// failing is FATAL under Restart=always, so a typo'd provisioning block
	// must never crash-loop the daemon and take down every recovery surface at
	// once — a syntactically valid but wrong-typed block logs and falls back
	// to defaults, while a SYNTAX error anywhere in the file still fails the
	// whole parse exactly as today (operator guidance: validate the JSON
	// before restarting). Existing keys keep their existing strict behavior.
	Provisioning json.RawMessage `json:"provisioning,omitempty"`

	// Control is the feral-file#3551 controller-authorization block
	// (docs/ff1-control-v1.md), raw and decoded permissively by
	// ControlTuning() for the same crash-loop reason as Provisioning.
	Control json.RawMessage `json:"control,omitempty"`

	// MACInfo contains MAC addresses for all network interfaces
	// e.g., map[string]string{"enp1s0":"aa:bb:cc:dd:ee:ff","wlp2s0":"11:22:33:44:55:66"}
	MACInfo map[string]string `json:"-"`
}

// ContentPolicyConfig contains the operator-only unrated archive audit gate.
type ContentPolicyConfig struct {
	BlockUnratedCurated bool `json:"blockUnratedCurated"`
}

// ContentPolicyTuning decodes the raw contentPolicy block permissively: an
// absent block, or one that decodes to the wrong shape, yields the zero value
// (gate inactive) — see the ContentPolicy field for why this must never fail
// the load. The gate can only ever be turned ON by a well-formed block, which
// is the safe direction: the failure mode of ignoring a typo is that an
// operator audit gate stays off, not that the daemon stops booting.
func (c *Config) ContentPolicyTuning(logger *zap.Logger) ContentPolicyConfig {
	var t ContentPolicyConfig
	if len(c.ContentPolicy) == 0 {
		return t
	}
	if err := json.Unmarshal(c.ContentPolicy, &t); err != nil {
		if logger != nil {
			logger.Warn("contentPolicy config block malformed; leaving the unrated-archive gate inactive",
				zap.Error(err), zap.String("raw", string(c.ContentPolicy)))
		}
		return ContentPolicyConfig{}
	}
	return t
}

// ControlConfig is the decoded "control" block.
//
// controld.json is replaced on every full-image OTA from a release-level
// secret (plan fact F11), so this block is a RELEASE setting, not a device
// one, and it must never be able to reopen a device that already has control
// state: main forces the protocol on whenever .state/control (or its
// retirement tombstone) exists, whatever Enabled says. See control_wiring.go.
type ControlConfig struct {
	// Enabled decides only whether a device WITHOUT control state starts the
	// protocol (creates its identity and offers invitations).
	Enabled bool `json:"enabled"`
	// Malformed records that the block (or one of its fields) did not
	// decode; the affected fields read false.
	Malformed bool `json:"-"`
}

// ControlTuning decodes the control block field by field. Absent means
// disabled. A malformed field reads false and sets Malformed: for Enabled
// that only affects devices without control state, so it degrades safely.
// Unknown keys are ignored: a stale "enforced" in an older controld.json
// (the state was removed by feral-file#3551) still parses.
func (c *Config) ControlTuning(logger *zap.Logger) ControlConfig {
	var t ControlConfig
	if len(c.Control) == 0 || string(c.Control) == "null" {
		return t
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(c.Control, &fields); err != nil {
		t.Malformed = true
	}
	for name, dst := range map[string]*bool{"enabled": &t.Enabled} {
		raw, ok := fields[name]
		if !ok {
			continue
		}
		if err := json.Unmarshal(raw, dst); err != nil {
			*dst = false
			t.Malformed = true
		}
	}
	if t.Malformed && logger != nil {
		logger.Error("control config block malformed; bad fields read as false (devices with control state keep enforcing it)",
			zap.String("raw", string(c.Control)))
	}
	return t
}

// LogStreamingConfig decodes optional remote-log settings without making a
// malformed block fatal to the daemon. Invalid configuration fails closed to
// local-only logging; an absent block retains the default upload-all policy.
func (c *Config) LogStreamingConfig(log *zap.Logger) *logger.StreamingConfig {
	if len(c.LogStreaming) == 0 || string(c.LogStreaming) == "null" {
		return nil
	}
	var stream logger.StreamingConfig
	if err := json.Unmarshal(c.LogStreaming, &stream); err != nil {
		if log != nil {
			log.Warn("logStreaming config block malformed; disabling remote delivery", zap.Error(err))
		}
		zero := 0.0
		return &logger.StreamingConfig{SampleRate: &zero}
	}
	return &stream
}

// HubEnabled reports whether the LAN hub should run. It defaults ON: only an
// explicit "enableHub": false disables it.
func (c *Config) HubEnabled() bool {
	return c.EnableHub == nil || *c.EnableHub
}

// SignatureVerificationEnabled reports whether DP-1 signature verification
// runs. It defaults ON: only an explicit "signatureVerification": {"disabled":
// true} turns it off (see SignatureVerificationConfig for why the switch
// exists at all).
func (c *Config) SignatureVerificationEnabled() bool {
	return c.SignatureVerification == nil || !c.SignatureVerification.Disabled
}

// GatewayUserAgentConfig scopes the kiosk User-Agent rewrite that keeps
// artworks on bot-challenging origins renderable (feral-file/ffos-user#296,
// and the uarewrite package's own doc for the mechanism).
//
// Hosts is the whole safety story of this feature. The rewrite is NOT
// applied globally on purpose: an origin that rejects unrecognized agents
// would start failing artworks that render today, and that regression would
// be far harder to attribute than the bug being fixed. Keeping the scope in
// config means a newly hostile gateway is an operator edit rather than a
// daemon release.
type GatewayUserAgentConfig struct {
	// Enabled gates the rewrite. Pointer so an absent key defaults ON —
	// only an explicit "enabled": false turns it off. Read via
	// IsEnabled(), never directly: it is nil-safe on both the section and
	// the field, which is what lets an absent block resolve to ON.
	Enabled *bool `json:"enabled"`
	// UserAgent replaces Chromium's own on matching requests. Empty uses
	// uarewrite.DefaultUserAgent. Do NOT set this to a browser UA: a
	// browser UA is precisely what the mitigation layer challenges.
	UserAgent string `json:"userAgent,omitempty"`
	// Hosts are the bare origins to rewrite for (scheme and port are
	// tolerated and stripped). Empty uses uarewrite.DefaultHosts.
	// Matching is exact per host — subdomains must be listed explicitly.
	//
	// An unusable entry (a wildcard such as "*.ipfs.io" being the likely
	// spelling) is DROPPED and named in an Error log; the rest of the list
	// still applies, so appending a typo'd gateway cannot revoke the hosts
	// that were already working. Only when NO entry survives does this fall
	// back to the defaults — the same landing point an unreadable block
	// gets. See uarewrite.NewFromOperatorHosts.
	Hosts []string `json:"hosts,omitempty"`
	// ReplacementGateway is where a `/ipfs/<cid>` request bound for one of
	// Hosts is sent instead, now that ipfs.io and dweb.link serve content
	// only through an in-browser service worker (see uarewrite.RewriteURL).
	// Scheme and host, e.g. "https://ipfs.filebase.io"; a trailing path is
	// tolerated and dropped. Empty uses uarewrite.DefaultReplacementGateway.
	// An unusable value, including one that names one of Hosts (a listed
	// host does not serve content, so it cannot be the fallback), is
	// DROPPED and named in an Error log, and the default applies — same
	// salvage rule as Hosts. If the default is itself listed, the CID
	// redirect is turned off and the User-Agent rule alone remains, which
	// is also logged. The interceptor is never disabled over this field.
	ReplacementGateway string `json:"replacementGateway,omitempty"`
}

// IsEnabled reports whether the rewrite should run. It defaults ON: this is
// a fix, not an opt-in feature, so a device whose controld.json predates the
// key must still receive it, and only an explicit "enabled": false disables
// it.
//
// Defined on the SECTION with a nil-receiver check rather than on Config,
// because initializeApp is handed individual config sections rather than the
// whole Config. A second Config-level accessor existed briefly and was
// removed: it was a pure alias with no production caller, and two spellings
// of one default is how the two drift apart.
func (g *GatewayUserAgentConfig) IsEnabled() bool {
	if g == nil || g.Enabled == nil {
		return true
	}
	return *g.Enabled
}

// GatewayUserAgentTuning decodes the raw gatewayUserAgent block.
//
// A malformed or wrong-typed block is NOT an error here: it logs and returns
// nil, which every caller reads as "absent" and therefore as the built-in
// defaults. That is deliberate, and it is the whole point of holding the
// block as RawMessage — see the field's doc for what failing instead used to
// cost.
//
// Falling back to defaults rather than to disabled is also deliberate. The
// realistic edit to this block is an operator ADDING a newly hostile gateway,
// so a typo that disabled the rewrite would break artworks that render today
// — a regression whose symptom (unrelated artworks failing) points nowhere
// near its cause (a config edit about a different host). Falling back leaves
// the device in exactly the state an unconfigured device is in.
//
// There is ONE exception, and it is not a nuance: an explicit
// "enabled": false is recovered on its own even when the rest of the block
// is unreadable. Defaults are ON, so without that carve-out a type error in
// a sibling field would silently re-arm the rewrite on a device whose
// operator had turned it off — the one direction where "the state an
// unconfigured device is in" is NOT what was asked for.
//
// The log is Error, not the Warn its Provisioning sibling uses, because the
// consequence differs: there, defaults replace some tuning knobs; here the
// operator's ENTIRE stated intent is discarded. It carries the raw block, not
// the effective host list: by definition the block did not parse, so there is
// no operator-supplied scope to name — the scope actually in force is logged
// by uarewrite's "kiosk User-Agent rewrite armed" line when the interceptor
// arms, which is the line to grep for the running scope.
func (c *Config) GatewayUserAgentTuning(logger *zap.Logger) *GatewayUserAgentConfig {
	if len(c.GatewayUserAgent) == 0 {
		return nil
	}
	var g GatewayUserAgentConfig
	if err := json.Unmarshal(c.GatewayUserAgent, &g); err != nil {
		// Falling back to defaults is right for a typo in the SCOPE, but
		// wrong for the switch: "enabled": false is an operator saying
		// "off", and defaults are ON. Discarding the whole block would arm
		// a rewrite on a device that explicitly asked for none, and the
		// only trace would be this log line. So recover the switch on its
		// own — encoding/json ignores unknown fields, meaning this narrow
		// decode succeeds precisely when the failure was in a SIBLING
		// field. A malformed "enabled" itself still falls through to
		// defaults, which is the case the paragraph above reasons about.
		if disabled := decodeDisableSwitch(c.GatewayUserAgent); disabled != nil {
			if logger != nil {
				logger.Error("gatewayUserAgent config block malformed; honoring only its explicit \"enabled\": false",
					zap.Error(err), zap.String("raw", string(c.GatewayUserAgent)))
			}
			return &GatewayUserAgentConfig{Enabled: disabled}
		}
		if logger != nil {
			logger.Error("gatewayUserAgent config block malformed; using built-in defaults",
				zap.Error(err), zap.String("raw", string(c.GatewayUserAgent)))
		}
		return nil
	}
	return &g
}

// decodeDisableSwitch pulls ONLY an explicit "enabled": false out of a block
// that failed to decode as a whole, returning nil for every other outcome
// (unreadable, absent, or true). Returning a pointer rather than a bool keeps
// "operator said false" distinct from "nothing to honor" — the caller must
// not turn the latter into a disable.
func decodeDisableSwitch(raw json.RawMessage) *bool {
	var sw struct {
		Enabled *bool `json:"enabled"`
	}
	if err := json.Unmarshal(raw, &sw); err != nil {
		return nil
	}
	if sw.Enabled == nil || *sw.Enabled {
		return nil
	}
	return sw.Enabled
}

// OnchfsConfig tunes the device's own onchfs reader (ffos-user#427). Every
// field is optional; the defaults (onchfs.DefaultEndpoints, a 15 s request
// timeout) are what an unconfigured device runs.
type OnchfsConfig struct {
	// Disabled turns the reader off: onchfs works are then left as
	// unplayable `onchfs://` sources, which is how a device behaved after
	// fxhash's gateway went away.
	Disabled bool `json:"disabled,omitempty"`
	// Chains overrides the nodes for a chain, keyed by CAIP-2 id
	// ("eip155:1", "eip155:8453", "tezos:NetXdQprcVkpaWU"). A chain listed
	// here replaces that chain's defaults; a chain not listed keeps them.
	// Nodes are untrusted (every byte is verified), so the risk of an edit
	// is availability and privacy, not integrity. Add a node only after a
	// whole work has been read through it from a device.
	Chains map[string]OnchfsChainConfig `json:"chains,omitempty"`
	// RequestTimeoutSeconds bounds one RPC request; 0 is the default.
	RequestTimeoutSeconds int `json:"requestTimeoutSeconds,omitempty"`
}

// OnchfsChainConfig is one chain's node list, in order of preference.
type OnchfsChainConfig struct {
	RPC []string `json:"rpc"`
}

// OnchfsTuning decodes the onchfs block. Absent or malformed, it is the zero
// value: the built-in defaults, as GatewayUserAgentTuning reasons. The one
// exception mirrors that function's too: an explicit "disabled": true is
// honored even when a sibling field does not decode, because defaults are ON
// and discarding the switch would turn the reader back on against the
// operator's stated intent.
func (c *Config) OnchfsTuning(logger *zap.Logger) OnchfsConfig {
	if len(c.Onchfs) == 0 {
		return OnchfsConfig{}
	}
	var o OnchfsConfig
	if err := json.Unmarshal(c.Onchfs, &o); err != nil {
		var sw struct {
			Disabled bool `json:"disabled"`
		}
		disabled := json.Unmarshal(c.Onchfs, &sw) == nil && sw.Disabled
		if logger != nil {
			logger.Error("onchfs config block malformed; using built-in defaults",
				zap.Bool("disabled", disabled), zap.Error(err), zap.String("raw", string(c.Onchfs)))
		}
		return OnchfsConfig{Disabled: disabled}
	}
	return o
}

// Web3Config tunes the device's own ERC-4804 reader (feral-file#3599). Every
// field is optional; the defaults (web3.DefaultEndpoints, a 15 s request
// timeout) are what an unconfigured device runs.
type Web3Config struct {
	// Disabled turns the reader off: web3 works are then left as unplayable
	// `web3://` sources, which is how every device behaved before this
	// reader existed.
	Disabled bool `json:"disabled,omitempty"`
	// Chains overrides the nodes for a chain, keyed by decimal EIP-155
	// chain id ("1", "8453") or its CAIP-2 spelling ("eip155:1"). A chain
	// listed here replaces that chain's defaults; a chain not listed keeps
	// them, and a chain the device ships no node for is added by listing
	// it.
	//
	// Unlike onchfs, these nodes are trusted: a contract call has no
	// content address, so a node's answer cannot be checked against one
	// (see the web3 package). Changing this list changes what the device
	// will show, not only where it looks. Add a node only after a whole
	// work has been read through it from a device.
	Chains map[string]Web3ChainConfig `json:"chains,omitempty"`
	// RequestTimeoutSeconds bounds one RPC request; 0 is the default.
	RequestTimeoutSeconds int `json:"requestTimeoutSeconds,omitempty"`
}

// Web3ChainConfig is one chain's node list, in order of preference.
type Web3ChainConfig struct {
	RPC []string `json:"rpc"`
}

// Web3Tuning decodes the web3 block, by the same rule as OnchfsTuning: absent
// or malformed is the built-in defaults, and an explicit "disabled": true is
// honored even when a sibling field does not decode.
func (c *Config) Web3Tuning(logger *zap.Logger) Web3Config {
	if len(c.Web3) == 0 {
		return Web3Config{}
	}
	var w Web3Config
	if err := json.Unmarshal(c.Web3, &w); err != nil {
		var sw struct {
			Disabled bool `json:"disabled"`
		}
		disabled := json.Unmarshal(c.Web3, &sw) == nil && sw.Disabled
		if logger != nil {
			logger.Error("web3 config block malformed; using built-in defaults",
				zap.Bool("disabled", disabled), zap.Error(err), zap.String("raw", string(c.Web3)))
		}
		return Web3Config{Disabled: disabled}
	}
	return w
}

// ArweaveConfig tunes the device's own ar:// reader. Every field is optional;
// the defaults (arweave.DefaultEndpoints, a 15 s request timeout) are what an
// unconfigured device runs.
type ArweaveConfig struct {
	// Disabled turns the reader off: ar:// works are then left as
	// unplayable `ar://` sources, as on every device before this reader.
	Disabled bool `json:"disabled,omitempty"`
	// Nodes replaces the default node list, in order of preference. Unlike
	// web3's, these nodes are NOT trusted with the bytes: every header and
	// chunk is verified against the transaction id (see the arweave
	// package), so a node can only fail to answer, not mislead. Add a node
	// only after a whole work has been read through it.
	Nodes []string `json:"nodes,omitempty"`
	// RequestTimeoutSeconds bounds one HTTP request; 0 is the default.
	RequestTimeoutSeconds int `json:"requestTimeoutSeconds,omitempty"`
}

// ArweaveTuning decodes the arweave block, by the same rule as Web3Tuning:
// absent or malformed is the built-in defaults, and an explicit
// "disabled": true is honored even when a sibling field does not decode.
func (c *Config) ArweaveTuning(logger *zap.Logger) ArweaveConfig {
	if len(c.Arweave) == 0 {
		return ArweaveConfig{}
	}
	var a ArweaveConfig
	if err := json.Unmarshal(c.Arweave, &a); err != nil {
		var sa struct {
			Disabled bool `json:"disabled"`
		}
		disabled := json.Unmarshal(c.Arweave, &sa) == nil && sa.Disabled
		if logger != nil {
			logger.Error("arweave config block malformed; using built-in defaults",
				zap.Bool("disabled", disabled), zap.Error(err), zap.String("raw", string(c.Arweave)))
		}
		return ArweaveConfig{Disabled: disabled}
	}
	return a
}

// IPFSConfig tunes the device's own ipfs:// reader. Every field is optional.
// It does not affect mediaHealth.ipfsGateways.
type IPFSConfig struct {
	// Disabled turns the reader off: ipfs:// works are then left unplayable.
	Disabled bool `json:"disabled,omitempty"`
	// ReadGatewayLinks makes the device read `https://<host>/ipfs/<cid>` and
	// `https://<cid>.ipfs.<host>` links by their CID, ignoring the host. Off by
	// default: such a link is then loaded from its gateway.
	ReadGatewayLinks bool `json:"readGatewayLinks,omitempty"`
	// Gateways replaces the default list of fallback gateways, asked in order
	// after the local node. They are not trusted with the bytes; they must
	// serve CAR responses.
	Gateways []string `json:"gateways,omitempty"`
	// KuboDisabled leaves the local feral-ipfs node out, so only Gateways are
	// asked.
	KuboDisabled bool `json:"kuboDisabled,omitempty"`
	// KuboSocket replaces the unix socket of the local node's API; empty is
	// the default (ipfs.DefaultKuboSocket).
	KuboSocket string `json:"kuboSocket,omitempty"`
	// StallTimeoutSeconds is how long a gateway may send nothing; 0 is the
	// default.
	StallTimeoutSeconds int `json:"stallTimeoutSeconds,omitempty"`
}

// IPFSTuning decodes the ipfs block, by the same rule as ArweaveTuning.
func (c *Config) IPFSTuning(logger *zap.Logger) IPFSConfig {
	if len(c.IPFS) == 0 {
		return IPFSConfig{}
	}
	var a IPFSConfig
	if err := json.Unmarshal(c.IPFS, &a); err != nil {
		var sa struct {
			Disabled bool `json:"disabled"`
		}
		disabled := json.Unmarshal(c.IPFS, &sa) == nil && sa.Disabled
		if logger != nil {
			logger.Error("ipfs config block malformed; using built-in defaults",
				zap.Bool("disabled", disabled), zap.Error(err), zap.String("raw", string(c.IPFS)))
		}
		return IPFSConfig{Disabled: disabled}
	}
	return a
}

// ProvisioningTuning carries the on-device knobs for the provisioning escape
// policy (docs/network-recovery-ux.md §4.1/§4.2). Every field follows the
// integer-with-unit-in-the-name convention (never time.Duration, which JSON
// would read as nanoseconds); zero means "use the built-in default" — the
// defaults live as constants in the provisioning package, next to the logic
// that runs on them, so config carries only overrides.
type ProvisioningTuning struct {
	// SetupIncompleteDisabled is the §4.1 kill-switch: disabling the
	// setup-incomplete fallback reverts unclaimed devices to
	// narration-plus-LAN-pairing only, with no other behavior change.
	SetupIncompleteDisabled bool `json:"setupIncompleteDisabled,omitempty"`

	EpisodeWindowSeconds         int `json:"episodeWindowSeconds,omitempty"`
	EpisodeApPhaseSeconds        int `json:"episodeApPhaseSeconds,omitempty"`
	EpisodeRaiseCycles           int `json:"episodeRaiseCycles,omitempty"`
	HubContactFreshSeconds       int `json:"hubContactFreshSeconds,omitempty"`
	DeferralCycleBudgetSeconds   int `json:"deferralCycleBudgetSeconds,omitempty"`
	DeferralEpisodeBudgetSeconds int `json:"deferralEpisodeBudgetSeconds,omitempty"`
	// EpisodeStationLadderSeconds overrides the escalating station-phase
	// ladder (default 300/600/1200).
	EpisodeStationLadderSeconds []int `json:"episodeStationLadderSeconds,omitempty"`

	RecheckApPhaseSeconds int `json:"recheckApPhaseSeconds,omitempty"`
	// RecheckApPhaseLadderSeconds overrides the escalating recheck AP-phase
	// ladder for the EARLY cycles (default 120/300/900); after the ladder,
	// every cycle uses recheckApPhaseSeconds.
	RecheckApPhaseLadderSeconds  []int `json:"recheckApPhaseLadderSeconds,omitempty"`
	RecheckBlinkCeilingSeconds   int   `json:"recheckBlinkCeilingSeconds,omitempty"`
	ActivationTimeoutSeconds     int   `json:"activationTimeoutSeconds,omitempty"`
	PortalActivityWindowSeconds  int   `json:"portalActivityWindowSeconds,omitempty"`
	PortalDeferralCeilingSeconds int   `json:"portalDeferralCeilingSeconds,omitempty"`
	UserRequestedSessionSeconds  int   `json:"userRequestedSessionSeconds,omitempty"`
	SessionAbsoluteCapSeconds    int   `json:"sessionAbsoluteCapSeconds,omitempty"`
}

// ProvisioningTuning decodes the raw provisioning block permissively: an
// absent block, or one that decodes to the wrong shape, yields the zero value
// (all defaults) — see the Provisioning field for why this must never fail
// the load.
func (c *Config) ProvisioningTuning(logger *zap.Logger) ProvisioningTuning {
	var t ProvisioningTuning
	if len(c.Provisioning) == 0 {
		return t
	}
	if err := json.Unmarshal(c.Provisioning, &t); err != nil {
		if logger != nil {
			logger.Warn("provisioning config block malformed; using built-in defaults", zap.Error(err))
		}
		return ProvisioningTuning{}
	}
	return t
}

//go:generate mockgen -source=config.go -destination=../mocks/config.go -package=mocks -mock_names=ConfigManager=MockConfigManager
type ConfigManager interface {
	Load(*zap.Logger) (*Config, error)
	Get() *Config
}

type defaultConfigManager struct {
	configLock sync.Mutex
	config     *Config
	os         wrapper.OS
	json       wrapper.JSON
	exec       wrapper.Exec
}

func NewConfigManager() ConfigManager {
	return &defaultConfigManager{
		os:   wrapper.NewOS(),
		json: wrapper.NewJSON(),
		exec: wrapper.NewExec(),
	}
}

// NewConfigManagerWithDeps creates a ConfigManager with custom dependencies (for testing)
func NewConfigManagerWithDeps(osWrapper wrapper.OS, jsonWrapper wrapper.JSON, execWrapper wrapper.Exec) ConfigManager {
	return &defaultConfigManager{
		os:   osWrapper,
		json: jsonWrapper,
		exec: execWrapper,
	}
}

func (m *defaultConfigManager) Load(logger *zap.Logger) (*Config, error) {
	logger.Info("Loading config", zap.String("file", constants.CONFIG_FILE))

	// Lock during the entire load process to prevent concurrent access
	m.configLock.Lock()
	defer m.configLock.Unlock()

	// Return existing config if already loaded
	if m.config != nil {
		return m.config, nil
	}

	// Try to read the file
	data, err := m.os.ReadFile(constants.CONFIG_FILE)
	if m.os.IsNotExist(err) {
		return nil, fmt.Errorf("config file not found: %w", err)
	} else if err != nil {
		return nil, fmt.Errorf("failed to read config file: %w", err)
	}

	var c Config
	if err := m.json.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("failed to parse config file: %w", err)
	}
	// A config without a "relayer" block means "no legacy relayer" (the
	// relayer latches retired on an empty endpoint), not a nil dereference
	// at startup.
	if c.RelayerConfig == nil {
		c.RelayerConfig = &RelayerConfig{}
	}

	// Fetch MAC info at startup
	c.MACInfo = m.getMACInfo(logger)

	logger.Info("MAC info loaded", zap.Any("macInfo", c.MACInfo))

	m.config = &c
	return m.config, nil
}

// getMACInfo fetches MAC addresses for all network interfaces and returns as a map
func (m *defaultConfigManager) getMACInfo(logger *zap.Logger) map[string]string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Get list of network devices
	devices := m.getNetworkDevices(ctx, logger)
	if len(devices) == 0 {
		return make(map[string]string)
	}

	// Get MAC addresses for each device
	macMap := make(map[string]string)
	for _, device := range devices {
		mac := m.getDeviceMAC(ctx, logger, device)
		if isValidMAC(mac) {
			macMap[device] = mac
		} else {
			logger.Debug("Invalid or missing MAC address, skipping device",
				zap.String("device", device),
				zap.String("mac", mac))
		}
	}

	return macMap
}

// getNetworkDevices returns a list of ethernet and wifi device names
func (m *defaultConfigManager) getNetworkDevices(ctx context.Context, logger *zap.Logger) []string {
	cmd := m.exec.CommandContext(ctx, "nmcli", "-t", "-f", "DEVICE,TYPE", "device")
	output, err := cmd.Output()
	if err != nil {
		logger.Warn("Failed to get network devices", zap.Error(err))
		return nil
	}

	var devices []string
	lines := strings.Split(strings.TrimSpace(string(output)), "\n")
	for _, line := range lines {
		parts := strings.SplitN(line, ":", 2)
		if len(parts) != 2 {
			continue
		}
		device, devType := parts[0], parts[1]
		if devType == "ethernet" || devType == "wifi" {
			devices = append(devices, device)
		}
	}

	return devices
}

// getDeviceMAC returns the MAC address for a given device
// It first tries ethtool for permanent address, then falls back to sysfs
func (m *defaultConfigManager) getDeviceMAC(ctx context.Context, logger *zap.Logger, device string) string {
	// Try ethtool first for permanent address
	cmd := m.exec.CommandContext(ctx, "ethtool", "-P", device)
	output, err := cmd.Output()
	if err == nil {
		// Parse "Permanent address: aa:bb:cc:dd:ee:ff"
		line := strings.TrimSpace(string(output))
		if strings.HasPrefix(line, "Permanent address:") {
			mac := strings.TrimSpace(strings.TrimPrefix(line, "Permanent address:"))
			if mac != "" && mac != "00:00:00:00:00:00" {
				return mac
			}
		}
	}
	return "" // Fallback to empty if ethtool fails or no valid MAC found
}

// isValidMAC checks if the given string is a valid MAC address
func isValidMAC(mac string) bool {
	if mac == "" {
		return false
	}
	return macRegex.MatchString(mac)
}

func (m *defaultConfigManager) Get() *Config {
	m.configLock.Lock()
	defer m.configLock.Unlock()

	if m.config == nil {
		m.config = &Config{
			RelayerConfig:     &RelayerConfig{},
			MintPairingConfig: &MintPairingConfig{},
			LogStreaming:      nil,
		}
	}
	return m.config
}

// Global instance for backward compatibility
var globalConfigManager ConfigManager = NewConfigManager()

// Backward compatible functions
func Load(logger *zap.Logger) (*Config, error) {
	return globalConfigManager.Load(logger)
}

func Get() *Config {
	return globalConfigManager.Get()
}

// For testing - inject a mock config manager
func InjectConfigManagerForTesting(cm ConfigManager) {
	globalConfigManager = cm
}

// Reset for testing
func ResetForTesting() {
	globalConfigManager = NewConfigManager()
}
