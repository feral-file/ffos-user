# Media health: device-side media probes and the observation store

Issue: feral-file/ffos-user#392. Design discussion and decisions:
https://github.com/feral-file/ffos-user/issues/392#issuecomment-6626228523.

The FF1 keeps its own record of whether each artwork URL it is handed can be
played. `feral-controld` observes at three layers, writes one record per
source into a permanent store, hints the player past items it has concluded
are broken, and reports one verdict per item to the app. Nothing central is
consulted and nothing leaves the device.

| Layer | When | What it sees | Package |
|---|---|---|---|
| L0 | before play (the accept-time pass) and ahead of play (the lookahead) | the first 32 KiB of the source: HTTP status, declared vs sniffed type, gateway error pages and directory listings, corrupt containers | `mediahealth` (rules), `offlinecache` (the guarded fetch) |
| play | every `checkStatus` poll | what the player reported for each item it mounted: ready, or failed at which stage | `mediahealth` (drain), `status` (poll) |
| L1 | nightly, while the panel sleeps (`mediaHealth.l1.enabled`, off by default) | a rendered frame of a software work: blank, or a known error-page fingerprint | `mediahealth` (classifier, runner), `offlinecache` (the headless render) |

Two rules bind every writer:

1. **No observation hides a work.** The device skips an item only on its own
   conclusive verdict: a `broken` record inside its recheck window. A transient
   failure (429, 5xx, timeout, guard refusal) is never persisted as a verdict.
   The one exception is corroborated over time: an origin that gives no
   usable answer on every counted attempt for a day, each while the device
   reached other origins, is broken (see the unreachable streak below).
   L1 verdicts are reported as `suspect` and never skip anything. No central
   block list is ever consumed.
2. **Source URLs stay on the device.** The record holds the source because
   hints are keyed by it over loopback CDP; status surfaces, error messages
   and log lines carry no URL (log lines use the redacted label: scheme, host,
   path).

## The record (`mediahealth.Record`)

One per source, keyed by `sha256(item.source)` — the same key the offline
cache uses (`offlinecache.SourceKey`), pinned equal by a test.

| Field | Meaning |
|---|---|
| `state` | `ok`, `broken`, `suspect`; absent = unknown |
| `category` | the app-facing class (table below) |
| `reason` | the detail code: the indexer's L0 taxonomy or a play stage |
| `layer` | `l0`, `play`, `l1`: which probe set the current state |
| `wireUrl`, `host` | what L0 actually dialed, after the kiosk gateway rewrite and redirects |
| `httpStatus`, `declaredType`, `sniffedType`, `mediaType` | evidence |
| `checkedAt`, `recheckAfter` | when the state was set and when it is due for another look |
| `observedAt` | when the device last really looked at the source, whether or not the look changed the verdict: a probe that got an answer (or none while other origins answered), a play outcome, a wall frame, a nightly render, a document the kiosk loaded 2xx (at most one write a minute for that alone; a source with no record gets one holding just the look). Never an answer served from the store, a player skip on a hint, a device-local failure, or an attempt with no answer during an outage. The report's `lastObservedAt`, with `checkedAt`; absent while nothing was a look. `observedTracked` marks a record written since the field exists: an older record is seeded once, when read, from its play, probe, wall and render times, and keeps the maximum from then on |
| `lastError`, `lastErrorAt` | the most recent transient attempt; never changes state |
| `plays` | ok / fail / skipped counts, consecutive failures, the last failure (stage, code, media type, attempt) |
| `build` | the controld version that wrote the verdict |

**Recheck policy.** Records never expire.

| state | re-probed | note |
|---|---|---|
| broken | after 24 h; after 7 consecutive broken rechecks, after 7 d | the hint keeps skipping until a reprobe or a play success heals it |
| ok | after 7 d | a play success refreshes it for free |
| transient (any state) | next attempt after 1 h (`retryAfter`) | the stored state is untouched; an expired broken verdict is NOT revived — the hold delays the probe, never the skip |
| unreachable streak (`unreachableSince`, `unreachableFailures`) | with the transient hold | broken (`unreachable` → `source_unreachable`, or `dns` → `source_missing` for a DNS-only failure; layer `l0`) once at least 3 counted failures span 24 h; any answer ends the streak |
| broken, from the play layer | after 24 h; after 7 consecutive re-conclusions, after 7 d | the same backoff as L0, so a work that stays dead costs one failed play a week, not a day |

A broken record **past** its recheck window is still shown to the app as
broken (it is the last thing observed) but no longer hints and no longer
counts toward rejecting a display request.

## Categories (what the app shows)

| category | reasons | state |
|---|---|---|
| `source_missing` | `http_status` 404/410/400-class, `dns` | broken |
| `source_unreachable` | `unreachable` (a day of attempts with no usable answer, each while other origins answered — including a gateway's unconfirmed 404 for a content-addressed source), and a play-layer `render_detect` 404/410-class answer for a content-addressed source (one gateway's answer; the play layer has no second gateway to confirm absence) | broken |
| `source_blocked` | the player's own HEAD saw 401/403 (`render_detect` with that code). L0 treats those as transient because its request identity is not the kiosk's | broken, corroborated |
| `not_media` | `type_mismatch`, `directory_listing`, `known_error_page`; `render_known_bad` (a frame — L1 or the wall — matching a known-bad fingerprint: a gateway's error page served with a 200, the same fact) | broken; `render_known_bad` is suspect, or broken when corroborated and `renderConclusive` |
| `corrupt_file` | `zero_length`, `truncated`, `container_invalid` | broken |
| `unsupported` | `unsupported_scheme`, `data_uri_invalid`, `unsupported_mime_type` (a `data:` URI declaring a type the kiosk cannot display), `transport` (reserved) | broken |
| `render_failed` | `render_detect`, `render_load`, `render_decode`, `render_watchdog`, `render_exhausted` | broken, corroborated |
| `render_blank` | `render_blank` (a frame — L1 or the wall — with no content) | suspect, or broken when corroborated and `renderConclusive` |
| `device_limit` | `webgl_lost` | recorded on `plays.lastFail` only; never a verdict |

## L0: the probe

Ported from `ff-indexer-v2/docs/media_viewability.md` with the rules in the
indexer's order, so a device verdict and an indexer verdict for the same bytes
agree. The regression inputs travel with the port (`mediahealth/validator_test.go`).

- One ranged GET of `bytes=0-32767` through the offline cache's guarded
  client (`offlinecache.NewMediaHealthFetcher`): source guard (reserved
  addresses, non-http schemes, every resolved address), guarded redirects (at
  most 10 hops, each re-checked, Referer stripped), no proxy, keep-alives off
  so `net/http` can never silently replay a request, 64 KiB response-header
  ceiling, a process-wide admission budget on in-flight parses (32 HTTP or 8
  TLS peers — re-admitted per hop, so a plain-HTTP request that redirects to
  HTTPS pays the TLS weight before the handshake; it releases its hold before
  acquiring the larger one, never hold-and-wait), and a hard cap on body
  bytes read.
- The probe dials the **wire the kiosk would**: a content-addressed path on a
  hostile gateway (`ipfs.io`, `dweb.link`) goes to the replacement gateway and
  any other path on those hosts gets the `uarewrite` User-Agent; every other
  request carries the kiosk Chromium's **own** User-Agent, read from the
  kiosk's DevTools endpoint (`/json/version`, every 10 min, the last good value
  kept; the client default until the first read). Never a made-up browser
  string: it is the agent the wall itself sends, so a CDN that refuses
  non-browser clients (bits.raster.art: 403 to Go's default agent, 200 to the
  kiosk) answers the probe as it answers the wall. All of this exactly as the
  kiosk interceptor does — on the initial URL and on **every redirect hop**
  (the interceptor evaluates its policy per request), each re-pointed before
  the guard and the dial, so a source that redirects onto a retired gateway
  is judged at the replacement, not at the retired gateway's 404. A **bare
  CID with a query** (`/ipfs/<cid>?fxhash=…`, the shape fxhash gentk v1/v2
  metadata carries) is dialed as `/ipfs/<cid>/?fxhash=…` on any host, the
  way the kiosk loads it: every gateway measured 301s the bare shape to
  `/<cid>/` and drops the query, the sketch reads a null hash, and the
  iframe still reports ready (PR #438 review). The kiosk interceptor heals
  the same shape with a **synthetic 301** to the slashed URL on a navigation
  (a `url` override would keep the document URL bare and send `./bundle.js`
  to `/ipfs/bundle.js`); a subresource of the shape takes the plain
  override. The gateway fallback (below) dials the slashed form too. One
  parser decides the shape for all three: `contentpath.SlashBeforeQuery`.
- A 206 is trusted only with a `Content-Range` starting at byte 0; otherwise,
  and on 416, and when a valid prefix is shorter than 512 bytes and shorter
  than the resource, the probe retries once without `Range`. A 206 to an
  unranged request is broken (`http_status`).
- Status table: 2xx → content rules; 400/404/410-class → dead; 401, 403, 406,
  407, 408, 416, 429 and every 5xx → transient; a 3xx that survives the
  redirect chain → transient. NXDOMAIN → dead (`dns`); every other transport
  failure → transient, including a deadline that expires mid-body (judged
  before any byte count: a timed-out short read is not truncation).
- **Gateway fallback for IPFS and Arweave.** On a content-addressed path —
  `/ipfs/<cid>` on any host, or `/<43-character transaction id>` on an
  Arweave gateway, as the `contentpath` package parses them: slash runs and
  repeated `ipfs` segments before the id are collapsed (`/ipfs//<cid>`,
  `/ipfs/ipfs/<cid>`), the same parser the kiosk rewrite uses, so the probe
  and the wall agree on which sources are content-addressed — a 404 or 410 means "this gateway could not retrieve it",
  not "it does not exist": on the office FF1, 7 of 60 healthy works in a
  labeled fixture read 404 from arweave.net while ar-io.dev served them. So
  the probe tries the network's other configured gateways
  (`mediaHealth.ipfsGateways`, `mediaHealth.arweaveGateways`), in order, at
  most two, inside the same item deadline, stopping at the first that serves:
  - **one serves it:** its bytes are judged by the normal content rules.
    Valid media is `ok` with `servedBy` = that gateway, and the kiosk loads
    the work through it (below), so the verdict and the wall agree;
  - **its content rule fails:** that is a verdict about the content, and it
    stands;
  - **every gateway says 404/410:** `broken`;
  - **nothing else answers** — a 5xx, a timeout, or any other status (402,
    403, 429: the gateway's policy, never the content's) — **or no other
    gateway is configured for the network:** a transient `server_error`
    feeding the unreachable streak; one gateway's 404 is never a verdict on
    its own. A deadline that runs out during the fallback at display records
    nothing, like any display request timeout.

  The confirmation is the request the kiosk makes — **no `Range` header**,
  the body read capped at the probe window — not the probe's ranged read.
  ar-io.dev served a 32 KiB range of a 195 MB video and answered the
  whole-file load with `402 Payment Required` (an x402 offer for "data
  egress"); on the ranged read it looked like a serving gateway, and every
  item routed through it failed to play (office FF1, 2026-11-06). The
  shipped Arweave list is therefore `arweave.net` alone — a fallback for
  sources on any other Arweave gateway, none for sources on arweave.net
  itself — and ar-io.dev was dropped. Add a fallback only after a whole-file
  load of a large work has been seen to succeed from the device.

  **The kiosk applies it.** The kiosk's request interceptor (`uarewrite`)
  asks the store for every `/ipfs/` request on any host and every request on
  an Arweave gateway: when the content's id has a `servedBy` record, the
  request goes to the same path and query on that gateway, invisibly to the
  page — the source, the offline-cache identity and every log keep the
  original URL, and a work's own files under the same CID or transaction
  follow. The override targets only a configured gateway origin plus the
  request's own path and query, never a URL from playlist content. It is
  indexed by route — the content id plus the gateway the source names — with
  one entry per source that needs it, in the store's `servedBy` bucket
  (mirrored in memory for the per-request lookup). A route stays while any
  source on it still needs the fallback, so one source recovering never
  drops another's — another file under the same CID, or the same CID named
  through another gateway — and it survives a restart. The choice is per
  source, not per route: two files under one CID can need different
  fallbacks (the first gateway serves `a.html` but answers 404 for
  `b.html`, which the second serves), so a request that is a recorded
  source loads through the gateway that served that source — its own
  gateway included: every ok content-addressed source is indexed, with `""`
  for "its own gateway", so a source that recovered while another file
  under the CID still needs a fallback is never mistaken for an untied
  request — a work's own files follow the document that embeds them (the
  request's `Referer`, which a same-origin subresource carries in full), and
  only a request nothing ties to a source takes the route's stable
  best-effort fallback. Only routes with a fallback are held in memory;
  the rest stay in the bucket, so memory is bounded by the sources that
  need a fallback. The override only ever targets a gateway still on the
  operator's lists: at startup a recorded fallback that is no longer
  configured is dropped and its source made due, so removing a gateway
  from the config (as ar-io.dev was) takes effect on the next restart, not
  when the 7-day ok verdict expires. Every probe still
  tries the source's own gateway first, so when it serves again `servedBy`
  clears and the kiosk goes back to it. A `broken` conclusion from ANY
  layer clears it too: a play-layer verdict over a work "served by" a
  fallback must not leave the kiosk loading the gateway the verdict has just
  proven does not play it. Without the interceptor
  (`gatewayUserAgent.enabled: false`) a fallback gateway serving a work is
  reported as a gateway failure (`server_error`, an answer that ends the
  streak) instead of `ok`: the verdict never claims what the wall cannot do.
  The kiosk observer matches a request loaded through a fallback gateway to
  its wall source by content id.
- **Unreachable streak.** An attempt in which the origin gives no usable
  answer is transient on its own, because it can be the device's network.
  Three classes count: DNS short of NXDOMAIN (SERVFAIL, a resolver timeout —
  expired domains answer SERVFAIL on most resolvers), no response at all (a
  timeout before any header, a refused or reset connection, a TLS failure —
  a retired gateway whose DNS still points at servers that drop
  connections), and a 5xx without `Retry-After`. Any answer ends the
  streak, including a 401/403/429, a 503 that names a `Retry-After`, and a
  deadline that expires mid-body, so a slow but alive origin never
  concludes. An attempt counts only when the device demonstrably reaches
  other origins: controld's internet verdict is online, or a DIFFERENT host
  gave an end-to-end answer (a 2xx–4xx, or a definitive NXDOMAIN) within the
  last hour. The evidence is read before the attempt's own answer is added,
  the failing host never vouches for itself, and a 5xx is never evidence: a
  captive portal or broken proxy answers 502 for every host. At 3 counted attempts spanning 24 h
  the record is broken (`unreachable`, or `dns` when the last attempt was a
  DNS failure) with the normal broken recheck, so it heals on the first
  answer. A probe cut short by the display request pass's own 10 s ceiling, rather
  than its 5 s item deadline, records nothing at all: running out of our
  own budget says nothing about the source, and an unrecorded item is
  reached by the lookahead within seconds. Fetch
  errors carry redacted URLs, so a signed redirect hop never reaches a log
  line or a stored `lastError`.
- Content rules, first failing rule wins, anything ambiguous is healthy:
  `zero_length`, `truncated` (judged against what THIS response promised, never
  the Content-Range total), sniff with `mimetype` v1.4.9 (pinned: verdicts are
  version-sensitive), `directory_listing` (two Kubo signals together, never a
  lone substring), `known_error_page` (operator markers,
  `mediaHealth.knownBadPageMarkers`), `type_mismatch` (declared image/video/
  audio sniffed as html/plain/json; text-based media types exempt),
  `container_invalid` (PNG, GIF, WebP, JPEG headers). The JPEG walk reads
  segments the way Chromium's decoder does: stray bytes between segments
  are skipped to the next marker (libjpeg warns and decodes on), and only a
  segment length below 2 is corrupt. Rejecting stray bytes outright marked
  two complete images `corrupt_file` and skipped them (38 bytes of an
  orphaned Photoshop block after the Exif segment, office FF1, 2026-11-06).
- `data:` URIs never dial. Proven-malformed metadata is dead. A well-formed
  one has its payload judged in place, by ff-indexer-v2's `data:` rule with
  Chromium's decoding (percent-decoding, then forgiving base64; only the
  first probe window of a large payload is decoded): a declared type the
  kiosk cannot display (anything but image/video/audio/text/model,
  `application/json`, `application/pdf`) is `unsupported_mime_type`, an
  empty payload `zero_length`, a payload whose sniffed type does not match
  the declared one `type_mismatch`. The kiosk renders a `data:` URI by its
  declared type, so a mismatch is what the wall shows: an SVG declared
  `application/json` shows the JSON viewer, a poem declared `text/markdown`
  a blank frame, and the player reports both as `ready`. Two allowances
  for what Chromium draws anyway: an image/video/audio type matches any
  sniffed type in the same family (those elements sniff), and `text/html`
  matches any text, XML or JSON body. A payload that passes is recorded
  `ok` (layer `l0`); one that does not decode is a reasoned inconclusive (a
  hold, no verdict). Every verdict is recorded and hinted like any other;
  the display request pass writes a passing one only when its record is due, and the
  lookahead walk and the sweep settle due `data:` records without
  network.
- onchfs works (`https://<base32 root>.onchfs.invalid/…`, ffos-user#427,
  [`onchfs.md`](onchfs.md)) never dial either: the device reads them from
  chain and verifies every byte when it reads them, so there is no origin
  to judge. The pass settles them inconclusive with no reason (never
  recorded), and `IsDeviceHeld` (`data:` or onchfs) keeps them out of the
  kiosk navigation observer, inferred play failures and the L1 render
  probe; the outcome drain (`Service.applyEntry`) records no player entry
  for an onchfs source, so a work not yet read from chain that the player
  fails is never counted. An RPC outage therefore cannot mark an onchfs
  work broken.
- Everything the pass settles outside the worker pool (`data:` URIs, a shared verdict fanned out to wire-identical siblings) is written in
  one store transaction after the request barrier, so a playlist repeating
  one source thousands of times costs one request and one write.

### The accept-time pass (replaces the #304 preflight)

`commandrouter`'s `displayPlaylist` runs `mediahealth.Prober.Preflight` over
the resolved sources after DP-1 resolution and before the playback lock. Shape
kept from the preflight: a fixed worker pool, wire-identical sources probed
once (fragment-stripped key — the request is shared, the verdict is recorded
under every variant's own source, and a variant with its own stored verdict
keeps it), a per-pass budget of 256 distinct wire URLs, a 5 s per-item
deadline covering guard DNS, a 10 s phase ceiling, and `displayAt` playlists
skipped entirely. There is no item cap in front of the pass: the refresher
re-resolves a playlist with no item limit, so the wall holds everything the
query returns and is judged whole; the pass bounds its own work by probing
only its first 24 items. What changed: no early exit on the
first alive source — every source the pass reaches is probed and recorded —
and a source with a **conclusive stored verdict** (broken or ok inside its
window) is answered from the store without a request, so a playlist seen
before costs no network at display.

The pass is paced, not a burst. It probes the **first 24 sources in play
order** (`castItems`) that need a request with **4 workers**
(`castConcurrency`) and at most **2 in flight per host** — a playlist served
by one CDN runs at 2, whatever the pool — then hands the rest of the wall to
the lookahead. Items beyond the pass are unknown at display: no record, no hint,
fail-open; their hint rides the next push once the lookahead has reached them.
The all-dead rejection keeps its reach: while **every** source seen so far is
dead (a stored alive verdict, an inline item or an inconclusive answer ends
it) the pass continues batch by batch up to the budget, so 200 dead items are
still refused and 24 dead items in front of a live one still play.

A host that answers **429 or 503** is cooled for its `Retry-After`
(60 s when it sends none, never more than 1 h) in a `HostLimiter` the pass and
the lookahead share: sources on a cooled host are stepped over without a
request and without a record (unknown, not held), and the probed source's own
transient hold is the origin's `Retry-After` bounded by the usual hour instead
of a flat hour.

The admission rule is unchanged: the display request is rejected with `sourceUnreachable`
only when EVERY item is dead (now including a conclusive broken record), and
the offline-cache rescue applies as before. A stored **render** verdict
(`render_failed`, `render_blank`: the work mounted on this device and failed,
or its frame read blank) is answered from the store as inconclusive, not dead:
it says nothing about the origin, so an owner who display requests that one work gets it
played, judged by the player's retry budget, instead of a `sourceUnreachable`
that names no unreachable source. The hint still steps the wall past it. A
play-layer content-type answer (404, 403) keeps its fetch category and still
counts as dead. The rejection message names items
by index and HTTP status, or by reason code for a content/DNS verdict, never
by URL.

### The lookahead

From the status poller's playback observer, `mediahealth.Lookahead` runs one
rule: starting after the current item, walk the wall in play order and probe
the first source that is **due** — no record, an expired verdict, or a passed
retry hold. The next items come first because they are first in the walk; the
rest of the wall follows, and the current item comes last (already on screen,
but a one-item playlist would otherwise never get its recheck). A cursor
remembers where the walk stopped, so each step reads one chunk of records,
not the whole wall, and resets when the playlist or the index changes. There
is no cap on the wall. With nothing due on the wall, the background sweep
takes one due record **not** on the wall, under a budget of 20 per hour, so a
fixed source heals without being display again and a 100k-record store never
becomes 100k probes a day.

Pace: the next probe starts as soon as the previous one finishes — no gap.
Politeness is the shared `HostLimiter` alone: at most 2 in flight per host
(the walk itself is one request at a time), and a host answering 429/503 is
paused for its `Retry-After`; a source on a paused host is stepped over, not
held. Each background request may take up to 30 s
(`Prober.BackgroundItemTimeout`), not the display request pass's 5 s: nothing waits on
it, and a short deadline only turned slow answers into timeouts (arweave.net
serves some 404 pages after 7–27 s). A probe that wrote a record is governed
by that record alone, so a 429 with `Retry-After: 30` is due again after 30 s.
A probe that wrote **no** record is held in memory for 1 h: the source guard
or the URL-length limit refuses some sources without a record (a policy
objection is never a verdict), and so does a write the store refuses. Without
the hold such a source would stay due and block everything behind it. New
hints ride the next push, or the hint-only push below.

## The hint (controld → player): `mediaHealth` on `displayPlaylist`

Manifest contract: `contracts.mediaHealth` version 1 in
`/opt/feral/feral-player/ffos-player-contract.json`. The field is sent only
when the installed player declares it (re-read when the manifest's mtime
changes), on every push: a display request, a scheduler cutover, a refresher soft refresh
or force display. Any `mediaHealth` a controller puts on a display request is dropped.

```json
"mediaHealth": {
  "<item.source>": { "state": "broken", "category": "source_missing", "reason": "http_status" }
}
```

Sparse: conclusively broken items only, minus any source the offline cache
can replay from a confirmed capture (the hint must not hide what replay
interception would show — the same reason the display request rescue exists). The player
skips a hinted item in its timeline without mounting it, keeps it in `items`,
and reports `{kind:"skip", stage:"hint"}` in its outcome ring.

### The hint-only push: `setMediaHealth`

A verdict reached **between** pushes (the lookahead, the sweep, the outcome
drain) would otherwise reach the player only on the next display request, cutover or
refresh, and a static inline display is never re-pushed. Since the display request pass
probes only its first 24 items, that is where most of a long wall's verdicts
land. `mediahealth.HintPusher` closes the gap with a player command that
replaces only the held hint map:

```json
{"command": "setMediaHealth", "request": {"castSeq": 7, "mediaHealth": {"<item.source>": {"state": "broken", "category": "source_missing", "reason": "http_status"}}}}
```

- **Player side.** Replace semantics: the map is the full hinted set for the
  wall, `{}` when nothing is broken any more, so a heal reaches the player as
  well. Applied only when `castSeq` is the outcome ring's current generation,
  else `{ok:false, error:"staleCast"}` with the held map untouched. The work on
  screen is never unmounted; the map is honoured at the next selection under
  the existing rules. Reply `{ok:true, skippedIndices}`.
- **Gate.** Sent only when the manifest's `mediaHealth` entry, still version
  1, lists `"commands": ["setMediaHealth"]`. Controld gates the contract on
  version 1 exactly, so a version bump would turn hints off on fielded
  daemons; the command is detected by name instead.
- **When.** Every 15 s the pusher recomputes the map for the wall with the
  same `Service.Hints` every push uses and sends it when it differs from what
  the player is believed to hold. Recomputing rather than listening for store
  writes also catches a verdict that **expires** past its recheck window. The
  belief is the map the last push path attached, or the last delivered
  push, bound to the display request generation. An unknown belief sends the current
  map, **the empty one included**: after a controld restart under a
  surviving page, the page may still hold hints that have since healed or
  expired, and only an explicit empty replacement clears them. That costs
  one send per display request with no belief, which replace semantics make harmless. Nothing is sent
  in the first 15 s after a new display request, since the display request's push carried the map.
- **Failure.** `staleCast` waits for the next poll's generation. A transport
  error or a reply that crossed a page generation change retries on the next
  tick. Any other refusal parks the pusher until the next display request, so it never
  loops against a player that does not implement the command.
- **Internal.** `setMediaHealth` is tier `internal` and the command router
  refuses it from a controller: only the daemon may install a skip map.

## The outcome ring (player → controld): `outcomes` on `checkStatus`

Beside the ring, the same contract carries the player's own report of what
it is skipping: `"skippedIndices": [1, 4]` — the indices into `items` the
timeline is currently resolving past because of a hint (empty or absent when
none; absent on a player without the contract). It is the one fact only the
player knows, which hint map it holds, and it feeds `mediaHealth[i].skipped`
(Status surfaces). Indices only, never sources. Live-only, like the ring.

```json
"outcomes": {
  "castSeq": 3,
  "entries": [
    { "seq": 17, "source": "<item.source>", "kind": "fail", "stage": "decode",
      "code": "decode", "mediaType": "video", "attempt": 2, "elapsedMs": 1532,
      "at": "2026-11-04T10:00:00.000Z" }
  ]
}
```

The last 64 entries; `seq` counts for the lifetime of the player page and
`castSeq` increments per display request. controld keeps a seq cursor that survives display requests
(a display request must not re-apply the entries still in the ring), resets it when the
ring's highest seq falls below it (a page restart), and logs when the ring
wrapped between polls. A player-session generation bump only flags the cursor:
a bump can be a CDP reconnect to the surviving page as well as a new page, so
controld remembers the identity of the entries it consumed (`seq`, `source`,
stage, attempt, `at`) and treats the next ring as the same page when it still
holds any of them, re-applying nothing; a ring holding none is a new page.
`at` is what tells one page's `seq: 1` from the next page's — always send it.
It also dates the outcome: the record keeps the player's time (clamped to the
device clock), and an outcome older than the record's current verdict counts
in the play history but never changes the state, advances the corroboration
run or refreshes a verdict — an old ring drained after a restart cannot
overturn a newer probe.
The store keeps the same identity (hashed, no URLs) for the last 256 entries
it applied, written in the same transaction as the record, so a controld
restart under a surviving page — a fresh process draining the whole ring
again — applies each entry once for the life of the store. Live-only on the
player.

| stage | kind | code |
|---|---|---|
| `detect` | fail | the content-type HEAD's HTTP status, or `network` (the device is offline: device-local, never a verdict) |
| `load` | fail | the element kind (image, video, audio, iframe, object, model) |
| `decode` | fail | the `MediaError` name |
| `watchdog` | fail | the deadline (`15s`, `45s`) |
| `webgl` | fail | device-local; recorded, never a verdict |
| `exhausted` | fail | the retry budget was spent |
| `hint` | skip | skipped on controld's hint |
| `ready` | ok | `elapsedMs` = mount → ready; a verdict only for `image`, `video`, `audio`, `model` (see below) |

**Corroboration.** One failure is recorded, not concluded. A record becomes
`broken` (layer `play`) on a second failure in a distinct play, or on one
failure when an L0 broken verdict is already standing. A play is a run of
consecutive failing entries for one source whose attempt counter does not go
backwards; the run ends on another source, a success, a skip, or an
`exhausted` entry. The several stages of one attempt (detect, load, retries,
exhaustion) count once; the last stage stays as the diagnostic. Only an
entry that can count takes part in a run: a device-local entry
(`detect`/`network`, `webgl`) is history only and never opens, continues or
ends one. Otherwise the uncountable `network` entry a play often starts with
opened the run and made every load timeout after it "the same play", so a
work that never rendered counted nothing. A `ready` from
a renderer that reports its own failures (`image`, `video`, `audio`, `model`)
writes `ok` and heals a broken record: the wall itself is the strongest
probe. A `ready` from an opaque embed (`iframe`, `object`, `pdf`) or with no
`mediaType` is counted as a play but writes no verdict, heals nothing and
leaves the record due: Chromium reports ready for its own error page inside
an iframe, so that ready proves the mount, not the work, and L0 has to keep
looking. A `ready` from an opaque embed that follows, in the same play, a
content-type check refused with a definite 4xx (any 4xx but 405, 408 and
416, which are about the check, not the resource) is the error page: it is
neither a success nor a reset, so a work refused on every play (429, 403,
404) concludes `broken` on its second play. A 401/403/407/429 seen by the
kiosk itself is `source_blocked`. After any other content-type failure (a
network failure, a 5xx, a 405) the fallback may well show the work, and its
`ready` ends the run as before. Two classes never count: device-local failures
(`webgl`, `detect`/`network`) and any failure observed while controld's own
internet verdict is offline (or not yet known) — an outage says nothing about
a source, and a verdict earned during one would be skipped before the play
layer could ever heal it. A real-renderer `ready` counts whatever the verdict
says: a work that rendered from cache rendered.

### The kiosk navigation observer (controld sees the iframe's real status)

A page may not learn anything about a cross-origin iframe's document, so the
player reports `ready` for Chromium's own 404 page. DevTools is not bound by
that rule. `offlinecache.KioskNavigationObserver` holds one passive CDP
session to the kiosk — `Network.enable` only, no interception, nothing that
can pause a frame — and reports the DOCUMENT load of every artwork frame to
`Service.ObserveNavigation`: the final HTTP status, or Chromium's error text
(`net::ERR_NAME_NOT_RESOLVED`, ...). The kiosk's root target reports the
document request of every cross-origin iframe the player mounts, so one
session is enough (verified on the office FF1). It is re-dialed on every
primary-CDP reconnect, like the User-Agent rewrite, and closed with it.

An observation is matched to a wall source by URL once the fragment and the
player's own query params (`display_mode`) are stripped, from the current
index forward. Then it is folded through the SAME play-run and corroboration
rules as a ring entry: a status ≥ 400 is a `detect` failure with that status
(404/410 → `source_missing`, or `source_unreachable` for a content-addressed
source; 401/403/429 → `source_blocked`, 5xx →
`render_failed`), a network error is a `load` failure with Chromium's reason,
a canceled load (the player replacing or giving up on a frame) and a 2xx/3xx
are ignored — a 2xx proves the mount, not the work. An observation never
concludes on its own: two failed plays, or one over a standing L0 verdict,
and only while the device is online. The observed 404 also marks the play
refused, so the error page's `ready` that follows is neither a success nor a
reset. `mediaHealth.kioskObserverDisabled: true` turns the observer off.

Without the contract, controld falls back to inference: a `renderStatus == 3`
sighting for the item at `index` counts as one failure per mount (stage
`inferred`).

## L1: the nightly render probe (experiment, off by default)

`mediahealth.L1` renders software-class sources in the offline cache's
off-screen `feral-display` CEF worker while the panel sleeps and classifies
the frame. Offline capture and L1 both use `offlineCache.headlessBinaryPath`.
It is an
experiment behind `mediaHealth.l1.enabled` (absent = off): its verdicts are
stored under the record's `l1` sub-record and shown to the app as `suspect`,
and they are **never** a hint and **never** count toward display rejection — a
blank frame is weaker evidence than a byte-level failure, and a false blank
would hide real art, the worst outcome here.

- **Gate.** Renders only while `devicectl.PlayerAsleep` is true: the sleep
  schedule (or a manual sleep from the controller — the same override
  path) wants the panel asleep AND the player confirmed it (any other
  tracker state reads awake) — and has been for at least `minAsleepSeconds`
  (default 120; negative disables the grace), counted from the player's
  confirmation of the current sleep (devicectl stamps every transition into
  sleep, `PlayerAsleepSince`), so a wake and a new sleep — even between two
  of the runner's checks — restart the grace and a short manual nap never
  starts the headless browser. The
  offline cache's admission gate, when enabled, is consulted read-only
  before each render. An in-flight render is cancelled within a couple of
  seconds when the gate closes. A wake (or a display request interrupting the night)
  records nothing and the candidate stays due. The admission gate closing
  while the panel sleeps on — most likely the render's own load: SwiftShader
  takes an x86 FF1 from 40 °C past the 75 °C software block within seconds
  — **defers** the candidate behind every other due one for an hour
  (`RecheckL1Deferred`, `l1.next`, `l1.lastError`; no verdict). Without it
  a heavy work headed the queue again each time the CPU cooled: on the
  office FF1 it was retried every minute and the rest of the night's queue
  never ran.
- **Candidates** (`Store.L1Candidates`): records whose L0 sniffed or
  declared type is HTML, or that the player rendered in an iframe; never
  images, video, audio or `data:` URIs (L0's container rules cover those,
  and a browser frame of them proves nothing more), and never an L0 or
  fetch-layer `broken` record (a frame of an error page adds nothing to a
  404). A record broken by a render-layer verdict (a play or a frame said
  it did not paint) IS rendered: a frame that paints heals it. Never-rendered
  sources first, then by the `l1.next` due time. The `l1` due time is not in
  the recheck index on purpose: the L0 lookahead and sweep must not pick L1
  work up.
- **Render** (`offlinecache.NewMediaHealthRenderer`, the capturer's own
  browser and source guard): each render runs in its **own disposable
  browser context** (`Target.createBrowserContext` on the browser session,
  a page created in it, attached flat, disposed on every exit path), so
  storage the page or any of its frames wrote — a frame removed mid-render
  included — dies with the context and can never reach a later render or an
  offline capture, which share the browser process but never a context.
  Viewport pinned to 1024×1024 (the pHash is only comparable at one
  geometry, and it matches the indexer's), the same reserved-address guard
  on every request the page makes, child targets included; navigate, settle
  (30 s; 45 s for the confirmation of a blank — the headless browser paints
  with software GL on the CPU, so it waits longer than the indexer's
  GPU-backed 15 s / 30 s, and longer than the wall capture's 15 s on the
  kiosk's GPU), viewport-bounded
  `Page.captureScreenshot`; the main document's status is the main frame's
  **latest** `Document` response, so a page that replaces itself onto an
  error page is judged by that page and a child frame's document never
  counts; a main-document navigation that fails after the first (a
  `loadingFailed`, a committed `chrome-error://` page) makes the render
  **stalled**, since Chromium's own error page is on screen. The URL
  rendered is the
  record's **own source**, fragment kept — never the record's `wireUrl`,
  which the display request pass copies from a wire-identical sibling (`work#one` and
  `work#two` are two works) — routed exactly as the kiosk's interceptor
  routes it (`offlinecache.MediaHealthRouting`), on the guard so **every**
  request of the render — the navigation, redirects, child frames,
  subresources — goes through it and the guard judges the destination it
  picks. In the interceptor's order: a bare CID with a query is navigated in
  its directory form (where the kiosk's synthetic redirect leaves the
  document; without it the gateway's own 301 drops an fxhash query and L1
  would judge the blank, hash-less page), a LATER document navigation of
  that shape (the work navigating itself, a frame it opens) gets the same
  synthetic 301 as on the kiosk — never an invisible override, which would
  keep the document's URL bare and send its relative assets to `/ipfs/`
  (F30) — and a bare subresource is sent there by plain override; then the store's recorded fallback gateway (`GatewayOverride`, by
  the request and then its Referer), so a work the wall plays through a
  fallback is rendered through it, its own files included; then the static
  gateway policy. The fallback and the bare-CID rule apply only when the
  kiosk interceptor is installed, as on the wall (PR #443 review, F29). A child target the guard could not
  contain (a worker: no Fetch domain) is left paused, as a capture leaves it
  — and the render is then **not evidence** (stalled), since the page painted
  without its worker; such works never get an L1 verdict.
- **Verdict ladder** (ported from ff-indexer-v2's `probe.Classify` and
  `phash`, same pHash algorithm and bit order, same per-channel variance
  blank signal): a known-bad fingerprint match first (`render_known_bad`,
  a render negative at once, label kept), then blank (`render_blank`: variance under
  0.0001 across every channel — hue without luma spread is art, not blank;
  a decade under the indexer's 0.001, measured on the wall's own frames:
  real blanks 0 to 0.000053, a dark-by-design work with a little text
  0.0004, the dimmest real art 0.025 — the device is the truth, not the
  indexer's GPU renders),
  else ok. A blank concludes only on a **second consecutive blank**, rendered
  immediately with the longer settle; a real frame or a successful play
  resets the count and clears the earlier negative (so a later blank is
  not corroborated by it), and a stalled confirmation keeps the blank pending so
  the next render is still the long one.
- **Learned fingerprints.** The known-bad list fills itself from the one
  conflict that proves a frame is not art: a wall frame that renders while
  the same play's content-type check said the document is not there
  (400/404/410 — the HEAD wins, the record keeps its state) is the
  gateway's error page, since a rendered artwork can never produce a 404.
  "The same play" is checked, not assumed: the refusal was not overruled
  by the kiosk's own GET, it was taken on the gateway the record routes
  through now (a frame through a fallback gateway L0 found since is the
  work, not the refusal), and it is at most 5 minutes old
  (`learnableErrorPage`). The nightly L1 render never learns: it counts a
  frame only when its own GET of the document was served 2xx, and a served
  GET outranks the HEAD. Its pHash is a candidate (`fingerprints` bucket); candidates within
  6 bits are one cluster, and a cluster seen on **3 different works** is a
  learned known-bad fingerprint (label `learned`, tolerance 6), used by both
  classifiers beside `mediaHealth.l1.knownBad` — so the same error page
  served with a 200 (an Arweave gateway's) is recognized on any work. Real
  art cannot become a candidate. Bounded (256 clusters — a promoted one is
  never evicted, so when all 256 are promoted a new hash is dropped — the least recently
  seen unpromoted one evicted; 16 works each); cleared with the store.
- **Render negatives and corroboration (step 2).** A concluded blank or
  known-bad render is `suspect`, advisory — unless `mediaHealth.render-
  Conclusive` is on AND something independent agrees: an L1 negative on an
  **earlier night** (at least 12 h before: a same-night confirmation is the
  same observation), an open play failure run, or the wall's own failing
  frame. Then it is `broken`, layer `l1`, with the ordinary broken window
  and backoff: skipped, and counted toward rejecting an all-broken display.
  When the open run is a fetch one (the content-type check refused the
  document), both layers failed and the verdict carries the fetch reason
  (`render_detect`, `source_missing`/`source_unreachable`). Off by default
  until the office fixture shows no false blanks among its healthy works: a
  false blank hides real art. A render-layer `broken` keeps its gateway
  route (`servedBy` indexes it): the work is retried at the window's end
  through the gateway that serves its bytes.
- **Stalled** (navigation failed, main document not 2xx, capture timed out,
  browser unavailable): no evidence, `l1.lastError` only, retried after 24 h.
- **Rechecks:** ok after 7 d, suspect after 24 h (a fixed page heals on the
  next night; the recheck of a suspect record — or of one concluded broken
  in the render layer — is a recovery probe and uses the longer
  confirmation settle, as the indexer's healing probes do),
  stalled after 24 h. **A rendered frame is the play layer's evidence
  for an HTML work** (an iframe's `ready` is not): it records `ok` with
  layer `l1` over unknown, an L0 `ok`, a `suspect` or a render-layer
  `broken`, ending the failure run — but never over an L0 or fetch-layer
  `broken` (the two layers, `layers.go`: a success in one never heals a
  failure in the other), and it resets L1's blank count and earlier
  negative, so a later headless blank starts a fresh sequence. It does not
  end a run opened by the
  content-type check (a 401/403/429/4xx refusal is a fetch question; the
  work still concludes on the next refusal). An L0 success on an `ok`
  record keeps layer `l1`: valid bytes say less than a frame. A `suspect`
  record is also healed to `ok` by a play success that proves a render
  (an image, video, audio or model `ready`; an iframe's `ready` fires for a
  blank frame too, so for an HTML work only the next L1 render heals it,
  and the blank run is kept); an L0 success only refreshes the record's L0
  metadata and recheck — valid bytes say nothing about a frame — while an
  L0 failure still outranks it. An L0 success never heals a render-layer
  `broken` either (a blank or known-bad frame, a load, decode or watchdog
  failure): the verdict, its window and its backoff count stand, and the
  next byte look is held through `retryAfter`, which never re-arms the
  skip — when the window ends the work plays and its frame decides. A
  failing wall frame never replaces an L0 or fetch-layer `broken` (both
  layers failing report the fetch reason; the hint stays). An L1 verdict never touches a `broken`
  record, `recheckAfter` or `retryAfter`, nor the gateway route: a
  `suspect` record stays in the override index like an `ok` one, so a work
  served by a fallback gateway keeps loading through it.
- **Cap:** `maxPerNight` renders per local calendar day (default 200), one
  at a time.

## Wall capture: the wall's own frame (experiment, off by default)

`mediahealth.WallCapture` judges what the wall actually shows: a fixed time
after an HTML work is on screen it captures the artwork from the kiosk — the
kiosk's own GPU, size and timing, which the nightly headless render only
approximates — classifies it with the L1 classifier, and feeds the verdict
into the play run as a `frame` outcome. Off unless
`mediaHealth.wallCapture.enabled`: it screenshots the live kiosk.

- **When.** Driven by the status poll: a *mount* is the item at the player's
  index while `renderStatus` is 2 (committed and on screen); a different
  source or index, or leaving 2, is a new mount. Once a mount has been ready
  for `settleMs` (default 15 s — the kiosk renders on its GPU, so it needs
  less than the nightly render's 30 s) it is captured, once, only while the
  panel is awake (a dark panel reads blank). Only HTML works (the L1
  candidate rule): an image, video, audio or model proves itself through its
  own `ready`. A source whose last frame rendered is left alone for 24 h; a
  source with a failing frame is captured every play, which is how a second
  play corroborates the first.
- **Capture** (`screenshot.CaptureArtwork`, the hub screenshot's own
  observation-only CDP connection and single flight — a hub screenshot and a
  wall capture never run at once): one `Runtime.evaluate` locates the
  artwork (the largest `img`/`video`/`iframe`/`object`/`model-viewer` with no
  ancestor at inline opacity below 1 — ff-player double-buffers two slots
  and fades the hidden one to 0, and marks neither; not found → the whole
  viewport), refuses a **covered** artwork (the element at its center is not
  the artwork: the loading overlay, the error modal, a setup or pairing
  overlay), and reports the **title label** while visible as a mask. The
  label is pinned to the viewport's bottom-left over the artwork for 30 s
  (or the whole item, by the owner's tombstone setting) and is masked, never
  hidden: that setting is the owner's. Then a clipped, downscaled
  (`maxEdge`, default 1024) `Page.captureScreenshot`. The DOM coupling is to
  ff-player's main at d748416; it degrades (whole viewport, no mask) rather
  than failing when that DOM changes.
- **Classify** (`ClassifyMasked`): the variance **skips** masked pixels
  (filling them would push a real frame toward blank); the pHash sees them
  filled with the mean color of the rest, so a wall frame's hash is
  approximate where the label sits. A frame less than half unmasked, a frame
  taken while the wall moved on, a busy capturer and a covered artwork are
  not evidence.
- **Into the play run** (`Service.ObserveWallFrame`, the same `applyEntry`
  as the player's own entries): a rendered frame is the play's evidence for
  an HTML work — `ok` with layer `play`, under the same rendered-frame rule
  as L1 (it heals a render-layer `broken`, never an L0 or fetch-layer one,
  changes nothing while the open fetch run's last failure is a 400/404/410 —
  the HEAD wins — and does not end a 401/403/429 run); it is not a play of
  its own (`plays.ok` is the player's). A blank or known-bad frame is a
  counted play failure (`frame`/`blank`, `frame`/`known_bad`), one per play;
  an opaque embed's `ready` does not end a frame run (it reports a blank
  frame as ready too). A failing frame while the play's content-type check
  has an open refusal is the frame of that error page — the same play,
  recorded under `wall` but not counted again. **A frame over a document
  the kiosk itself failed to fetch is no evidence at all:** when the
  kiosk observer's latest document navigation of this mount for the source
  answered 400 or above (or failed on the network), the frame is a picture
  of that response — the gateway's error page — whatever the classifier
  makes of it. It is recorded as `wall.verdict: stalled` with
  `wall.mainStatus`, like an L1 render whose main document was not 2xx; it
  heals nothing, resets nothing and counts nothing (the play's failure —
  the GET itself, or the stage before it — is already counted), and its
  hash is a learned-fingerprint candidate (the kiosk's own failed answer is
  the strongest proof a frame is an error page). A retry served 2xx later
  in the mount makes the frame the work's again: the latest answer is what
  the wall shows. The mount is bounded by the status poll before the item
  was first seen on screen, so repeat-one's earlier failure never taints
  the next mount. Office FF1, 2026-11-10: a frame of nftstorage.link's 504
  page had healed Soundgarden Live 1992 #18 to `ok` and reset its failure
  run. Two plays — or one over a
  standing L1 negative — conclude a render negative (`render_blank` /
  `render_known_bad`, layer `play`): `suspect`, or `broken` under
  `renderConclusive` (see L1, step 2).
- The record keeps the last frame's verdict, variance and hash under `wall`;
  the frame itself never leaves the device.

## Status surfaces

- `player_status` gains a controld-owned `mediaHealth` array, index-aligned
  with `items`: `{"state":"ok","skipped":false}`, `{"state":"unknown",…}`,
  `{"state":"broken","category":"…","reason":"…","layer":"l0","skipped":true}`
  or `{"state":"suspect","category":"render_blank","layer":"l1",…}`. Two facts
  per item, kept apart on purpose: `state` (with its category, reason and
  layer) is **the last observation** this device made; `skipped` is whether
  **the player is resolving past the item right now**, from the player's own
  report of the hint map it holds (`skippedIndices` below). They differ in
  four cases, and the app's "Skip" badge must come from `skipped` only:
  an expired verdict (past `recheckAfter`: still reported `broken`, no longer
  hinted), a source the offline cache can replay (hint dropped), a player
  without the contract (nothing hinted), and push lag in either direction
  (a verdict concluded mid-playlist reaches the player on the next push; a
  record healed to `ok` is still skipped until then). When `state` is
  `broken` and `skipped` is false, `unskipped` says which:
  `expired` | `replayable` | `player` | `pending` (hinted now, push not yet
  received — or the player chose to play it: repeat-one, an all-broken map).
  `issue` (below) rides beside `state` when there is one.
  Nothing else is pushed; freshness (`checkedAt`) stays on `getMediaHealth`.
  The raw `outcomes` ring and `skippedIndices` are stripped from the
  notification and from direct `checkStatus` replies (hub and relayer): they
  are inputs, consumed on the device only.
- `getMediaHealth` (controller tier, query class, no arguments) returns the
  whole playlist on screen: `{ok, status, items:[{index, id, title, state,
  category, reason, layer, skipped, unskipped, checkedAt, lastObservedAt,
  issue, issueSince, nextCheckAt, failedPlays, plays:{ok,fail}}], total,
  truncated, castSeq}`,
  `skipped`/`unskipped` by the same rule as the push. The empty request
  returns the first 2048 rows (`truncated`); a request with `offset` (≥ 0),
  `limit` (1–1000, default 500) or `filter` (`all` | `attention`: broken,
  suspect, any `issue`, or skipped) is paged — `matched` counts the rows the
  filter admits across the wall, `nextOffset` is present while more remain,
  every row keeps its absolute `index`, and `castSeq` is the consistency
  token (a change between pages means the wall changed). Anything else is
  rejected: the storm gate dedupes on type + arguments, so the argument space
  stays bounded by the playlist's page count. No source URLs.

### Honest reporting of temporary failures: `issue`

A temporary failure has no verdict, so it reads `state: unknown` — before this
field, exactly like a source never checked. `issue` is the latest REAL
attempt's problem, beside `state`, never instead of it. It is omitted while
`state` is `broken` (the category says it) and when there is none.

| `issue` | Set by | Cleared by |
|---|---|---|
| `no_answer` | a background probe (30 s) got no response: timeout, refused, reset, TLS | any answer, from a probe or the kiosk |
| `dns` | the name did not resolve, short of NXDOMAIN (which is `broken` at once) | any answer |
| `server_error` | a 5xx without `Retry-After` | any answer |
| `rate_limited` | 429, or 503 with `Retry-After` | the next probe answering, or a kiosk 2xx |
| `access_denied` | 401/403/407 to the probe (may be the probe's identity) | the next probe answering, or a kiosk 2xx |
| `play_failed` | one counted failed play (player ring or kiosk observer) | any `ready` that ends the failure run (an opaque embed's included — not the error page shown after a refused content-type check), or the verdict at 2 |

Rules: only real attempts write an issue — the display request pass's 5 s deadline
expiring writes nothing at all (no record, no hold, no streak count; the
lookahead's 30 s probe is the real attempt), and neither does an unreachable
result while the device reached no other origin, nor a play while offline. A
2xx document the kiosk observer sees clears a probe-side issue and ends the
unreachable streak, and is a look at the source (`observedAt`), but never
writes `ok` (a 200 does not prove the work rendered) and never clears
`play_failed`. It does overrule the player's
content-type check in the same play: the kiosk's GET is the real fetch and
the HEAD the weakest fetch evidence (another method, sometimes another
answer — a 405, or a 404 on HEAD and a 200 on GET). A HEAD refusal drained
after a 2xx GET of the same document within 60 s is history only (it
neither counts nor makes the play's `ready` an error page); one already
counted is reverted when the 2xx arrives — its count, its `play_failed`,
and a verdict that very refusal concluded, which goes back to unknown. A
refusal is reverted once (`superseded`); an observed GET failure is never
reverted. Only a refusal that counted is undone: the run is classified by
its last counted failure (`plays.runFail`), kept apart from `plays.lastFail`
(the most recent failure, a play's terminal stage included, for the app),
so an uncounted HEAD — the same play, already overruled, offline — never
reclassifies the run nor is reverted in place of the blank frame before
it, while the play's uncounted retries never shield its counted refusal;
a reverted refusal hands the run back to the counted failure before it,
marked `settled` so that GET never reverts it in its turn; a refusal the
kiosk's own GET confirmed by failing too is settled as well, in either
arrival order. Withdrawing a verdict the refusal concluded restores the
verdict it replaced (`runFail.replaced`: state, reason, window, backoff,
route — a blank verdict from the wall, L0's `ok`), and goes to unknown
only when nothing preceded it. A record
from before `runFail` keeps its open run, classified by its `lastFail`. A
wall frame stays with its play: an observed navigation after it (the
iframe reloading in the same mount) is the same play, while the player's
next entry with an attempt — which only the next mount produces — starts
a new one, so the next mount's content-type check counts as its own
failure. When the GET overrules the play's counted refusal, the play's
count is freed: its next real failure (a watchdog, an exhaustion) counts
once, in either arrival order. Withdrawing a verdict the HEAD alone
concluded restores the fallback route that conclusion dropped, and the
kiosk loads through it again. A probe answer the vocabulary does
not name (a 406, 408, 416) still clears a probe-side issue — the source
responded — while an attempt with no answer during an outage leaves the
standing issue as it is. `issueSince`
is when the current run of trouble began, kept across a change of kind and
reset when the issue clears. `checkedAt` is the verdict's age, unchanged by
a look that does not change the verdict; `lastObservedAt` is the latest look
of any kind (a probe attempt, a play outcome, a wall frame, a nightly
render), the one to show as "last checked". `nextCheckAt` is the later of
the verdict's recheck and a transient hold: the next probe on the device's
own schedule, not the next judgement — a play is judged whenever it plays. `failedPlays` counts the failed plays in the
current failure run (a verdict at 2); any `ready` but the error page ends it. The raw `lastError` text never leaves the
device: it carries the host and path.

## Store

`/home/feralfile/.state/media-health/store.db`, a bbolt file: buckets `items`
(key → record), `recheck` (`<recheckAfter>|<key>` index) and `meta`. Point
reads for hints and status; batched, fsynced writes; no eviction and no count
bound (~300 B per record). A disk guard refuses writes while the filesystem is
under the offline cache's 5 GiB reserve and logs once per episode. A record
written by a newer binary is neither read nor rewritten.

Open is crash-safe (`store_open.go`). A damaged bbolt file can panic, take an
unrecoverable fault, loop in its first write transaction (a damaged
freelist), or make `tx.Check` loop while allocating (a page cycle), instead of
returning an error; controld opens the store before SoftAP, the OTA gate and
the LAN hub start, under `Restart=always`. So the open runs inside a marker
(`store.db.opening`), and `tx.Check`, a walk of every page, runs read-only
before the first write. A marker found at start, or an open or check that
fails, deletes the file and starts an empty store (no copy is kept: nothing
on the device would read it). A check that does not finish within 5 s (or
0.5 s after reporting damage) deletes the file and exits controld, whose
restart opens the fresh store. At most one restart per damaged file (1,200
page-corruption cases, none stuck), and the observations are re-learned. Not
deleted: a newer schema (a rollback; kept for the newer binary), a lock
timeout, and permission or missing-path errors; media health then runs
without a store. An unclean shutdown leaves no marker and
keeps the store.

Lifetime: survives reboot; cleared by factory reset
(`devicectl.SetMediaHealthResetter`); survives a full-image OTA once the ffos
updater's carry step includes the directory (a separate ffos change on the
image rail — until then the store is lost on OTA, which costs one re-probe
cycle).

## Configuration (`controld.json`)

```json
"mediaHealth": {
  "disabled": false,
  "knownBadPageMarkers": ["gateway time-out"],
  "probeMaxBytes": 32768,
  "lookahead": 16,
  "castItems": 24,
  "castConcurrency": 4,
  "ipfsGateways": ["https://ipfs.filebase.io", "https://gateway.pinata.cloud"],
  "arweaveGateways": ["https://arweave.net"],
  "l1": {
    "enabled": false,
    "maxPerNight": 200,
    "minAsleepSeconds": 120,
    "blankVarianceThreshold": 0.0001,
    "settleMs": 30000,
    "confirmSettleMs": 45000,
    "knownBad": [{"phash": "0x…", "maxDistance": 6, "label": "kubo-500"}]
  },
  "wallCapture": {
    "enabled": false,
    "settleMs": 15000,
    "maxEdge": 1024
  },
  "renderConclusive": false
}
```

`l1` is absent (off) unless an operator enables it; it also needs the
offline cache (its headless browser). `knownBad` fingerprints are operator
data: capture the offending render once, record its pHash (the indexer's
`render_probe.known_bad_fingerprints` use the same algorithm), keep
`maxDistance` small (4–8; a loose tolerance hides real art). An entry that
does not parse is logged and dropped.

`disabled` is the kill switch: no store, no pass (display requests forwarded unprobed,
the pre-#304 behavior), no hints, no lookahead, no per-item status, no kiosk
observer. `kioskObserverDisabled: true` turns off only the kiosk navigation
observer (the one media-health piece that holds a socket to the kiosk). The
retired `sourceProbe.disabled` is read as `mediaHealth.disabled`. `lookahead:
-1` disables the lookahead and the background sweep. `castItems` and
`castConcurrency` tune the accept-time pass for an origin that still
rate-limits the defaults; the per-host cap (2 in flight) is fixed, and the
lookahead has no gap — it is paced by the per-host rules alone.

## Boundaries

- `mediahealth` never imports the transports, the router, `offlinecache` or
  `uarewrite` (pinned by `mediahealth/importlint_test.go`); it never builds an
  HTTP client. `offlinecache` implements its `Fetcher`.
- The store observes. Playback is gated only by the hint and by the existing
  all-dead rejection; L1 never gates, and it renders only while the panel is
  asleep.
