# Offline playback

The player owns disposable browser and libmpv media caches under
`~/.cache/player-artworks`. The shared limits default to 30 days and 1 GiB.
Local files and captured artwork bypass these caches. Controld retains ownership
of explicit downloads, automatic capture, content-addressed blobs and garbage
collection in its existing offline store. The player reads that store directly.

The host binds replay to the current artwork manifest. Explicit captures run in
a network-isolated worker. Automatic captures may use eligible fresh responses
and fall back to live artwork requests under the current network policy.
Legacy media blobs remain playable. When an older website download lacks original
response headers, an online cast opens the website through the normal live path.
Offline playback requires a fresh download. Signed capsules and virtual origins
retain their network isolation.
Unsupported writes remain coverage misses. A missing analytics POST does not invalidate a
captured GET.

CEF reports settled dependencies through `liveObserved`. Controld downloads
the observed resources and decides when to refresh or promote a capture.
Explicit Keep can temporarily cycle uncached works through the same renderer
under the download overlay. Standalone media needs no browser observation.

## Works controld reads by address

`onchfs`, `web3` and IPFS works have a host under `.invalid`. Controld reads
them and stores an automatic record; the player opens only that. A file the
store does not hold fails and never goes to the network. An onchfs work runs
with no network at all. A web3 or IPFS page may load other hosts live, and its
own files over 32 MiB are streamed from the store in every mode. On an IPFS host
a query that matches nothing is ignored, because the path already names one file.

## Replay instructions

The playback plan binds a source and optional archive digest. Downloads,
promotion and clear can occur after a cast, so controld publishes the decision
with the resources in one atomic rename of `items/<sha256(source)>.json`.
Display reads this contract at occurrence start, even on cold boot.

`replayV1` sits at the top level for both ordinary and automatic records.
An automatic website fallback uses
`{"online":"live","offline":"mixed","onlineUntil":0,"web":"allow"}`.

| Required field | Execution |
| --- | --- |
| online | Use live rendering, mixed resources until the deadline, or isolated replay. |
| offline | Mixed uses available resources with network disabled. Isolated remains isolated. |
| onlineUntil | Earliest Unix expiry in seconds for online mixed replay. Zero means expired for that mode. |
| web | Browser actions are `allow`, `live`, `needsRecapture` (live online, error offline) and `reject`. |

The shared resource table carries request identity, redirects, response headers,
MIME, coverage and content hashes. Display checks source, capsule identity, method,
header support and isolation before serving bytes. Invalid instructions fail
closed. Only records without `replayV1` use the pre-upgrade policy adapter.
Old readers ignore the added field. A save or touch upgrades the record in place.

An occurrence pins its capture manifest and holds temporary hardlinks to the available blobs.
Retiring the occurrence releases those links. An atomic recapture takes effect on
the next play. Mixed online playback fetches large full GETs live so a cache
miss always reaches the selected gateway.

Small browser responses travel over the private engine pipe. For a large GET,
the worker receives read-only mounts for this artwork's eligible blobs and
serves the original URL through a CEF resource handler. The handler checks the
digest of the open file before streaming and retains the captured response
headers. The browser applies its normal origin and response policies. Native
media receives a read-only descriptor. No cache broker runs in controld.

See [the cutover mapping](MIGRATION.md) for ownership of the former kiosk CDP
consumers.

