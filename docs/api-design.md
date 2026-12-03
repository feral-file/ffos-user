# API and Protocol Direction

This document defines the canonical API and protocol design direction for `ffos-user`.
Agents should treat these rules as stable constraints when adding, changing, or removing any interface.

## FF1 log streaming

`feral-controld` mirrors its emitted zap records to the public FF1 Cloudflare
Pipeline Stream documented by the sibling `ff-logging` repository. Records use
service `feral-controld` and the hostname-backed FF1 device ID. The optional
`logStreaming.sampleRate` configures `feral-controld`, while
`logStreaming.playerSampleRate` independently configures player sessions.
Each value is evaluated once per log session, defaults to `1` when absent, and
uses `0` to disable that service's remote delivery. The browser always hands
complete player sessions to controld, so fractional values are never
multiplied by a second client-side sampling decision.

A log session ends after five seconds without a record or after one minute of
continuous records, whichever happens first. Every record carries the shared
session ID in `context.session_id`. Routine heartbeat, ping/pong, and unchanged
status-poll messages must not be logged because they would join otherwise
independent activity into artificial long-running sessions.

The public stream receives the stable log message, logger name, device ID, and
session context, but not arbitrary zap fields. Those fields can contain signed
URLs, Wi-Fi identifiers, MAC addresses, and command payloads, so they remain in
the local journal. Message sanitization strips URL credentials/query strings
and recognizable credential assignments before upload.

The bundled player posts its already-sessionized records to
`POST http://127.0.0.1:1111/api/logs`. The route accepts only loopback requests
with Origin `http://127.0.0.1:8080`, validates the narrow browser payload, and
overwrites `service`, `device_id`, and `environment` before forwarding it to
Cloudflare. The browser session ID is replaced with a stable opaque digest, so
browser-controlled context never enters the public stream. Trace and debug
records remain local; remote player delivery starts at Info. The browser
therefore owns neither trusted attribution nor public Cloudflare credentials
and does not depend on public Cloudflare CORS configuration.

---

## Version posture

The registries and wire shapes below document the deployed interfaces.
Controller authorization is [`ff1-control-v1.md`](ff1-control-v1.md)
(feral-file#3551), the normative contract: an `ff1Envelope` carries a
controller's signed and encrypted request on the LAN hub, the legacy topic
relayer and relay v2 (both of its channels) alike, and the per-state plaintext policy
(§7.2) decides what each route admits without one. The earlier MQTT/mTLS
"FF1 communication API v2" drafts are deleted; nothing implemented them.
`feral-controld` is the only runtime external-control owner and owns setup
and recovery UX in-process (see [`architecture.md`](architecture.md), "The
setupd merge"). mDNS is discovery, never proof of identity or authority.

A paired website using a display grant can send sealed `getDeviceStatus` with
`req: {}` in the signed claims over relay v2. Its sealed reply contains only
`res: {"screenRotation":"portrait"}` (one of `landscape`, `portrait`,
`landscapeReverse`, or `portraitReverse`). See the
[display-grant authorization rules](ff1-control-v1.md#57-display-grants).

---

## D-Bus Naming and Versioning Conventions

### Bus name pattern

```
com.feralfile.<service>
```

Examples:
- `com.feralfile.controld`
- `com.feralfile.sysmonitord`
- `com.feralfile.watchdog`

### Object path pattern

```
/com/feralfile/<service>
```

Examples:
- `/com/feralfile/controld`
- `/com/feralfile/sysmonitord`

### Interface pattern

```
com.feralfile.<service>
```

Or, for logical grouping within a service:

```
com.feralfile.<service>.<category>
```

Example: `com.feralfile.controld.general` (controld's general-purpose RPC interface).

### Versioning

There is currently no version suffix in any D-Bus name. Adding a version suffix (e.g. `com.feralfile.controld.v2`) is the correct escape hatch if a breaking change cannot be avoided. Do not break existing names in place. If a version bump is needed, keep the old interface active until all callers are updated and deployed together.

### Complete interface registry

| Bus name | Object path | Interface | Type | Members |
|---|---|---|---|---|
| `com.feralfile.controld` | — | — | Bus name only (no exported RPCs) | — |
| `com.feralfile.controld` | `/com/feralfile/controld` | `com.feralfile.controld` | Signal emitter | `cdp_stuck` (ffos-user#356) |
| `com.feralfile.sysmonitord` | `/com/feralfile/sysmonitord` | `com.feralfile.sysmonitord` | RPC | `GetConnectivityStatus(refresh bool) → (bool, error)`, `GetSysMetrics() → (*SysDBusMetrics, error)` |
| `com.feralfile.sysmonitord` | `/com/feralfile/sysmonitord` | `com.feralfile.sysmonitord` | Signal emitter | `sysmetrics`, `connectivity_change`, `sysevent` |
| `com.feralfile.watchdog` | — | — | Bus name only (no exported RPCs or signals) | — |

Before the setupd merge, `feral-controld` exported a `GetRelayerTopicID` RPC and emitted `show_pairing_qr_code` / `factory_reset` / `system_update` / `upload_logs` / `upload_logs_with_bundle` signals to `feral-setupd` on its own bus. Those handlers are now in-process inside `feral-controld`, so it exports no RPCs and emits none of those legacy signals. Its `dbus` package holds the inbound `com.feralfile.sysmonitord` constants it consumes, plus (ffos-user#356) its own outbound `cdp_stuck` — the first signal `feral-controld` emits since the setupd merge. `feral-watchdog` consumes `cdp_stuck` the same way it consumes sysmonitord's signals: by duplicating the member-name string locally, since the two are separate Go modules and neither imports the other's `dbus`-equivalent package. `cdp_stuck` is report-only — see architecture.md invariant 12 — `feral-controld` must never itself restart `chromium-kiosk.service` or reboot.

---

## Request and Response Schema Rules

### D-Bus RPC

- Methods return typed Go values plus `*dbus.Error` as the final return value.
- A nil `dbus.Error` means success. A non-nil `dbus.Error` means failure; the error message is a human-readable string.
- Callers must treat an error response as a signal to retry, fall back, or log — not silently ignore.
- Boolean parameters that control behavior (e.g. `refresh bool` on `GetConnectivityStatus`) should be explicit positional args, not buried in a map.

### D-Bus Signals

Signals carry either:
- A single primitive value (e.g. `connectivity_change` carries a single `bool`; so does `cdp_stuck` — `true` when feral-controld's CDP page-target dial has been stuck for `cdphealth.StuckThreshold` and re-affirmed every threshold while it stays stuck, `false` the moment it reconnects and re-confirmed every threshold while it stays healthy)
- A JSON-serialized byte slice for structured data (e.g. `sysmetrics` carries `[]byte` which is a JSON-encoded metrics struct)

A daemon whose match rule covers the `/com/feralfile` path namespace also receives the signals it emits itself: godbus skips a client's own signals by comparing the sender's unique name with the name from `NameAcquired`, which is the well-known name once `RequestName` succeeds, so the skip never matches. Signal handlers must drop payloads on their own object path before logging or dispatching them (feral-controld's mediator does this for `/com/feralfile/controld`).

Do not add ad-hoc fields to signal bodies without updating all consumers. Prefer the byte-slice JSON pattern for structured payloads so the schema can evolve with additive fields.

### Current-v1 relayer WebSocket protocol

All messages are JSON. The message envelope is:

**Inbound (device receives from relayer):**
```json
{
  "messageID": "system" | "<arbitrary-id>",
  "message": {
    "command": "<command-type>",
    "request": { "<key>": <value> }
  }
}
```

- `messageID == "system"`: a system message. The `message.topicID` field, if present, must be saved to state; on the first (empty → non-empty) assignment the mediator also fires the topic observer that re-triggers the auto-claim flow. (The BLE-era `GetRelayerTopicID` RPC and its pending callers are retired — the topic is consumed in-process.)
- Any other `messageID`: a command message. Route to `commandrouter`.

**Outbound (device sends to relayer):**
```json
{
  "type": "<response-type>",
  "messageID": "<echoed-from-request>",
  "message": <any>
}
```

**Relayer reconnect diagnosis:** transient network errors use a randomized 1–5 second retry delay. Server-busy errors (HTTP 429/5xx or connection refused) use 10–60 seconds to reduce pressure on an unavailable endpoint. Unclassified errors also use 10–60 seconds, returning after the eleventh failed attempt; permanent errors stop immediately. The LAN relayer fields report socket state, not a changed recovery policy. A faster first retry for unclassified errors remains unvalidated: capture the actual dial/read error during a failed installation and test recovery against both a brief link interruption and a busy endpoint before reducing this delay.

**Relayer keepalive control messages:**
- `controld` sends both a transport-level WebSocket `Ping` frame and an application-level `{"type":"ping"}` message on the relayer WebSocket.
- The relayer should reply to the transport ping with a WebSocket `Pong` frame and to the application ping with `{"type":"pong"}` once the new keepalive path is deployed.
- During rollout, either pong path may keep the connection alive so older relayer builds do not time out before the protocol upgrade lands.
- `pong` is handled internally by `relayer` and is not dispatched to `commandrouter` or command handlers.

**Command routing logic (inside controld):**
- If `Command.DeviceCtlCommand()` returns true → route to the device executor (`devicectl`).
- If `command == "startMintPairingSession"` → handle inside `feral-controld`
  as a commandrouter pre-CDP special case that creates or reuses the Mint
  Pairing Broker session and drives the player overlay through
  `mintPairingDisplay`.
- If `command == "joinMintPairingChannel"` → handle inside `feral-controld`
  as a commandrouter pre-CDP special case that joins a site-created Mint
  Pairing Broker channel on the device's configured broker; no overlay is
  painted for it (see `docs/controld-inbound-controller-messages.md`).
- If `command == "mintPairingApprovalDecision"` → handle inside
  `feral-controld` as a commandrouter pre-CDP special case that validates and
  completes a pending browser-session approval request.
- If `command` is one of `downloadPlaylistItem`, `downloadPlaylist`,
  `clearPlaylistItemCache`, `clearPlaylistCache`, or `getOfflineCacheStatus`
  → handle inside `feral-controld` as a commandrouter pre-CDP special case
  that drives the `offlinecache` package (offline artwork download/clear/
  status for every cacheable item class — software via headless Chromium,
  plain media/unknown single-file items via direct HTTP download; only
  live/HLS streaming sources are excluded; never forwarded to the
  player). See `docs/controld-inbound-controller-messages.md`'s "Offline
  Artwork Caching Inbound Messages" section and
  `docs/offline-artwork-capture.md` for the full command/notification
  contract and on-disk design.
- Otherwise → route to Chromium via CDP (`Runtime.evaluate`).

On `checkStatus` replies, the command router removes noncanonical
`deviceSettings.showingKey` values before both LAN and relayer responses.
This shares the UUID rule used by `player_status` notifications: older player
identities may contain signed source URLs. Other direct-response fields and
the player's envelope remain intact; the reply is not projected through the
lightweight notification schema.

**Device-control relayer commands**

The following command names are routed to `devicectl` and use the standard relayer/hub envelope (`command` plus `request`):

| Command | Request fields | Notes |
|---|---|---|
| `dragGesture` | `cursorOffsets` | Array of `{dx, dy}` step deltas. |
| `tapGesture` | `button` | `button` selects left, right, or middle; missing or empty defaults to left. |
| `doubleTapGesture` | `button` | Same button selection as `tapGesture`. |
| `longPressGesture` | `button` | Same button selection as `tapGesture`. |
| `clickAndDragGesture` | `cursorOffsets` | Press, then move. Consecutive batches are one drag: the button stays down across them and is released 600 ms after the last (longer than a relay round trip), or at once by another gesture. A failed batch or release closes the input connection, which releases the button in the player. Batches are capped at 16 offsets to keep a single request from monopolizing the executor. |
| `zoomGesture` | `scaleSteps` | Array of positive float scale factors. The executor dispatches non-Ctrl `mouseWheel` input at the current cursor anchor so Chromium does not apply browser/page zoom. |
| `setSleepSchedule` | `enabled`, optional `sleepTime`, `wakeTime` (HH:MM), optional `days` | Persists the FF1 sleep/wake window plus active weekdays and enables or disables automatic transitions. See the active-days contract below. |
| `sleepNow` | — | Manual override toward sleep until the next schedule boundary (when the schedule is enabled). |
| `wakeNow` | — | Manual override toward awake until the next schedule boundary (when the schedule is enabled). |
| `setDeviceName` | `name` (required, non-null string) | Sets the owner-visible label for this unit. `""` clears it. See the device-name contract below. |

`devicectl` also exposes two device-control commands for panel control over DDC/CI via `ddcutil`: `ddcPanelControl` (set brightness, contrast, speaker volume, mute, or power using a single JSON request body that selects the action) and `ddcPanelStatus` (query the same VCPs and return a structured status object). Both share the standard relayer/hub envelope; detailed field shapes live alongside the executor in `devicectl/ddc.go`.

**Device name (contract):** `setDeviceName` stores an owner-chosen label in `/home/feralfile/.state/device-name.json`. It is a **display label, never an identity**: the hostname stays the device's serial and remains the value advertised as mDNS TXT `id`, the key the pairing app, registry, telemetry, and owner-contact record all resolve on. `name` is **required and must not be null** — `{}`, `null`, and `{"name":null}` are rejected as invalid arguments, because an incomplete controller request must not silently erase a label; an **explicit empty string is the supported clear**, after which the unit falls back to its serial. The stored value is normalized before it is written: control characters become a space, formatting characters (zero-width, bidi overrides and isolates, BOM, line/paragraph separators) are removed, whitespace is collapsed, and the result is truncated to **32 runes** with no ellipsis. The success response and the mDNS/status values all carry the **stored** form, not the caller's input, so a controller must read the reply rather than echo what it sent. The name reaches controllers two ways: **mDNS**, where a change forces a Stop+Start re-registration (TXT is published once at Register time) and where an empty name resolves back to the serial rather than dropping the `name` key — the DNS-SD **service-instance** label is bounded separately and falls back to the serial when the name exceeds 63 octets **or contains a dot or a backslash** (RFC 6763 §4.3 makes the instance name a single DNS label, and the zeroconf library does no escaping, so both DNS presentation-format metacharacters are live: consecutive dots would produce an empty label that silently kills every mDNS response while registration still reports success, a trailing backslash would escape the label separator and publish the record outside the browsed service type, and `\DDD` would be consumed as a decimal escape advertising a different label than stored; a serial containing either character falls through to a literal `FF1`), while TXT carries the full name; and **`device_status.message.deviceName`**, which is **always present on firmware that supports the command** (empty string when unnamed) and absent on older firmware, making its presence the capability gate a controller should use to decide whether to offer renaming. Mutations are serialized with **factory reset**, which clears the record: a rename admitted before a reset staged itself is rejected once the reset latches, so a rolled-back reset cannot retain the previous owner's label.

**Sleep schedule vs. FFP panel power (contract):** `setSleepSchedule`, `sleepNow`, and `wakeNow` apply **FF1 player sleep mode** over CDP **synchronously** for the purpose of command success: if the handler returns success, the player has been asked to enter or leave sleep mode on that request path. **FFP panel power** (DDC standby / on) is aligned **asynchronously** in a dedicated worker so slow or flaky `ddcutil` calls do not block relayer or hub deadlines. DDC failures are **best-effort** (logged; command success is still possible). Rapid sleep/wake transitions are **coalesced** so an older in-flight DDC call cannot overwrite a newer intended state. **`device_status.message.sleepSchedule`** (and the `sleepSchedule` object returned on these commands) reflects the **schedule and player sleep intent**; **DDC-derived fields** (for example from `ddcPanelStatus`) may **temporarily disagree** until alignment completes (**eventual consistency**). **`device_status` refresh** after a transition may run before DDC finishes, so consumers must not assume panel power and player sleep mode flip in the same notification. On **process exit**, `feral-controld` does **not** wait for queued or in-flight DDC alignment work.

**Display requests while asleep (contract):** a `displayPlaylist` or `displayDefaultPlaylist` that arrives from a controller (the LAN hub or the relayer) while the player is asleep first applies the `wakeNow` override, then displays; the wake expires at the next schedule boundary like any manual override, and a wake that fails fails the request. Pushes the device originates itself (`displayAt` cutovers from the playlist scheduler, OOM-recovery re-displays) do not wake a sleeping player. Before this contract a controller's display request was accepted with `ok: true` and reached a page parked on `/sleep`, so the screen did not change.

**Sleep schedule active days (contract):** `setSleepSchedule` accepts an optional `days` array of lowercase three-letter weekday tokens (`sun`, `mon`, `tue`, `wed`, `thu`, `fri`, `sat`; matching is case- and whitespace-insensitive, duplicates are dropped, and the stored list is canonicalized Sunday-first). On days **in** the selection the panel follows the normal wake/sleep window; on days **not** in the selection the panel sleeps for the **entire civil day** (so deselecting Sat and Sun sleeps at Friday's sleep time and wakes at Monday's wake time). Field semantics on `setSleepSchedule`: **omitted or `null` `days` preserves the currently stored selection** (same preserve-when-absent rule as empty `sleepTime` / `wakeTime`); an **explicit empty array is rejected** as invalid arguments (a schedule with no awake day is not representable); a **full seven-day selection normalizes back to omitted**, which also means the pre-days record shape (no `days` key) is exactly the every-day schedule, so older apps and older firmware interoperate without migration (older firmware ignores the unknown key). **Manual overrides are day-blind:** `sleepNow` / `wakeNow` expire at the next clock occurrence of the opposite schedule boundary regardless of day selection — for example `wakeNow` on an unselected Saturday lasts until Saturday's sleep time, not until Monday — after which the day-aware schedule resumes.

Successful `setSleepSchedule`, `sleepNow`, and `wakeNow` responses include `{"ok": true, "sleepSchedule": { ... }}` where `sleepSchedule` matches `sleepschedule.Status` JSON: `enabled` (bool), `sleepTime` / `wakeTime` (HH:MM strings), optional `days` (canonicalized weekday tokens; omitted means every day), `currentState` (`awake` | `sleeping`), optional `overrideState`, optional `overrideUntil` / `nextTransitionAt` (RFC3339 timestamps when present). The same object shape appears under `device_status.message.sleepSchedule` when the schedule file is readable (omitted when the file is missing or unreadable without blocking status).

**Command type constants** are defined in `components/feral-controld/commands/types.go`. New remote commands must be added there with a corresponding entry in `deviceCtlCommands` if they require executor handling.

The `runNetworkDiagnostics` command runs the netlog diagnosis ladder once on demand and replies synchronously with the classification and per-rung evidence (link → lease/gateway → DNS configured-vs-public → TCP 443 backend+neutral → captive-portal 204; see [`wan-outage-observability.md`](wan-outage-observability.md) stage 2c and the field reference in [`controld-inbound-controller-messages.md`](controld-inbound-controller-messages.md)). A full pass worst-cases at ~16 s (bounded at 25 s in the executor, inside the hub's 30 s write deadline); the storm gate caps it at the disruptive tier and dedupes identical in-flight requests into one shared run. It observes only — it never feeds recovery decisions.

The `uploadLogs` command accepts `userId`, `apiKey`, and `title`, plus optional `supportBundleID` or `support_bundle_id` (the camelCase form wins when both are present). `feral-controld` performs the upload **in-process** (the feral-setupd `log_uploader.rs` flow ported into `devicectl/loguploader.go` — no D-Bus signal is emitted; the retired `upload_logs` / `upload_logs_with_bundle` signals no longer exist). The command ACKs as soon as the upload is scheduled; a detached worker then zips the device logs and submits them through the v2 pre-sign API (JSON pre-sign request returning a pre-signed S3 URL, then an `application/zip` PUT), bounded by a 10-minute budget and single-flighted so a duplicate command while an upload is running is ACKed and ignored. `userId`/`title` are validated for parity with the old contract but unused by the v2 API; upload failures are logged on-device, not surfaced to the caller.

The `startMintPairingSession` command is a controller-to-controld request to create one Mint Pairing Broker channel and display its pairing code through the player overlay via CDP command `mintPairingDisplay`. The command returns explicit `RPC` payloads with `ok`, `status`, `channelID`, `pairingCode`, and `expiresAt` on success; failures return `ok: false` with `error.code`. If a non-expired session is already active, it returns `already_started` and re-displays the same code. The broker short code is intentionally visible; raw browser session tokens are not. Any terminal pairing state hides the overlay so the bundled local player continues normal artwork playback. Shutdown cleanup is bounded within `feral-controld`'s process-level forced-exit window, so late terminal delivery is explicitly best-effort once that internal budget is exhausted.

The `mintPairingApprovalDecision` command is a controller-to-controld approval response for browser-session mint pairing. It is handled inside `feral-controld`, not forwarded to Chromium. Success and validation failures both return explicit `RPC` payloads with `ok`, `status` or `error.code`, and `approvalRequestID` where available. An approval may carry optional `keepPaired: true`, which asks for an owner-kept browser session: `feral-controld` requests `persistent: true` from `ff-relayer` with no `expiresInSeconds` and ignores the browser's `requestedExpiresInSeconds`. That request is made only for a requester whose mint request declared `supportsPersistentSessions`; one that did not cannot parse a session without an expiry, so its `keepPaired` approval is minted as a timed session at the 86400 s maximum and reported to the controller as `lifetime: "timed_fallback_requester"` on the approval outcome. The delivered session's persistence and expiry follow the relayer's answer, not the request: `persistent: true` with a null `expiresAt` when the relayer mints the kept session — it then ends when the owner removes the site, not on a clock — or an ordinary timed session with a real `expiresAt` when the relayer does not honor `persistent`, delivered as the timed session it is rather than re-labelled as kept. Without the flag the controld-owned TTL policy applies (default 3600 s, floor 90 s, cap 86400 s). Raw browser session tokens and DP1 playlist content must never appear in this command or in `mint_pairing_approval_request` / `mint_pairing_approval_outcome` relayer messages.

**Outbound notifications (`feral-controld`):** The device periodically pushes status notifications over the relayer WebSocket and local hub clients with an envelope that includes `notification_type` and a structured `message`. Mint-pairing approval notifications are relayer-only because the controller/mobile approval UI is reached through the relayer topic, not through the trusted-local hub socket. At minimum:

- `player_status` — playback/UI state from Chromium via CDP `checkStatus` (display command, playlist, pause, etc.). This is not a substitute for hardware or OS-level facts. It now includes a numeric `renderStatus` beside `index` so consumers can branch on stable render outcome codes: `0` pending, `1` loading, `2` ready, `3` failed. `renderStatus` is the authoritative artwork render outcome and should be forwarded unchanged by controller relays and notifications. It also carries an optional controld-owned `signatureStatus` (`valid|invalid|unsigned`, feral-file/ffos-user#307): the DP-1 signature verdict of the playlist controld last pushed, attached only when the reply identifies the playlist controld last pushed to the player with a verdict — by `playlist.id` when both sides carry one (a document republished at the same URL is a different document and never inherits), by `playlistURL` only when either side lacks an id —, and omitted otherwise (player-fetched default playlist, the offline cached-copy fallback — which also clears any earlier verdict for the same URL —, a display request from before this process started, verification disabled). A displayAt-deferred display request parks its verdict as pending until the scheduler's cutover push proves the cohort reached the screen; until then the still-showing playlist keeps its own annotation. Every producer that replaces the schedule restages pending (the refresher's future-only path included), and a scheduled document without a verdict is staged as "unverified" so its promotion clears the field rather than inheriting the previous document's. The refresher's soft refresh (`refresh: true`) may leave the previous item on screen after the player accepts, so it never attests on acceptance: the annotation is kept when the verdict is unchanged; when the two documents' ids differ and the verdict changed, the slot becomes id-only (a reply naming the old id still matches, a URL-only reply no longer does) and stays so across any later soft refresh until a force display or cutover; otherwise it is cleared. Every refresh that replaces the scheduler's cache — future-only or with an active cohort — restages the pending verdict to the document the schedule now holds. Player-owned replacement — any player-session generation bump (CDP reconnect, navigation, stamp mismatch), cleared synchronously inside the bump so the very status round that detected it cannot re-attest, or an accepted `displayDefaultPlaylist` — clears the attested verdict too, preserving a parked schedule verdict that the re-push promotes again. Every producer that can replace the screen (display, refresher, scheduler cutover, the claim-time default-playlist push) invalidates the slot immediately before its CDP send and publishes only after the accepted reply, so the window in which the player already shows the new document but controld has not yet judged the reply is an omission, never a stale claim; and publication is fenced on the player-session generation, so a reply that arrives after the page was replaced publishes nothing. The field is controld-owned: any `signatureStatus` a player reply carries is discarded before annotation. Absent means "not verified", never "unsigned". It also carries a controld-owned `overlay` object (issue #381; #388, #389) on both `player_status` notifications and direct `checkStatus` replies: `{owner, state, channelId?, pairingCode?, expiresAt?}`. `owner` is `mint` or `setup` — whichever painter of the shared overlay controller currently owns the screen — and `state` is that painter's own state name (`pairing_code` | `request_received` | `creating_token` for mint; setupui's narration state, `claim_qr` among others, for setup). The mint identifiers are set only for `owner: mint`, and `pairingCode`/`expiresAt` only while `state` is `pairing_code`. The whole object is omitted when nothing is showing; there is never a `hidden` state. Like `signatureStatus`, any `overlay` a player reply carries is discarded before annotation. It also carries a controld-owned `mediaHealth` array (feral-file/ffos-user#392, `docs/media-health.md`), index-aligned with `items`: `{"state":"ok","skipped":false}`, `{"state":"unknown",…}`, `{"state":"broken","category":"…","reason":"…","layer":"l0"|"play","skipped":true|false,"unskipped"?:"expired"|"replayable"|"player"|"pending"}` or `{"state":"suspect","category":"render_blank","layer":"l1",…}` — `state` is this device's last observation of the item, from its media observation store; `skipped` is whether the player is resolving past it right now, from the player's own report of the hint map it holds (the two differ: an expired verdict, a replayable source, a player without the contract, a push not yet received — `unskipped` names which when a broken item is not skipped). A controller's "Skip" label comes from `skipped`, never from `state`. Nothing else per item (no timestamps, counters or URLs; `getMediaHealth` carries those). Omitted when the feature is disabled or the lookup fails; any `mediaHealth` a player reply carries is discarded. The player's raw `outcomes` ring and `skippedIndices` (the `mediaHealth` player contract's per-item play outcomes and its hint-skipped indices) are consumed by the daemon and stripped from the notification and from direct `checkStatus` replies alike. Every body and `checkStatus` reply also carries the controld-owned `playlistSummary` (`id`, `itemCount`, `itemsDigest` over ids and sources, `itemIdsDigest` over ids alone so a rotated signed source does not read as a new list, `healthRevision`; `null` when nothing plays), `currentItem` and `currentItemHealth` (feral-file/feral-file#3597 step 2, `docs/ff1-control-v1.md` §9.1). The **summary form** is that body without `items`, `mediaHealth` and `playlist`: a sealed controller that opted in with `setStatusForm` receives it in its own copies and replies (chosen per controller at seal time, in `controlgate`, never by a second producer), the list is read with `getPlaylistItems` keyed by `itemsDigest`, and a **sealed** copy or reply whose full body would not fit one 4 MiB message once sealed (`statusform.MaxSealedNotificationBodyBytes`, about 3 MiB, for a notification, which is JWE only; `statusform.MaxSealedReplyBodyBytes`, about 2.25 MiB, for a reply, which is JWS inside JWE) carries the summary form, opted in or not, since it would otherwise never arrive. Plaintext copies and replies are never changed: the device sets no outbound bound on them, and released apps and ff-cli read their full list. The opt-in is in memory with a one-hour expiry, so a downgraded app that never renews returns to the full form on its own; a new summary member must be added to both forms, and a new list-sized member must be added to the summary projection (`statusform.Summary`, `status.SummaryForm`, pinned together by a test).
  Current composition fields and their typed relay contract: [player composition status](player-composition-status.md).
- `device_status` — device-oriented fields assembled by `status.DeviceStatus.GetStatus` (screen rotation, Wi‑Fi name, installed/latest version, volume, feature toggles, MAC info, best-effort `displayURL`, optional `sleepSchedule`, the always-present `deviceName` (empty when unnamed; see the device-name contract above), and the optional additive `lastOutage` summary `{start, end, class, count24h}` from the netlog flight recorder — attached inside `GetStatus` so the pushed feed and the pulled `getDeviceStatus` reply carry the same object; omitted until an outage has closed since process start, not persisted across restarts). The `displayURL` field is the top-level URL of the sole Chromium **page** debug target (DevTools `/json`), when exactly one such target exists; it is omitted when the URL cannot be resolved. Consumers that previously read a Chrome document URL from player payloads should use `device_status.message.displayURL` instead. When present, `sleepSchedule` follows the same **sleep vs. DDC** eventual-consistency rules as the `setSleepSchedule` / `sleepNow` / `wakeNow` contract above.
- `mint_pairing_approval_request` — browser-session mint request details sent to controller/mobile approval UI, including browser information and the E2EE challenge.
- `mint_pairing_approval_outcome` — terminal mint-pairing result used to clear controller/mobile approval UI.

### LAN hub HTTP surface (port 1111)

`feral-controld`'s `hub` package binds `0.0.0.0:1111`. The listener is up unconditionally when `enableHub` is set (default on) — it is the BLE-replacement LAN recovery channel, not an optional feature. Every route is registered through one shared middleware (`hub/middleware.go`) that applies an in-flight storm cap (HTTP `429` over `MAX_INFLIGHT_REQUESTS = 64`) and per-request logging. That middleware is the single chokepoint for authorization too. It serves **local sources only** (`hub/localsource.go`): a request from any other source, on every route, gets `403 {"error":{"code":"lan_only"}}` (loopback, RFC 1918, `169.254/16`, `fe80::/10`, `fc00::/7`, CGNAT `100.64/10` for Tailscale, or on-link to an interface prefix read per request; `docs/ff1-control-v1.md` §7.2). With the control protocol on (feral-file#3551), `/api/cast` plaintext is limited to the LAN-open set (the controller tier: what the next command can undo), plus `showPairingQRCode` before an owner exists, and to nothing once the owner closes the LAN switch (`setLanControl`); owner-tier commands need an owner's envelope. Refusals are `403 {"error":{"code":"enrollment_required"}}`. Within the LAN-open set the hub stays **unauthenticated** by design (see `docs/architecture.md` "Deliberately-open LAN surface").

| Route | Method | Purpose |
|---|---|---|
| `/api/cast` | POST | Same JSON command envelope as the relayer (`command` + `request`); routed through the same `commandrouter`, including the pre-CDP mint-pairing commands. Non-POST → `405`. A per-command token-bucket gate inside `commandrouter` can additionally return `429`. |
| `/api/status` | GET | LEGACY device/setup status JSON (below), `contract: "1"`. Kept for transitional tooling; not the pairing surface. Non-GET → `405`. |
| `/api/v2/status` | GET | The LAN **pairing** surface: identical payload, `contract: "2"`. The versioned route is the firmware gate — old firmware 404s here (and advertises no `api` mDNS TXT key), which is how the app tells LAN-pairable devices from old ones. Non-GET → `405`. |
| `/api/screenshot` | GET | PNG of the active Cage output, including artwork and device UI. Optional `width` and `height` query parameters define an aspect-ratio-preserving bounding box. Browser-originated requests are rejected. With the control protocol on (feral-file#3551, `docs/ff1-control-v1.md` §7.2): `403 {"error":{"code":"enrollment_required"}}` in every state but `legacy`; in `legacy`, `403 {"error":{"code":"screen_protected"}}` while a first-owner invitation is live, re-checked after the capture (an invitation minted during it discards the image). Non-GET → `405`. |
| `/api/notification` | GET → WS | Upgrades to a WebSocket that streams the same outbound notifications the relayer receives. Non-GET → `405`. |
| `/metrics` | GET | Prometheus text exposition: playback metrics plus the stage-0 network-observability gauges (`net_link_state`, `net_wifi_signal_percent`, `net_wifi_link_info`, `relayer_connected`, `relayer_last_close_code`, `relayer_disconnects_total`; see [`wan-outage-observability.md`](wan-outage-observability.md)) and the legacy-relayer retirement gauges that Gate B reads ([`ff1-control-v1.md`](ff1-control-v1.md) §15.4): `relay_v2_connected` (1 while at least one of the two v2 sockets, keyed or device-ID channel, is up; a pre-G3 controld does not export it, which is how Gate B tells firmware generations apart), `relayer_legacy_retired` (1 while the legacy relayer is latched retired or not configured; 0 means the image still dials the legacy host), `control_state{state}` (1 for the current `legacy`/`enrolled`/`locked`), `legacy_topic_present`, `device_claimed`, and `reset_target_version_info{target_version}` (the image a factory reset would boot, read from `/home/feralfile/.state/reset_target_version`, which ffos `feral-recovery-update.sh` writes; `target_version="unknown"` while the file is missing, which Gate B counts as below G3). Cache-only — a scrape never triggers probe work. No gauge label may be named `job`, `instance`, `version`, `branch`, `cpu_model` or `memory_model`: vmagent stamps those on every pushed sample (`run-vmagent.sh -remoteWrite.label`) and VictoriaMetrics overwrites a same-name scraped label rather than renaming it, so the device's own `/metrics` looks right while the fleet store carries the running version instead (pre-release 3.0.0 staging builds shipped `reset_target_version_info{version}` that way; released 3.0.0 exports `target_version`). |

The hub does not carry `messageID == "system"` messages; topic assignment is relayer-only.

For installation diagnosis, `curl --fail http://<device-ip>:1111/api/screenshot -o screenshot.png` saves the current renderer output (from a local source, on a device without an owner and no live invitation; an owned device refuses it, `403 enrollment_required`). Read `/api/v2/status` alongside it to distinguish LAN connectivity from the relay socket state.

The native backend reads the enabled output mode, transform and scale from `wlr-randr --json` and captures that Wayland output with `grim`. The PNG includes CEF, libmpv and device UI. Its source header is `X-FF1-Capture-Source: wayland-compositor`. Width and height are optional positive integers up to 4096 with a combined budget of 8,294,400 pixels. Capture has a ten-second deadline and concurrent raw requests share one slot through response delivery.

An enrolled owner can request a preview using a signed `ff1Envelope` on LAN `POST /api/cast` with inner command `captureScreenshot`. Its request is an object with optional integer `width` and `height`, each 1–512 and defaulting to 512. The encrypted reply's `res` contains `source`, `mimeType`, `width`, `height`, `sha256` and base64 PNG `data`. The smaller bounding box keeps the sealed response within the control wire limit. The capture is discarded if the invitation changes during capture or the owner's grant is withdrawn.

**`GET /api/status` / `GET /api/v2/status` body** (`hub/status.go`; identical shape, only `contract` differs):

```json
{
  "device_id": "...",
  "version": "...",
  "branch": "...",
  "contract": "1",
  "claimed": true,
  "internet": true,
  "relayer_connected": true,
  "relayer_last_connected_at": "2026-10-14T02:00:00Z",
  "relay_v2_connected": true,
  "setup_state": "online",
  "connectivity": "...",
  "topic_id": "...",
  "control": {"v": 1, "state": "legacy|enrolled|locked", "profile": {"v": 1, "dev": "...", "gen": "...", "sig": {}, "enc": {}}, "lan": "open|closed"}
}
```

- `control` (feral-file#3551, `docs/ff1-control-v1.md` §11) is present only when the control protocol runs on this device; its presence is the capability signal. A `locked` device omits `profile`. `lan` (the owner's LAN switch, §7.2) is present only in `enrolled`; absent means closed or unknown. Outside `legacy`, `topic_id` is `""` even before the relayer claim. `getDeviceStatus` and the `device_status` notification carry the same block.

- `contract` is owned by the hub (not the status provider): `"1"` on the legacy route, `"2"` on `/api/v2/status`. The versioned route — not the field — is the firmware gate the pairing app uses: a device that 404s on `/api/v2/status` (or lacks the `api` mDNS TXT key) is old firmware and must be treated as **not LAN-pairable** (no discovery notification, no pairing offer). The field remains the dual-running-window signal for retiring the open `:1111` surface.
- `setup_state` is a coarse provisioning-state string. When the provisioning machine is wired in (production), it is the live machine state: `starting`, `online`, `offline_retrying`, `unprovisioned`, `ap_active`, `joining`. The bare status provider falls back to `claimed` / `unclaimed`.
- `relayer_connected` reports the cached relayer WebSocket lifecycle state, independently of LAN link and internet reachability. It is not proof that a cloud command will complete. `relayer_last_connected_at` is the UTC RFC3339 timestamp of the most recent successful socket dial in this daemon process; it remains after disconnect and is `null` until the first successful dial (including after restart). Status reads trigger no relayer probe. These two describe the legacy relayer only; `relay_v2_connected` is true while at least one of the device's two relay v2 sockets (keyed channel, device-ID channel; `ff1-control-v1.md` §10) is up (additive, feral-file#3551 G3).
- `claimed` mirrors the mDNS TXT `claimed` value.
- `topic_id` is served only while the device is unclaimed; once claimed the key stays present with the value `""` (feral-file#3551). The released app reads claimed + empty `topic_id` as `alreadyClaimed`. Additional phones join by owner-initiated registration (`docs/ff1-control-v1.md` §5.6): an owner scans the new phone's controller QR; no claim QR is shown on an owned device for them.
- `branch` and `version` are read from the same `ff1-config.json` the OTA gate uses, so the LAN payload can never disagree with the claim QR.
- `internet` is live internet reachability (sys-monitord's cached signal, one local D-Bus round-trip per poll). It is distinct from `connectivity`, which is LAN-link state: a device on a healthy LAN with a dead WAN is `connectivity: "connected"`, `internet: false`.

**Claim-QR parity.** The `device_connect` claim QR encodes `device_id|topic_id|internet|branch|version|setup_phase`. Each of these six segments is recoverable from this endpoint. The first-owner invitation appended to the on-screen code on a control-protocol device is not in this payload, so discovering the device over mDNS and reading these fields does not make a client a first owner: an unclaimed device is set up only by scanning the code on its screen, which also carries the device keys, so that setup reads nothing from this endpoint (`ff1-control-v1.md` §11, §14 rule 11). The mapping: `device_id` → `device_id`, `topic_id` → `topic_id` (served only while unclaimed — the window the first claim needs it. The topic is a bearer credential on ff-relayer, so a claimed device withholds it from LAN peers; additional phones are added by owner-initiated registration (the new controller shows its keys as a QR and an owner registers them, `docs/ff1-control-v1.md` §5.6), and a sole-phone owner who lost the phone recovers by factory reset), `internet` → `internet`, `branch` → `branch`, `version` → `version`, and the QR's constant `pairing` phase → derivable as `claimed == false` (`topic_id` may be empty: a v2 device paints the claim QR without a topic; `setup_state` + `claimed` carry strictly more information).

**mDNS advertisement** (`mdns` package): service type `_ff1._tcp` in `local.`, port `1111`. TXT keys: `id`, `name`, `claimed` (always published, even when `false`, so resolvers can rely on the key's presence), and `api` (always published; value mirrors the v2 status contract, currently `api=2`). `api` is the discovery-time firmware gate: the pairing app requires it before treating a discovered device as pairable, so old firmware — whose records lack the key — never triggers a pairing notification, without a per-device HTTP probe. Discoverability is link-keyed (advertised whenever there is any network link, torn down when the link drops), and a claim-state flip triggers a Stop+Start re-registration so the TXT `claimed` value is refreshed.

---

## SoftAP provisioning and captive portal

First-run and offline-recovery Wi-Fi provisioning is done over a NetworkManager hotspot plus a device-served captive portal. There is no BLE/GATT surface. Ownership is split across `softap` (raise/lower the AP), `portal` (HTTP), `provisioning` (state machine), and `wifictl` (nmcli scan/join).

### The access point

- **SSID:** `FF1-<device_id>` (constant prefix `FF1-`, device id read from `/etc/hostname`).
- **PSK (WPA2):** a deterministic **8-digit numeric code** derived from the device id: the first 4 bytes of `SHA-256(device_id)` reduced modulo 10⁸ and zero-padded to exactly 8 digits (WPA2's minimum key length). Digits-only because users type it on a phone keyboard while reading it off the TV; deterministic so the same device always advertises the same key. Same convenience-level security posture as the earlier id-derived scheme — the on-screen QR carries the credentials, and the AP is short-lived and offline.
- **Backend:** NetworkManager shared mode via `nmcli device wifi hotspot con-name ff1-softap ssid <SSID> password <PSK>`. NM runs the DHCP/NAT/gateway itself; the gateway IP is NM's shared-mode choice and is not pinned by our code. The active profile's `IP4.ADDRESS` is read by a separate `Backend.PortalURL` call — invoked by the provisioning machine **only after the captive portal has bound `:80`**, never inside `Up`: `Up` returns with beacons already out and DHCP answering, and on the rescan path the phone auto-rejoins the saved SSID immediately, so any lookup sitting between AP activation and the portal bind widens the window where the phone's captive probe gets a RST and the sign-in sheet never raises. The result is an optional direct `http://<gateway>` portal URL; reading it rather than assuming `10.42.0.1` remains correct if NM chooses a different shared subnet to avoid a collision. The screen first tells Android users to accept the unvalidated setup Wi-Fi (`Stay connected` / `Use this network without internet`); Android then makes that explicitly accepted network available to normal apps, and the on-link IP bypasses Private DNS or cellular DNS. Discovery failure is non-fatal: the AP and automatic captive flow still work, while the player omits the manual-address instruction. The `softap.Backend` interface is the A/B containment boundary (NM hotspot vs. standalone hostapd+dnsmasq); flipping it touches only that package.

### Captive portal HTTP endpoints

The portal binds `:80` (permitted by the system-wide `net.ipv4.ip_unprivileged_port_start=80` sysctl shipped in the `ffos` image, since `feral-controld` runs as a `systemd --user` service where `CAP_NET_BIND_SERVICE` is inert).

| Route | Method | Behavior |
|---|---|---|
| `/` | GET/POST | Renders the network-picker page: the SSID list from the pre-AP scan cache **plus** an always-rendered manual name field and a "hidden network" checkbox (picker-only rendering made hidden networks unprovisionable whenever any network was in range — D3). Scan failure leaves just the manual field. |
| `/connect` | POST | Credential submit. Form fields: `ssid` (picker), `ssid_manual`, `hidden`, `password`. A non-blank manual entry wins over the picker, carries the manual flag (downstream trims manual entries only; picker values pass verbatim), and is the only branch that honors `hidden`. On acceptance renders a "watch the frame's screen" page; on outright rejection re-renders the picker. Non-POST → `303` to `/`. |
| `/status` | GET | JSON `{ "state", "ssid?", "reason?", "message?" }` where `state` ∈ `idle` / `joining` / `succeeded` / `failed`. Sourced from the provisioning machine so it survives a portal restart across the AP bounce. `Cache-Control: no-store`. |
| `/rescan` | GET | Plain-HTML confirmation page (`rescan_confirm.html`) warning that the setup Wi-Fi will restart and the QR must be re-scanned. A page rather than `window.confirm()` because captive-portal mini-browsers (iOS CNA, Android sign-in sheet) suppress JS dialogs. Viewing it does not bounce the AP. |
| `/rescan` | POST | Performs the bounce: the machine tears the AP down, runs a fresh station-mode scan, and re-raises — disconnecting the phone; the response page (sent before the bounce lands) tells the user to re-scan the QR code to reconnect. Renders `rescan.html` on acceptance, re-renders the picker on rejection. Other methods → `303` to `/`. |
| `/fonts/<name>.woff2` | GET | Serves the embedded PP Mori faces (`PPMori-Regular.woff2`, `PPMori-Bold.woff2`) referenced by the inline stylesheet. `Content-Type: font/woff2`; `Cache-Control: max-age=3600`. Registered explicitly so the subtree escapes the unmatched-path probe redirect below; an unknown, non-`.woff2`, or slash-containing name under `/fonts/` returns `404` (never a redirect). |
| OS probe paths | GET | `/generate_204`, `/gen_204`, `/hotspot-detect.html`, `/library/test/success.html`, `/connecttest.txt`, `/ncsi.txt` all `302` to `/`. Any other unmatched non-root path is also redirected, covering unenumerated probe variants (the explicitly registered `/fonts/` asset routes above are the exception). |

Captive detection is a three-layer design split across the `ffos` image and this portal:

- **DNS layer (image-shipped, `ffos` repo):** the hotspot's dedicated dnsmasq instance resolves every name to `192.0.2.1` (`address=/#/192.0.2.1` in `archiso-ff1/airootfs/etc/NetworkManager/dnsmasq-shared.d/captive.conf`, plus an explicit legacy `address=/ff1.config/192.0.2.1` pin). The answer is a public-looking RFC 5737 TEST-NET address, NOT the hotspot gateway: Samsung One UI's NetworkStack refuses captive detection when probe hostnames resolve to private IPs ("DNS response to the URL is private IP", verified on a Galaxy S23 Ultra), so answering probes with the gateway's RFC 1918 address would break the sign-in prompt on Samsung phones. This DNS path exists for OS captive detection, not as the human recovery path: a normal browser can resolve through Android Private DNS, a VPN, or cellular and bypass the hotspot's dnsmasq. The TV therefore shows the active hotspot's direct on-link IP from `softap.Info.PortalURL`; `ff1.config` remains compatible inside the captive-network context but is not surfaced in setup instructions.
- **NAT layer (image-shipped, `ffos` repo):** `/etc/nftables.conf` redirects client traffic to `192.0.2.1:80` back to the local portal, and `192.0.2.1:443` to a closed local port so HTTPS probes fail fast with a RST instead of hanging. The NAT rule matches only the synthetic destination IP; the direct on-link gateway address reaches the portal normally because it binds `:80` on every local interface.
- **HTTP layer (this service):** once the redirected probe lands on the routes above, the `302`-on-probe (rather than returning the 204/success body each OS expects) is what makes the phone conclude it is behind a captive portal and auto-open the page.

The DNS and NAT layers only make the probe request arrive; the HTTP layer is what makes it look like a captive portal.

Every portal page includes the shared `portal/static/setup.css` template in its HTML response. Connecting or rescanning shuts the portal down, so styling must arrive with the page rather than depend on a later stylesheet request. Fonts remain separate requests; the CSS supplies system-font fallbacks when those cannot load.

### AP trigger state machine (`provisioning`)

Machine states: `online`, `offline_retrying`, `unprovisioned`, `ap_active`, `joining`. The AP is raised or suppressed from connectivity and link signals. A raised AP additionally runs under a **session policy** latched from the raise reason — bounded sessions, the link-absent recheck cadence, the unclaimed setup-incomplete episode, portal-activity deferral, and the wired exit; the canonical rules are the session-policy table and episode section in [`setup-flow.md`](setup-flow.md):

- **Unprovisioned (no saved Wi-Fi profile) + offline + confirmed no link → raise the AP immediately at the boot assessment only** (a fresh device with no saved Wi-Fi and no ethernet needs the AP right away). Every later confirmed link loss — the online→offline edge (a LAN-switch reboot must not flash setup over artwork), the tick probe on a parked device (a cable unplug emits no connectivity event), or a redundant offline re-emission (a `sys-monitord` restart re-emits its first probe unconditionally) — gets the full continuous-confirmed-absence window, since a raised `ap_active` has no link-based exit. With no link guard wired the immediate raise keeps its original scope (nothing can confirm absence over time).
- **Provisioned + offline → arm a sustained link-loss window** (`defaultOfflineWindow = 5m`, probed on a `15s` tick). The window is **sample-counted**: the raise requires a full window of confirmed-absent probe samples, a `linkPresent` sighting fully resets the count, and an **inconclusive probe pauses it** — bounded by a discard after a window-length pause and a 2-fresh-sample debt before expiry — so a brief router reboot never pops the AP and a flaky probe can no longer starve the raise forever (D7). The window is armed by the first confirmed-absent probe, not by the offline reading that preceded it (that reading counts as at most the first sample).
- **A redundant offline reading in `ap_active` keeps the AP up** while the AP is actually raised: the hotspot holds the radio, so "offline" is the definition of that state, not news; both trigger branches reconcile and stay put rather than tearing the portal down under a phone mid-setup. A *failed* raise (`ap_active`, hotspot not up) is the exception — a confirmed link-present reading, from an assessment or a tick probe, exits back to `offline_retrying`/`unprovisioned` so a late successful retry never drops a link that recovered while NM was refusing the raise.
- **Any live local link suppresses the AP** — wired (ethernet) or an associated Wi-Fi station — even while reported offline. The AP raises on **link loss, not internet loss**: broken credentials and vanished SSIDs present as link *down*, while up-but-offline means a dead upstream the AP cannot fix — and raising it would drop the station link on the single radio (#233). The device's own setup hotspot never counts as a link (`status.LinkChecker.ExternalLink` excludes the `ff1-softap` profile by name, covering leftovers from a failed teardown), and a failed `nmcli` probe reads as *unknown*, which defers the AP rather than authorizing it.
- **Any transition back online tears the AP down.**
- **Network health surface (§4.7):** the hub status routes (`/api/status`, `/api/v2/status`) and the `getDeviceStatus` reply all carry an additive `network` object — `{state, reason, ssid?, link, internet, deferred?}` — sourced from the provisioning machine's mu-guarded snapshot plus the cached monitord internet verdict; a status poll performs no probe, and `link` is the machine's last real probe evidence (the AP-phase short-circuit never overwrites it). `deferred` tells the app its own contact is holding an escape-policy raise down. Full shape in [`controld-inbound-controller-messages.md`](controld-inbound-controller-messages.md).
- **App-triggered setup (`startWifiSetup`):** the app can put the frame into this same setup mode over the relayer or the LAN hub (command reference in [`controld-inbound-controller-messages.md`](controld-inbound-controller-messages.md)). The reply (`{ok, ssid}` or `{ok:false, code}` with `wired_link_active`/`busy`) is produced before the raise is queued — not synchronized against the transport, which is why the app treats a timed-out send as success: a raise that severs the station link can drop the reply in flight on either transport. Acceptance queues the standard entry sequence and the session runs under the `user-requested` policy row. The relayer `getDeviceStatus` reply carries `contract:"2"` (equal to the hub's v2 contract — one firmware gate, two transports) so the app can identify a v2 frame off-LAN.
- **Join sequencing (the "AP bounce"):** on credential submit the machine tears the AP down *before* the station-mode join (the single radio cannot host the AP and join at once), then joins via `wifictl` under a **120s deadline** (`Config.JoinTimeout` — the one long blocking call on the loop goroutine; expiry surfaces as the timeout failure, D10). On **any** join failure (including wrong password) the AP is re-raised so the user can retry; the portal `/status` reports `failed` with a reason.

`wifictl` wraps `nmcli` for saved-profile enumeration, scanning (with a pre-AP scan cache, because NM serializes Wi-Fi operations on the single radio and the driver rejects every scan while the setup AP holds it: the portal reads the cache at any age and never scans live (#261); an empty refresh never replaces the list, at any age, the device's own setup SSID is dropped before that test, and the picker shows the list's age (#404)), and joining. A hidden-network join passes `hidden yes` and skips the scan-visibility wait; an open network omits the `password` argument entirely; the pre-join stale-profile purge matches the profile's **target SSID** (not its name) and deletes only PSK/open profiles — never 802.1X (D9). Join errors are classified as auth / SSID-not-found / timeout / unknown and mapped to portal messages.

### Setup narration (`setupDisplay`) extension states and send-time downgrades

The player manifest's `setupDisplay` **required** state set is frozen at seven states (`softap_qr`, `joining`, `join_failed`, `updating`, `claim_qr`, `ready`, `hidden`) — growing it would latch narration off entirely on every device that takes the controld package before the player bundle (the delivery-skew posture). Everything newer is an **extension state**, in two classes:

- **No-op-tolerant** (`scanning`, `finalizing`, `factory_reset`): older players accept them as `{ok:true}` and render nothing; no fallback needed.
- **Downgradeable** (`connecting`, `setup_error`): these narrations are the only thing between a stuck device and a silent or lying screen, so a send against a manifest that PROVABLY lacks the state (a decoded manifest whose state list omits it — read/decode failures keep the last real verdict, never latch) substitutes a fallback at send time via one shared table (`setupui.sendFallbacks`). Both currently fall back to `join_failed` (degraded title, prose intact in `reason`); the table's value shape also admits a hide-operation fallback for pushes whose false-failure title would be worse than clearing the screen. `setup_error` carries its prose in `reason`, matching the `connecting` convention, and narrates the §4.6 escalation latches (persistent AP raise/teardown failure).

### Claim QR (`device_connect` URL)

After provisioning and the mandatory pre-claim OTA gate pass, `feral-controld` paints the claim QR through the `setupui` `setupDisplay` contract. The encoded URL is:

```
https://link.feralfile.com/device_connect/<device_id>|<topic_id>|<internet>|<branch>|<version>|<setup_phase>
```

- The payload is a **pipe-delimited string**, not base64/JSON. It is kept byte-identical to the string the former setupd/launcher path produced so the phone parser cannot tell the difference.
- `branch` is URL-safe encoded (`/` → `%2F`); nothing else is encoded.
- `internet` is the literal `"true"` / `"false"` (it is `"true"` here, since reaching the claim QR means the pre-claim live version check just succeeded).
- `setup_phase` is the literal `pairing` at this point (the one surviving `setup_phase`-shaped value; the durable setupd phase machine was not ported).

This string is a contract with the mobile app: field order and the `|` separator are fixed; the sixth field is an additive extension. Do not remove or reorder existing fields without a coordinated mobile-app release.

With the control protocol on, more fields follow the six, all defined in [`ff1-control-v1.md`](ff1-control-v1.md) §11: `|<inv>|<thumb(sig)>|<thumb(enc)>|<gen>` in every state but `locked` (`<inv>` empty when the code carries no invitation), and, after a live invitation on a device that dials relay v2, `|<exp>|<sig>|<enc>|<host>`: the invitation's expiry (Unix seconds), the two device keys as `b64u` compressed SEC 1 points, and the device's private or link-local IPv4 literal (or empty). The full link is then about 350 characters. `control/testdata/fixtures/claim_qr.json` is the cross-language vector for it, and a test pins `formatDeviceConnectURL` to that vector.

**Claim QR lifecycle (`showPairingQRCode`).** `show=true` runs the mandatory pre-claim OTA gate (`EnsureLatestBeforeClaim`) and only paints the claim QR on `no-update-needed`; if an update starts, the device is too old, or the version check fails, the QR is withheld. `show=false` (cloud ended pairing) records the `ready` narration state **before** hiding the overlay, so a durable "pairing succeeded" transition is never lost if the hide is interrupted.

**Auto-claim retry cadence (F-12).** The online-triggered claim flow (`MaybeShowClaimQROnOnline`) retries a failed gate on two distinct cadences, decided per round by whether the gate's failure latch was stamped during that round (`updateLadderFailureLatchedSince` — freshness against a same-clock `t0`, with error identity for singleflight joiners): a cheap failure (version check, ctx cancel) retries on the transient 30s-doubling-to-5m backoff, while a round whose update **ladder** ran to exhaustion (up to 3 full image downloads — the latch records exhaustion, not the transient/permanent classifier verdict) retries on a stretched cadence escalating 1h → 24h across consecutive latched rounds — consecutive strictly: a transient round in between resets the escalation to its 1h floor, since a cheap failure means the network itself broke and reattributes the earlier ladder exhaustion toward the flaky-network cause. The stretched wait is preemptible with two guards: an online transition or topic assignment landing **while the loop is parked** shortens the remaining wait to at most the wake floor (`autoClaimLadderWakeFloor` = `autoClaimRetryMax`, 5 minutes), while pokes arriving during the gate run itself are dropped (drain-before-park) — so a moved or fixed device recovers within minutes, but a flapping link can never run download ladders back-to-back. Neither cadence is terminal — the claim flow has no nightly-timer fallback, so it never gives up while the process lives.

---

## Current-v1 backward-compatibility posture

These rules preserve every device running the current-v1 or rollback image.
They do not require permanent v1/v2 dual semantics in a successfully promoted
v2 device image; device-image removal and hosted-infrastructure retirement
follow the separate explicit gates above and in the migration plan.

1. **Additive changes are always safe.** Add new D-Bus methods, new JSON fields, new portal/hub fields, or new relayer command types without breaking existing callers.
2. **Never rename or remove existing methods or fields** without a version bump or a coordinated multi-service release that updates all callers simultaneously.
3. **Never change D-Bus signal payload shapes** (member name, body types) without updating all subscribers in the same PR.
4. **Portal and hub wire surfaces** (captive-portal form fields `ssid`/`password`, `/status` JSON, `GET /api/status` fields, mDNS TXT keys) are contracts with phones, LAN clients, and resolvers. Change them additively; the `contract` field on `/api/status` is the escape hatch for a breaking change to the `:1111` surface.
5. **Relayer command field names** (`command`, `request`) are shared with the web app layer and potentially the mobile app. Do not rename them without coordinating with all consumers (the `FIXME` comments in `commands/types.go` acknowledge this debt).
6. **Claim QR `device_info` string** is parsed by the mobile app. Field order and separator (`|`) are fixed.

---

## Error Payload Conventions

### Content policy commands

`getContentPolicy` accepts `{}`. `setContentPolicy` accepts exactly
`{"showMatureContent":bool,"strictPersonal":bool}`; controllers cannot set the
operator-owned `blockUnratedCurated` audit gate. Success is reported only after
the daemon's atomic store is durable and the current player generation returns
a matching awaited acknowledgement:

```json
{"ok":true,"contentPolicy":{"version":1,"showMatureContent":false,"strictPersonal":false,"blockUnratedCurated":false},"active":true}
```

Unsupported or unsynchronized players return `ok:false` with `unsupported` or
`contentPolicyUnavailable`; they never return a false `active:true`. An optional
`contentContext` on `displayPlaylist` is `curated` or `personal`; absence means
`curated`. This context is outside the signed DP-1 document and is preserved by
refresh and display-at scheduling. `retireBlockedCurrent:true` is a narrow
daemon-to-player, refresh-only flag: it tells the player to retire a current
item whose newly refreshed label is blocked, selecting an allowed replacement
or blacking the display if the projection is empty. The player reads it only
beside `refresh:true`, so the daemon always sends the two together, on every
retirement. Controllers do not send it.

An optional `startItem` on `displayPlaylist` names the work the display request opens on:

```json
{
  "command": "displayPlaylist",
  "request": {
    "intent": { "action": "now_display" },
    "playlistUrl": "https://feed.example/playlists/abc",
    "contentContext": "curated",
    "startItem": { "id": "<item id>", "source": "<item source>" }
  }
}
```

Either member may be omitted. It names a work, not an index, because a
controller does not know the order a `playlistUrl` or a dynamic query resolves
to, and the list the player plays is the one left after `displayAt`
filtering, the content-policy projection and the player's own admission.
`feral-controld` forwards the member to the player and never resolves it to
an index; the player finds the work in the list it admitted, by `id`
across the whole list first and by `source` only when no item carries the
`id` (a dynamic playlist regenerates ids; two members of a series can share a
source), and starts there. The one change controld makes is to the spelling
of an onchfs `source`: every onchfs item reaches the player under its
device-local source ([`onchfs.md`](onchfs.md)), so a `source` naming the same
work another way (the `onchfs://` URI, the dead fxhash gateway URL, a
different chain label) is replaced by the source of the first item holding
that work, unless some item already holds the given string exactly
(feral-file/feral-file#3636). The match is the work's root, path, query and
fragment, whatever chain label either side carries, so two fxhash editions of
one project, which differ in their query, stay distinct. The playlist still
plays whole and in its own order; only the entry point moves, and the
document is not rewritten, so a signed playlist keeps its verdict.

Absent, malformed, or naming a work that is not in the admitted list, the
display starts at its beginning, exactly as without the member. It never causes
a rejection. It is ignored on `refresh`, and it is not retained: the
scheduler's later `displayAt` cutovers, the playlist refresher, a series
re-display, a History replay and the boot replay all start where they did
before. Like `contentContext` it sits outside the signed DP-1 document. A
display-role site grant cannot send it: the exact Play shape
([`ff1-control-v1.md`](ff1-control-v1.md) §5.7) admits `intent` and
`dp1_call` only. A player that predates the member ignores it, so a
controller may send it to any device and should keep its own
`moveToArtwork` fallback for older ones.

### D-Bus errors

Use `dbus.NewError(message, []interface{}{})` for all D-Bus method errors. The first argument is a human-readable error message. The second is an empty slice (no additional error body values). Do not put structured data in the error body.

### DP-1 schema conformance

`feral-controld` plays only a playlist document that conforms to the DP-1 schema (core with the playlists and content-rating extensions); `dp1.CheckPlayable` is the one gate, run on bytes as received or as stored, on every path that plays a document (inline `dp1_call`, fetched `playlistUrl`, replay and series re-display, offline cached copy, persisted inline `displayAt` source). A refusal is `playlistInvalid` with JSON pointers only. Signatures are not judged by this gate, and the typed decode treats a wrong-typed `signature`/`signatures` as absent. A document that repeats a member name in any object is refused before the schema runs. `items` may be empty only beside `dynamicQuery`, as the schema says; the legacy `dynamicQueries` does not allow it (inline documents aside, below). Items controld takes from elsewhere (catalog series editions, legacy indexer tokens) are judged one by one and a failing one is dropped. Documents controld reads back from the player's status are not re-judged: they were judged on entry. A new path that decodes a playlist to play it must call the gate.

**Compressed inline documents (feral-file/feral-file#3597).** A sealed request may carry an inline document as `dp1_call_gz` (base64 of its gzip) instead of `dp1_call`; the device advertises this as `control.features: ["dp1_call_gz"]` (and in the display-grant status reply). Rules a change must keep: resolve it in ONE place (`commandrouter/inline_gz.go`, run from `Process` after `control.Permits` and before any `dp1_call` reader), rewriting both the decoded map and the verbatim `RawArguments` token so every downstream gate sees the exact document bytes; never accept it on plaintext; keep the inflated cap (`dp1.MaxInflatedInlineBytes`, 2.25 MiB) at today's effective sealed plaintext size until status stops carrying the full item list; a new optional request form is advertised in `control.features`, never by changing the strict `profile` or the envelope. Wire contract: [`ff1-control-v1.md`](ff1-control-v1.md) §10.

**Temporary ff-app exemption.** Inline documents — a controller's `dp1_call` (display and offline download), and what controld rebuilds or keeps from one (replay, series re-display, persisted inline `displayAt` source) — go through `dp1.CheckInlineCast`, which also accepts a playlist or item `id` that is not a UUID, a `created` with no timezone offset, a playlist `title` over 200 characters, and an empty `items` beside the legacy `dynamicQueries`. Released ff-app builds send these. Documents fetched by URL, and offline cached copies of them, get none of it. Remove it (`components/feral-controld/dp1/inline_exemption.go`, and these sentences in this file, `controld-inbound-controller-messages.md` and the component `AGENTS.md`) once ff-app's wire converter is fixed, shipped, and made the app's `required_version`.

An offline record of a playlist without `id` (optional in DP-1) is filed under `offlinecache.PlaylistRecordKey`.

### DP-1 signature verification contract notes

`feral-controld` verifies every `displayPlaylist` document with dp1-go's §7.1 verifier and reports a three-way verdict — `valid|invalid|unsigned` — on the display request reply (`signatureStatus`, `signers[]`, `legacySignature`) and on `player_status` (feral-file/ffos-user#307; wire shapes in [`controld-inbound-controller-messages.md`](controld-inbound-controller-messages.md)). Verification is over the JCS-canonical form, so re-marshaled bytes verify identically to wire bytes; a dropped field does not, which is why the inline path verifies the caller's original `dp1_call` token (retained verbatim by both ingress decoders as `Command.RawArguments`) rather than a re-marshal of the decoded map — `encoding/json` HTML-escapes `&`/`<`/`>`, which can inflate an honest document past the verifier's size bound; its float64 rounding of large integers is absorbed by JCS — or the typed struct, and why the offline cached copy — a typed, hydrated re-marshal — carries no verdict at all rather than a false one (persisting the download-time verdict beside the record is the follow-up). Bounds: every ingress caps the document before decoding, but not at one figure — the inline paths at 4 MiB (the hub's request body, the relayer's websocket frame `relayer.MAX_MESSAGE_BYTES`, the control v1 compact form) and a URL fetch at 16 MiB (`dp1.MaxPlaylistBodyBytes`), so the Feral File series published between 4.9 and 8.9 MiB compact (up to ~11.9 MiB as served, formatting included) are displayable by URL (feral-file/feral-file#3597) without widening the hub's open door; the verifier carries its own cap at the LARGEST of them (`sigverify.MaxDocumentBytes`), which must never sit below an ingress, because an over-cap document is reported `invalid` rather than left unjudged; verification stops at 16 `signatures[]` entries (counted by streaming the array and halting at the 17th, so the cap costs no per-entry allocation), and signer fields (`alg`/`role`/`kid`) past 32/32/256 bytes are blanked and reported as malformed before any cryptography runs (in-bounds siblings are reported as `unverified`) — so the unauthenticated hub cannot buy unbounded cryptography or megabytes of log with one display request. Per-entry cost is no longer document-sized: dp1-go canonicalizes the document once per call and each entry is then one check over the resulting 32 bytes, which is what makes the 16 MiB URL bound affordable at all. The verdict is cryptographic only: it does not establish that the signer is one the device trusts. Trust anchoring is a later, separate layer; the reported `kid`s are its input.

**Supported algorithms.** dp1-go registers exactly two verifiers at package init, `ed25519` and `eip191` (did:pkh), and the production feed already carries an `eip191` signature. Stated without a version on purpose: the pinned version is `go.mod`'s to say, and a number repeated here goes stale on the next bump while the supported set is what this paragraph is about. Any other `alg` (for example `ecdsa-p256`) verifies as `unsupported alg` → `invalid`; until the library supports it, the `signatureVerification.disabled` config flag is the remedy if such documents appear.

Signature verification is informational only: no verdict blocks a display request, refresh, or scheduled cutover, and no signature notice is shown. The phone preference, device modes, and setter are retired; persisted mode records are ignored. Release the daemon before or with the phone setting removal. Verification on original bytes, internal verdicts, and generation fencing remain unchanged.

### DP-1 `dynamicQuery` resolution

`feral-controld` picks the resolver for a `dynamicQuery` by `responseMapping.itemSchema`, and the choice is a contract with every publisher that sends to an FF1:

- **`dp1/<major>.<minor>`** (or an absent schema, for documents that predate the check): dp1-go hydration. The device pages by filling `{{limit}}`/`{{offset}}` placeholders in `query`, and every object at `itemsPath` is validated as a DP-1 item. An invalid one is discarded and the valid ones are displayed (playlists extension §4.6.2); the sender is not told, the device logs the count and JSON pointers. A response with no valid item is refused as `playlistInvalid`. Paging counts discarded items toward the page size and stops once 255 items have been discarded in total (see `processDynamicPlaylistSpec`).
- **Any other schema** is refused by name (`dp1.ErrUnsupportedItemSchema`) before any request is made.

`raster/tokensOwned/1.0` is refused like any other vendor schema. It was a device-side Raster wallet walk that ff-app sent for an address playlist; it was removed on 2026-11-23 (feral-file/feral-file#3576, section 7 of that card's plan). Raster's API needs a key since mid-November, that key lives only in ff-source-resolver-service (feral-file/feral-file#3612), and the device must not carry one, so a keyless walk cannot run. ff-app reads the wallet through the service and casts an address playlist as a fixed DP-1 list (items, no `dynamicQuery`), so with the service blocked the wall keeps playing what it was sent. An older app that still sends the walk gets the named error; the device does not page `api.raster.art`. The `dynamicQuery.pagination` block that walk used is not a dp1-go field and is now dropped on decode, like any other field dp1-go does not model. How a wallet larger than one DP-1 list reaches the device is an open product decision on that card, not something the device resolves.

### DP-1 `seriesRegistry` expansion (art catalog)

A `seriesRegistry` item is a series, not an edition: core 1.1.0 §6's whole-series form, `contract.seriesId` stated and `tokenId` absent. The same provenance type **with** a `tokenId` names one specific edition and is an ordinary item — `feral-controld` expands only the whole-series form, and a missing `seriesId` is not a series either, because there is nothing for the catalog to resolve. The predicate is a lockstep copy of the one the catalog resolves a series by (`isSeriesItem` in art-catalog-service's `series-editions.ts`); the two must agree, or the device asks for the editions of something the catalog will not treat as a series.

The editions are read from the art catalog, which is the component that reads the SeriesRegistry contract: `contract.seriesId` names an entry, the contract holds that series' `tokenDataURI`, and the catalog resolves the two into DP-1 items. The device does not read the contract itself, and no longer asks the chain index — the index was keyed on the item's slug as `release_vendor_slug`, which is editorial rather than an identity, so a series the index did not carry under that slug had no editions at all.

- **Route.** `GET {base}/api/v1/playlists/<playlist>/items/<item>/editions?limit=<n>`, one request per series item, addressed by the playlist's id and the item's — not by `seriesId`. Only `items` and `total` are read from the answer; `total` greater than the page is logged as a partial expansion. The answer's `series` block is deliberately not read.
- **Endpoint allowlist.** `https` is required and the built-in default base (`https://catalog.feralfile.io`) is held to the closed `CATALOG_HOSTS` set, for the same reason `FF_INDEXER_HOSTS` exists: the answer decides what the screen plays. Matched on `Host`, so any port is a different host, and never on a suffix — a suffix match would accept `catalog.feralfile.io.attacker.example`. The set carries production and the Development deployment the app also points at, both fronting the same `/api/v1` shape.
- **Degradation is never a failure.** A series the catalog cannot answer for — unreachable, non-2xx, an undecodable answer, an empty set, or a payload carrying no playlist-level `id` to address the route by — keeps the item exactly as it arrived, and its own `source` plays the representative edition. An unresolvable series therefore looks like the pre-expansion behavior rather than a failed display request.
- **Bounded work.** The walk spends at most `maxSeriesPerPlaylist` (= `MAX_PLAYLIST_ITEMS_LIMIT`) catalog calls per playlist and stops once the caller's context is done. It is bounded in wall clock as well as in calls: the whole walk gets one `HTTPClientTimeout`'s worth of deadline (`seriesExpansionBudget`), because a call budget alone bounds nothing in time against a catalog that is reachable but slow — 255 sequential attempts at 30 s each is ~2.1 hours inside one synchronous call, and every caller is synchronous. `playlist-refresher`'s is its single `select` loop, the one that also services the 5-minute tick, `ForceRefresh` resyncs, startup escalation and shutdown, and nothing memoizes a slow answer, so the next tick would pay again. The deadline is observed between attempts only (the shared client takes no context), so the real worst case is that budget plus one in-flight request. The three *defensive* `ExpandSeriesItems` call sites — `processPlayingPlaylist`'s static-inline branch and both `resolveDisplayedPlaylist`s, which re-derive what is displayed from player status and did no network work before this change — get a far shorter `DefensiveSeriesExpansionTimeout` instead, since a series that does not expand in that window simply keeps the representative the player is already showing. This is separate from the `maxItems` result cap, which several callers pass as 0 (unbounded) — including `CMD_DOWNLOAD_PLAYLIST`'s — so without its own budget a document carrying N series items would buy N sequential round trips at the shared HTTP client's 30 s timeout each. The shared client takes no context, so a request already issued still runs to that timeout.
- **Where expansion (unconditional, full) happens.** `ProcessPlaylistURL`/`ProcessDynamicPlaylist` — the non-display variants, used by the three *defensive* `ExpandSeriesItems` call sites (`processPlayingPlaylist`'s static-inline branch and both `resolveDisplayedPlaylist`s, which re-derive what is displayed from player status — unchanged, see above) — and the dynamic-playlist branch of the offline-cache download path (`CMD_DOWNLOAD_PLAYLIST`'s `dp1_call`-with-`dynamicQuery` and `playlistUrl`-resolving-to-dynamic cases), which stays on this unconditional, group-identity-discarding expansion deliberately: a dynamically-resolved item carries no original document bytes, so there is no per-item `seriesPlayback` to preserve for it anyway, and neither of the two issues below names a dynamic-playlist reproduction (tracked as an explicit follow-up, not a silent gap). Offline caching keeps expanding every *curated* series in full, unaffected by `seriesPlayback` (feral-file/ffos-user#446, out of scope): it stores for later offline playback, not for the live screen, and narrowing it is a separate decision — see the next bullet for how a curated series now does this without losing its group identity.
- **Where narrowing (mode-aware) happens.** Every path that starts a live display calls `ResolveSeriesCastPlan` instead: `commandrouter`'s `dp1_call` branch (static or carrying a `dynamicQuery`) under `CMD_DISPLAY_PLAYLIST`, and `ProcessPlaylistURLForCast`/`ProcessDynamicPlaylistForCast` for a `playlistUrl` display (feral-file/ffos-user#452 — before this, a `playlistUrl` display and a `dp1_call` carrying a `dynamicQuery` both called `ExpandSeriesItems` unconditionally, so a series display request this way ignored `seriesPlayback`, the device override and `artworkModel` entirely). A dynamically-resolved item is synthesized at display time and carries no original document bytes, so only the device-level override and `artworkModel` apply to it — its own `seriesPlayback` always reads as absent.
- **A curated offline-cache download resolves groups too, without narrowing what it caches (feral-file/ffos-user#455, #453).** `CMD_DOWNLOAD_PLAYLIST`'s/`CMD_DOWNLOAD_PLAYLIST_ITEM`'s `playlistUrl`/static-`dp1_call` resolve calls `ResolveSeriesCastPlan` (uncapped, `maxItems=0`, `deviceMode=nil`) instead of `ExpandSeriesItems`, then `CastPlan.Full()` — a sibling of `Narrow` that always takes every group's full edition set regardless of `artworkModel`, so the bytes queued for download start from the same "cache everything" list `ExpandSeriesItems` already produced. `Full()` additionally queues the group's own `Representative` whenever its source is not already one of the catalog's editions (deduped by exact source match) — the catalog's `/editions` answer only guarantees each edition's own source, never that it also carries the series item's own declared one, and `Narrow`'s `first`/`single`/`multi` case selects `Representative` verbatim, so without this a download could narrow-at-read-time (below) to an item that was never actually cached (feralfile-bot F1, 2026-11-12). Appending it at the end of each group's own flatten created a second gap of its own: `handleDownloadPlaylist` queues only up to `MAX_PLAYLIST_ITEMS_LIMIT` (`Service.DownloadPlaylist`'s `maxQueued`, bounding the queueing WORK, never the persisted record — see the next bullet), so a group whose edition count already reaches that ceiling pushed its appended `Representative` to position `maxQueued+1`, where a plain positional bound excluded it — downloading every catalog edition successfully while still leaving the one item a non-distinct-editions group's `Narrow(nil)` can ever select uncached (feralfile-bot F1, 2026-11-13). `DownloadPlaylist`'s own bound now keeps every `SeriesSegment`'s `Representative` ahead of ordinary editions when trimming to `maxQueued`, via `requiredDownloadSources`/`boundQueuedItems`. `requiredDownloadSources` protects the `Representative`'s source unconditionally — not only when `Full()` appended it as an extra item past `Editions` — because the same loss is just as real when the source already equals one of the catalog's own editions but that specific edition's position already falls past the queue bound: the representative is exactly as unreplayable either way (feralfile-bot F1, follow-up, 2026-11-13). `ExpandSeriesItems` itself is unaffected: a live full-mode display was never narrowed down to only the representative the way this offline path's read-time `Narrow` now can be, so its pre-existing shape carries no equivalent risk. The difference beyond that extra item is what else survives: the resolved `CastPlan.Segments`, converted to `offlinecache.SeriesSegment` at the one boundary that imports both packages, are persisted alongside the playlist record in a nested sidecar (`playlists/series-segments/<id>.json`, invisible to the main record's own listing/pruning the same way the existing `by-url/` URL index already is) — so the series item's own identity (representative, full edition set, the document's stated mode, `artworkModel`) is no longer discarded the moment the download flattens it into editions. A non-series playlist, or a series that never resolved into real catalog data, writes no sidecar at all — byte-for-byte the same cache as before this existed. `boundQueuedItems`'s reservation pass reserves at most ONE slot per DISTINCT required source, not one per occurrence: a multi series whose editions all share one source (the same artwork reused across catalog entries) let every occurrence of that shared source consume the budget in the first pass, exhausting `maxQueued` before a second, equally-required group's own source was ever reserved, even though one slot per distinct source would have fit both (feralfile-bot F1, second follow-up, 2026-11-13).
- **Narrowing from a cache instead of a live catalog call (feral-file/ffos-user#455, #453).** Both `commandrouter.loadCachedPlaylistForURL` (the `playlistUrl` display-failure fallback, #455) and `playlist-refresher`'s own copy of the same helper (used by both its periodic resync's cache-fallback branch and `resolveDisplayedPlaylist`'s, #453) now read the sidecar via `Service.CachedPlaylistForURL`'s extended return and, when present, reconstruct a `dp1.CastPlan{Segments: ...}` and call its existing `Narrow(deviceMode)` — the exact narrowing logic a live display already applies, with no network round trip — instead of serving every cached edition unnarrowed. `playlist-refresher`'s LIVE-reachable resync path (`processPlayingPlaylist`'s and `resolveDisplayedPlaylist`'s own `playlistUrl` branches) is fixed the same way, via a new `narrowedPlaylistFromURL` helper that calls `FetchPlaylist` + `ResolveSeriesCastPlan` + `Narrow` instead of the unconditional `ProcessPlaylistURL` — this was the actual root cause of #453's reported symptom: a resync with a perfectly healthy catalog was still re-expanding a series an earlier display had narrowed, because it called the non-display, mode-ignorant variant regardless of network state. `playlist-refresher` reads the device-level override through a new `SetSeriesPlaybackSource` optional setter, wired in `main.go` from the same `commandrouter.SeriesPlaybackSource(rawCmdHandler)` accessor `status.Poller` already uses, so the two packages can never disagree about which mode is current. Deliberately **not** reusing `ProcessPlaylistURLForCast` for this: that variant caps at `CAST_PLAYLIST_ITEMS_LIMIT`, which would newly truncate a resync of an already-larger-than-that playlist — a regression this fix does not introduce.
  Both of `playlist-refresher`'s own call sites flatten through a package-local `narrowStable`, not `dp1.CastPlan.Narrow` directly: a `random`-mode group's pick is remembered per `dp1.SeriesGroupKey` across the package's own `PLAYLIST_REFRESH_INTERVAL` ticks, so an unchanged series does not get a fresh roll on every resync — `NarrowEditions`'s own "picks once, at display/narrow time" contract (above) describes one call, and this resync calls it on every tick regardless of whether anything changed. The remembered pick is dropped, forcing a fresh one, when the group's resolved mode is no longer `random` (a setting change) or the picked edition's source is no longer among the group's current editions (the catalog's answer moved on) — otherwise a `random`-mode series lost its currently-shown edition on every refresh with no display request or setting change involved (feralfile-bot F3, 2026-11-12). This memory never applies to a `single`/`multi` group at all — gated on the now-exported `SeriesArtworkModel.HasDistinctEditions()`, the same rule `NarrowEditions` enforces internally — because such a group has nothing distinct to pick between, and reusing or memoizing a pick for it risked replaying some other edition whose source happened to coincide with the representative's or with whatever was on screen, instead of the representative `NarrowEditions` itself would always choose (feralfile-bot F5, 2026-11-12). This memory is local to `playlist-refresher`; a live `setSeriesPlayback` display or the initial display still makes its own independent fresh pick through `commandrouter`'s own `Narrow` call, which this memory does not see directly — so every tick for a still-`random`, distinct-editions group checks what the player actually displays FIRST, before trusting any remembered pick, and adopts the display's answer whenever it disagrees. That is what lets a newer accepted display request's own choice replace a stale remembered pick instead of being silently reverted by the next periodic resync (feralfile-bot F6, 2026-11-12); an ordinary tick, where the display still agrees with what was last remembered, is unaffected. That check is by OCCURRENCE — the group's own slot in the flattened list, the position `narrowStable`'s own build-up has already reached when it reaches that group — never a scan of the whole displayed list for any item whose source matches one of the group's editions: a playlist can carry the same edition's source more than once (an explicit standalone item alongside a series that also contains that edition, or two groups sharing one), and a whole-list scan mistook that OTHER item's position for this group's own live pick (feralfile-bot F7, 2026-11-12). Accepted risk: matching by occurrence assumes displayed was flattened under the same per-segment item counts this tick's plan computes for every segment ahead of the group — true whenever nothing upstream changed, but an EARLIER `full`-mode, distinct-editions group contributes its whole editions set (not one item), and that group is re-resolved fresh from the catalog on every tick (no caching), so its contributed count can drift between the live display and this tick from ordinary catalog churn (editions added/removed) or that series item's own document-mode changing — not only a device-level setting change. When it does, a later group's occurrence can point at the wrong slot; the match still requires that slot's source to coincide with one of THIS group's own editions, so a misfire can only replay a different edition of the same group, never a foreign item (run-reviewer, round 3 on this fix, 2026-11-12). A second, larger gap in the same occurrence count needed no catalog drift at all: `narrowStable` runs BEFORE `processPlayingPlaylist`'s own content-policy projection (`ProjectLocked`), so `occurrence := len(items)` counted earlier curated items the DEFAULT policy removes on every ordinary tick (a `mature` item under `ShowMatureContent=false`) as if they would still be on screen, shifting every later group's slot by however many such items precede it and reading an unrelated item out of `displayed` — which already reflects that same filtering from the prior successful display (feralfile-bot F7, 2026-11-13). `narrowStable` now takes a `displayFilter` predicate (built from `contentpolicy.Store.Snapshot()` — read lock-free, the same established reader this store's `snap` field documents, since this runs ahead of and without the policy lock `processPlayingPlaylist` takes only after resolution — and the resolved `Context`; nil when the context behind this tick's display is unknown, matching `processPlayingPlaylist`'s own projection guard that skips `ProjectLocked` in exactly that case) and counts occurrence only over the items that predicate admits, so it agrees with what the policy will actually keep instead of the raw curated position. A third, independent filtering stage still ran AFTER `narrowStable` with no equivalent correction: `playlistschedule.Scheduler.PrepareWithSource`, called on `narrowStable`'s own flattened output later in the same function, strips any item whose `displayAt` schedule is not currently active before the result reaches the player — so a future-scheduled item counted toward occurrence here even though it would never reach `displayed` at all, again shifting every later group's slot (feralfile-bot F7, 2026-11-13, the scheduling-specific sibling of the content-policy gap above — reproducible with no catalog, mode, or policy change). `narrowStable` now precomputes `scheduleActiveSegments`, one `displayat.ComputeActiveSet` call over a per-segment preview built from each segment's own `Representative`/`Item` `DisplayAt` (every edition in a group shares its parent series item's `DisplayAt` — `dp1/series.go`'s expansion re-applies it to each one — so one representative value per segment is enough; no edition needs picking first), and occurrence counts only items that are both schedule-active and `displayFilter`-admitted. A group whose OWN segment is itself schedule-inactive has no active slot in `displayed` to compare against at all, so it skips the live-display check entirely and falls straight to its remembered pick (or a fresh roll) — preserving what was last shown rather than reading an unrelated, coincidentally-positioned item as if it were this group's own live choice. `scheduleActiveSegments` itself excludes a content-policy-withheld segment from the preview it hands `displayat.ComputeActiveSet`, rather than computing the cohort over every raw segment and correcting for policy only afterward: `ComputeActiveSet` picks ONE "latest past-due" cohort out of whatever it is given, so a withheld item with a newer past `displayAt` than a legitimately-displayable, older-past one could still win that cohort and wrongly mark the earlier item inactive before `filteredOccurrence`'s own filtering ever runs — shifting a following random group's occurrence onto an unrelated item with no catalog, mode, or schedule-boundary change at all (feralfile-bot F7, second follow-up, 2026-11-13). And the live-display check itself now also skips when the group's own remembered pick is content-policy-withheld, not only when the segment is schedule-inactive: a withheld remembered pick has no slot in the real, already-filtered `displayed` list at all, so occurrence would land on whatever follows it instead, and a coincidental source match there was wrongly adopted as the group's live pick — overwriting the still-withheld remembered one instead of continuing to withhold the same one next tick (feralfile-bot F8, 2026-11-13). F8's own guard reopened a narrower version of F6 it had not been checked against: once the remembered pick is withheld, the live-display check it skips is the ONLY path that would ever notice a newer, independently accepted display request's own fresh random choice, so that choice was silently reverted back to the withheld pick on the very next tick regardless of how long ago it was accepted (feralfile-bot F6, reopened 2026-11-13). Closed at the source rather than by teaching the live-display check to tell the two cases apart: `dp1.CastPlan.RandomPicksFromNarrowed` re-derives, from items a `Narrow(device)` call already returned, exactly which edition each `random`-mode distinct-editions group resolved to — read off the already-narrowed items, never a second, re-rolling call to `NarrowEditions`/`randomEdition` — and `playlist-refresher` exposes `RecordAcceptedPicks` (via `AcceptedPickRecorder`, wired in `main.go` the same reverse direction as `SeriesPlaybackSource`) for `commandrouter` to call the moment a display request is ACCEPTED: `settleSeriesCast`'s own accepted-only defer (the initial display request and any `playlistUrl`/dynamic/static branch that resolves a group) and `recastForMode`'s own re-narrow (a `setSeriesPlayback` switch into `random`, whose re-entrant `Process` call resolves no groups of its own to push, the rebuilt document carrying no `seriesRegistry` marker — so `recastForMode` is the only place that pick is ever recorded). The remembered pick is now correct immediately on acceptance, independent of whether it is withheld, so narrowStable's live-display check (and every guard on it, F6/F7/F8 above) keeps its existing, narrower job: drift recovery and the post-restart case (the in-memory map is empty after a daemon restart), not learning of a newer display at all. The first version of this push, however, was wrong in three ways a `run-reviewer` pair caught, all against the SAME claim (run-reviewer, consolidated, 2026-11-16): first, the pick it pushed was read from `Narrow`'s own unfiltered output, taken BEFORE `commandrouter.Process`'s later content-policy and scheduler filtering — a display request is accepted as soon as any ONE item survives, so a group's own random pick could be the specific item filtering removed and still get pushed as "accepted". `handler.go`'s own push now re-checks, inside the same defer, whether each candidate's Source is still present in `playlist.Items` as it stands by the time the defer runs — after every later filtering stage has already mutated it through the same pointer — by Source membership, never by re-running `RandomPicksFromNarrowed`'s lockstep walk against the filtered list (which filtering can desync, since it can remove items from the middle of a segment's own contribution). `recastForMode`'s own push has no equivalent visibility into the re-entrant `Process` call's internal filtering, so it instead re-checks each candidate's edition against a lock-free `contentpolicy.Store.Snapshot()` read (the same established pattern `narrowStable`'s own `displayFilter` uses) — an accepted, narrower residual risk, since it does not also cover schedule (`displayAt`) exclusion the way `handler.go`'s own check does. Second, `recastForMode` gated its push on the re-entrant `Process` call returning no Go error alone, which a legitimate player refusal (`ok:false`) never sets — it now also checks `playerresponse.OK` on that call's own result, the same two-part check `handler.go`'s defer already made. Third, the push had no ordering guard against two display requests of the same group settling out of order (the command gate's own concurrency budget allows this): `RandomGroupPick` now carries the display request's own acceptance order (`Seq`, from `commandrouter`'s existing `lastSeriesCast.seq` counter), and `RecordAcceptedPicks` only applies a write when it is at least as new as whatever it already holds for that group.

A second `run-reviewer` pair, run against that same fix, found that `recastForMode`'s own push defeated its own `Seq` guard: it captured `seqBefore` and released `lastSeriesCast.mu` *before* calling its re-entrant `Process`, then assumed — never verified — that the re-entrant call's own `rememberSeriesCast` would land at exactly `seqBefore+1`. An unrelated `CMD_DISPLAY_PLAYLIST` display landing in that window (the command gate's heavy tier allows it) advances the SAME shared counter first, so the re-entrant call's real seq becomes something other than `seqBefore+1` — yet the push still recorded `seqBefore+1` as if it were ground truth, which could tie with or appear no older than a genuinely newer display's own real `Seq` for the same group, silently defeating the very ordering guard just added (run-reviewer, consolidated, pass 2, 2026-11-16). Fixed by tagging and pushing the picks under the SAME lock and the SAME `lastSeriesCast.seq == seqBefore+1` check `recastForMode` already performs for its cache restore: only when that check is true is `seqBefore+1` known to be the re-entrant call's actual seq, and only then is it pushed; otherwise the push is dropped entirely (fail closed, matching this branch's established risk posture elsewhere), leaving `narrowStable`'s own live-display self-heal as the fallback for that one tick. A second, lower-severity sighting from the same pass — `survivingRandomPicks`/`survivingContentPolicyPicks` both decide "did this candidate survive" by raw Source-string membership, which the branch's own prior F7 finding already established can coincide across a duplicate-Source item elsewhere in the same playlist — is accepted as the identical, already-accepted risk class `narrowStable`'s own occurrence check carries for the same reason (narrow trigger: needs a duplicate Source *and* a rating/schedule difference between the two same-Source items; no foreign-item leak beyond the duplicate).

A third `run-reviewer` pair, run against that pass's own fix, found the `Seq` ordering guard itself was not durable: `narrowStable`'s two PRE-EXISTING write sites to `randomSeriesPicks` — the live-display reconfirm (which runs on essentially every ordinary `PLAYLIST_REFRESH_INTERVAL` tick for a schedule-active, non-withheld group) and the fresh-roll fallback — each construct a brand-new `randomSeriesPick{}` literal that never set `acceptedSeq`, implicitly resetting it to zero. Once that happened (within ~5 minutes of any accepted push, in the common case), `RecordAcceptedPicks`'s whole ordering check was defeated: any later push, however stale, passed `pick.Seq < 0`, which is never true (run-reviewer, consolidated, pass 3, 2026-11-16). Fixed by having both write sites carry forward the entry's existing `acceptedSeq` (already read into `pick` at the top of this group's own iteration) into the new literal, instead of discarding it — a mechanical, two-line change with no behavior change to the reconfirm/fresh-roll logic itself.

A fourth `run-reviewer` pair, run against that fix, converged on one more gap: the push never fired at all for a `random`-mode group whose own segment carries a `displayAt` in the future at display-acceptance time. `handler.go`'s survival check read `playlist.Items` after `h.scheduler.PrepareWithSource` had already narrowed it down to the active-now cohort — a future segment's items are not members of that cohort at all, so `survivingRandomPicks` found nothing to push, even for a display request that was genuinely accepted (`ok:true`, possibly `deferred:true` when the WHOLE display is future-only) and whose random choice is already final: a `displayAt` schedule only defers WHEN a decided edition reaches the screen, never WHAT it is (run-reviewer, consolidated, pass 4, 2026-11-16). Fixed by capturing a second item list — `scheduleUnfilteredItems`, set only inside the scheduler branch to that branch's own `fullPlaylist.Items` right before `PrepareWithSource` narrows `playlist` itself, i.e. the content-policy-filtered but not-yet-schedule-filtered list — and checking survival against that instead of the final, schedule-narrowed `playlist.Items` whenever the scheduler branch ran. `recastForMode`'s own push is unaffected: its `survivingContentPolicyPicks` check was never schedule-aware in the first place (an already-accepted, narrower residual risk from an earlier pass), so this gap did not exist there to begin with.

A fifth `run-reviewer` pair, run against that fix (the last inner pass this fix-review run allows), split: one reviewer found `RandomPicksFromNarrowed`'s pick-detection condition never checked `seg.Group.Resolved`, so `unresolvedSeriesGroup`'s catalog-failure fallback (`ArtworkModel` left at its zero value, which `hasDistinctEditions()` treats as true BY DESIGN for the unrelated displaying decision) satisfied the condition and reported a "pick" for the bare representative on ANY transient catalog error on ANY later display of an already-resolved series — not only a `setSeriesPlayback` change. Tagged with a strictly newer `Seq` (every display request increments the shared counter), that false pick unconditionally overwrote a genuinely remembered one via `RecordAcceptedPicks`, and `narrowStable`'s own `pickValid` mismatch on the next tick does not restore the original pick — it forces a brand-new random roll, permanently losing it. The other reviewer, investigating the identical mechanism, read `pickValid`'s self-correction as sufficient and returned accept; the orchestrator read the fresh-roll fallback directly and confirmed it is a NEW roll, not a restore, so the first reviewer's finding stood (run-reviewer, consolidated, pass 5, 2026-11-16). Fixed by adding `seg.Group.Resolved &&` to the condition — the same gate `CastPlan.HasSeriesGroups`/`Full()` already use to exclude this identical fallback shape for their own, unrelated reasons.
- **Which fields an edition takes from the item in hand.** The catalog merges each edition against **its own** stored copy of the series item, taken at its last ingest, so that copy is not necessarily the document being played. Curation fields are the item in hand's outright: `displayAt` is reset before being re-applied, because a stale schedule both makes the display request preflight read an unscheduled playlist as scheduled and arms a timer nothing intends; `contentRating`/`contentReasons` are the one asymmetry — they may only ever move an edition toward being withheld. The item in hand fills a rating the edition does not state and tightens one it does, but an edition the catalog rated **more strictly** keeps its own, and nothing clears a rating: both loosening directions are the same defect. A `general` series can legitimately contain one `mature` edition (the catalog's merger preserves each edition's own rating), and copying the series item's `general` over it downgraded that edition, after which the default policy admitted a mature work on a device configured to hide it (feralfile-bot F5, 2026-10-29); clearing instead would let a `mature` series whose rating reached the catalog but not this copy stop being refused. "Stricter" is a comparison rather than a special case for `mature`, so the sibling shape goes the same way: a label this build cannot read is unrated to `contentpolicy` and withheld by the operator's `blockUnratedCurated` gate, so a series item's `general` must not overwrite that either. Reasons travel with whichever rating was applied. Playback settings the catalog also inherited (`duration`, `license`, `display`, `override`) are **not** re-based: they stand exactly as the catalog merged them. Re-basing them needs to know which editions stated a value for themselves, and the `/editions` answer carries merged items with no field origin — inferring it from how many editions share a value reads a curator's shared override as an inherited default and overwrites it, so a series whose editions deliberately state 20 against a series duration of 5 played 5 (feralfile-bot F4, 2026-10-29). The accepted cost is the other direction: a series item edited after the catalog's last ingest plays its editions on the catalog's older playback settings, the same staleness an unreachable catalog degrades to. Closing it needs the catalog to state which fields each edition stated for itself, which is a cross-repo change. `repro`, `title`/`slug` and `ref`/`refHash`/`inlineManifest` stay the edition's.

### Series playback resolution (feral-file/ffos-user#425)

Choosing which of a series' editions actually play is the daemon's, not the player's — the reverse of this doc's earlier claim (and of `ff-player#320`, which is being reduced accordingly). The player receives an ordinary DP-1 playlist with no notion of a series, no group marker, no mode field, and nothing left to narrow.

- **Where it runs.** Every `CMD_DISPLAY_PLAYLIST` display path calls `dp1.ResolveSeriesCastPlan` instead of `ExpandSeriesItems` (feral-file/ffos-user#452): `commandrouter`'s static `dp1_call` branch, reading the verbatim bytes the document was decoded from (`Command.RawArguments` — a per-item `seriesPlayback` read needs them, since `dp1-go`'s typed `PlaylistItem` has no such field); and `ProcessPlaylistURLForCast`/`ProcessDynamicPlaylistForCast` for a `playlistUrl` display or a `dp1_call` carrying a `dynamicQuery`, reading the fetched document's own raw bytes (`fetchPlaylist` keeps them) or `nil` for a synthesized dynamic item, which has none.
- **Resolution.** Per series item: the device-level override (nullable, see below) wins when set; otherwise the item's own `seriesPlayback`, read from the raw bytes; otherwise `full` — the same always-expand default every caller already had before this issue, so content that states nothing keeps displaying exactly as it does today. `full`/`first`/`random` narrow to the full edition set, the representative, or one genuinely randomly-picked edition respectively, each gated by `artworkModel.hasDistinctEditions()`: a `single`/`multi` series (identical or singleton editions) always narrows to the representative regardless of mode, since there is nothing distinct to choose between. `random` picks once, at display/narrow time (`math/rand/v2`, self-seeded) — FF1 still has no re-roll-per-loop behavior, so a fresh pick happens on each new display request or `setSeriesPlayback` re-display, not on each loop iteration (`dp1.NarrowEditions`).
- **Grouping key.** Contract chain + address + `seriesId`, never `seriesId` alone — two different contracts sharing a numeric `seriesId` are distinct series (feralfile-bot's F1 evidence on `ff-player#320`).
- **Device-level override.** A nullable series-playback setting (`components/feral-controld/seriesplayback`), persisted the same way content policy is (atomic file write, same `.state` directory) but without content policy's CDP acknowledgement — the player never sees this setting, so there is nothing for it to acknowledge. Set and read via `setSeriesPlayback`/`getSeriesPlayback` (controld-owned, never forwarded to `window.handleCDPRequest` — see `controld-inbound-controller-messages.md`). Reset on factory reset, same as content policy and the device name.
- **Status exposure.** The current override also rides `PlayerStatus.DeviceSettings.SeriesPlayback` (wire key `deviceSettings.seriesPlayback`) passively, on every poller-pushed `player_status` notification and on a direct `checkStatus` reply, not only in reply to an explicit `getSeriesPlayback` query — same controld-owned, drop-then-set contract as `deviceSettings.showingKey`/`overlay`: any player-supplied value is dropped and the key is set only from the device's own store. Omitted when no override is set.
- **Changing the setting re-displays.** The full (unnarrowed) edition set is always fetched when a series is resolved, regardless of which mode it narrows to, and kept (`dp1.CastPlan`) alongside the currently displayed display request (`commandrouter`'s `lastSeriesCast`) so a later setting change re-narrows and re-displays with no second catalog call. When nothing currently displayed resolved a series this boot (a fresh process, or the screen shows plain content), a setting change is a pure persist with no re-display: once a series is narrowed and display, the player's playlist carries no marker telling controld one was ever there, so there is nothing to re-fetch FOR.

### Relayer errors

Most command failures are not standardized: when an executor command fails, `controld` logs the error and does not send an explicit error response to the relayer unless the command protocol requires a reply. When adding new commands that need error responses, document the response shape in code comments near the command handler.

**Command-storm rejection (standardized).** Command-storm protection (see below) is one of two paths with a defined controller-visible error envelope (the other is the dead-source display rejection below). When the command router rejects a command (rate limit or concurrency budget) or the relayer sheds a command under dispatch saturation, the controller receives an RPC response whose `message` body is:

```json
{
  "error": "rate_limited",
  "command": "displayPlaylist",
  "message": "human-readable reason"
}
```

The command-router rejection reply (rate limit / concurrency budget) is reliable. The relayer-side shed reply under **dispatch saturation** is **best-effort**: to avoid blocking its read loop under a sustained storm, the relayer drops the reply when its shed-response writers are all busy. Controllers must not rely on receiving it for that case and should fall back to a request timeout and retry.

The LAN-hub ingress reports the same condition with HTTP `429 Too Many Requests`. Controllers should treat both as "device busy" and back off; the command was not applied.

**Dead-source display rejection (standardized).** A `displayPlaylist` display whose every resolved item source is definitively unreachable is rejected at accept time instead of being forwarded to the player and reported as playing (feral-file/ffos-user#304). "Definitively" is the accept-time L0 media probe pass of feral-file/ffos-user#392 (`docs/media-health.md`): an identity-independent HTTP 4xx answer, a failed L0 content rule (a gateway error page or directory listing served with 200, a declared image/video/audio whose bytes are text, an empty, truncated or corrupt container), an unresolvable host, a `data:` URI with malformed metadata (payload bytes are not validated), or a conclusive `broken` record already in the device's observation store. The controller receives a reliable RPC response (command-router path, never the best-effort shed path) whose `message` body is:

```json
{
  "ok": false,
  "error": "sourceUnreachable",
  "command": "displayPlaylist",
  "message": "sourceUnreachable: no playlist item source is loadable (item 0: HTTP 400; item 1: HTTP 404)"
}
```

`ok: false` is contractual — existing controllers decide success by that field. The human-readable `message` names items by INDEX and HTTP STATUS, or by the probe's reason code for a content or DNS verdict (`item 2: type_mismatch`, `item 3: dns`, `item 4: unusable data: URI` — the closed vocabulary of `docs/media-health.md`), capped at 10 entries plus an `and N more` count; it never carries source URLs (resolved sources are playlist content the caller may not have supplied, and signed CDN URLs carry credentials in their query strings). The error name matches DP-1 core spec §14's `sourceUnreachable` player error code.

The LAN-hub ingress reports the same condition with HTTP `422 Unprocessable Entity`, body = the same `message` text. In both transports the command was **not applied** — the device keeps displaying what it had. This is a caller-input error, not "device busy": retrying without fixing the sources fails again. Two conditions are deliberately never rejected by this path: a `displayAt`-scheduled playlist (its sources may legitimately be dead until go-live, so it is not probed at all — the preflight adds no latency in front of a due cutover), and a playlist with at least one cached offline capture whose replay scope also arms at least one cached source at accept time (replay can then serve it regardless of origin state; if the scope sync fails or arms nothing, the rejection stands). ONE cached item out of N is the intended rescue bar: a mostly-dead request with a single capture is accepted and reported `ok` — the uncached items render as failures, which is strictly better than discarding the one item that can play — and a controller gets no distinct signal for the partial case. Anything short of a definitive dead verdict for every item — network errors, timeouts, auth walls/bot challenges (401/403/406/407/408/416/429), 5xx — fails open and the request proceeds.

A partially dead display is accepted and the dead items are not merely logged: their verdicts go to the observation store, and on every push (display, scheduler cutover, refresher soft refresh and force display) the player receives a controld-owned `mediaHealth` request field — `{"<item.source>": {"state":"broken","category":"…","reason":"…"}}`, conclusively broken items only, sent only when the installed player manifest declares `contracts.mediaHealth` — so it skips them without mounting; the items stay listed and are reported with their reason. Any `mediaHealth` a controller puts on a display request is dropped.

The pass has an operator kill switch: `{"mediaHealth": {"disabled": true}}` in the controld config (the retired `{"sourceProbe": {"disabled": true}}` is read the same way) restores the pre-#304 always-forward behavior at the next daemon start, and also turns off the store, the hints, the lookahead and the per-item status. It exists because the verdict table's accepted residual — an origin that answers this probe's identity an HTTP 4xx while still rendering in the kiosk (the `uarewrite` class) — must be recoverable in the field by a config edit rather than a package rollback.

### Command-storm protection

`feral-controld` protects the shared command path from flooding across both the relayer and LAN-hub ingress (see feral-file/ffos-user#208). High-cost or disruptive commands are rate-limited, deduped, and bounded by a global concurrency budget; internal lifecycle flows (e.g. OOM recovery) bypass the gate so client traffic cannot shed them.

It is on by default with tuned defaults. The optional `commandStorm` config section tunes it:

```json
{
  "commandStorm": {
    "disabled": false,
    "maxConcurrent": 16
  }
}
```

- `disabled` (default `false`) — turn the gate off entirely. Accept-time source probes still enforce their own process-wide 8 MiB TLS/header parsing budget; disabling the command gate does not disable that resource bound.
- `maxConcurrent` (default `16`, used when `> 0`) — requested global in-flight command budget. A command's internal weight is clamped to this budget, so setting it below a heavy command's weight throttles that command (it reserves the whole budget while in flight) rather than rejecting it forever. Source-preflight memory admission is independent: a probe uses a status-only HTTP/1 client that accepts at most 64 KiB and 128 fields across informational plus final header blocks, discards fields through a fixed reader rather than building a `MIMEHeader` map, and closes before the body so trailers are never parsed. Its shared 8 MiB semaphore has 32 x 256 KiB budget units: HTTP spends one; HTTPS spends four (1 MiB), limits all peer handshake bytes to 64 KiB before certificate parsing, and does not retain TLS connection state. Slow probes queue on those weighted units instead of shrinking the command gate and rejecting unrelated controls. `commandStorm.disabled: true` removes the command gate but not the probe parsing-memory bound; `sourceProbe.disabled: true` removes the probe surface entirely.

### Provisioning join errors

There is no BLE error-code table. Join failures surface through the captive portal instead: `wifictl` classifies an `nmcli` join failure as auth (wrong password), SSID-not-found, timeout, or unknown, and the provisioning machine renders the corresponding reason on the portal `/status` response (`state: "failed"`, plus `reason` / `message`) while re-raising the AP for a retry.

---

## Timeout and Retry Expectations Across Service Boundaries

### D-Bus call timeouts

| Caller | Callee | Method | Timeout |
|---|---|---|---|
| `feral-controld` | `feral-sys-monitord` | `GetConnectivityStatus` | 7 seconds |

RPCs that timeout should log the error and either fail the calling operation or fall back to a cached/default value. Do not silently swallow D-Bus timeouts. With the setupd merge, controld no longer waits on a peer daemon at startup or issues cross-process `GetRelayerTopicID` calls; the topic is read directly from local state.

### Relayer connection

`feral-controld` retries the relayer WebSocket connection with exponential back-off. The relayer connection is conditional on reachability ONLY (`GetConnectivityStatus` returning true) — never on a persisted `TopicID`. Connecting with an **empty** topic is the designed topic-assignment path: the connect URL omits the `topicID` parameter and the server answers with a `MESSAGE_ID_SYSTEM` carrying the assigned topic, which the mediator persists. Gating on a non-empty topic would deadlock a factory-fresh device that boots already online (no `connectivity_change` edge ever fires on it). When the device is offline, `controld` waits for the `connectivity_change` D-Bus signal before attempting to connect.

### OTA gate (`otagate`)

The OTA gate is single-flight across its entry points via one `singleflight` key (`"ota"`): concurrent callers **coalesce** onto the one in-flight update and share its result rather than being rejected. The entry points are:

- `RequestUpdate` — the user-triggered `updateToLatestVersion` command, mode `Available` (update to any newer version). The command does **not** wait on it: `devicectl` ACKs immediately and runs this on a detached goroutine, because a successful ladder ends in a reboot that would kill the reply in flight. The outcome reaches the caller only through screen narration and the post-reboot `installedVersion`.
- `EnsureLatestBeforeClaim` — the mandatory pre-claim gate, mode `Required` (update only if a mandatory/minimum version demands it).
- `EnsureLatestAtStartup` — the boot-time mandatory check for **settled (claimed)** devices, mode `Required`, restoring the setupd-era "Required-mode check on every boot with internet" for the Ready phase. Triggered by the provisioning notifier's WAN-confirmed transitions (`StateOnline`, or `StateUnprovisioned` with reason `unprovisioned`), it runs once per process; a `VersionCheckFailed` outcome retries with the auto-claim backoff bounded at 8 attempts, after which the nightly updater timer owns the update. The trigger is wired **only when controld started within the two-minute kernel boot window** (`feral-controld.service` is `Restart=always`, so an ungated hook would let a mid-exhibition daemon crash-restart spring a required update and reboot on a healthy playing device). Its guard predicate is `claimSettled()` — the exact complement of the pre-claim gate's early return — so for any device state exactly one of the two online-triggered flows owns the boot gate. Independently of that trigger-wiring gate, the gate re-checks its OWN, WIDER `startupOTAGateEntryWindow` (30 minutes) at entry, every time the hook fires — deliberately wider than the two-minute wiring window above, because WAN routinely trails boot by several minutes on a site-wide power restore, exactly the boot this gate most needs to cover. Checked once, at entry only, not on every retry: a gate that started inside the 30-minute window may keep retrying a failing version check (bounded at ~22.5 minutes across `startupOTAGateMaxCheckAttempts`) well past it — boot-time DNS convergence is the common cause, and per-retry re-probing would defeat that rationale.

Updates are **always driven locally** now — the gate starts the updater systemd unit on-device and tails its log. There is no remote/BLE-triggered update path, and the setupd `setup_phase` machine and `pre_failure_phase` persistence were deliberately not ported; the gate tracks only in-memory `Mode`/`Result` enums and a permanent-failure latch.

Two retry ladders:

- **Version-check ladder:** up to 3 attempts, fixed 2-second wait between them, each attempt capped at a 10-second per-request timeout so an unstable connection fails fast with a classified network error instead of hanging. A failed version check returns `ResultVersionCheckFailed` and **does not latch**.
- **Update-spawn ladder:** up to `MaxUpdateRetries = 3` attempts; a transient failure before the final attempt backs off `2^attempt` seconds (2s then 4s) and retries. A permanent failure — or a transient failure on the final attempt — **latches** the in-memory permanent-failure state and fires the `OnPermanentFailure` callback. An explicit retry clears the latch. Transient vs. permanent is decided by exact-string matching against the `ffos` updater script messages (`classifyUpdaterMessage`), so that companion script output must stay aligned.

The setupd one-attempt BLE refresh variant (`RefreshRetries::Single`) is intentionally absent — there is no BLE response deadline to protect.

**Narrator policy on `OnPermanentFailure`** (all three entry points share one gate and one callback): decided at emit time by reading the LIVE claim state, not the state at flight start — a settled-device `updateToLatestVersion` call that joins an in-flight update another (pre-claim) caller started still gets the settled policy. Claim not settled: today's behavior, the pairing flow's `join_failed` narration. Claim settled: there is no "join" to fail, so the callback instead hides a stuck `updating` overlay (`HideIfShowing`) and logs — it never repaints `join_failed` over a claimed device. A separate post-ladder watchdog (`Deps.OnUpdateSucceededNoReboot`, default 5 minutes) hides a stuck `updating` overlay if a successful ladder's expected reboot never happens.

---

## Protocol Invariants Agents Must Not Break

1. The relayer `messageID == "system"` path is the canonical source of the device's `TopicID`. Do not add a second path that sets `TopicID` without going through this flow.
2. The `TopicID` is read from local state (`controld.state`); it is no longer fetched via a cross-process `GetRelayerTopicID` D-Bus RPC. Do not reintroduce a peer-daemon dependency for the topic.
3. `sysmetrics` signal body is a JSON-encoded byte slice. Consumers unmarshal it into the metrics struct. Adding fields to the struct is safe; removing or renaming fields is a breaking change.
   - `gpu.gpu_busy` is the driver-reported utilization field and should be preferred by app consumers when they need a direct busy percentage.
   - `gpu.current_frequency / gpu.max_frequency` remains available as a clock-ratio fallback, but it is not a substitute for actual utilization.
4. `connectivity_change` signal body is a single `bool`. It must stay a single `bool`. If more data is needed, add a new signal rather than replacing this one.
5. The claim QR `device_info` string is a single pipe-delimited field list kept byte-identical to the pre-merge format. Do not reorder or re-encode it without a coordinated mobile-app release.
6. The LAN hub `POST /api/cast` accepts exactly the same command envelope as the relayer, and both paths share `commandrouter`. Do not diverge them without explicit justification.

### Read-only mint-pairing session state

`getMintPairingSession` is an owner-only, in-process snapshot of mint-pairing
session state, independent of screen overlay state. It must perform no broker
or CDP I/O and must not start, cancel, renew, or re-display a session. Session
workers own cleanup; querying an expired device-created session reports none
without canceling it. The wire schema is documented in
`controld-inbound-controller-messages.md`.
