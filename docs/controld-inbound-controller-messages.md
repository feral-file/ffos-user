# feral-controld Inbound Controller Messages

This document describes inbound messages from `ff-controller` clients to
`feral-controld`, their current payloads, current response behavior, and
mint-pairing messages for ephemeral browser-session minting.

`ff-controller` clients can reach `feral-controld` through the remote
`ff-relayer` WebSocket. Local hub clients use the same command envelope over
`POST /api/cast` on port `1111`, but this document focuses on the
controller-to-controld contract. When enabled, the local hub is a
trusted-local-network control surface and routes through the same
`commandrouter` as relayer commands, including mint-pairing commands.

## Current Message Envelope

Inbound relayer command:

```json
{
  "messageID": "controller-message-id",
  "message": {
    "command": "getDeviceStatus",
    "request": {}
  }
}
```

Outbound success response when a command returns a result:

```json
{
  "type": "RPC",
  "messageID": "controller-message-id",
  "message": {
    "ok": true
  }
}
```

System messages are not controller commands. `messageID: "system"` is reserved
for relayer topic assignment:

```json
{
  "messageID": "system",
  "message": {
    "topicID": "topic_ff1_abc123"
  }
}
```

## Current Routing

`feral-controld` routes inbound commands by `message.command`:

- Device-control commands are handled by the `devicectl` executor.
- `displayPlaylist` is resolved through DP1 first, then forwarded to Chromium
  through CDP as `window.handleCDPRequest(...)`. Controld defaults missing CDP
  `intent.action` to `now_display` so the player accepts the request. When the
  playlist contains item-level `displayAt` values, controld filters them to the
  current active set before CDP, commits only the refreshable source identity to
  durable cache after the player accepts that filtered request, keeps the resolved
  full playlist in memory, and advances the player on the next `displayAt`
  (timer), sleep-schedule wake, or CDP reconnect with a force display
  (`intent.action=now_display`, not `refresh: true`) so cutover is not deferred
  until the current artwork duration ends. URL / dynamic playlist refresh still
  uses `refresh: true`, except the first scheduled reconstruction after a
  controld restart force-displays because scheduler ownership may need to be
  restored from persisted state. Every display request is then filtered against the
  device's content policy for the request's `contentContext` before it reaches
  CDP, so a playlist without item-level `displayAt` is forwarded unchanged only
  when the policy admits all of its items (see "Content policy effect on
  playlists" below). An optional `request.startItem`
  (`{ "id", "source" }`, either member optional) names the work the display request
  opens on; controld forwards it to the player, re-spelling only an onchfs
  `source` as the device-local source the item carries, and the player
  resolves it against the list it admits, starting at the beginning when the
  work is absent (contract in `api-design.md`).
- `getMintPairingSession`, `startMintPairingSession`, `joinMintPairingChannel`,
  `closeMintPairingSession`, and `mintPairingApprovalDecision` are handled by
  `feral-controld` as commandrouter pre-CDP special cases.
- `getRecentlyPlayed`, `playRecentlyPlayed`, `getContentPolicy`, and
  `setContentPolicy` are likewise handled by `feral-controld` as commandrouter
  pre-CDP special cases (see "Recently Played and Content Policy Inbound
  Messages" below).
- `downloadPlaylistItem`, `downloadPlaylist`, `clearPlaylistItemCache`,
  `clearPlaylistCache`, and `getOfflineCacheStatus` are likewise handled by
  `feral-controld` as commandrouter pre-CDP special cases, owned by the
  `offlinecache` package (see "Offline Artwork Caching Inbound Messages"
  below).
- `getMediaHealth` is likewise a commandrouter pre-CDP special case, owned by
  the `mediahealth` package (see "getMediaHealth" below).
- `refreshArtwork` clears Chromium cache, then forwards to Chromium through
  CDP.
- Any other non-device command is forwarded to Chromium through CDP.

Current relayer error behavior is important: if command processing fails,
`feral-controld` logs and returns an internal handler error. It does not
send a standardized RPC error response over the relayer for most failures, so
new inbound message families that require controller-visible errors must define
their own response shape.

There are three standardized exceptions. The first is **command-storm rejection**. When the device
sheds a command to protect itself from flooding (rate limit, concurrency
budget, or relayer dispatch saturation — see feral-file/ffos-user#208), it
sends an RPC response whose `message` body is:

```json
{
  "error": "rate_limited",
  "command": "displayPlaylist",
  "message": "human-readable reason"
}
```

The command-router rejection reply (rate limit / concurrency budget) is
reliable. The relayer-side shed reply under **dispatch saturation** is
**best-effort**: to keep its read loop responsive under a sustained storm, the
relayer drops the reply when its shed-response writers are all busy. Controllers
must not depend on receiving it in that case and should fall back to a request
timeout and retry.

The LAN-hub ingress reports the same condition as HTTP `429`. Controllers
should treat this as "device busy", back off, and retry; the command was not
applied. Control-plane messages (e.g. the `system`/topic-state message above)
are never shed by command pressure.

The second is the **dead-source display rejection** on `displayPlaylist`
(feral-file/ffos-user#304): when every resolved item source is definitively
unreachable (an identity-independent HTTP 4xx, or a malformed `data:` URI),
the request is rejected at accept time and the controller receives a reliable
RPC response whose `message` body is:

```json
{
  "ok": false,
  "error": "sourceUnreachable",
  "command": "displayPlaylist",
  "message": "sourceUnreachable: no playlist item source is loadable (item 0: HTTP 400)"
}
```

`ok: false` is contractual (existing controllers decide success by that
field). The detail names items by index and HTTP status only, capped at 10
entries plus an omitted count — never source URLs. The LAN hub reports the
same condition as HTTP `422`, body = the same message text. The command was
not applied, and this is a caller-input error, not "device busy": retrying
without fixing the sources fails again. See the `displayPlaylist` section's
source preflight notes for the conditions that are deliberately never
rejected (scheduled playlists, cached captures, and every non-definitive
probe outcome).

## Control Protocol Envelope (`ff1Envelope`, feral-file#3551)

Active when `controld.json` sets `"control":{"enabled":true}`, and always on
a device that already has control state (`.state/control/` or the
factory-reset tombstone), whatever the config says: the config is replaced by
every full-image OTA and must never reopen an owned device. With the
protocol off, `ff1Envelope` is an unknown command like any other (forwarded
to the player, which rejects it) and nothing below applies. The normative
contract is `docs/ff1-control-v1.md`; this section is the message-level
summary.

### Request

Same JSON on both routes (LAN `POST /api/cast`, relayer topic cast):

```json
{"command":"ff1Envelope","request":{"v":1,"jwe":"<compact JWE>"}}
```

`request` has exactly the members `v` (=1) and `jwe`. The JWE is the §3
request: an ECDH-ES/A256GCM JWE to the device's `devEnc`, wrapping an ES256
JWS by the controller over claims carrying `op` (`cmd`, `enroll`,
`requestAccess`), `cmd`, and `req` — the inner command name and its usual
`request` object, unchanged. The admitted command runs through the same
router, storm gate and handlers as a plaintext one.

### Reply

- Authenticated outcomes (success, `command_failed`, and every encrypted
  error: `invalid_request`, `expired`, `replay`, `permission_denied`,
  `access_revoked`, `invitation_invalid`, `pending`, `not_approved`,
  `rate_limited`, `locked`, `internal_error`): LAN `200` /
  relayer RPC `message`, body `{"v":1,"jwe":"<compact>"}`, readable only with
  the request's reply key and verified against the pinned device key.
  A handler's own reply (including bodies with `ok:false` that the handler
  returns rather than raises) is `ok:true` with that body as `res`; a handler
  error is `command_failed` with `res` =
  `{"ok":false,"error":"rate_limited|sourceUnreachable|contentBlocked|playlistInvalid|failed","command","message"}`.
- Public errors, when no reply key can be trusted: body
  `{"error":{"code":"bad_envelope|unknown_controller|bad_signature|locked|busy"}}`,
  LAN status 401 (`busy`: 503, retry), relayer RPC `message`. The plaintext
  refusals `enrollment_required`, `envelope_required`, `screen_protected`
  (403) and `invalid_message` (400) are listed under the plaintext policy
  below; the full table is the spec §4.4.

### Owner commands handled by the authority

`approveController {ctl, role, expiresAt?}`, `revokeController {ctl}`,
`registerController {sig, enc, label, platform, role, expiresAt?}`,
`releaseOwnership {}`, `listControllers {}` and `setLanControl {open}`
(→ `{"open":bool}`, the owner's LAN switch, stored in
`/home/feralfile/.state/control/lan.json`) are owner-tier envelope commands answered by the
authority itself; they never reach the router (see the spec §5.5 and §5.6.4
for results and `command_failed` reasons). `revokeController` of the
signer's own `ctl` is also accepted from a controller grant (self-revoke).

### Plaintext policy (state-dependent, spec §7.2)

`/api/v2/status` (and `getDeviceStatus`) carry
`"control":{"v":1,"state":"legacy|enrolled|locked","profile":…,"lan":"open|closed"}`
(`lan` only in `enrolled`).

The LAN-open set is the controller tier (spec §7.1): what the next command
can undo. Every hub route refuses a non-local source first with
`403 {"error":{"code":"lan_only"}}` (spec §7.2 defines local).

| State | LAN plaintext `/api/cast` | Relayer plaintext |
|---|---|---|
| `legacy` | the LAN-open set and `showPairingQRCode`; anything else `403 {"error":{"code":"enrollment_required"}}` | allowed |
| `enrolled` | switch open (`lan:"open"`, the default): the LAN-open set; anything else, and everything with the switch closed, `403 enrollment_required` | controller-tier commands only |
| `locked` | `401 {"error":{"code":"locked"}}` | controller-tier commands only |

Owner-tier plaintext (`sshAccess`, `factoryReset`, `startWifiSetup`,
`shutdown`, …) is refused on the LAN in every state (a
retired device's `factoryReset` is the one exception, spec §8). The
relayer column applies only to an image that still configures a legacy
relayer (none from the 3.0.0 LAN-open build on, spec §15.4).

Relay v2 (both channels, spec §10) has no column: every plaintext command
there is refused with the public `{"error":{"code":…}}` of the state
(`enrollment_required`, `envelope_required`, `locked`), except one request
in `legacy`, `showPairingQRCode` with exactly
`{"show":true,"purpose":"enroll"}` (see that command, and spec §7.2).

A refused relayer plaintext command gets the RPC `message`
`{"ok":false,"error":"envelope_required"|"locked","command":"<name>","message":"<text>"}`:
`ok:false` and a flat string `error`, the shape every released client
(ff-app, ff1-cli, Play) reports as a failure without crashing. Outside
`legacy`, `GET /api/screenshot` answers `403 enrollment_required` and status
serves `topic_id:""`.

Two more refusals apply whenever the protocol is on:
- A plaintext message whose top level repeats a member name, exactly or in
  another case (`"request"` and `"Request"`), is refused in every state:
  LAN `400 {"error":{"code":"invalid_message"}}`, relayer
  `{"ok":false,"error":"invalid_message",…}`. Accepted plaintext runs with
  its `request` decoded from the exact bytes the policy judged. Behaviour change
  when the protocol is wired: a message whose ONLY request member is a
  case variant (`"Request"`, no `"request"`) used to reach the handler
  through encoding/json's case-insensitive decode; it now runs with no
  arguments, because only the exact `request` token is judged and used.
- In `legacy`, `GET /api/screenshot` answers
  `403 {"error":{"code":"screen_protected"}}` while the first-owner
  invitation is live (the claim QR carries it).

## Shared Success Responses

Most side-effect commands return:

```json
{
  "ok": true
}
```

Commands with command-specific responses are documented below. If a command
returns `nil`, `feral-controld` sends no relayer RPC response.

## Current Command Registry

### connect

Purpose: record the connected controller client in local `feral-controld` state.

Example:

```json
{
  "messageID": "msg-connect-1",
  "message": {
    "command": "connect",
    "request": {
      "clientDevice": {
        "device_id": "ios-device-123",
        "device_name": "Alice iPhone",
        "platform": 1
      },
      "primaryAddress": "192.168.1.50"
    }
  }
}
```

Current success response:

```json
{
  "type": "RPC",
  "messageID": "msg-connect-1",
  "message": {
    "ok": true
  }
}
```

Current error cases:

- Invalid JSON shape under `request` causes command failure.
- Missing or blank `clientDevice.device_id` causes command failure.
- A staged factory reset rejects the claim — see the shared rule under [`factoryReset`](#factoryreset).
- State persistence failure causes command failure.
- `primaryAddress` is accepted but not currently used by the executor.

Current relayer error response: none standardized; command failure is logged.

LAN hub (`POST :1111/api/cast`): `connect` is in the LAN-open set (controller
tier): the released ff-app sends it LAN-first before every display request. Under the
control protocol only an owner claims or rebinds with it; a non-owner
`connect` to a claimed device is answered `ok` and changes nothing
(`ff1-control-v1.md` §7.1).

### showPairingQRCode

Purpose: show or hide the setup pairing (claim) QR code. Handled in-process by `feral-controld`: `show=true` runs the mandatory pre-claim OTA gate and, on no-update-needed, paints the claim QR through the `setupDisplay` narration contract; `show=false` records the `ready` state before hiding the overlay.

Example:

```json
{
  "messageID": "msg-pairing-1",
  "message": {
    "command": "showPairingQRCode",
    "request": {
      "show": true
    }
  }
}
```

`request.purpose`, optional: `"enroll"` with `show:true` asks a claimed
`legacy` device (set up under 2.0.x, or released by its owner) to put the
first-owner invitation on its claim QR (spec §11). A code requested this way
on a claimed device comes down after 10 minutes on screen without an
enroll; a later `showPairingQRCode` re-arms or clears that deadline.

Current success response: `{"ok": true}`.

Current error cases:

- Invalid `request.show` shape causes command failure.

Current relayer error response: none standardized; command failure is logged.

Relay v2: in `legacy` this command is the one plaintext request admitted,
and only with `request` exactly `{"show":true,"purpose":"enroll"}` (those
two members, `show` the literal `true`). `show:false`, a missing or other
`purpose`, or any extra member is refused `enrollment_required`. Before the
command runs the device applies a precheck (spec §7.2): not claimed →
`enrollment_required`; a live code already on screen, or an earlier request
still in its gate or paint → `{"ok":true}` with nothing run; three gate runs
already started from v2 since the daemon started → `rate_limited`. A
command failure is `command_failed`. Errors are the public
`{"error":{"code":"…"}}` body in the RPC `message`. The reply is plaintext
on a public channel and proves nothing to the sender.

### getDeviceStatus

Purpose: return device-oriented status for controller UI.

Example:

```json
{
  "messageID": "msg-status-1",
  "message": {
    "command": "getDeviceStatus",
    "request": {}
  }
}
```

Current success response example:

```json
{
  "type": "RPC",
  "messageID": "msg-status-1",
  "message": {
    "contract": "2",
    "screenRotation": "normal",
    "connectedWifi": "Studio WiFi",
    "installedVersion": "1.2.3",
    "latestVersion": "1.2.4",
    "analyticsDisabled": false,
    "betaFeaturesEnabled": true,
    "macInfo": {
      "eth0": "00:11:22:33:44:55"
    },
    "volume": 75,
    "isMuted": false,
    "displayURL": "http://127.0.0.1:8080/",
    "deviceName": "Living Room"
  }
}
```

`deviceName` is the owner-set display label (see `setDeviceName`). Like
`contract`, it is **always present** on firmware that supports it and carries
`""` when the unit has never been named — so its PRESENCE, not its value, is
the capability signal: a controller offers renaming when the key exists and
withholds the affordance when it does not. An empty value means "unnamed, show
the serial", never "this frame cannot be renamed".

`lanHost` (feral-file/feral-file#3597) is the device's LAN IPv4 literal: the
source address of its default route, present only when that is a private or
link-local address — the same value as the claim QR's host field. It rides
both this reply and the pushed `device_status`, so a changed address reaches
a phone within one status poll. A controller may remember it to reach the hub
when mDNS is blocked, but it is a hint, never identity: a controller marks the
address usable only after a sealed reply from it verifies under the device's
pinned key, and probes it only from a matching private subnet.

`contract` is always `"2"` on this firmware (equal to the hub's
`/api/v2/status` contract — one firmware gate, two transports): it lets the
app identify a v2 frame over the relayer when mDNS is unavailable. Its
PRESENCE is the capability
signal — old firmware's reply simply lacks the key.

The reply additionally carries the additive `network` health object — the
same diagnosis the on-screen
narration shows, also served on the hub status routes:

```json
"network": {
  "state": "offline_retrying",
  "reason": "joined-no-internet",
  "ssid": "Studio WiFi",
  "link": "wifi",
  "internet": false
}
```

(`deferred` is `omitempty`: it appears only while true.)

`link` ∈ `wifi`/`ethernet`/`none`/`unknown` from the machine's cached probe
evidence (a status poll never runs a probe); `deferred` tells the app its own
control-plane contact is holding a pending setup-mode raise down, so it should
surface the pairing/`startWifiSetup` action instead of waiting.

The reply also carries the additive `lastOutage` object when the netlog
flight recorder (docs/wan-outage-observability.md stage 2b) has closed at
least one outage episode since process start:

```json
"lastOutage": {
  "start": "2026-08-13T02:10:00Z",
  "end": "2026-08-13T02:14:30Z",
  "class": "wan-down",
  "count24h": 3
}
```

`class` is the diagnosis-ladder taxonomy (`link-down`, `no-lease`,
`gateway-dead`, `dns-broken`, `captive-portal`, `wan-down`,
`backend-only-down`, `online`, or `unknown-*`); `count24h` counts outages that
ENDED in the 24 h before the reply. `class: "online"` on a closed outage is
meaningful, not contradictory: connectivity was reported down while the ladder
measured a healthy network — the connectivity probe's target itself is suspect,
not the venue (bench-reproduced 2026-08-14 by blocking only monitord's
8.8.8.8/8.8.4.4 probe targets; the 223.5.5.5/1.12.12.12 fallback added later for feral-file#3539 means a repro now has to block both families). Consumers must not treat it as a no-op or a
bug. Omitted when the recorder is disabled or
nothing has closed yet; not persisted across daemon restarts (the on-device
netlog ring keeps the full history and rides every `uploadLogs` bundle).

Current error cases:

- Status collection dependencies may fail; unavailable fields are usually
  omitted when best-effort collection can continue.
- A hard status collection error causes command failure.

Current relayer error response: none standardized; command failure is logged.

### startWifiSetup

Purpose: put the frame into its existing SoftAP setup mode on the app's
request, so a user can re-configure Wi-Fi.
Reachable over the relayer and the LAN hub `POST /api/cast` like every
device-control command. Ships with the initial v2 release, so the v2 gate
(mDNS TXT `api=2` + `/api/v2/status` → `contract:"2"`, or the relayer
`contract` above) is the capability gate.

Example:

```json
{
  "messageID": "msg-wifisetup-1",
  "message": {
    "command": "startWifiSetup",
    "request": {}
  }
}
```

Current success response example (produced before the raise is queued, so it
normally wins the race by a wide margin — the raise is seconds of `nmcli` work
— but it is NOT synchronized against the transport, and raising the AP severs
the station link that carries the reply, so the app must treat a send timeout
as success):

```json
{
  "type": "RPC",
  "messageID": "msg-wifisetup-1",
  "message": { "ok": true, "ssid": "FF1-8EVTK3RE" }
}
```

Rejections are normal replies, not transport errors:

```json
{ "ok": false, "code": "wired_link_active", "message": "…" }
```

| Code | When |
|---|---|
| `wired_link_active` | a live ethernet link, or the wire probe errored or is unavailable (fail closed) |
| `busy` | the provisioning machine is in `joining` or `starting` |
| `unavailable` | the provisioning seam is not wired (test/partial builds) |

Acceptance queues the raise on the provisioning loop: the standard entry
sequence runs there, and the session is bounded by the `user-requested` row of
the AP session policy (30 minutes, portal-activity deferral, 2h cap — see
`setup-flow.md`). Everything after the raise is the unchanged out-of-box flow.

### deviceMetrics

Purpose: return the last system metrics JSON received from
`feral-sys-monitord`.

Example:

```json
{
  "messageID": "msg-metrics-1",
  "message": {
    "command": "deviceMetrics",
    "request": {}
  }
}
```

Current success response: the latest metrics object, or `null`/empty if no
metrics have been received yet. controld forwards `feral-sys-monitord`'s
payload **verbatim** — this document does not restate that daemon's schema,
and the field names are its `snake_case`, not the `camelCase` used
elsewhere here. Note the units are not uniform across that payload, so read
`components/feral-sys-monitord/metric/metric.go` before consuming a field
rather than inferring from a neighbouring one.

One group is called out because `getOfflineCacheStatus` invites a direct
comparison with it. `disk` describes the **device root filesystem**:

```json
"disk": {
  "total_capacity": 121387538,
  "used_capacity": 74047216,
  "available_capacity": 41155284
}
```

Those are **KiB** floats, straight from `df -k /`. `getOfflineCacheStatus`'
`diskUsed`/`diskLimit` are **bytes**, and they scope to the cache directory
and its policy budget rather than to the whole filesystem — so the two are a
factor of 1024 apart *and* describe different things. A client showing both must convert
and must keep them as separate quantities. Values persist from the last
successful probe, so a failed read leaves the previous figures in place
rather than zeroing or removing them; all-zero means no successful read
since boot.

Current error cases:

- Stored metrics JSON cannot be unmarshaled.

Current relayer error response: none standardized; command failure is logged.

### displayPlaylist

Purpose: display a DP1 playlist on the FF1 player.

When forwarding to Chromium, controld sets `intent.action=now_display` on the
CDP payload if the controller request did not already include an intent action.
The player rejects `displayPlaylist` without a known DP1 action
(`Unknown DP1 action: undefined` → `ok: false`). Soft refresh remains on the
5-minute URL/dynamic refresher path (`refresh: true`), which does not use this
default.

When a resolved playlist contains `displayAt`, controld validates and compiles
its dates into a parallel native `activationTimes` array. Timezone-less values
use device local time, Z/offset values are absolute, and date-only values are
rejected. It sends the complete source and times to the native host. The host
persists the plan and executes the newest due cohort plus evergreen works.
Future-only casts retain the current artwork until activation, but supersede
older scheduled/pending casts. A later accepted schedule_play survives earlier
cohort boundaries. Controld restart requires no refetch to resume host timers.

Native refresh updates the full source/plan atomically and retains unchanged
current occurrences. Refresh commands retain their pre-fetch generation fence.
Host restart restores current playback; an OS boot applies saved boot intent
once. Reconnect/wake does not force-recast a playlist. The former Go scheduler
and document-session behavior below is historical, superseded by this contract.

Legacy implementation (not active in the native session): initial casts and timed / wake / reconnect pushes were force casts
(`intent.action=now_display`
without `refresh`) so the player applies the playlist immediately even if the
current artwork still has remaining duration; the 5-minute URL/dynamic
playlist-refresher path continues to use `refresh: true`. The legacy
`displayDefaultPlaylist` command is forwarded to the player as a player-owned
fallback and does not clear controld's displayAt cache; with
`onlyIfNoPlaylist`, a successful response may mean the player no-opped because
content was already playing.

**Signature verification (feral-file/ffos-user#307, verify-and-report).**
Every `displayPlaylist` document is verified with dp1-go's DP-1 §7.1 verifier
at accept time, before dynamic hydration: the URL path verifies the fetched
bytes and the inline path verifies the caller's own `dp1_call` token exactly
as it arrived — both ingress decoders retain the `request` object verbatim
beside the decoded map — never a re-marshal of the map (whose HTML escaping
of `&`/`<`/`>` can inflate a valid document past the verifier bound)
and never the typed struct (which drops fields the signer covered). The offline
cached-copy fallback carries NO verdict — the stored body is a typed,
hydrated re-marshal, not the signed bytes — so a display request served from it omits
the fields below. Bounds, all aimed at untrusted ingress, and no longer one figure: the inline
paths refuse a document larger than 4 MiB before decoding (hub body limit,
relayer frame limit, control v1 compact-form limit) while a URL fetch refuses
one larger than 16 MiB, which is also the verifier's own cap. The URL path is
allowed the larger document on purpose — the Feral File series published
between 4.9 and 8.9 MiB compact (up to ~11.9 MiB as served, formatting included) are displayed that way (feral-file/feral-file#3597),
and a URL fetch runs behind the command gate's heavy budget (at most 4
concurrent) rather than at the hub's open door (64). At most 16 `signatures[]` entries are verified and a document
with more is `invalid` (`too many signatures`) without any cryptography
running; an entry whose `alg`, `role`, or `kid` exceeds 32/32/256 bytes makes the
document `invalid` before any cryptography runs: that entry is reported as
`malformed signature` with the oversized field blanked, and its in-bounds
siblings as `unverified`. The outcome is one of three `signatureStatus` values:
`valid`
(every `signatures[]` entry verifies and at least one has role `feed` or
`curator`, §7.1.1; otherwise `invalid` with reason
`no feed or curator signature`), `invalid` (signatures present, at
least one fails: tampered content, placeholder or wrong-key signature,
unsupported `alg`, a `role` outside the DP-1 §7.1 set
(`curator`, `feed`, `agent`, `institution`, `licensor`) reported as `malformed signature`, malformed entry), or `unsigned` (no `signatures[]`; a
legacy v1.0 `signature` string alone also counts as unsigned and is flagged).
Verification is informational only: the display reply, `player_status`, and device
logs retain diagnostic verdicts, but signatures never block playback or trigger
alerts. The silent/notify/strict modes and their setter are retired, and existing
`signature-verification.json` records are ignored. `device_status` omits the
mode field, which also hides the setting in older apps. Release this daemon
before or with the phone change that removes the setting, so older Strict
devices cannot be left with a hidden blocking preference.

Validity is cryptographic only: it proves the document is what the
key named in each `kid` signed, not that the signer is trusted. The
`signatureVerification.disabled` config flag skips verification entirely and
omits every field below (the shape old firmware has).

Playlist URL example:

```json
{
  "messageID": "msg-display-1",
  "message": {
    "command": "displayPlaylist",
    "request": {
      "playlistUrl": "https://gallery.example/dp1/feed.json"
    }
  }
}
```

**Schema conformance.** Every document the device plays must conform to the
DP-1 playlist schema (core with the playlists and content-rating extensions):
an inline `dp1_call`, a fetched `playlistUrl`, a replay or series re-display
controld builds, an offline cached copy, and a persisted inline `displayAt`
source. One that does not is refused as `playlistInvalid`, naming JSON
pointers only. One allowance: signatures are not judged (a missing or
malformed one never blocks; see signature verification above). `items` may be
empty only beside `dynamicQuery`, never beside the legacy `dynamicQueries`
(inline documents aside, below). A series edition that fails the schema
is dropped on its own; if a series
has no conforming edition its representative item plays. Member names are
matched exactly, so a case variant (`"Source"`) is an unknown member. A
document that names a member twice in one object is refused.
A dpVersion of another major is logged, not refused.

**Temporary, inline documents only** (a `dp1_call`, and what controld rebuilds
or keeps from one): a playlist or item `id` that is not a UUID, a `created`
with no timezone offset, a playlist `title` over 200 characters, and an empty
`items` beside the legacy `dynamicQueries` are also accepted, because released ff-app builds send them. A `playlistUrl` document
gets none of this. To be removed once ff-app's wire converter is fixed,
shipped, and made the app's `required_version`
(`components/feral-controld/dp1/inline_exemption.go`).

The `signatures` block in the examples below is a placeholder that does not
verify.

Inline DP1 example:

```json
{
  "messageID": "msg-display-2",
  "message": {
    "command": "displayPlaylist",
    "request": {
      "dp1_call": {
        "dpVersion": "1.1.0",
        "title": "Works",
        "items": [
          {
            "id": "7f0c2b52-3f6a-4a37-9a55-0d8d4a5b1c10",
            "title": "Work 1",
            "source": "https://cdn.example/work-1.mp4",
            "duration": 300
          }
        ],
        "signatures": [
          {
            "alg": "ed25519",
            "kid": "did:key:z6MkhaXgBZDvotDkL5257faiztiGiC2QtKLGpbnnEGta2doK",
            "ts": "2025-01-01T00:00:00Z",
            "payload_hash": "sha256:0000000000000000000000000000000000000000000000000000000000000000",
            "role": "feed",
            "sig": "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
          }
        ]
      }
    }
  }
}
```

Dynamic DP1 example:

```json
{
  "messageID": "msg-display-3",
  "message": {
    "command": "displayPlaylist",
    "request": {
      "dp1_call": {
        "dpVersion": "1.1.0",
        "title": "Dynamic works",
        "items": [],
        "signatures": [
          {
            "alg": "ed25519",
            "kid": "did:key:z6MkhaXgBZDvotDkL5257faiztiGiC2QtKLGpbnnEGta2doK",
            "ts": "2025-01-01T00:00:00Z",
            "payload_hash": "sha256:0000000000000000000000000000000000000000000000000000000000000000",
            "role": "feed",
            "sig": "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
          }
        ],
        "dynamicQuery": {
          "profile": "graphql-v1",
          "endpoint": "https://api.example/graphql",
          "query": "query { items { id title source } }",
          "responseMapping": {
            "itemsPath": "data.items",
            "itemSchema": "dp1/1.0"
          }
        }
      }
    }
  }
}
```

An address playlist (a wallet) is sent as a static DP-1 list (items, no
`dynamicQuery`) and takes the inline path above. The device-side Raster
wallet walk (`itemSchema: "raster/tokensOwned/1.0"`) was removed: Raster
needs a key the device does not carry, so ff-app reads the wallet through
ff-source-resolver-service and casts the list (feral-file/feral-file#3576;
see [`api-design.md`](api-design.md), "DP-1 `dynamicQuery` resolution").
A display request that still carries the walk is refused by name, below.

Current success response: Chromium/player response from
`window.handleCDPRequest(...)`, with the signature verdict merged in as
additive keys beside `ok` (the displayAt-deferred acceptance
`{"ok": true, "deferred": true}` carries them too):

```json
{
  "type": "RPC",
  "messageID": "msg-display-1",
  "message": {
    "message": {
      "ok": true,
      "signatureStatus": "valid",
      "signers": [
        {"alg": "ed25519", "kid": "did:key:z6Mk…", "role": "feed", "ok": true}
      ]
    }
  }
}
```

`signatureStatus` is `valid|invalid|unsigned`. `signers` lists every
`signatures[]` entry (at most 16) in document order with its own `ok`, plus
a `reason` on a failed entry (`payload_hash mismatch`, `signature invalid`,
`unsupported alg` — the algorithm itself is in `alg` — `malformed signature`); it is omitted when
unsigned or when the document exceeded the entry cap (`too many
signatures (N > 16)` is then the document-level reason). `legacySignature: true` appears only when a v1.0 `signature`
string was present. Kids are DIDs (public keys) and safe to relay; no field
ever carries a URL. All three keys are absent when verification is disabled
by config, when the request was served from the offline cached copy, or on
firmware that predates it — controllers must treat absence as "not
verified", never as unsigned. `ok` alone still decides success.

If offline caching is enabled and `playlistUrl` was previously used with
`downloadPlaylist` for this exact URL, a live DP1 fetch/processing
failure (e.g. no network) falls back to that downloaded copy instead of
failing the command — see `offline-artwork-capture.md` §6. This is a
"last known good" copy: it will not reflect anything republished at that
URL since it was downloaded.

If offline caching is enabled, this command also switches the kiosk's
live offline-replay `Fetch`-interception scope to the newly-requested
playlist's cached items *before* the CDP send below (so replay is ready
before the player starts requesting the new playlist's resources — see
`offline-artwork-capture.md` §6). If the CDP send then fails, or the
player rejects the command (`ok:false`), that scope switch is reverted:
the command re-queries whatever the player actually reports as currently
displayed and re-syncs replay scope to that, since the kiosk never
actually switched away from it. This revert is itself best-effort and
does not change the error/response shape below in any way.

**Compressed inline document (`dp1_call_gz`, feral-file/feral-file#3597).**
A sealed (`ff1Envelope`) request may carry `dp1_call_gz` — standard base64 of
the gzip of the exact document JSON — in place of `dp1_call`, on firmware
whose status `control.features` (or, for a display grant, `getDeviceStatus`
`features`) lists `dp1_call_gz`. controld inflates it once, right after the
tier check and before any reader (`commandrouter/inline_gz.go`), into the
same `dp1_call` the caller could have sent: the schema gate, the signature
verdict and the arguments forwarded to the player are identical, and the
player never sees `dp1_call_gz`. The inflated document is capped at
2,359,296 bytes (`dp1.MaxInflatedInlineBytes`). Wire rules and the sender's
downgrade are in [`ff1-control-v1.md`](ff1-control-v1.md) §10. The same
applies to `downloadPlaylist` and `downloadPlaylistItem`.

Current error cases:

- Missing both `playlistUrl` and `dp1_call` (and no `dp1_call_gz`): command
  failure with `unknown payload type`.
- `dp1_call_gz` refused: on a plaintext request, together with `dp1_call`,
  or not a string that inflates (within the cap) to a JSON object. Command
  failure naming `invalid dp1_call_gz`; on `downloadPlaylist` /
  `downloadPlaylistItem` an `invalid_request` body instead.
- `playlistUrl` is not a non-empty string.
- DP1 URL fetch or processing fails, and no cached fallback exists for
  that URL (never downloaded, offline caching disabled, or since
  cleared).
- `dp1_call` is not an object.
- Inline DP1 cannot be marshaled/unmarshaled.
- Dynamic query resolution fails. For a `dynamicQuery` whose
  `responseMapping.itemSchema` names a vendor shape this firmware has no
  mapper for, the error names the schema (`dynamicQuery: unsupported
  itemSchema "<schema>"`) and no request is made. This includes the
  retired Raster wallet walk, `raster/tokensOwned/1.0`. A playlist carrying
  the legacy `dynamicQueries` array (Feral File indexer queries) is refused
  with `dynamicQueries: indexer dynamic queries are no longer supported` and
  no request is made: the indexer has been shut down. A `dp1/*` response in
  which no item is a valid DP-1 item fails as `playlistInvalid`; when only
  some are invalid they are discarded and the command succeeds with the rest.
- CDP send to Chromium fails.
- Player response is not `{"message":{"ok":true}}`; this records playback
  failure metrics but the raw player response is still returned if CDP
  succeeded.
- Every resolved item source definitively unreachable (source preflight,
  #304), unless the playlist is `displayAt`-scheduled or has a cached
  offline capture: standardized `sourceUnreachable` rejection — see the
  standardized error envelopes near the top of this document for the RPC body (`ok:false`, capped index+status detail)
  and the LAN hub's 422 mapping. Anything short of a definitive dead
  verdict for every item (network errors, timeouts, 401/403/406/407/408/
  416/429, 5xx) fails open and the request proceeds. The preflight stops after
  its first reachable or inline source; unfinished probes are canceled and
  remain inconclusive. It is an all-dead admission check, not a full playlist
  health audit. Completed verdicts still govern a policy change that removes
  the reachable item; unprobed sources cannot be treated as dead.

Current relayer error response: the `sourceUnreachable` rejection above is
standardized (`ok:false` RPC body, HTTP `422` on the LAN hub); all other processing failures remain
non-standardized and are logged as command failures.

### displayDefaultPlaylist

Purpose: tell the player to resume or display its default playlist. This is
forwarded to Chromium through CDP as a legacy player-owned fallback. It does
not clear controld's cached `displayAt` playlist because a successful player
response does not prove that default playback replaced the current playlist.

Example:

```json
{
  "messageID": "msg-default-playlist-1",
  "message": {
    "command": "displayDefaultPlaylist",
    "request": {}
  }
}
```

Current success response: Chromium/player response.

Current error cases:

- Command JSON marshal failure.
- CDP send failure.

Current relayer error response: none standardized; command failure is logged.

### refreshArtwork

Purpose: clear Chromium browser cache, then forward an artwork refresh command
to the player.

Example:

```json
{
  "messageID": "msg-refresh-1",
  "message": {
    "command": "refreshArtwork",
    "request": {}
  }
}
```

Current success response: Chromium/player response — or, when the player page
is unresponsive, a synthesized `{"message": {"ok": true, "recovered": "navigate"}}`
(see below).

Current error cases:

- Cache clear failure is logged as a warning and does not stop the command.
- CDP page-evaluate failure does NOT fail the command: controld falls back to
  the `playersession.Session` recovery primitive
  (`NavigateHomeInline({PurgeCache: true})`) — navigate-to-entry, not
  reload-in-place: the static export is flat files only, so a client-route
  reload 404s. A refresh is most needed exactly when the page is broken (e.g.
  Chromium serving stale cached chunks after a player bundle swap), so cache
  clear + navigate is the complete recovery, and it runs through the same
  sleep/error-page/overlay gates every recovery navigation does. The
  synthesized success response carries `recovered: "navigate"` so controllers
  can distinguish it from a normal player reply.
- Only when the navigate escalation also fails (dead CDP connection, or no
  session wired) does the command fail, surfacing the original evaluate
  error.

Current relayer error response: none standardized; command failure is logged.

### clearDisplayCache

Send a signed `ff1Envelope` as an enrolled Owner with command
`clearDisplayCache` and an empty request object. An applied response contains
`message.ok: true` and `message.outcome: "applied"`.

The display uses a fresh HTTP and media cache for subsequent artwork loads.
An already-running renderer can keep data it has loaded. The display reclaims
retired data after renderers release it. Saved offline artwork stays available.

### sendKeyboardEvent

Purpose: dispatch a keyboard event to Chromium.

Example:

```json
{
  "messageID": "msg-keyboard-1",
  "message": {
    "command": "sendKeyboardEvent",
    "request": {
      "code": 13
    }
  }
}
```

Current success response: `{"ok": true}`.

Current error cases:

- Invalid `request.code` shape.
- Unsupported key code. Supported values are printable ASCII `32` through
  `126`, plus `Tab` `9`, `Enter` `13`, `Escape` `27`, and `Backspace` `8`.
- CDP key-down failure causes command failure.
- CDP key-up failure is logged but does not fail the command.

Current relayer error response: none standardized; command failure is logged.

### dragGesture

Purpose: move the on-screen cursor using relative offsets, then dispatch the
final mouse move to Chromium.

Example:

```json
{
  "messageID": "msg-drag-1",
  "message": {
    "command": "dragGesture",
    "request": {
      "messageID": "cursor-ui-correlation-id",
      "cursorOffsets": [
        { "dx": 10, "dy": -5 },
        { "dx": 15, "dy": 2 }
      ]
    }
  }
}
```

Current success response: `{"ok": true}`.

Current error cases:

- Invalid `cursorOffsets` shape.
- Failure to marshal cursor positions for the player UI.
- CDP failure while updating cursor UI.
- CDP failure while dispatching final mouse move.

Current relayer error response: none standardized; command failure is logged.

### tapGesture

Purpose: dispatch a mouse click at the current tracked cursor position.

Example:

```json
{
  "messageID": "msg-tap-1",
  "message": {
    "command": "tapGesture",
    "request": {}
  }
}
```

Current success response: `{"ok": true}`.

Current error cases:

- CDP mouse press failure.
- CDP mouse release failure.

Current relayer error response: none standardized; command failure is logged.

### rotate

Purpose: rotate the display orientation.

Example:

```json
{
  "messageID": "msg-rotate-1",
  "message": {
    "command": "rotate",
    "request": {
      "clockwise": true
    }
  }
}
```

Current success response:

```json
{
  "type": "RPC",
  "messageID": "msg-rotate-1",
  "message": {
    "orientation": "portrait"
  }
}
```

Possible `orientation` values are `landscape`, `portrait`,
`landscapeReverse`, and `portraitReverse`.

Current error cases:

- Invalid `request.clockwise` shape.
- `wlr-randr` query fails.
- Active output cannot be found.
- Rotation command fails.
- Saving orientation can fail; this is logged as a warning and does not fail the
  command.

Current relayer error response: none standardized; command failure is logged.

### setVolume

Purpose: set device audio volume from a controller-visible percentage.

Example:

```json
{
  "messageID": "msg-volume-1",
  "message": {
    "command": "setVolume",
    "request": {
      "percent": 80
    }
  }
}
```

Current success response: `{"ok": true}`.

Current error cases:

- Invalid `request.percent` shape.
- `percent` outside `0..100`.
- `pamixer --set-volume` fails.
- Persisting saved volume can fail; this is logged as a warning and does not
  fail the command.

Current relayer error response: none standardized; command failure is logged.

### toggleMute

Purpose: toggle device audio mute state.

Example:

```json
{
  "messageID": "msg-mute-1",
  "message": {
    "command": "toggleMute",
    "request": {}
  }
}
```

Current success response: `{"ok": true}`.

Current error cases:

- `pamixer --toggle-mute` fails.

Current relayer error response: none standardized; command failure is logged.

### analyticsToggle

Purpose: enable or disable analytics collection by updating the local sentinel
file.

Example:

```json
{
  "messageID": "msg-analytics-1",
  "message": {
    "command": "analyticsToggle",
    "request": {
      "enabled": false
    }
  }
}
```

Current success response: `{"ok": true}`.

Current error cases:

- Invalid `request.enabled` shape.
- State directory creation fails.
- Sentinel file write/remove fails.

Current relayer error response: none standardized; command failure is logged.

### setDeviceName

Purpose: set the owner-visible display label for this Art Computer. The label
is not an identity — the hostname remains the device serial and the advertised
mDNS TXT `id`.

Example:

```json
{
  "messageID": "msg-device-name-1",
  "message": {
    "command": "setDeviceName",
    "request": {
      "name": "Living Room"
    }
  }
}
```

Current success response: `{"ok": true, "deviceName": "Living Room"}`. The
returned value is the **stored** form after normalization (control characters
to a space, formatting characters removed, whitespace collapsed, truncated to
32 runes), which may differ from what was sent. Controllers should adopt the
returned value rather than echoing their own input.

Clearing: send `{"name": ""}`. The record is removed from the display path.
**mDNS** falls back to the serial, so the unit still announces something a
person can read. **Status does not**: `device_status.message.deviceName` is
always present on firmware carrying this command and becomes the empty string,
because its presence is the capability gate a controller uses to decide whether
to offer renaming, and a serial there would be indistinguishable from a name
somebody chose. A controller reading status for a cleared unit gets `""`, not
the serial. This matches `docs/api-design.md`.

Current error cases:

- `request` absent or `null`, `name` absent, or `name` explicitly `null` —
  rejected as invalid arguments. This is deliberate: an incomplete request must
  not silently erase an owner-set label, and `""` remains the way to clear.
- A factory reset has staged. The rename is rejected rather than racing the
  reset's clear.
- State directory creation, temp write, or rename fails.

`setDeviceName` is classified as a disruptive command in the storm gate
(~1 per 5 s, deduped): every accepted change is a persisted write plus a
full mDNS re-registration, so a flood of renames answers with the
standardized command-storm rejection above rather than churning the LAN.

Current relayer error response: none standardized; command failure is logged.

### betaFeaturesToggle

Purpose: enable or disable beta features by updating the local sentinel file.

Example:

```json
{
  "messageID": "msg-beta-1",
  "message": {
    "command": "betaFeaturesToggle",
    "request": {
      "enabled": true
    }
  }
}
```

Current success response: `{"ok": true}`.

Current error cases:

- Invalid `request.enabled` shape.
- State directory creation fails.
- Sentinel file write/remove fails.

Current relayer error response: none standardized; command failure is logged.

### sshAccess

Purpose: enable or disable temporary SSH access.

Enable example:

```json
{
  "messageID": "msg-ssh-1",
  "message": {
    "command": "sshAccess",
    "request": {
      "enabled": true,
      "publicKey": "ssh-ed25519 AAAAC3Nza... alice@example",
      "ttlSeconds": 3600
    }
  }
}
```

Disable example:

```json
{
  "messageID": "msg-ssh-2",
  "message": {
    "command": "sshAccess",
    "request": {
      "enabled": false
    }
  }
}
```

Current success response:

```json
{
  "type": "RPC",
  "messageID": "msg-ssh-1",
  "message": {
    "enabled": true,
    "ttlSeconds": 3600,
    "expiresAt": "2026-06-16T04:00:00Z"
  }
}
```

Disable response:

```json
{
  "type": "RPC",
  "messageID": "msg-ssh-2",
  "message": {
    "enabled": false
  }
}
```

Current error cases:

- Invalid request shape.
- `publicKey` missing when enabling SSH.
- Authorized key write fails.
- `systemctl start sshd.service` fails; `feral-controld` attempts rollback.
- Scheduling the disable timer fails; `feral-controld` attempts rollback.
- Disabling can fail while clearing timer, stopping SSH, or removing
  authorized keys.

Current relayer error response: none standardized; command failure is logged.

LAN hub (`POST :1111/api/cast`): `sshAccess` is owner tier. With the control
protocol on, plaintext `sshAccess` is refused with
`403 {"error":{"code":"enrollment_required"}}` in `legacy` and `enrolled`
(before an owner exists too; `locked` refuses it as `locked`); an owner sends
it sealed (`ff1-control-v1.md` §7.2).

### updateToLatestVersion

Purpose: ask the device to update to the latest available version. Handled
in-process by `feral-controld`'s OTA gate (`otagate.RequestUpdate`, mode
`Available`) and **fire-and-forget** (see [`api-design.md`](api-design.md)): the
command schedules the request and ACKs immediately; a detached worker then runs
the version check, decides whether an update is warranted, and only then drives
the local updater, narrating progress on screen. Single-flighted — a duplicate
command while a request is already being handled is ACKed and dropped.

The ACK is unconditional and carries no outcome. **It means only "the request
was accepted for evaluation"** — not that an update started, and not that one
succeeded. Every one of these ends in the same `{"ok": true}`:

- the request was deduplicated into one already in flight, and nothing else
  happened;
- the version check failed, so no decision was reached (`VersionCheckFailed`);
- the running build already satisfies the gate, so no update was warranted
  (`NoUpdateNeeded`);
- the build is below the minimum upgradeable version and must be reflashed, so
  no update was attempted (`TooOldToUpgrade`);
- an update ran (`UpdateStarted`) and then failed;
- an update ran and succeeded — in which case the device reboots, so no
  completion reply could reach the caller anyway.

Controllers must therefore never read this response as confirmation that
anything happened. Track the outcome through the on-screen narration and the
device's reported `installedVersion` once it is back, never by waiting on this
response.

This is why the command was made fire-and-forget: it was previously synchronous,
and the reboot tore the process down mid-request, so the caller got a dropped
connection instead of any response at all.

Example:

```json
{
  "messageID": "msg-update-1",
  "message": {
    "command": "updateToLatestVersion",
    "request": {}
  }
}
```

Current success response: `{"ok": true}`.

Current error cases: none are returned to the caller. There is no pre-schedule
validation to fail (the command takes no arguments), so the command always
answers `{"ok": true}`.

Everything after the ACK — the gate's decision as much as its failures: a
deduplicated request, a failed version check, a no-update-needed or
too-old-to-upgrade verdict, a failed or permanently latched update ladder — is
logged on-device by the detached worker and is **not** surfaced to the caller.
Note that a failed version check (the common outcome
when the distributor is unreachable, which is exactly the case on the offline
LAN-hub path) neither latches nor fires `OnPermanentFailure`, so it produces no
screen narration either: the device log is the only record.

Current relayer error response: none standardized; command failure is logged.

### factoryReset

Purpose: execute factory reset. Handled in-process by `feral-controld`: it clears the persisted claim (relayer topic and `ConnectedDevice`), narrates `factory_reset`, and starts `set-factory-boot.service` (which stages a one-shot boot into the pristine factory snapshot and reboots, abandoning the running subvolume). The live relayer session stays open, so this command's ack is deliverable — see [`architecture.md`](architecture.md) for why closing it was removed.

Example:

```json
{
  "messageID": "msg-reset-1",
  "message": {
    "command": "factoryReset",
    "request": {}
  }
}
```

Current success response: `{"ok": true}`.

Current error cases:

- Starting `set-factory-boot.service` fails.

**While a reset is staged, the command surface closes.** Every command except read-only reporting (`getDeviceStatus`, `deviceMetrics`, `ddcPanelStatus`) is rejected with `factory reset in progress: <command> is not accepted`, including a repeat `factoryReset`. The reset clears the claim so a rolled-back candidate boot comes up unclaimed, and any write behind it — a new claim, an SSH key, a toggle sentinel, a competing update one-shot — would survive that rollback and undo the reset. The closure normally ends when the device reboots; it is also lifted if the reset unit fails to start, or by a watchdog if no reboot follows (a clean `systemctl start` does not prove the reset was staged — the unit is `Type=simple`).

Current relayer error response: none standardized; command failure is logged.

### uploadLogs

Purpose: upload device logs. Handled in-process by `feral-controld` and
**fire-and-forget** (see [`api-design.md`](api-design.md)): the command
validates the request, schedules the upload, and ACKs immediately; a detached
worker then zips the device logs and submits them (JSON pre-sign request to the
FF1 log-submissions endpoint returning a pre-signed S3 URL, then a PUT of the
zip), bounded by a 10-minute budget and single-flighted — a duplicate command
while an upload is running is ACKed and ignored. The optional support bundle id
is included in the submission request.

Example:

```json
{
  "messageID": "msg-logs-1",
  "message": {
    "command": "uploadLogs",
    "request": {
      "userId": "user_123",
      "apiKey": "redacted-api-key",
      "title": "Living room issue",
      "supportBundleID": "sb_123"
    }
  }
}
```

Current success response: `{"ok": true}`.

Current error cases (returned to the caller — only pre-schedule validation can
fail the command):

- Invalid request shape.
- Missing `userId`, `apiKey`, or `title`.

Failures after the ACK (zipping, obtaining the presigned URL, or uploading the
zip) are logged on-device by the detached worker and are **not** surfaced to
the caller.

Current relayer error response: none standardized; command failure is logged.

Security note: `apiKey` is currently part of the inbound payload. Logs should
continue to truncate command payloads and should avoid exposing full secrets.

The uploaded bundle includes the netlog flight-recorder ring
(`~/.logs/netlog/*.jsonl`, docs/wan-outage-observability.md) — the uploader
walks the log directory recursively, so no dedicated flag exists or is needed.
The device can also trigger this same upload path itself after an outage heals
(stage 2a), but only when an operator has provisioned the support-logs API key
in the on-device config (`netlog.selfUploadApiKey`); the device ships with no
credential for this API. Self-uploads are bounded to at most one per 6 h — a
flapping site must not push a bundle per recovery — while
controller-initiated `uploadLogs` commands are never subject to that bound.

### runNetworkDiagnostics

Purpose: run the netlog diagnosis ladder once, on demand, and return the
classification with per-rung evidence (docs/wan-outage-observability.md stage
2c). This is the remote "why does the device think it is offline" probe:
link/carrier → lease + gateway → DNS (configured vs public) → TCP 443 (backend
+ neutral) → captive-portal 204 check.

Example:

```json
{
  "messageID": "msg-netdiag-1",
  "message": {
    "command": "runNetworkDiagnostics",
    "request": {}
  }
}
```

Current success response example (abbreviated):

```json
{
  "type": "RPC",
  "messageID": "msg-netdiag-1",
  "message": {
    "trigger": "on-demand",
    "class": "dns-broken",
    "link": { "status": "ok", "detail": "wifi", "ms": 210 },
    "lease": { "status": "ok", "detail": "gw=192.168.1.1 dns=192.168.1.1", "ms": 180 },
    "gateway": { "status": "ok", "detail": "icmp", "ms": 12 },
    "dns_configured": { "status": "fail", "detail": "lookup timeout", "ms": 3000 },
    "dns_public": { "status": "ok", "ms": 40 },
    "tcp_backend": { "status": "fail", "detail": "dial timeout", "ms": 3000 },
    "tcp_neutral": { "status": "ok", "ms": 35 },
    "portal": { "status": "ok", "detail": "204", "ms": 90 },
    "portal_verdict": "clear",
    "nm_snapshot": "GENERAL.DEVICE:wlan0\n...",
    "ms": 6600
  }
}
```

Reply semantics: **synchronous**, unlike the fire-and-forget `uploadLogs` —
the caller asked a question and the answer takes probe time. A full ladder
pass worst-cases at ~16 s (the lower rungs run concurrently, and every rung
timing out is itself the evidence); the executor bounds the run at 25 s so
the reply stays inside the hub's 30 s write deadline. Callers should use a
≥30 s timeout. A request arriving while a pass is already in flight joins it
and shares its result, so the reply's `trigger` may read `failure-edge`
rather than `on-demand` — the classification and rung evidence are the same
either way.

Probe discipline: on-demand runs bypass the recorder's automatic rate limit
(the automatic ladder runs only on failure edges, min 60 s apart) but share
its one-run-at-a-time serialization. Each run is also recorded to the netlog
ring, and a confident classification upgrades an open outage episode's class.
The storm gate additionally caps the command at the disruptive tier (~1 per
5 s, burst 2) and DEDUPES identical in-flight requests into one shared run —
this command is reachable from the unauthenticated LAN hub, and stacked
callers must share one answer rather than stacking probe load on an
already-sick network.

Current error cases:

- The netlog recorder is disabled or unavailable → command fails with
  "network diagnostics unavailable".

Current relayer error response: none standardized; command failure is logged.

### shutdown

Purpose: shut down the device.

Example:

```json
{
  "messageID": "msg-shutdown-1",
  "message": {
    "command": "shutdown",
    "request": {}
  }
}
```

Current success response: `{"ok": true}` if the command returns before shutdown
takes effect.

Current error cases:

- `sudo shutdown -h now` fails.

Current relayer error response: none standardized; command failure is logged.

### reboot

Purpose: reboot the device.

Example:

```json
{
  "messageID": "msg-reboot-1",
  "message": {
    "command": "reboot",
    "request": {}
  }
}
```

Current success response: `{"ok": true}` if the command returns before reboot
takes effect.

Current error cases:

- `sudo reboot -h now` fails.

Current relayer error response: none standardized; command failure is logged.

### ddcPanelControl

Purpose: control attached panel settings through DDC/CI.

Examples:

```json
{
  "messageID": "msg-ddc-1",
  "message": {
    "command": "ddcPanelControl",
    "request": {
      "action": "brightness",
      "value": 65
    }
  }
}
```

Supported actions:

- `brightness`: integer `0..100`
- `contrast`: integer `0..100`
- `volume`: integer `0..100` (VCP 0x62; `0` silences the panel's own
  speaker)
- `power`: string `standby`, `off`, or `on`

There is no `mute` action, and `ddcPanelStatus` has no `mute` field. Both
used MCCS VCP 0x8D, which the Toko driver board uses for a different function,
so a mute request changed something else and the status read that other
function back as on/off. A `mute` request now fails as an unknown action. The
Art Computer's own mute is system audio (`toggleMute`).

Current success response: `{"ok": true}`.

Current error cases:

- Invalid request shape.
- Unknown `action`.
- Missing `value`.
- Value type/range mismatch for the action.
- `ddcutil` control failure. Some display-not-found failures trigger a detect
  and retry path before failing.

Current relayer error response: none standardized; command failure is logged.

### ddcPanelStatus

Purpose: read attached panel settings through DDC/CI.

Example:

```json
{
  "messageID": "msg-ddc-status-1",
  "message": {
    "command": "ddcPanelStatus",
    "request": {}
  }
}
```

Current success response:

```json
{
  "type": "RPC",
  "messageID": "msg-ddc-status-1",
  "message": {
    "brightness": 65,
    "contrast": 70,
    "volume": 40,
    "power": "on",
    "monitor": "DEL 4098",
    "errors": {
      "contrast": "VCP read failed"
    }
  }
}
```

Current error cases:

- Total DDC status collection failure.
- Partial read failures can be returned in the `errors` map while other fields
  are still present.
- Some display-not-found or empty-output failures trigger a detect and retry
  path.

Current relayer error response: none standardized; command failure is logged.

### Unknown or Empty Commands

Empty command:

```json
{
  "messageID": "msg-empty-1",
  "message": {
    "request": {}
  }
}
```

Current behavior: logged warning, no command result, no relayer RPC response.

Unknown command:

```json
{
  "messageID": "msg-unknown-1",
  "message": {
    "command": "someUnknownCommand",
    "request": {}
  }
}
```

Current behavior: forwarded to Chromium/CDP unless the command is added to the
device-control map. If Chromium rejects or CDP fails, command failure is logged
without a standardized relayer error response.

## Mint-Pairing Inbound Messages

The mint-pairing flow adds an approval decision message from
`ff-controller` to `feral-controld`. The surrounding flow is:

1. Browser requester sends encrypted `mint_request` to `feral-controld` through
   the Mint Pairing Broker.
2. `feral-controld` decrypts the request and sends an approval request to
   controller clients through `ff-relayer`.
3. A controller client sends `mintPairingApprovalDecision` inbound to
   `feral-controld`.
4. `feral-controld` accepts exactly one valid decision.
5. On approval, `feral-controld` creates a browser session through
   `ff-relayer` and sends the raw token only inside encrypted
   `mint_succeeded` to the browser. An approval with `keepPaired` asks for an
   owner-kept session instead: `feral-controld` sends `persistent: true` to
   `ff-relayer` and sends no `expiresInSeconds` — but only for a requester that
   declared `supportsPersistentSessions` in its mint request. A requester that
   did not (every client released before owner-kept sessions existed) requires
   a real `expiresAt` and cannot parse a session without one, so a `keepPaired`
   approval for it is minted as a timed session at the policy maximum (86400
   seconds) instead, logged with the requesting origin. The approval is not
   rejected — the owner still approved the site; it simply lapses and has to be
   approved again. **The delivered session's shape follows the relayer's
   answer, not the request.** When the relayer
   mints the owner-kept session, the delivered session carries
   `persistent: true` with a null `expiresAt` and ends only when the owner
   removes the site from the app's paired-sites screen. When the relayer
   answers with an ordinary timed session — an older relayer, or one that does
   not honor `persistent` — `feral-controld` delivers exactly that: no
   `persistent`, a real `expiresAt`, and a session that expires on its own. It
   is never re-labelled as kept, because a session the relayer will expire must
   not be presented as one that never will. Anything read from the delivered
   session — the app's paired-sites row, its copy, the browser client's local
   expiry — must follow the delivered shape rather than what was requested.
6. On rejection or terminal failure, `feral-controld` sends encrypted
   `mint_rejected` to the browser. If the session was already created when the
   failure landed, `feral-controld` revokes it through
   `DELETE /api/ephemeral-sessions/{sessionID}?topicID=...` — best effort,
   logged on failure — but only when the browser provably never received it:
   the device topic changed before the send, or the broker refused the message
   outright (a client-error status). A failed send that leaves delivery in
   doubt — a timeout, a transport error, a broker 5xx — is **not** revoked: the
   browser may already hold that session, so `feral-controld` logs it with the
   session id and leaves it alone. A timed session then expires on its own; an
   owner-kept one appears in the app's paired-sites list, where the owner can
   remove it. `feral-controld` also revokes a session it refuses as
   contradictory (see the session-shape rules above), so a reply it will not
   deliver never holds one of the topic's persistent-session slots — including
   a reply that grants MORE than was asked: a `persistent` session for an
   approval that did not send `keepPaired` is refused, never delivered.
   One more revoke happens after a successful delivery: `feral-controld`
   re-reads the relayer topic once the encrypted `mint_succeeded` has gone out,
   and if the topic moved while it was being sent — reassigned, cleared, or
   factory reset — it revokes the session, because the topic it was minted for
   no longer exists. The browser's terminal message is not taken back and the
   outcome still reports `completed`; the session simply no longer exists on
   the relayer, and the site pairs again when the owner approves it under the
   current topic.

`ff-controller` must not receive raw browser session tokens or DP1 playlist
content.

Factory reset ends every browser session too, in this order:

1. **Invalidate the claim.** `feral-controld` clears the persisted relayer
   topic in one locked step that hands back the topic id. From that instant the
   device's topic generation has moved, so any mint already in flight fails its
   own guard check — before creation, or after delivery — and revokes the
   session it made.
2. **Close the pairing session in progress.** The pairing worker sits in a
   broker poll on a socket the device still holds, so until it is gone a
   browser request can still arrive for the claim being wiped. The reset closes
   it and waits, boundedly, for the worker to exit; a pairing that is still
   *starting* — its broker call in flight, nothing published yet — is canceled
   and awaited the same way, and the close repeats until neither exists, since
   a start it is waiting on can publish a session while it waits. Every one of
   those surfaces also guards itself against the claim moving: a start whose
   claim went while the broker answered closes its channel and returns
   `topic_changed` rather than painting a code, the same check runs again once
   the code is on screen (taking it back down instead of publishing a session
   for a claim that went while it painted), and a request read after the claim
   moved is dropped with a log — never displayed on the panel, never sent to a
   controller.
3. **Let creations already at `ff-relayer` settle.** A session-creation POST
   sent a moment earlier can commit AFTER the sweep below has listed the topic,
   and that listing would never see it. So the reset waits for those creations
   to return — each one then runs its own guard, sees the invalidated claim,
   and revokes the session it made. A decision counts as in flight from the
   moment it is admitted — before it re-reads the claim, not after — so a reset
   can never slip between that read and the POST. The wait is bounded: a create
   that never returns must not hold a wipe, and giving up is logged at error
   level with the number still outstanding, since those are exactly the
   sessions the sweep can miss. This wait and the sweep below share ONE 20 s
   budget with the close above (5 s closing, up to 12 s waiting, the remainder
   for the sweep, never less than 3 s), because the reset is answered
   synchronously: over LAN the reply cannot
   start until the cleanup returns, against the hub's 30 s write timeout. A creation whose response is lost entirely is the relay
   idempotency case — the device never learns the session id — tracked as
   ff-relayer #20.
4. **Sweep the topic.** It lists that topic's sessions
   (`GET /api/ephemeral-sessions?topicID=...`) and revokes each one. Sessions
   live on `ff-relayer`, keyed by topic, and an owner-kept one has no expiry to
   reclaim it, so this is the last moment anything can end them: afterwards the
   device cannot name the topic they belong to, and the re-claimed device's
   paired-sites screen reads a new one.
5. **Clear the rest of the claim.**

The order is deliberate. Sweeping first would leave a hole: an approval
accepted a moment before the reset could mint its session after the sweep had
already listed the topic, and that session would survive the wipe. The sweep is
bounded and best effort — a reset completes even if `ff-relayer` is unreachable,
and what could not be revoked is logged at error level, because a session that
survives is a live session against a device its previous owner no longer
holds. The cleanup does NOT depend on mint pairing being enabled: a device can mint an
owner-kept session, be restarted with the feature turned off, and only then be
reset — the credential outlives the flag. Having no topic is the only thing
that keeps the reset off the network, because then there is nothing to name.

Implementation note: `feral-controld` embeds the temporary Go minter client from
`ff-art-computer-handoff` for Mint Pairing Broker channels, encrypted browser
requests, and encrypted browser results. Relayer approval dispatch and
`POST /api/ephemeral-sessions?topicID=...` session creation are owned by
`feral-controld`; the minter library does not know relayer API keys, approval
transport, or token minting policy. Runtime support is opt-in through
`mintPairing.enabled` in `feral-controld` config and starts only after a
controller sends `startMintPairingSession` or `joinMintPairingChannel`.

### getMintPairingSession

Read-only owner command, handled in `feral-controld` before CDP. Send an empty
request. Unlike `startMintPairingSession`, this never starts, renews, cancels,
or re-displays a pairing; it performs no broker or player I/O and works while
Chromium is unavailable. Poll this command to inspect pairing state.

```json
{
  "command": "getMintPairingSession",
  "request": {}
}
```

The RPC message is `{ "ok": true, "status": "none", "active": false,
"pendingApproval": null }` when idle (also for an expired device-created
session awaiting worker cleanup). `status: "starting"`, `active: false` means
a start/join is still in flight. An active session returns:

```json
{
  "ok": true,
  "status": "active",
  "active": true,
  "phase": "pairing_code",
  "channelID": "ch_example",
  "expiresAt": "2026-11-16T04:00:00Z",
  "codeAgeSeconds": 12,
  "pendingApproval": null
}
```

`phase` is `pairing_code`, `joined` (site-initiated, with no screen overlay),
or `pending_approval`. `codeAgeSeconds` is a nonnegative whole-second age of
the current device-created code, omitted outside `pairing_code`. The code
itself and broker/browser credentials are never returned. An undecided,
unexpired approval for this channel appears as
`pendingApproval: { "approvalRequestID": "mpa_example", "expiresAt": "..." }`;
accepted, ended, expired, or absent approvals return null. The phase can remain
`pending_approval` while an accepted decision is being delivered.

A joined channel remains active until its worker removes it: an in-flight
broker poll can extend its reported expiry. This snapshot neither contacts
the broker to verify liveness nor mutates worker state. Disabled mint pairing
returns the existing `disabled` command error. Secure control requires owner
authority, like the other mint-pairing commands; pure reporting is also
available during the staged factory-reset window.

### startMintPairingSession

Purpose: create one Mint Pairing Broker channel, display the broker pairing
code on the Art Computer QR screen, and wait for the browser requester to
connect through the broker.

Example:

```json
{
  "messageID": "msg-start-mint-pairing-1",
  "message": {
    "command": "startMintPairingSession",
    "request": {}
  }
}
```

Success response:

```json
{
  "type": "RPC",
  "messageID": "msg-start-mint-pairing-1",
  "message": {
    "ok": true,
    "status": "started",
    "channelID": "ch_pQ9Yab...",
    "pairingCode": "PAIR-123",
    "expiresAt": "2026-06-16T03:05:00Z"
  }
}
```

If a non-expired pairing session is already active and still waiting for a
browser request, `status` is `already_started` and `feral-controld` re-displays
the same pairing code. If a browser request is already pending controller
approval, `status` is `pending_approval`; `feral-controld` re-displays the
request-received overlay instead of showing the QR/code again.

The code's deadline is the broker's channel expiry, and it follows the broker:
a browser that joins the channel and sends its request renews the broker's
idle deadline, so the approval runs to the renewed deadline (bounded by the
approval timeout) rather than to what was left of the code's own. An unused
code is refreshed when it expires: a new channel and code replace it on screen
and the old channel is closed. Before closing, `feral-controld` polls the
broker once more, so a browser that joined in the last poll interval keeps its
channel instead of finding it gone (issue #333).

Error response:

```json
{
  "type": "RPC",
  "messageID": "msg-start-mint-pairing-1",
  "message": {
    "ok": false,
    "error": {
      "code": "topic_not_ready",
      "message": "relayer topic is not ready",
      "retryable": true
    }
  }
}
```

Error cases:

- `disabled`: `mintPairing.enabled` is false.
- `invalid_config`: broker base URL is missing, or mint pairing is enabled
  without a valid player contract manifest.
- `topic_not_ready`: device has no current relayer topic ID and cannot
  issue display grants (§5.7 of `ff1-control-v1.md`). A device that issues
  display grants pairs without a topic; its approval request and decision
  then carry `topicID: ""`, and a Play 0.4 session request (no display
  keys) on it is refused on the channel before the owner is asked.
- `broker_unavailable`: broker channel creation failed before a pairing code
  was available. When the broker (or the proxy in front of it) answered, the
  error also carries `brokerStatus` (the HTTP status) and, when its body named
  one, `brokerCode` (for example `rate_limited`), and `message` names the
  status; `retryable` is false for a refusal other than 408/429. With no
  answer (unreachable, timed out) neither field is present and `retryable` is
  true.
- `broker_response_invalid`: broker did not return a pairing code.
- `display_unavailable`: Chromium/CDP did not accept the player overlay
  display command.

On success, `feral-controld` sends CDP command `mintPairingDisplay` to the
bundled player with `state: "pairing_code"` and `pairingCode`. The player
renders a QR overlay above active artwork playback and shows the same code in
large text for long-distance readability. When a browser sends a mint request,
`feral-controld` updates the overlay to `state: "request_received"` with the
browser name. After an approve decision, it updates the overlay to
`state: "creating_token"` before creating and returning the ephemeral token.
The deployed player must accept `mintPairingDisplay` requests with states
`pairing_code`, `request_received`, `creating_token`, and `hidden`, and must
return an application response equivalent to `{"ok": true}` through
`Runtime.evaluate` when it accepts the display update. When
`mintPairing.enabled` is true, `feral-controld` validates
`/opt/feral/feral-player/ffos-player-contract.json` before creating a broker
channel or sending the first display command. Deployments that enable mint
pairing should also set `FF_PLAYER_REQUIRE_MINT_PAIRING_CONTRACT=1` for
`feral-player.service`; in that mode the player service validates the same
manifest before reporting readiness. Legacy/default player boot does not require
the manifest so older static bundles can still start when mint pairing is
disabled.

When the mint-pairing attempt reaches a terminal state, `feral-controld`
hides the overlay with `state: "hidden"` so normal artwork playback remains on
the same player page. This hide is attempted after success, controller
rejection, approval expiry, controller/service cancellation, and terminal
failure. During process shutdown, terminal broker/relayer delivery and display
cleanup are bounded so mint-pairing cleanup fits within `feral-controld`'s
two-second forced-exit guard; if a terminal delivery exceeds that budget, it is
logged and treated as best-effort.

### joinMintPairingChannel

Purpose: join a Mint Pairing Broker channel that a site created
(site-initiated pairing). The site shows an app link, a QR code of it, or a
six-digit code; the app brings the Art Computer to the channel by sending this
command. The device joins on its own configured broker (`mintPairing.brokerBaseURL`),
becomes the channel's minter, and from there runs the same flow as
`startMintPairingSession`: the site's encrypted `mint_request` produces a
`mint_pairing_approval_request`, the controller answers with
`mintPairingApprovalDecision`, and the session is minted and delivered. Nothing
is shown on the panel for a joined channel: no `mintPairingDisplay` call is
made at any stage, including the terminal `hidden`.

A site on a library that announces its mint request at create (play#17) hands
the request to the device in the broker's join response. The device then sends
the `mint_pairing_approval_request` as soon as it joins, while the visitor is
still in the app, instead of waiting for the site's page to poll again (a phone
browser stops polling in the background). The site still sends the encrypted
`mint_request` under the same message id for older devices; a device that
answered the announcement never reads it, because a joined pairing answers one
request. Sites that announce nothing are answered from the encrypted request as
before.

Arguments, exactly one of:

```json
{ "channelId": "ch_...", "pairingToken": "pt_..." }
```

```json
{ "shortCode": "123456" }
```

No broker URL is accepted from the controller; any key other than these is
refused with `invalid_request`.

Example:

```json
{
  "messageID": "msg-join-mint-pairing-1",
  "message": {
    "command": "joinMintPairingChannel",
    "request": { "channelId": "ch_pQ9Yab...", "pairingToken": "pt_..." }
  }
}
```

Success response (flat on the LAN hub, wrapped in the RPC envelope over the
relayer, exactly as `startMintPairingSession`):

```json
{
  "type": "RPC",
  "messageID": "msg-join-mint-pairing-1",
  "message": {
    "ok": true,
    "status": "joined",
    "channelId": "ch_pQ9Yab...",
    "origin": "https://www.artblocks.io",
    "browserInfo": { "name": "Art Blocks", "label": "artblocks.io" }
  }
}
```

`origin` is the site origin the broker attested when the site created the
channel (from the site's HTTP `Origin` header), not a value the site chose.
The controller uses it for its "Connecting <site> to <device>" line.

A join replaces any pairing in progress: a device-initiated pairing (its code
on the panel, or a request pending approval) or an older joined channel is
cancelled the way `closeMintPairingSession` cancels it, including the
`cancelled` rejection to its browser and approval outcome to the controller.
This happens before the broker is called, so the replaced pairing is gone even
if the join then fails; a start or another join still inside its broker call
is canceled rather than waited for. The same join sent twice
(for example a LAN attempt whose reply was lost, retried over the relayer) is
answered from the pairing it already made, without spending the single-use
token again.

A replaced pairing the owner had already approved is fenced by pairing
identity, not only by claim: if its session has not been handed to the broker
yet, it is not delivered (a session already created is revoked) and both its
browser and the controller get the `cancelled` rejection and outcome. If the
delivery is already in flight it cannot be recalled, so the join waits for it
to finish before taking the active slot; if the join's own request ends first,
it answers `replace_in_progress` (retryable).

A joined pairing's lifetime is owned by its worker, which follows the broker's
extended expiry. Other commands never expire it from its join-time deadline,
so a retry or a `startMintPairingSession` that arrives while a poll is
extending the deadline finds the pairing live.

While a joined pairing waits for the site's request, `startMintPairingSession`
answers `site_pairing_active` (retryable) instead of painting a code; once the
request is pending approval it answers `pending_approval` without painting.
`closeMintPairingSession` closes a joined pairing like any other.

Error cases (`ok: false`):

- `disabled`: `mintPairing.enabled` is false.
- `invalid_request`: missing, extra, or malformed arguments.
- `invalid_config`: the broker base URL is not configured.
- `topic_not_ready`: device has no current relayer topic ID and cannot
  issue display grants (§5.7 of `ff1-control-v1.md`). A device that issues
  display grants pairs without a topic; its approval request and decision
  then carry `topicID: ""`, and a Play 0.4 session request (no display
  keys) on it is refused on the channel before the owner is asked.
- `topic_changed`: the claim changed while the device was joining.
- `replace_in_progress` (retryable): the pairing being replaced was still
  delivering its approved session when the join's request ended.
- `pairing_closed` (not retryable): a `closeMintPairingSession` (or a newer
  join) canceled this join while it was inside its broker call. If the broker
  accepted the join anyway, the device closes that channel instead of
  publishing it, so no approval is ever asked for it.

`closeMintPairingSession` also reaches a start or join still inside its broker
call: it cancels it, waits for it to unwind, and answers `closed`.
- `code_not_found` (broker 404, not retryable): no channel for this code or
  token.
- `code_expired` (broker 410, not retryable): the channel expired.
- `code_used` (broker 401, not retryable): the token or code was already used
  by another join.
- `rate_limited` (broker 429, retryable).
- `broker_error` (retryable): any other broker failure or a transport error.

Attestation check: if the site's `mint_request` names an origin other than the
attested one, or was encrypted with a browser key other than the one the broker
returned at join, the minter refuses it and the owner is not asked.
`feral-controld` sends the browser an encrypted `mint_rejected` with reason
`origin_mismatch` or `browser_key_mismatch` (not retryable), sends the
controller a `mint_pairing_approval_outcome` with `status: "cancelled"`, the
same `reason`, the joined `channelID`, and the refused request's
`requestMessageID` (its `approvalRequestID` is fresh, since no approval request
was ever sent; match it by `channelID` and `requestMessageID`), and then closes
the channel.

A joined pairing waits for the site's request until the broker's channel
expiry as reported at join, or for the device's idle TTL when the broker
reports none. The broker extends its idle deadline on every accepted message,
so once the request arrives the deadline moves to the later of the two, and
the approval wait (bounded by the approval timeout) runs to that. A
device-created channel follows the broker the same way (see
`startMintPairingSession`), and both ask the broker once more at the deadline
before ending the wait.

### Outbound Approval Request

This is included for context because it creates the pending inbound decision.

Direction: `feral-controld` -> `ff-relayer` -> `ff-controller`.

```json
{
  "type": "notification",
  "notification_type": "mint_pairing_approval_request",
  "messageID": "mpa_01JZ6Y9M7S0H9G9ER4T52Q70W8",
  "persist_record_count": 10,
  "message": {
    "v": 1,
    "topicID": "topic_ff1_abc123",
    "approvalRequestID": "mpa_01JZ6Y9M7S0H9G9ER4T52Q70W8",
    "channelID": "ch_pQ9Yab...",
    "requestMessageID": "msg_2WaF8D7xV9zJvdm8SK5LSA",
    "origin": "https://gallery.example",
    "browserInfo": {
      "name": "Chrome",
      "userAgent": "Mozilla/5.0 ...",
      "label": "Living room laptop"
    },
    "requestedExpiresInSeconds": 86400,
    "effectiveExpiresInSeconds": 86400,
    "supportsPersistentSessions": true,
    "requestedAt": "2026-06-16T03:00:00Z",
    "expiresAt": "2026-06-16T03:05:00Z",
    "challenge": {
      "algorithm": "P256-HKDF-SHA256-AES-256-GCM",
      "browserPublicKeyFingerprint": "sha256-base64url...",
      "minterPublicKeyFingerprint": "sha256-base64url..."
    }
  }
}
```

`requestedExpiresInSeconds` is the browser-supplied session lifetime request.
`effectiveExpiresInSeconds` is the actual session lifetime `feral-controld`
will request from `ff-relayer` if the controller approves. `feral-controld`
owns this policy: omitted or non-positive requests default to 3600 seconds,
requests below 90 seconds are raised to 90 seconds, and requests above 86400
seconds are capped at 86400 seconds. Both fields are moot when the
controller approves with `keepPaired` and the requester can hold an owner-kept
session: it has no TTL and the browser's request is ignored.

`supportsPersistentSessions` says whether this requester declared that it can
hold a session with no expiry. It is `false` for every client released before
owner-kept sessions existed. A `keepPaired` approval for such a requester is
minted as a timed session at 86400 seconds, so a controller may use this field
to tell the owner up front that this site cannot be kept paired yet.

### mintPairingApprovalDecision

Purpose: approve or reject one pending browser-session mint request.

Approve example:

```json
{
  "messageID": "mpa_01JZ6Y9M7S0H9G9ER4T52Q70W8",
  "message": {
    "command": "mintPairingApprovalDecision",
    "request": {
      "v": 1,
      "approvalRequestID": "mpa_01JZ6Y9M7S0H9G9ER4T52Q70W8",
      "topicID": "topic_ff1_abc123",
      "channelID": "ch_pQ9Yab...",
      "requestMessageID": "msg_2WaF8D7xV9zJvdm8SK5LSA",
      "decision": "approve",
      "keepPaired": true,
      "decidedAt": "2026-06-16T03:00:20Z",
      "controller": {
        "clientID": "ios_abc123",
        "platform": "ios"
      }
    }
  }
}
```

Reject example:

```json
{
  "messageID": "mpa_01JZ6Y9M7S0H9G9ER4T52Q70W8",
  "message": {
    "command": "mintPairingApprovalDecision",
    "request": {
      "v": 1,
      "approvalRequestID": "mpa_01JZ6Y9M7S0H9G9ER4T52Q70W8",
      "topicID": "topic_ff1_abc123",
      "channelID": "ch_pQ9Yab...",
      "requestMessageID": "msg_2WaF8D7xV9zJvdm8SK5LSA",
      "decision": "reject",
      "reason": "rejected_by_user",
      "retryable": true,
      "decidedAt": "2026-06-16T03:00:20Z"
    }
  }
}
```

Required fields:

- `v`: `1`
- `approvalRequestID`
- `topicID`
- `channelID`
- `requestMessageID`
- `decision`: `approve` or `reject`

Optional fields:

- `keepPaired`: meaningful for `approve`, ignored for `reject`, default
  `false` when absent. Only a literal `true` or `false` is accepted — `null`
  or any non-boolean is `invalid_request`, never a silent `false`. `true` asks
  for an owner-kept session: `persistent: true` to
  `ff-relayer`, no `expiresInSeconds`. Two things can still make the delivered
  session timed — a requester that did not declare
  `supportsPersistentSessions` (minted at 86400 seconds instead) and a relayer
  that answers with a timed session — so read the shape from what was
  delivered, not from the request (see the flow above)
- `reason`: required for `reject`, ignored for `approve`
- `retryable`: meaningful for `reject`, default `false`
- `decidedAt`
- `controller`

Success response:

```json
{
  "type": "RPC",
  "messageID": "mpa_01JZ6Y9M7S0H9G9ER4T52Q70W8",
  "message": {
    "ok": true,
    "status": "accepted",
    "approvalRequestID": "mpa_01JZ6Y9M7S0H9G9ER4T52Q70W8"
  }
}
```

Duplicate success response for a replay of the same accepted decision:

```json
{
  "type": "RPC",
  "messageID": "mpa_01JZ6Y9M7S0H9G9ER4T52Q70W8",
  "message": {
    "ok": true,
    "status": "already_accepted",
    "approvalRequestID": "mpa_01JZ6Y9M7S0H9G9ER4T52Q70W8"
  }
}
```

Error response:

```json
{
  "type": "RPC",
  "messageID": "mpa_01JZ6Y9M7S0H9G9ER4T52Q70W8",
  "message": {
    "ok": false,
    "approvalRequestID": "mpa_01JZ6Y9M7S0H9G9ER4T52Q70W8",
    "error": {
      "code": "topic_mismatch",
      "message": "approval decision does not match this device topic",
      "retryable": false
    }
  }
}
```

Error cases:

| Case | Detection | controld response to controller | Browser result |
|---|---|---|---|
| Malformed decision payload | Missing required fields, invalid `decision`, non-object `request`, non-boolean `keepPaired` (`null` included) | `ok: false`, `invalid_request`, `retryable: false` | Keep waiting until approval timeout |
| Unknown approval request | No pending request for `approvalRequestID` | `ok: false`, `not_found`, `retryable: false` | No change |
| Topic mismatch | Decision `topicID` differs from the current device topic, or the claim the pairing began under was cleared and re-taken (a factory reset and re-claim, even onto the same topic id) | `ok: false`, `topic_mismatch`, `retryable: false` | Keep waiting until timeout |
| Channel/request mismatch | `channelID` or `requestMessageID` differs from pending request | `ok: false`, `request_mismatch`, `retryable: false` | Keep waiting until timeout |
| Expired decision | Request deadline passed before valid decision | `ok: false`, `expired`, `retryable: false` | Encrypted `mint_rejected` with `approval_expired` |
| Channel gone before the decision | While the approval is pending, controld polls the channel every few seconds. The broker answered 404 or 409 `closed` (the page canceled, timed out, or retried onto a new channel), or 410 `expired` | `ok: false`, `browser_gone` (404/409) or `expired` (410), `retryable: false` (`not_found` once controld has finished ending it). A 404 counts only when the broker names it `not_found`, so a bare 404 from a proxy cannot end a live approval. The outcome already sent is `cancelled` with `reason: "browser_gone"` for 404/409, and `expired` for 410: on a joined pairing the approval deadline is the broker's, so a 410 is the owner not answering in time, not the site leaving. The split is best-effort: the broker sweeps expired channels to 404, and a page whose own wait ran out closes its channel (409) just before controld's timer fires, so an unanswered prompt can end either way; both dismiss it. A reload or closed tab is not detected, because the page leaves its channel open | None: a gone channel carries nothing, and no session is minted. A decision accepted before controld saw the channel go is answered without minting: an approve reports outcome `failed`, a reject reports `rejected` |
| Duplicate same decision | Same accepted decision delivered again | `ok: true`, `status: "already_accepted"` | No duplicate minting |
| Conflicting duplicate decision | Different terminal decision, or the same decision with a different `keepPaired`, after one was accepted | `ok: false`, `already_decided`, `retryable: false` | No change |
| Controller rejects | Valid `decision: "reject"` | `ok: true`, `status: "accepted"` | Encrypted `mint_rejected` with controller reason or `rejected_by_user` |
| Topic changes after approval | Current device topic no longer matches the approval request topic before relayer session creation or browser delivery | Optional outcome `failed`; ACK remains accepted | Encrypted `mint_rejected` with `topic_changed` |
| Session creation fails after approval | `ff-relayer` ephemeral-session creation fails | Optional outcome `failed`; ACK remains accepted | Encrypted `mint_rejected` with `session_create_failed` |
| Broker response send fails | Encrypted browser response cannot be delivered | Optional outcome `failed`; ACK remains accepted | Browser times out or observes broker terminal state |

Recommended mint-pairing error codes:

- `invalid_request`
- `not_found`
- `topic_mismatch`
- `request_mismatch`
- `expired`
- `already_decided`
- `browser_gone`
- `session_create_failed`
- `browser_delivery_failed`

### Optional mint_pairing_approval_outcome

Purpose: clear pending approval UI on all controller clients after terminal
processing.

Direction: `feral-controld` -> `ff-relayer` -> `ff-controller`.

```json
{
  "type": "notification",
  "notification_type": "mint_pairing_approval_outcome",
  "messageID": "mpa_01JZ6Y9M7S0H9G9ER4T52Q70W8",
  "persist_record_count": 10,
  "message": {
    "v": 1,
    "approvalRequestID": "mpa_01JZ6Y9M7S0H9G9ER4T52Q70W8",
    "channelID": "ch_pQ9Yab...",
    "requestMessageID": "msg_2WaF8D7xV9zJvdm8SK5LSA",
    "status": "completed",
    "lifetime": "persistent",
    "completedAt": "2026-06-16T03:00:22Z"
  }
}
```

`lifetime` is present only on `completed` and is read from the session the
browser actually received, never from what the approval asked for — a
`keepPaired` approval answered by `ff-relayer` with a timed session reports
`timed`. It names the shape:

- `persistent`: an owner-kept session; it ends when the owner removes the site.
- `timed`: an ordinary session with an expiry.
- `timed_fallback_requester`: the owner approved with `keepPaired`, but the
  requester had not declared `supportsPersistentSessions`, so it received a
  timed session at 86400 seconds. A controller showing "kept until you remove
  it" should correct that copy when it sees this value — as it should for a
  plain `timed` after a `keepPaired` approval, which means `ff-relayer` did not
  mint a kept session.

Allowed `status` values:

- `completed`
- `rejected`
- `failed`
- `expired`
- `cancelled`

`reason` is optional and present only on `cancelled`. `origin_mismatch` and
`browser_key_mismatch` mark a joined channel whose request contradicted the
broker's attestation. `browser_gone` marks an approval ended because the
browser closed or abandoned its channel (broker 404/409) while the owner had
not yet decided; a broker expiry (410) is reported as `expired` instead. A
controller should dismiss the prompt and may tell the owner the website
stopped waiting. Absent means a replace, close, or shutdown. Controllers must
ignore reasons they do not know.

The outcome must not include the browser session token.

## Offline Artwork Caching Inbound Messages

`feral-controld` can download a DP-1 playlist item into a local cache so
`ff-player` can play it back without internet access — a software
(HTML/JS) item via a headless-Chromium capture, or any other single-file
mime type (image/video/audio/SVG/`model/gltf`/PDF/unrecognized) via a
browser-free direct HTTP download; see `docs/offline-artwork-capture.md`
§1/§3.3. This is a `commandrouter`-owned, pre-CDP command family (same
precedent as mint-pairing): these commands never reach
Manifest-based streaming sources — HLS (`.m3u8`) and DASH (`.mpd` /
`application/dash+xml`) alike — are the one class rejected outright; see
`classify.go`'s `ClassStreaming`. Both families must be excluded, not
just HLS: a manifest points at segments fetched progressively during
playback rather than a single fixed byte sequence, so a manifest that
fell through to the single-file download path would cache only the
manifest itself with `coverageComplete: true`, then fail every segment
request offline under the default fail-closed miss policy while status
still reported the item as fully cached.

The subsystem is opt-in through `offlineCache.enabled` in `feral-controld`
config. When disabled (or the config is absent), every command below returns:

```json
{
  "ok": false,
  "error": {
    "code": "disabled",
    "message": "offline caching is not enabled",
    "retryable": false
  }
}
```

`downloadPlaylistItem`/`downloadPlaylist` also return this same `disabled`
shape (message: `"offline cache: service is not started"`) if the offline
cache's background worker never started successfully — `feral-controld`
treats a `Service.Start` failure (e.g. an unreadable cache root) as
best-effort and keeps running rather than crashing, so this guards against
silently queuing a download nothing will ever process. As with the
feature-disabled case, this is not retryable by the client; it clears only
on a daemon restart (or after the underlying startup failure is fixed).

**Item identity on the wire is the item's `source` URL, never its DP-1
`id`.** The DP-1 core schema makes `id` optional (only `source` is
required) and specifies it as UUID v4 — a random identifier — so a
conforming playlist may omit it or change it between resolutions, and
nothing durable can key on it. In the field, items materialized from a
`dynamicQuery` (including address-based playlists) have been observed
arriving with fresh ids on each resolution, which is what orphaned
records keyed the old way. Every
command and notification below identifies an item by the exact,
byte-for-byte `source` string as it appears in the resolved playlist (no
URL normalization — `https://a/x` and `https://a/x/` are distinct).
Items sharing a `source` share ONE cache entry, within and across
playlists: downloading one downloads them all, and clearing one clears
them all (no refcounting, by design).

This **replaced** an earlier `itemId`/`itemIds` shape for these same five
commands and the notification. `docs/api-design.md`'s current-v1 posture
(rule 2) forbids renaming a wire field without a version bump or a
coordinated release that updates every caller; this rename satisfies it
because the offline-cache command family had never shipped in any release
when it changed — it has no `RELEASES.md` entry and no tag contains it —
so there was no fielded caller to strand, and the coordinated mobile
release introduces the first one already speaking `source`. A stale
client is failed closed rather than silently misread: `itemIds` is
rejected by name (see `getOfflineCacheStatus`), and the other commands
reject a request with no `source` as a non-retryable `invalid_request`.

All five commands use the explicit RPC ok/error shape from
["Response Shape Recommendation for New Inbound Commands"](#response-shape-recommendation-for-new-inbound-commands)
below. Downloads are asynchronous: the command ACKs `queued` immediately and
per-item progress arrives later over the `offline_cache_status` notification.

Common error codes across this command family:

- `disabled`: offline caching is not enabled.
- `invalid_request`: a required field (`source`, `playlistId`) is missing,
  neither `playlistUrl` nor `dp1_call` was supplied, or — for
  `getOfflineCacheStatus` only — an argument is the wrong type or out of
  range (see that command's own section).
- `resolve_failed`: DP1 playlist resolution failed (bad URL, fetch failure,
  malformed `dp1_call`); `retryable: true`.
- `not_found`: the requested `source` was not found (byte-for-byte) among
  the resolved playlist's items' `source` fields (`downloadPlaylistItem`),
  the source being *cleared* is entirely unknown to the device — neither
  cached nor queued nor otherwise tracked
  (`clearPlaylistItemCache`; see that command for why a clear that cancels
  a still-queued download is a success instead) — or the playlist being
  cleared is not cached (`clearPlaylistCache`, which is unaffected by that
  distinction: `downloadPlaylist` writes the playlist record before queuing
  any item, so a cached playlist always has a record).
  `getOfflineCacheStatus` never returns `not_found` for an unrecognized
  `source` — it always answers `ok: true` with that item reported as
  `state: "not_cached"` (see below), since querying an item that simply
  has no cache yet is not itself an error condition.
- `unsupported_media`: the item's source classifies as HLS/DASH manifest streaming
  (see `classify.go`'s `ClassStreaming`); this item can never be cached
  offline, so `retryable: false`. Every other class (software, media,
  unknown) is queueable.
- `offline_cache_error`: a store/disk/network failure inside the offline
  cache service; `retryable: true`.

### downloadPlaylistItem

Purpose: resolve a playlist, verify one item is not a live/streaming
source, and queue it for offline capture.

Example:

```json
{
  "messageID": "msg-dl-item-1",
  "message": {
    "command": "downloadPlaylistItem",
    "request": {
      "playlistUrl": "https://gallery.example/dp1/feed.json",
      "source": "https://cdn.example.com/work-1/index.html"
    }
  }
}
```

`dp1_call` (inline/dynamic DP1) is also accepted in place of `playlistUrl`,
using the same shapes as `displayPlaylist`.

Success response:

```json
{
  "ok": true,
  "status": "queued",
  "source": "https://cdn.example.com/work-1/index.html"
}
```

Error cases: `invalid_request` (missing `source`), `resolve_failed`,
`not_found` (`source` not in the resolved playlist — matched
byte-for-byte, no URL normalization), `unsupported_media`,
`busy`, `offline_cache_error`.

`busy` here (retryable) covers a `clearPlaylistItemCache`/
`clearPlaylistCache` for the same item that landed while this download was
still resolving and queuing. The clear wins by design — the alternative
would resurrect a record the device already told a client was deleted — so
nothing was queued, and this command reports that rather than answering
`status: "queued"` for work no worker will run. Re-issue the download once
the clear has settled and it queues normally. No `offline_cache_status`
notification is emitted for an item in this case, so a client must not
wait on one.

`status: "not_queued_inline"` (with `ok: true`) is the same principle for
a different cause: the item's `source` is a `data:` URI, so its bytes
already travel inside the playlist body and there is nothing to download.
The request is accepted and the item IS available offline — but no work
was queued, and **no `offline_cache_status` notification will ever be
emitted for it**, so a client must not wait on one. This is reported
distinctly rather than as `"queued"` precisely because a client cannot
otherwise tell the difference between "in progress" and "already done,
nothing coming".

When the request was resolved via `playlistUrl` (not `dp1_call`) and the
item is queued successfully, `feral-controld` also best-effort indexes the
resolved playlist body under that same `playlistUrl` so a later offline
`displayPlaylist` by that URL can fall back to it (see
`docs/offline-artwork-capture.md`'s on-disk-format section). This indexing
is best-effort and never changes this command's own response: a failure
to index is logged, not surfaced as an error here, since the requested
item is genuinely queued either way.

#### Keeping what is on display: `displayed`

A controller that never held the document (another phone or ff-cli sent
it, or it is the default playlist) cannot name an on-screen item by
`source`, because `player_status` blanks item sources. It names the item by
position instead (feral-file/feral-file#3633):

```json
{
  "messageID": "msg-dl-item-2",
  "message": {
    "command": "downloadPlaylistItem",
    "request": { "displayed": { "index": 3, "id": "<the item's DP-1 id>" } }
  }
}
```

- `index` is the item's position in `player_status` `items`. That list is
  the player's admitted list (after content policy, schedule, series
  narrowing and shuffle), and the device reads the same list.
- `id`, when given, must equal that item's DP-1 `id`. Send it whenever the
  item has one. If the display changed since the caller's status, the id no
  longer matches and nothing is queued. A selector without `id` is accepted,
  because DP-1 makes ids optional, but it has no such guard. ff-app and ff-cli
  never send it for an id-less item.
- `displayed` cannot be combined with `source`, `playlistUrl` or `dp1_call`.
- Success is the usual `{ok, status, source}`. Here `source` is the item's
  real source, and it is how such a controller learns the cache identity that
  `getOfflineCacheStatus`, `clearPlaylistItemCache` and `offline_cache_status`
  key on.
- What is persisted depends on how the work was cast:
  - **By URL** (`player_status` carries `playlistURL`, the default playlist
    included): the request is handled exactly as `{playlistUrl, source}`. The
    playlist is resolved fresh, the record and its URL index are written as
    above, and `not_found` is returned if the live document no longer holds
    that source.
  - **Inline or dynamic:** the item is queued and no playlist record is
    written. The status list is already narrowed and filtered, so a record
    built from it could replace a fuller one with the same id. Replay after an
    offline reboot does not need a record (it is armed from source keys). As a
    result, `clearPlaylistCache` for that playlist does not include a work kept
    this way, while `clearPlaylistItemCache` by its source does. A `data:` item
    answers `not_queued_inline` and nothing is saved: the source carries its
    own bytes, and the reply returns it.

Errors:

| Code | Retryable | When |
|---|---|---|
| `invalid_request` | no | `displayed` is not an object; `index` is not an integer; `id` is not a non-empty string; or it is combined with another way of naming the item. An FF OS without this selector also answers `invalid_request` (`source is required`). |
| `not_found` | no | Nothing is on display, the cast is not a playlist, `index` is out of range, or `id` does not match the item at `index`. |
| `resolve_failed` | yes | The device could not read its own player status. |
| `busy` | yes | As in the main table above. |

### downloadPlaylist

Purpose: resolve a playlist and queue every cacheable item it contains (up
to `dp1.MAX_PLAYLIST_ITEMS_LIMIT` items) — every class except HLS/DASH manifest
streaming; streaming items are silently skipped rather than failing the
whole request.

Example:

```json
{
  "messageID": "msg-dl-playlist-1",
  "message": {
    "command": "downloadPlaylist",
    "request": {
      "playlistUrl": "https://gallery.example/dp1/feed.json"
    }
  }
}
```

Success response:

```json
{
  "ok": true,
  "status": "queued",
  "total": 12,
  "queuedCount": 5
}
```

`total` is every item in the resolved playlist; `queuedCount` is how many
distinct sources were actually queued for offline capture — duplicate
sources within one playlist are one cache entry and count once — every class except HLS/DASH manifest
streaming (software via headless Chromium, media/unknown via direct HTTP
download; see `docs/offline-artwork-capture.md` §3.3).

Four kinds of item are excluded from `queuedCount` **successfully** —
`ok: true`, no error, nothing wrong. This is the normal shape for a
playlist with few or no cacheable items, and none of them should be
treated by a controller as a failure to retry:

- an item classified as HLS/DASH manifest **streaming**;
- an item **missing a `source`**;
- an **inline `data:` item** (`ClassInline`). Its bytes are already in
  the playlist body, so there is nothing to fetch and nothing is queued.
  It is already available offline — excluded because the work is
  unnecessary, not because it was refused. The single-item command
  reports this case distinctly as `status: "not_queued_inline"`;
- an item whose `source` **exceeds the 2048-byte limit**
  (`MaxSourceURLBytes`). A source is retained as the cache key and
  re-emitted in status and notifications, so it is bounded at admission;
  see `docs/offline-artwork-capture.md` §9. Such an item is skipped
  rather than counted as a classification failure, so one oversized
  source cannot make a whole playlist look like classification is down. If classification itself fails
(e.g. a transient network error reaching the classify target) for every
eligible item so nothing could be queued at all, this command instead
fails with `offline_cache_error` rather than returning that same
`ok: true`/`queuedCount: 0` shape: a broken classifier must not look
identical to "this playlist genuinely has no cacheable items" to the
controller. A classify failure for only *some* items still returns
`ok: true` with `queuedCount` reflecting whatever did queue
successfully; the skipped item(s) are logged server-side but not
individually reported here.

Classification of the playlist's items is **time-bounded**, and by TWO
nested bounds doing different jobs — a single shared budget would either
starve a large playlist or let one dead host hold the whole command:

- **10s per item** (`classifyItemTimeout`). This is what actually decides
  each item's outcome: one unreachable source costs that item and nothing
  else. Items are classified concurrently, so this is not a serial sum.
- **25s for the whole phase** (`classifyPhaseCeiling`). A backstop, not
  the normal limit — it exists so that a pathological playlist still
  acknowledges inside the LAN hub's 30s response deadline. Reaching it
  truncates the phase.

An item not classified before whichever bound it meets first is treated
exactly like a classification failure: logged, skipped, and absent from
`queuedCount`. Re-issuing the command retries those items — and because
the per-item bound is independent, a retry after a transient failure at
one host is not penalized by how slow the rest of the playlist was.

An item excluded because a concurrent clear won the race (see
`downloadPlaylistItem`'s `busy` case) is likewise absent from
`queuedCount` without failing the whole command: a playlist download is an
aggregate whose other items may well have queued fine, and `queuedCount`
already reports exactly how many did.

The resolved playlist (as `dp1.DP1` returns it —
`dynamicQuery` items already materialized, all field values including
`source` intact) is stored as-is (`playlists/<playlistId>.json`, no further
mutation) so a later `clearPlaylistCache` can operate on it. When the
request carried `playlistUrl` (as opposed to `dp1_call`), that URL is
additionally indexed so `displayPlaylist` with the same `playlistUrl` can
still find and display this exact cached playlist offline if live DP1
resolution later fails — see `displayPlaylist`'s section above and
`offline-artwork-capture.md` §6. Both the playlist body and its `playlistUrl`
index are written only after classification/queuing finishes, never
before — a request that ends up returning `offline_cache_error` above
(every eligible item failed classification) persists neither, so a
failed download can never leave a "last known good" offline fallback
that looks like a successful one. This is not
guaranteed to be byte-identical to whatever a publisher originally served
(`dp1` resolution re-serializes the Go struct, so key order/whitespace can
differ). DP-1 signatures verify against a JCS-canonicalized form rather
than raw bytes, which neutralizes serialization differences ONLY while
every signed field survives — and this copy does not qualify: dynamic
hydration has rewritten `items`, and the typed struct drops any field the
pinned `dp1-go` does not model. The cached copy therefore carries no
signature verdict and is never re-verified; a `displayPlaylist` served
from it omits `signatureStatus` (see that section and
`docs/offline-artwork-capture.md` §6/§7.1).

Error cases: `resolve_failed`, `offline_cache_error`.

### clearPlaylistItemCache

Purpose: delete one cached item's record and garbage-collect any blobs it
was the last referent of.

Example:

```json
{
  "messageID": "msg-clear-item-1",
  "message": {
    "command": "clearPlaylistItemCache",
    "request": {
      "source": "https://cdn.example.com/work-1/index.html"
    }
  }
}
```

Success response:

```json
{
  "ok": true,
  "source": "https://cdn.example.com/work-1/index.html"
}
```

Because cache entries are per-source, this clears the cached artifact for
EVERY playlist item — in any playlist — whose `source` matches, not just
the one the caller had in mind.

A clear that finds no cached record but *does* cancel a still-queued
download for `source` — including a first-time download that has not
captured anything yet — is also a success, not a `not_found`: work really
was canceled, and the item ends up `not_cached` either way.

Every item this command settles at `not_cached` (a deleted record, or a
canceled queued download) is pushed as an `offline_cache_status`
notification, so a connected controller does not have to poll
`getOfflineCacheStatus` to learn the item is gone. An item that was already
`not_cached` produces no notification — nothing transitioned.

Error cases: `invalid_request` (missing `source`), `not_found` (the device
has no cached record, queued download, or other tracked state for `source`
— nothing to clear), `busy` (retryable — `source` is the one item currently
mid-capture; retry once its in-flight download finishes, typically within a
few seconds up to the configured capture window), `offline_cache_error`.

### clearPlaylistCache

Purpose: delete a cached playlist's record and every one of its cached
items, garbage-collecting shared blobs.

Example:

```json
{
  "messageID": "msg-clear-playlist-1",
  "message": {
    "command": "clearPlaylistCache",
    "request": {
      "playlistId": "playlist-1"
    }
  }
}
```

Success response:

```json
{
  "ok": true,
  "playlistId": "playlist-1"
}
```

Member items are cleared **by source**: a source this playlist shares
with another cached playlist becomes `not_cached` for that playlist too
(cache entries are shared per-source with no refcount — by design).
Duplicate sources within the playlist settle, and notify, once.

As with `clearPlaylistItemCache`, each member item this command settles at
`not_cached` is pushed as its own `offline_cache_status` notification.
Member items that were already `not_cached`, and any whose deletion failed
(the record — and therefore its `ready`/`partial` status — is still on
disk), are deliberately not announced.

Error cases: `invalid_request` (missing `playlistId`), `not_found` (playlist
is not cached), `busy` (retryable — one of the playlist's items is
currently mid-capture; the whole clear is rejected rather than clearing
everything else and leaving that one item to reappear once its capture
finishes — retry once it completes), `offline_cache_error` (also covers a
genuine per-item deletion failure partway through the sweep — e.g. a
permissions/I/O error deleting one item's on-disk record; every item that
*did* delete successfully, plus the playlist record and GC, still ran
before this is reported, so a retry only needs to contend with whatever
actually failed).

### getOfflineCacheStatus

Purpose: return a cache-state snapshot for the mobile app to render.

Example (specific items):

```json
{
  "messageID": "msg-status-1",
  "message": {
    "command": "getOfflineCacheStatus",
    "request": {
      "sources": ["https://cdn.example.com/work-1/index.html", "https://cdn.example.com/work-2.mp4"]
    }
  }
}
```

Omitting `sources` (or passing an empty array) reports on every item this
process currently knows about, on disk and in flight, except automatic
playback captures (below). That whole-store listing carries no
`not_cached` entries: it lists what the device holds or is working on.

**Automatic playback captures are not reported.** Media the FF1 captured
on its own while playing (see
[automatic playback cache](automatic-playback-cache.md)) is kept for its
own playback and offline replay, not because anyone asked, so the app's
Downloads lists only the works someone downloaded. A whole-store request
leaves these captures out of `items` and `totals`; a request that names
one in `sources` gets `state: "not_cached"` for it, with no
`coverageComplete`, `bytes` or `reason`, so the app offers Download.
`downloadPlaylistItem`/`downloadPlaylist` for such a source is reported
like any other download: `queued`/`downloading` while it runs, then the
finished capture's state, because the download makes it an explicit one.
`diskUsed` still counts their bytes, since it measures the whole store
(see below) and they occupy it until evicted. `offline_cache_status`
never announces them either (see that notification).

Request fields, all optional:

| Field | Type | Meaning |
|---|---|---|
| `sources` | string[] | Restrict the report to the items with these source URLs. Omitted or `[]` means every known item. At most **1024** sources per request. |
| `limit` | integer | Cap on how many entries `items` carries. Omitted, `0`, or above the cap is clamped to **1000**, which is also the maximum. (A value above 2^20 is rejected as `invalid_request` rather than clamped — an overflow guard, far above any meaningful page size.) |
| `cursor` | string | The `nextCursor` from the previous page — an opaque token, not a source URL. Omitted means the first page. |
| `totalsOnly` | boolean | Return the summary block (`totals`/`diskUsed`/`diskLimit`) with an empty `items`, for a summary view. Cannot be combined with `cursor`. |

Unlike the other commands in this family, these arguments are validated
strictly: a wrong type (for example `"sources": "https://…"` instead of
an array) is rejected with `invalid_request` rather than ignored, because
every one of these fields decides how much work the device does and how
large the response gets.

The pre-source-keying `itemIds` key is rejected **by name** for the same
reason, rather than ignored as an unrecognized field: an absent filter
means "report on every known item", so silently dropping `itemIds` would
widen a stale client's two-item query into a whole-store scan. The
rejection is deliberately narrow — only this one known-legacy key —
so genuinely additive future fields stay safe to introduce.

Success response:

```json
{
  "ok": true,
  "items": [
    {
      "source": "https://cdn.example.com/work-1/index.html",
      "state": "ready",
      "percent": 100,
      "bytes": 4213456,
      "coverageComplete": true
    },
    {
      "source": "https://cdn.example.com/work-2.mp4",
      "state": "partial",
      "percent": 100,
      "bytes": 189234,
      "coverageComplete": false,
      "reason": "loading_failed(net::ERR_CONNECTION_RESET):https://cdn.example/track.mp3"
    }
  ],
  "totals": {
    "total": 2,
    "ready": 1,
    "downloading": 0,
    "failed": 0
  },
  "diskUsed": 5219840,
  "diskLimit": 10737418240
}
```

Both `coverageComplete` and `bytes` are **omitted when they would be
`false`/`0`** (the example above shows them spelled out for readability;
on the wire a `coverageComplete: false` entry simply has no
`coverageComplete` key). Clients must read a missing `coverageComplete`
as `false` and a missing `bytes` as `0`.

`items` is always ordered by the source's internal cache key
(`sha256(source)` — fixed-length and stable, the same value `nextCursor`
carries), NOT lexicographically by URL and not in the order given in
`sources`; duplicate sources collapse to one entry. Clients match entries
to their own playlist items by the `source` field.

**Paging.** `items` never carries more than 1000 entries. When more
remain, the response adds `"truncated": true` and `"nextCursor":
"<opaque key of the last entry>"`; pass that value back as `cursor` for
the next page, and repeat until `nextCursor` is absent. Both fields are
absent on the last page, so a client can treat "no `nextCursor`" as
"that was everything". Because paging is by sort order rather than by
position, a cursor stays valid even if the item it names is cleared or
evicted between pages.

`totals`, `diskUsed`, and `diskLimit` form the **summary block**, returned
**only on the first page** (a request with no `cursor`). Deriving `totals`
and `diskUsed` costs one on-disk read per item in the set, so recomputing
them for every page would make walking a large cache cost far more than it
needs to. `diskLimit` is a constant the daemon already holds and costs
nothing, but it rides the same gate because a ceiling is not renderable
without the usage measured against it. A continuation page omits all
three; carry forward what the first page reported. Use `totalsOnly: true`
when the summary is all you need — it skips the per-item disk measurements
and the response body entirely.

`totals` counts the **whole requested set**, not the current page.
`diskUsed` is different: it measures the **whole store** — committed blobs,
item records, playlist bodies, and the by-url index — and is *not* narrowed
by a `sources` filter. A filtered request still reports total cache usage,
not the usage of the items it asked about.

It is the **committed** footprint, not everything occupying the cache
directory: partially-written `.tmp` files are excluded by design, since a
mid-write file is not yet cache content. Two visible consequences. A
download in flight consumes disk that `diskUsed` does not report until it
lands — and a single artwork can be gigabyte-scale, so a gauge can sit
still while the device is demonstrably busy and free space is falling. And
if the daemon is killed mid-write (SIGKILL, power loss), the orphaned
temporary is reclaimed only by the sweep on the **next daemon start** —
neither GC nor eviction reclaims it — so until then it occupies space that
neither `diskUsed` nor the budget below accounts for.
So `diskUsed` does not equal the sum of `items[].bytes`, in either
direction: it counts metadata no item reports, while blobs shared between
items are counted once in `diskUsed` but reported by each item that
references them. Use `diskUsed` for a total; never add up per-item bytes
to get one.

`diskUsed` reads **`0` if the device failed to measure the store** (a
transient I/O error; the device logs a warning locally). The field is
still present, so a `0` is not distinguishable on the wire from a genuinely
empty cache. Do not present a lone `0` as authoritative "cache is empty"
if other fields — a nonzero `totals.ready`, say — contradict it.

**Cache size and eviction.** `diskLimit` is the effective artwork-cache byte
budget: 50% of its filesystem by default (`offlineCache.maxDiskPercent`), capped
by a positive `offlineCache.maxDiskBytes`, and reduced when needed to preserve
the larger of 5 GiB (`minFreeDiskBytes`) or 10% of the filesystem as free space.
These are ceilings, not reserved/preallocated files. `diskUsed` and `diskLimit`
are bytes; `deviceMetrics` filesystem figures use KiB.

Eviction removes expired automatic records first, then prefers least recently
played artwork, using capture time until an item has played. Speculative warming
preserves explicit offline snapshots and fresh members of the active playlist.
No item is exempt from the hard ceiling. Evicted records leave the whole-store
listing; explicit source queries and eviction notifications still report
`not_cached`. Reclaim runs before/after captures, on startup and at least
once per minute while idle. Downloads also check available space while streaming.
The pre-capture margin is currently one eighth of the effective budget; this is
an implementation detail that clients must not hardcode.

Clamp `diskUsed / diskLimit`: metadata and asynchronous enforcement can leave
usage temporarily above the limit. A zero limit means no storage headroom.
An absent first-page `diskLimit` means unlimited (only lower-level constructors
support this); absence on later pages means carry forward the first page's value.
Do not substitute a default budget. Use "removed to make room" for eviction copy.

Automatic caching is enabled with the offline-cache feature unless
`automaticPlaybackDisabled` is true. It warms the actual playing item list,
requires at least an hour of explicit remaining HTTP freshness, and serves expired/missing resources from the
network. Software, streams, ambiguous types and redirect-followed responses stay
on their normal live path. Explicit downloads retain snapshot semantics and
playlist-URL offline recovery. Automatic warming alone does not persist a full
playlist for offline recovery. See [automatic playback cache](automatic-playback-cache.md).

To keep a live gauge current, re-poll with `totalsOnly: true` — the
`offline_cache_status` notifications below carry per-item state only, never
the summary block, so an eviction or a completed download moves `diskUsed`
with nothing on the wire to say so.

`state` is one of `not_cached`, `queued`, `downloading`, `ready`, `partial`,
`failed`, `broken_online`. `percent` is coarse (`0` or `100`): capture is a
single bounded-window operation, not chunked, so there is no meaningful
mid-download progress beyond queued/downloading vs. done. `100` covers
every state where the capture window already finished — `ready`,
`partial`, and `broken_online` (a finished capture whose only failures
were CSP blocks, so the artwork itself, not the download, is what is
broken — see below) — since none of those three will ever progress
further on their own; `0` covers `not_cached`, `queued`, `downloading`,
and `failed` (no successful capture ever completed to report progress
on). `reason` is only
present when `coverageComplete` is `false` and is free text, not a fixed
enum — it is a semicolon-joined list of per-resource capture outcomes,
each one of:
- `csp_blocked` embedded inside `loading_failed(csp_blocked):<url>` — the
  resource's own request failed even with live network, because the
  origin's Content-Security-Policy blocked it (see
  `offline-artwork-capture.md` §4.5). Clients should treat this as
  permanently degraded, not a transient capture failure.
- `loading_failed(<errorText>):<url>` — the browser's own
  `Network.loadingFailed` event for that URL, with `errorText` as CDP
  reported it (e.g. `net::ERR_CONNECTION_RESET`).
- `fetch_failed:<url>` — the resource loaded successfully in-browser but
  controld's own out-of-band re-fetch of its bytes failed.
- `unresolved_at_deadline:<url>` — the page requested this URL but it
  never reached a terminal `Network.responseReceived`/`loadingFailed`
  event before the capture window closed (e.g. a hanging/slow origin).
- `over_disk_budget:<url>` — the resource was seen but deliberately not
  stored because writing it would have pushed the cache past its
  configured `maxDiskBytes` ceiling. Retrying after older items have
  been evicted (or after the budget is raised) can succeed.
- `gltf_external_dependency:<uri>` — the item is a JSON `.gltf` manifest
  whose spec-defined `buffers[].uri`/`images[].uri` entries reference
  separate external files the direct-download path does not capture
  (see `offline-artwork-capture.md` §3.3). Like `csp_blocked`, treat
  this as permanently degraded for this source, not a transient capture
  failure — re-downloading the same manifest can never capture the
  missing files.

Clients should match on the fixed prefix before the first `:`/`(` rather
than the whole string, and must not assume the reason list is exhaustive
or stable in wording — only `coverageComplete` itself is a stable
boolean contract.

`reason` is **truncated to roughly 512 bytes** on the wire (both here and
in the `offline_cache_status` notification). One entry is emitted per
failed resource with that resource's full URL inline, and nothing bounds
how many resources an artwork loads, so an item captured with no network
can otherwise produce tens of KB of reason text on its own. Entries are
kept whole — a truncated list ends with `…(+N more)`, where `N` is how
many entries were dropped, so a partial list never reads as a complete
one. The untruncated text stays in the device's on-disk record for
support/debugging.

Error cases: `invalid_request` (an argument of the wrong type, more than
1024 `sources`, a negative or non-integral `limit`, an empty `cursor`, or
`totalsOnly` combined with `cursor`), `offline_cache_error`.

### offline_cache_status notification

Purpose: push per-item state transitions (queued, downloading, terminal
state) to the mobile app as they happen, so it does not need to poll
`getOfflineCacheStatus` to keep a live view current. Delivery is
best-effort, not guaranteed — see the delivery rules below, and prefer
`getOfflineCacheStatus` whenever a definitive answer is needed.

That includes transitions the app did not itself cause or cannot see the
result of: an item evicted by the disk-budget sweep, and an item cleared by
`clearPlaylistItemCache`/`clearPlaylistCache`, both push `not_cached`.
Clears are pushed even though the clearing client already got an `ok: true`
response, because *other* connected controllers (and local hub WebSocket
clients) would otherwise keep rendering a stale `queued`/`ready` entry
until they next poll.

Automatic playback captures are not announced: an automatic attempt
pushes no `queued`, `downloading`, failure or finished state (see
`getOfflineCacheStatus`). The only push that names one is the
`not_cached` sent when eviction or a clear removes it, which is the same
answer a `getOfflineCacheStatus` request naming it gets. When an explicit
download joins an automatic attempt already in flight, that attempt's
finished state is pushed like any download's.

Direction: `feral-controld` -> `ff-relayer` -> `ff-controller`, and mirrored
to local hub WebSocket clients.

```json
{
  "type": "notification",
  "notification_type": "offline_cache_status",
  "persist_record_count": 1,
  "message": {
    "source": "https://cdn.example.com/work-1/index.html",
    "state": "ready",
    "percent": 100,
    "bytes": 4213456,
    "coverageComplete": true
  }
}
```

Delivery is best-effort on both transports, and **neither one runs on the
goroutine that produced the notification**. Both are enqueued
(non-blocking) onto one bounded background queue (`notifyQueueCapacity`,
1024 entries in `notifier.go` — the DP-1 per-playlist item cap), drained
one notification at a time by a dedicated worker that performs the relayer
send and then the hub-WS send for each.

**Successive states of the same item coalesce while queued.** The queue
holds at most one pending notification per `source` — the latest state
that item has reached — so an item may go straight from `queued` to
`ready` on the wire with no `downloading` in between, and may appear only
once for a whole burst of transitions. Clients must therefore treat each
notification as *the item's current state*, never as a step in a sequence
they can count on receiving in full. Delivered notifications are never
reordered — one worker sends them in queue order, so `downloading` can
never arrive after `ready` for the same item — intermediate states are
simply skipped.

This is what keeps the bound safe: the queue's capacity counts in-flight
*items*, which a single command's playlist size bounds, rather than
*transitions*, which nothing bounds. A max-size playlist emits 1024 `queued` notifications from
command admission alone, before any `downloading`/terminal transitions —
with one slot per transition, those overran the buffer and accepted items
silently lost progress.

The capacity is one max-size playlist, which is the largest burst a single
command can produce — not a guarantee that drops cannot happen. Several
back-to-back `downloadPlaylist` calls (the rate limiter admits a burst of
3), or a disk-budget eviction sweep (bounded by the device's record count,
not by any playlist size), can exceed it in aggregate. That is what the
reconciliation advice below is for.

That matters because notifications are produced from two places that
must not pay for delivery: the single capture worker (which would
otherwise stall the whole download queue behind a slow transport) and
command admission itself — `enqueue` emits `queued` per item, and
`downloadPlaylist` drives that in a loop, so an inline relayer send
bounded at 5s each turned one playlist request into (item count) x 5s of
blocking, minutes past the LAN hub's own response deadline.

Per transport, at delivery time:

- **Relayer**: skipped silently (no log) when the relayer is not
  connected; otherwise write-deadline-bounded to 5s via
  `notifySendTimeout`, and only a failed `Send` is logged.
- **Hub WS**: `ws.WS.SendAll` is itself a no-op (debug-logged, not a
  drop/warning) when no hub clients are connected — that is `SendAll`'s
  own behavior (`ws.go`), not a decision `Notifier` makes before
  enqueueing. Its per-connection writes are each bounded
  (`ws.go`'s `sendWriteWait`), but the loop across however many clients
  are connected has no aggregate bound, which is the other reason
  delivery cannot run inline.

Two situations drop a notification outright, logged as a warning each
time: the queue is full (more than 1024 *distinct items* are pending
delivery at once — more than a whole max-size playlist; an update to an
already-pending item is coalesced into its existing slot and so is never
dropped for lack of room), or the notification was still queued when the
daemon began shutting down
(`Notifier.Close` does not drain the remainder — see its doc for why
flushing to a client the process is about to stop serving has no value).
Shutdown bounds how long it waits on the delivery already in flight:
`main.go` uses `Notifier.CloseWithin` with a budget well inside the
daemon's own shutdown timeout, because neither leg finishes fast enough
for it — the relayer send waits on that connection's mutex (bounded, but
several times over the whole shutdown timeout), and the hub fan-out
bounds each per-connection write but not the loop across clients, so that
leg grows with client count. Note this bounds that *step*, not shutdown
as a whole: the abandoned delivery keeps the transport mutex it was
using, and both transports take that same mutex for their own teardown
later in the shutdown sequence, so a wedged delivery delays shutdown
either way. A connection that hits its write deadline (either transport)
is dropped as a failed write and closed, same as any other write error;
the
queued/downloading captures behind it are unaffected either way.

The `message` body is one `items[]` entry of `getOfflineCacheStatus` and
follows the same rules, including the ~512-byte `reason` truncation
described there.

Clients that need a definitive current state should still poll
`getOfflineCacheStatus` rather than relying on every notification having
been delivered.

This notification is attempt-level, not cache-level: it reports the
outcome of one specific capture attempt for `source`, which is not always
the same thing as whether that item is currently playable offline. The
one case where they diverge: re-downloading an item that already has a
successful cached copy (`downloadPlaylistItem` on an already-`ready` item)
and that re-download fails. This notification fires `state: "failed"` for
the attempt, but the earlier successful capture's blobs and record on
disk were never touched by the failed attempt, so a `getOfflineCacheStatus`
call made right after (or the next `offline_cache_status` notification for
an unrelated event) will still report `ready`/`partial` for that same
`source` — the old cached copy remains valid and playable offline the
entire time. Clients should treat this notification as "this attempt's
result", and use `getOfflineCacheStatus` as the source of truth for
"is this item currently cached" when the two might disagree.

## Recently Played and Content Policy Inbound Messages

These four commands back the mobile app's **History** and **Content** screens
(feral-file/ff-app#788). All four are commandrouter pre-CDP special cases: the
daemon owns the reply shape rather than passing the player's answer through.

### getRecentlyPlayed

Purpose: list the works this device actually rendered, newest first, so the
owner can put back a work they replaced without knowing its title or artist.

Request: `{}` — no fields, and a **non-empty request is rejected** rather than
forwarded, for the same storm-gate reason as `getContentPolicy` below: the
gate's dedupe key is command type plus arguments.

The history is device-owned. The player appends a record only at a *successful
render*, which is why the list includes automatic playlist advances and
survives a player restart; a selected-but-never-rendered item produces no
record. The reply carries only the bounded label snapshot — `recordId`,
`playedAtMs`, `isActive`, `itemId`, `title`, `artist`, `thumbnailUrl` (query
string stripped, like any other URL the device hands out), plus
`status`, `activeOccurrenceKnown` and `incomplete`. Item source and the full
DP-1 item stay device-local and are never sent to a controller.

Controld rebuilds a successful reply from that allow-list rather than
forwarding what the player returned, and bounds it by **rows and by bytes** —
each label is truncated to 512 bytes on a rune boundary, and the reply stops
adding rows once its label payload reaches 128 KiB. `recordId` is exempt from
truncation — it is the opaque replay handle `playRecentlyPlayed` forwards
verbatim, so clipping it would advertise a row that cannot play; a handle too
long to be plausible drops its row instead. Rows alone are not a bound:
the LAN hub accepts a 4 MiB inline playlist, its metadata becomes retained
history labels, and those come back through this reply. The bound is
enforced on this side of CDP because item sources can be signed URLs carrying
credentials in their query strings and this query is reachable from the
unauthenticated LAN hub — a guarantee that held only while the player happened
to honor it would not be a guarantee.

```json
{
  "messageID": "msg-history-1",
  "message": { "command": "getRecentlyPlayed", "request": {} }
}
```

A player that predates this feature answers the unknown command with a bare
`ok:false` — no `status`, no `error`, nothing else. Controld classifies exactly
that shape as an explicit **`unsupported`** capability reply. It is never
flattened into an empty history: "this device cannot do it" and "this device
has played nothing yet" are different answers, and the app renders them
differently.

A failure that carries any explanation of its own (an `error`, a code, or a
result field) is a modern player failing for a real reason — an evicted or
malformed record, say. Controld gives it `status: "error"` and keeps the
player's own error rather than relabelling it `unsupported`, so a retryable
failure is not reported as a missing capability.

Error cases: `unsupported` (older player), `error` (a real player-side
failure), plus transport errors. A transport failure is an error, never an
empty list.

Failure replies are rebuilt from the allow-list too — `ok`, `status` and
`error` only — and the player's explanation is sanitized: query strings are
stripped from any URL it names. A failure is exactly where a player tends to
quote the source it could not load, and a signed CDN URL carries its
credentials there.

### playRecentlyPlayed

Purpose: put a listed work back on this device.

Request: exactly `{"recordId": "<opaque id from getRecentlyPlayed>"}`. Any
other field is rejected rather than ignored — the storm gate dedupes on the
whole arguments map while this command uses only `recordId`, so an ignored
extra field would miss dedupe and repeat the same resolve-and-replay work.

The command never accepts a controller-supplied source. Controld resolves the
opaque record on the device, rebuilds a one-work unsigned DP-1 call from the
retained item, and re-enters its ordinary `displayPlaylist` path — which is what
preserves scheduler ownership, playback/replay-scope locking, accept-time source
preflight, and the content-policy gate. Extracting one item from a signed
playlist invalidates that playlist's signature, so the rebuilt call carries no
signature; only the work's `defaults` are preserved.

The replay is re-admitted under **the content context the work was recorded
under**, not the default. A work that played as `personal` is replayed as
`personal`, so History cannot offer a work the policy gate then refuses.

The acknowledgement names the requested occurrence and is bounded — `ok`, and
`status`/`error` when present, rebuilt from an allow-list rather than forwarded
from the player. The retained item never leaves the device, so an
acknowledgement that echoed the request must not carry its source out either.
It does not claim a successful wall render. Callers still wait for `player_status`,
particularly when the same work is deliberately replayed twice.

Error cases: `recordId is required`; an evicted, malformed, or unknown record;
`contentBlocked` if policy refuses the rebuilt request; plus every
`displayPlaylist` error, since that is the path it re-enters. A source that was
valid when recorded can still fail later during rendering; that is reported
honestly rather than promised away.

### getContentPolicy

Purpose: read the device's durable audience policy for the app's Content
screen.

Request: `{}` — no fields, and a **non-empty request is rejected** with
`invalidRequest` rather than ignored. This is a storm-gate contract, not
pedantry: the gate deduplicates on command type plus arguments, so ignoring
junk arguments would let one LAN caller mint unlimited distinct dedupe keys.

```json
{ "ok": true, "contentPolicy": { "version": 1, "showMatureContent": false, "strictPersonal": false, "blockUnratedCurated": false }, "active": true }
```

`active:true` is only ever returned when the durable store is readable **and**
the current player generation returned a matching acknowledgement. If the
policy file could not be read, the device keeps admitting content on safe
defaults but answers `contentPolicyUnavailable` — it never presents defaults as
the owner's saved setting.

Error cases: `invalidRequest`, `unsupported` (older player),
`contentPolicyUnavailable`. A player that predates these commands answers the
unknown command with a bare `{"ok":false}`; controld classifies that shape as
`unsupported`, the same way it classifies the legacy history reply. A transport
failure, or a modern player whose acknowledged policy does not match, stays
`contentPolicyUnavailable` — the app retries one and not the other.

### setContentPolicy

Purpose: change the audience policy from the app.

Request: exactly `{"showMatureContent": bool, "strictPersonal": bool}`. Any
other argument count, or a non-boolean value, is `invalidRequest`.

`blockUnratedCurated` is **operator-owned** and cannot be set by a controller.
It comes from the daemon's `contentPolicy` config block and is re-applied from
that config on every boot, so neither a controller request nor a stale
persisted file can turn it on or off.

An accepted change also re-sends the current playlist, because the playlist on
screen was projected under the *old* policy: enabling mature content cannot
bring back items the previous projection removed, and disabling it leaves
blocked items up, until something re-resolves. A refused change re-sends
nothing.

If the displayed source cannot be resolved at all — a 404 or an outage, with
offline caching off and no scheduled cohort to fall back to — there is nothing
to re-project, so the on-screen item is judged on its own rating instead and
retired if the policy refuses it. The wall goes blank until the source returns,
which is the accepted trade: a work the owner has just blocked must not keep
playing. An item the policy has nothing to say about — unrated, or carrying a
label this build does not recognize — is left alone.

That applies to a **static inline** request too — the shape an app's request usually
takes, with no URL or dynamic query to re-resolve. A newly blocked item is
removed and the player is told to retire it if it is the frame on screen.
Restoring items a previous projection removed is the one thing this cannot do:
the device holds only the filtered set that was displayed, so relaxing a policy takes
effect on the next display request rather than retroactively.

Success is reported only after the atomic durable write succeeds *and* the
player returns a matching acknowledgement. A repeated identical set performs no
durable write, so holding the toggle does not amplify flash writes.

A factory reset clears the content policy along with the claim and the device
name, and pushes the default to the player. On the success path the file is
discarded with the subvolume anyway; this is for the rollback path, so a resold
device cannot inherit the previous owner's admission rules. The operator-owned
`blockUnratedCurated` gate survives, because it is device configuration rather
than an owner setting.

The order is **acknowledgement first, then the durable write**. Only values the
current player generation has accepted are ever written or enforced, so a caller
told the update failed is never left with a device that quietly changed its
filtering — and since the file is the only thing a restart restores, a refused
policy cannot come back as the active one after a reboot. If the write fails
after the player accepted, the device keeps its previous policy and reports the
failure; the next reconnect sync re-pushes the stored policy and puts the player
back in step. If the write lands but its directory entry cannot be confirmed
durable even on retry, the reply is `contentPolicyUnavailable` rather than
success — a restart could still revert it, and `ok:true` means saved. That
applies to later reads too: `getContentPolicy` keeps answering
`contentPolicyUnavailable` until a confirmation succeeds, so the owner is never
told the setting is safely saved while its directory entry is unconfirmed. The
factory reset's deletion is made durable the same way.

Error cases: `invalidRequest`, `unsupported`, `contentPolicyUnavailable`.

### getSeriesPlayback

Purpose: read the device-level series-playback override (feral-file/ffos-user#425) — the
one setting that forces every series on this device into a single playback
mode, regardless of what each document asks for.

Request: `{}` — no fields, and a **non-empty request is rejected** with
`invalidRequest` rather than ignored, the same storm-gate reason
`getContentPolicy` rejects one.

```json
{ "ok": true, "seriesPlayback": null, "active": true }
```

```json
{ "ok": true, "seriesPlayback": "first", "active": true }
```

`seriesPlayback` is `null` when no override is set — "follow each document's
own `seriesPlayback`" — or one of `"first"`, `"full"`, `"random"` when an
owner has configured one. `null` is distinguishable from an explicit `"first"`:
the two mean different things (one series item's own intent followed per item,
versus every series on the device forced to its representative).

Unlike `getContentPolicy`, there is no player acknowledgement to check: the
player has no notion of a series to configure, so `active:true` reports only
whether the durable store is readable.

Error cases: `invalidRequest`, `seriesPlaybackUnavailable` (the store could not
be read).

### setSeriesPlayback

Purpose: set or clear the device-level series-playback override.

Request: exactly `{"seriesPlayback": "first" | "full" | "random" | null}`. Any
other argument count, an unrecognized string, or any other JSON type, is
`invalidRequest`.

Unlike `setContentPolicy`, there is no CDP round trip: the player never sees
this setting, so a write either commits durably or it does not — there is no
second, player-held state to reconcile against it.

An accepted change re-displays the currently displayed playlist **only if** it
currently holds a series controld resolved this way (a static `dp1_call`
request with at least one `seriesRegistry` item). The full edition set for every
such series is kept from the request that resolved it, so the re-display narrows
under the new setting without a second catalog call. If nothing currently
displayed went through that resolution this boot — a freshly started process,
or the screen simply shows non-series content — the setting is saved with no
re-display: once a series is narrowed and displayed, the playlist the player holds
carries no marker telling controld a series was ever there, so there is
nothing to re-narrow.

A factory reset clears the series-playback override along with content policy,
the claim, and the device name — the owner's preference must not outlive
their claim.

Error cases: `invalidRequest`, `seriesPlaybackUnavailable` (the durable write
failed, or its directory entry could not be confirmed durable even on retry —
`ok:true` means saved, the same contract `setContentPolicy` holds).

### getAutoUpdate

Purpose: read whether the FF1 installs scheduled OS updates automatically
(feral-file/feral-file#3657). Authorized at the **controller** tier (and
permitted during factory reset, like other read-only status queries).

Request: `{}` — no fields. Any non-empty request is rejected with
`invalidRequest`.

```json
{ "ok": true, "autoUpdate": true }
```

```json
{ "ok": true, "autoUpdate": false }
```

Default is `true` when `/home/feralfile/.state/auto-update` is absent. The same
boolean also rides passively on `player_status.deviceSettings.autoUpdate` (and
direct `checkStatus` replies) as a controld-owned, drop-then-set field: its
presence is the capability signal for clients (older firmware omits the key).

Error cases: `invalidRequest`, `autoUpdateUnavailable` (the durable store could
not be read cleanly at startup and has not yet been repaired by a durable
write).

### setAutoUpdate

Purpose: turn scheduled automatic OS updates on or off on the FF1
(feral-file/feral-file#3657). Authorized at the **owner** tier only; manual
`updateToLatestVersion` remains available when automatic updates are off, and
there is no server-side override.

Request: exactly `{"autoUpdate": true | false}`. Any missing key, extra key, or
non-boolean value is rejected with `invalidRequest`.

Response:

```json
{ "ok": true, "autoUpdate": false }
```

Persistence: atomically written as `"true\n"` or `"false\n"` to
`/home/feralfile/.state/auto-update` (fsynced file + parent directory), read by
both `feral-updater.sh --auto` and `feral-recovery-update.sh`, carried across
full-image updates by `ota-control-state.sh`, and cleared on factory reset
(restoring default `true`).

Error cases: `invalidRequest`, `autoUpdateUnavailable` (the durable write or
parent directory sync failed).

### getMediaHealth

Purpose: read this device's media verdict for every item of the playlist on
screen (feral-file/ffos-user#392, `docs/media-health.md`), so a controller can
show which works play and why one does not. The rows are built from the
player's own item list, so they line up with what the app already displays.

Request: `{}` for the original form (the first 2048 rows, `truncated` past
that), or a **paged** request with any of:

| Field | Type | Rule |
|---|---|---|
| `offset` | integer ≥ 0 | first row to return, among the rows the filter admits |
| `limit` | integer 1–1000 | default 500 |
| `filter` | `"all"` \| `"attention"` | `attention` = `state` broken or suspect, or any `issue`, or `skipped` |

Any other key, type or value is **rejected** with
`{ "ok": false, "status": "error", "error": "invalid request" }` rather than
ignored — the storm gate dedupes query-class commands on type + arguments, so
the argument space must stay bounded (valid pages are bounded by the
playlist's size, the same reason `getContentPolicy` rejects arguments). A
paged reply carries `offset`, `limit`, `matched` (rows the filter admits
across the whole wall) and `nextOffset` (omitted on the last page) beside
`total`; every row keeps its absolute playlist `index`; `castSeq` is the
consistency token — if it changes between pages the wall changed, start
over. Typical use is one request: `{"filter":"attention"}`.

```json
{
  "ok": true,
  "status": "ok",
  "castSeq": 3,
  "total": 2,
  "truncated": false,
  "items": [
    { "index": 0, "id": "a", "title": "Genome #12", "state": "broken",
      "category": "source_missing", "reason": "http_status", "layer": "l0",
      "skipped": true,
      "checkedAt": "2026-11-04T10:00:00Z", "lastObservedAt": "2026-11-04T10:00:00Z",
      "plays": { "ok": 0, "fail": 2 } },
    { "index": 1, "id": "b", "title": "Study", "state": "ok", "skipped": false,
      "checkedAt": "2026-11-04T09:00:00Z", "lastObservedAt": "2026-11-04T13:05:00Z",
      "issue": "play_failed", "issueSince": "2026-11-04T13:05:00Z",
      "nextCheckAt": "2026-11-11T09:00:00Z", "failedPlays": 1,
      "plays": { "ok": 12, "fail": 1 } },
    { "index": 3, "id": "d", "title": "Interface Token", "state": "unknown",
      "skipped": false, "issue": "no_answer",
      "issueSince": "2026-11-06T06:58:51Z", "nextCheckAt": "2026-11-06T07:58:51Z",
      "failedPlays": 1, "plays": { "ok": 0, "fail": 1 } },
    { "index": 2, "id": "c", "title": "Drift", "state": "broken",
      "category": "source_missing", "reason": "http_status", "layer": "l0",
      "skipped": false, "unskipped": "expired",
      "checkedAt": "2026-11-01T10:00:00Z" }
  ]
}
```

`skipped` is whether the player is resolving past the row right now, from
the player's own report of the hint map it holds — the only input for a
"Skip" label; `state` is the last observation and the two differ (an
expired verdict, a replayable source, a player without the contract, a push
not yet received). `unskipped` (`expired` | `replayable` | `player` |
`pending`) says which, and is present only when `state` is `broken` and
`skipped` is false.

`state` is `ok`, `broken`, `suspect` (an L1 render verdict, reported but never
acted on) or `unknown` (never observed). `category` is the closed app-facing
set — `source_missing`, `source_unreachable`, `source_blocked`, `not_media`, `corrupt_file`,
`unsupported`, `render_failed`, `render_blank`, `device_limit` — and `reason`
the detail code beneath it; `layer` says which probe set the state (`l0`,
`play`, `l1`). `castSeq` echoes the player's outcome-ring display sequence when
the player declares the `mediaHealth` contract.

`issue` is the latest real attempt's problem when there is no verdict to say
so — `no_answer`, `dns`, `server_error`, `rate_limited`, `access_denied`,
`play_failed` — a closed set the app renders labels for, present only while
`state` is not `broken`. It complements `state`: an `ok` row with
`rate_limited` plays fine while the host throttles the device's checks.
`checkedAt` is when the current `state` was set — the verdict's age, which a
look that does not change the verdict (a play that fails once, a probe that
only hits a transient error, a render with no evidence) leaves as it was.
`lastObservedAt` is when the device last looked at the source by any means —
a probe attempt, a play outcome, a wall frame, a nightly render — and is the
value to show as "last checked" (never earlier than `checkedAt`; absent for a
source never observed). Row 1 above is a work verified at 09:00 whose play
failed at 13:05: "verified 4 h ago", "last checked 15 min ago", "play failed
15 min ago".
`issueSince` is when the current run of trouble began, `nextCheckAt` when the
device next probes the source on its own schedule (any state) — a play of
the work is judged whenever it plays, so a work with `failedPlays` can
conclude well before `nextCheckAt`; `failedPlays` the failed plays since the last
real success (a verdict at 2, omitted at 0). `servedBy` is the **host** of the fallback
gateway the device loads the work through when the source's own gateway
could not serve it (e.g. `"gateway.pinata.cloud"`), never a URL; absent when the
source's own gateway serves it. An outage writes no issue: the
device only reports a source's problem while it can reach other hosts. See
`docs/media-health.md` for what sets and clears each value. Rows are capped at 2048
(`truncated: true` past that); `total` is the full item count. No source URL
ever appears in a row.

`{ "ok": true, "status": "empty", "items": [], "total": 0 }` when nothing is
on screen. `{ "ok": false, "status": "error", "error": "mediaHealthUnavailable" }`
when the feature is disabled by config or its store could not be opened.

The same verdicts ride every `player_status` notification as the index-aligned
`mediaHealth` array (state, category, reason, layer, skipped, unskipped and
`issue` — the time fields stay here), and every
`displayPlaylist` push carries a controld-owned `mediaHealth` request field
naming the conclusively broken items for the player to skip — a controller
cannot set that field; any value sent is dropped.

### Content policy effect on playlists

`displayPlaylist` takes an optional `contentContext`, whose only valid present
values are `curated` and `personal`; an absent field means `curated`. Present
but empty (`""`) or `null` is **rejected**, not treated as absent: at public
ingress that is a malformed request, and silently widening it into the default
audience would hide the client bug. (Scheduler state persisted before this
field existed omits the key entirely, which stays compatible.)

The device filters the playlist against its policy before displaying:

- A `mature`-labelled item is withheld unless `showMatureContent` is on, or the
  request is `personal` and `strictPersonal` is off.
- An *unrated* item is withheld only from a `curated` request, and only while the
  operator's `blockUnratedCurated` gate is on.
- When any item is removed, the projection's signatures are cleared: the source
  document's signature does not describe the projection. Rating fields
  themselves remain signed in the source.
- When the projection is empty, the request is refused with `contentBlocked`
  (HTTP 422 on the LAN hub, `"error":"contentBlocked"` over the relayer). A
  scheduled **cutover** whose cohort projects empty is different: there is no
  caller to refuse, so the empty list is sent with `retireBlockedCurrent` —
  retiring the frame rather than leaving blocked content on screen because the
  only cohort that could replace it is the one the policy emptied.

**Only `mature` hides anything.** A `contentRating` this build does not
recognize is treated exactly as **unrated** — `general`, an absent rating, and
any other string all take the same path — and a document is never refused for
carrying one (DP-1 §3.3, display-protocol/dp1#52). Nothing is assumed from a
label the daemon cannot interpret, so an unrated item is withheld only by the
operator's `blockUnratedCurated` gate, and an unknown label is withheld on
exactly the same terms.

A `contentRating` of the wrong **type** is different and still fails closed: it
cannot decode as a rating at all, so the playlist is rejected as
`playlistInvalid`. That rejection names the failing field by **JSON pointer
only** — `playlistInvalid: at /items/0/contentRating` — never the offending
value: the underlying validator prints the value whole, and this text is
returned verbatim to LAN and relayer callers. A pointer can still carry a
member name the sender chose, so each one is cut to 256 bytes (ending in
`…`) and at most 10 are named, to keep the reply and the log line small
whatever the body. The
rejection is carried as a typed error to both transports — HTTP 422 on the LAN
hub, `"error":"playlistInvalid"` over the relayer — for inline `dp1_call` and
for fetched `playlistUrl` documents alike. Inline bytes are validated before
they are decoded into typed structures, so a wrong-typed rating
(`"contentRating": 123`) is classified rather than surfacing as a generic
decode failure.

The context survives refresh. When a periodic refresh has to rebuild the source
from player status and that status omits `contentContext` — only a player
predating this feature does — the origin is treated as **unknown** and that
refresh is left unprojected, rather than reclassified as `curated`. Guessing
`curated` would strip the mature items an owner deliberately sent as
`personal`. Such a player has no policy mirror of its own either
(`setContentPolicy` answers `unsupported`).

`retireBlockedCurrent:true` is a narrow daemon-to-player, refresh-only flag. The
player reads it only beside `refresh:true`, so the daemon sends the two together
on every retirement, including ones whose `intent.action` is `now_display`.
Controllers do not send it.

## Player Status Form Inbound Messages

feral-file/feral-file#3597 step 2: a controller may receive a small player
status (a playlist reference and the current item) and read the item list in
pages. The wire contract, including the members every `player_status` body
and `checkStatus` reply now carries (`playlistSummary`, `currentItem`,
`currentItemHealth`), the `itemsDigest` definition and the "cannot fit" rule,
is `docs/ff1-control-v1.md` §9.1. Both commands are controld-owned (never
forwarded to the player), controller tier, and advertised by
`"player_status_summary"` in `control.features`. Implementation:
`commandrouter/statusform.go`, `statusform/`, and the sealing paths in
`controlgate`.

Their refusals follow the step 2 design rather than the object-shaped error
recommended below: `{"ok": false, "error": "<code>", …}` with a string code,
the shape ff-app implements against.

### setStatusForm

Purpose: opt this controller in (or out) of the summary form of its sealed
`player_status` copies and its `checkStatus` replies.

Request: exactly `{"playerStatus": "summary" | "full"}`, in a sealed request.

```json
{ "ok": true, "playerStatus": "summary", "ttlSeconds": 3600 }
```

The opt-in is held in memory for the sending `ctl` only, lapses after
`ttlSeconds` unless renewed and on a daemon restart, and `"full"` cancels it.
It changes nothing for other controllers or for plaintext copies.

Error cases: `invalid_request`, `sealed_request_required` (plaintext has no
controller to apply it to), `unavailable` (control protocol off). Each also
carries a human-readable `message`.

### getPlaylistItems

Purpose: read the list the summary form leaves out, one page at a time,
for the list identified by `itemsDigest`.

Request: `{"itemsDigest": "<43 chars>", "offset"?: int ≥ 0, "limit"?: int,
"form"?: "items" | "ids"}`. `limit` is 1–100 for `items` (the default form)
and 1–5000 for `ids`, defaulting to the maximum. Anything else is
`invalid_request`: the argument space stays bounded because the storm gate
dedupes this query tier command on type + arguments.

```json
{ "ok": true, "itemsDigest": "…", "itemIdsDigest": "…", "itemCount": 1728,
  "offset": 0, "items": [ … ], "mediaHealth": [ … ], "healthRevision": 17 }
```

`items` entries have `source` blanked, like `player_status`; a page holds at
most 256 KiB of items but always at least one, so continue from
`offset + items.length`. An `offset` past the end returns an empty page
with `offset` clamped to `itemCount`. `mediaHealth` is index-aligned with
`items` and is omitted when the device has no verdicts (and on an empty
page). `form: "ids"` returns `"ids"` instead (`null` for an item without an
id) and no health.

Neither command is served while a factory reset is staged (unlike
`getMediaHealth`): the screen then shows the reset narration, not a
playlist.

A digest that is not the current list's is
`{"ok": false, "error": "stale_playlist", "itemsDigest": "<current>", "itemIdsDigest": "<current>", "itemCount": n}`
(`null`, `null` and `0` when nothing is playing): start again from the new
`itemsDigest`. An unchanged `itemIdsDigest` means the same works in the same
order with rotated sources, so rows already shown stay valid while they are
re-read (spec §9.1).

## Response Shape Recommendation for New Inbound Commands

Existing commands keep current behavior unless changed intentionally. New
controller-visible command families should use explicit RPC success/error
responses:

```json
{
  "type": "RPC",
  "messageID": "same-as-inbound",
  "message": {
    "ok": false,
    "error": {
      "code": "invalid_request",
      "message": "human-readable sanitized detail",
      "retryable": false
    }
  }
}
```

Rules:

- Echo the inbound `messageID`.
- Use stable `error.code` values for client behavior.
- Keep `error.message` sanitized; do not include API keys, browser session
  tokens, DP1 playlist content, or raw decrypted mint payloads.
- Treat unknown fields in `request` as forward-compatible unless the command
  has a security reason to reject them.
- Make commands idempotent when relayer delivery can be retried.

## Security Notes

- `ff-controller` inbound messages are user/client controlled; validate type,
  bounds, and required fields before side effects.
- The current command envelope can contain secrets such as `uploadLogs.apiKey`;
  avoid full-payload logs.
- Mint-pairing approval messages must never include raw browser session tokens.
- **Item sources** (which can be signed URLs carrying credentials) are
  blanked on the **broadcast** that describes the display (`player_status`),
  and `getRecentlyPlayed` returns a bounded label snapshot without them.
  They are not secret from a controller-tier caller. These surfaces carry
  them:
  - **`checkStatus` (reply).** A direct `checkStatus` is answered with the
    player's own status: the full `playlist` and every `items[].source`.
    controld sanitizes only the showing key and the outcome ring. This is the
    widest surface: everything on screen.
  - **`getOfflineCacheStatus` (reply).** The source of each work someone asked
    to keep.
  - **`offline_cache_status` (notification).** Each kept work's source,
    pushed to every connected controller and every local hub WebSocket client.
  - **`downloadPlaylistItem` with `displayed` (reply).** The source of the one
    on-screen work the caller asked to keep. That is a subset of what
    `checkStatus` already returns, so this selector widens nothing.

  `checkStatus`, `getOfflineCacheStatus` and `downloadPlaylistItem` are
  controller tier, so on the device's own network they are in the LAN-open
  plaintext set (§7.2 of `docs/ff1-control-v1.md`). Anyone there can read the
  sources of whatever is on display. A change that needs sources to stay
  secret from that set has to close all four surfaces, starting with
  `checkStatus`.
- DP1 feed URLs are allowed in `displayPlaylist`, but DP1 playlist content must
  not be sent to `ff-controller` as part of mint approval.
- Device-control commands with destructive side effects (`shutdown`, `reboot`,
  `factoryReset`, `updateToLatestVersion`, `sshAccess`) should remain explicit
  command names with narrow request bodies.
- The LAN hub serves local sources only (`lan_only` otherwise). With the
  control protocol on, plaintext on it is limited to the LAN-open set
  (controller tier) in every state, plus `showPairingQRCode` before an
  owner exists, and to nothing once the owner closes the switch; see
  "Plaintext policy" above. Relay v2 admits one plaintext request, the
  exact "show your code" form of `showPairingQRCode`, before an owner
  exists. With the protocol off (no control state and
  `control.enabled` false) the hub admits every command from a local
  source, as before the protocol.
