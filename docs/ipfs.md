# ipfs:// works verified on the device

controld reads an `ipfs://<cid>[/<path>]` work itself, checks every block
against the CID, and serves it from the offline cache under
`https://<cid>.ipfs.invalid/…`. Not released.

A gateway link (`https://<host>/ipfs/<cid>…` or `https://<cid>.ipfs.<host>…`)
is read the same way, by its CID with the host ignored; no gateway host is
loaded from. Only `ipfs.disabled` turns this off.

## Where blocks come from

A local Kubo node (`feral-ipfs.service`, `users/feralfile/scripts/run-ipfs.sh`)
is asked first, over a unix socket (`/run/user/1000/feral-ipfs.sock`). It has
no gateway, listens on nothing, announces nothing, and is capped at 512 MB. The
directories on the way to a path are fetched one block at a time
(`block/get`) and walked here; the target's own DAG is then read as a CAR
(`dag/export`). Every block is hashed here, so the node is not trusted.

When the node fails (down, nothing found within the stall timeout), the
fallback gateways below are asked in order. They are the only gateways left in
FF OS and are not needed once the node can find a work: Kubo did not find two
of 35 works in the exhibition sample, which a gateway still serves. Removing
them is a config change (`ipfs.gateways`) with no code change.

## What is checked

- The CID given is the only thing trusted. The reader asks a gateway for a CAR
  (`GET /ipfs/<cid>/<path>?format=car&dag-scope=all`), hashes every block
  itself, and walks from that CID. CAR header roots and section CIDs are
  ignored. A missing or altered block fails the read and the next gateway is
  asked.
- No signature and no publisher: the CID is the content. Availability is the
  only thing left to the gateway.
- A HAMT directory lookup searches the shards received instead of hashing the
  name (murmur3 is not implemented). Every shard is verified, so a found name
  is in the directory; a name placed in the wrong bucket by whoever built the
  directory would be found here and not by a gateway.

## Which files are read

The path asked for. A directory is read whole. A path ending `.html`/`.htm`
reads its parent directory, so relative URLs work. References that leave that
directory, and absolute `/ipfs/…` URLs inside a page, do not resolve.

## Limits and refusals (this device's choice, not the protocol's)

| | |
|---|---|
| file bytes per work | 1 GiB, read to disk (ar:// stays 16 MiB, in memory) |
| files per directory work | 2000 |
| one CAR block | 4 MiB |
| silence from a gateway | 60 s, then the next one |
| whole read | 2 h backstop; a read that keeps receiving is not cut off |

Also refused: hashes other than sha2-256 and identity, codecs other than raw
and dag-pb, symlinks, entry names that are empty, `.`, `..` or contain `/`.
A refused work shows as a failed load on screen; the reason is logged by
controld as `device-local: work not materialized`.

Blocks and assembled files are written under `<cache root>/ipfs-tmp` (not
`/tmp`, which is memory); only the block index is in memory. A read takes about
twice the work's size there, plus the stored copy. That directory is emptied at
start. Replay still loads a blob whole when it serves it through the browser.

A work near its 30-day expiry is not fetched again: the stored files are hashed
again and kept for another 30 days (also onchfs and `ar://`). `ipfs` reads have
their own limit on how many run at once, apart from the other schemes.

Content type: UnixFS records none. File extension, else the first bytes.

## Config

`controld.json` → `ipfs: {disabled, gateways, kuboDisabled, kuboSocket, stallTimeoutSeconds}`.
`mediaHealth.ipfsGateways` is a separate list and unchanged: with the reader on, an
IPFS source is device-held and no longer reaches it.

## Measured (2026-12-16, from a Mac, not an FF1)

`?format=car` and `?format=raw` with one CID: `ipfs.filebase.io` and
`gateway.pinata.cloud` answered 200 (the defaults). `ipfs.feralfile.com`
answered a 120-byte CAR (raw: 404). `trustless-gateway.link`, `ipfs.io` and
`dweb.link` answered 52x, `ipfs.raribleuserdata.com` 403, `4everland.io` 301.
One probe each.

Sample exhibition S01:E01 (35 items, 34 distinct paths, all as
`ipfs.raribleuserdata.com` links), read as `ipfs://`: 33 of 34 read and
verified, 0.4 to 19 s each, largest 98 MB (video) and 108 MB (a 53-file
directory). Refused: "World is Turning" — its CID is a directory of 240 MB.

## Measured on one FF1 (2026-12-17, one cold cast each, Wi-Fi 4 to 25 Mbit/s)

A 104 MB video that needs 11.1 Mbit/s showed its first picture 6 to 15 s after
the cast and froze until the read caught up (the https link of the same file
also froze). A 40 MB GIF, a 31 MB GLB and a web directory were shown when the
read ended (110 s, 84 to 165 s, 5 to 7 s).

## Contracts read

| Fact | Where |
|---|---|
| CAR requests take a path and `dag-scope`, default `all` | IPFS Trustless Gateway spec, "dag-scope" |
| A client must verify CAR completeness; an incomplete stream is a failure | same, "Streaming and Missing Child Blocks" |
| 404 when the root block is not available | same, "404 Not Found" |
| CARv1: varint-prefixed sections, header first, then CID + block | IPLD CARv1 spec |
| dag-pb field numbers; both field orders accepted; UnixFS types and fields; links and blocksizes must agree; HAMT fanout ≤ 1024, multiple of 8, hex prefix on names | IPFS UnixFS spec |

Observed only, not promised: which gateways serve CAR; that a gateway's CAR for
a path includes the HAMT shards on the way (the walk fails, and does not guess,
when they are absent).

## Casting a work that is not on disk yet

The player cannot show a device-local source (`.ipfs.invalid`, `.arweave.invalid`, …) before its record is complete. A `displayPlaylist` whose opening work is still being read after 5 s answers `{ok: true, deferred: true}`, and controld sends the request to the player when the read ends. Until then the previous work stays on screen with nothing drawn over it; one cast is enough. A failed read shows the player's "could not be displayed" notice. A newer cast, `disconnect` or a stopped player drops the held request. Works later in a playlist, and `displayAt` playlists, are still read in the background with no such hold.

A video larger than 8 MiB plays while it is read, when the player announces `artworkStream.v1`: the held cast is sent as soon as the start of the file is on disk. Only MP4/QuickTime with the `moov` index before the media, WebM and Matroska qualify; anything else (web works, 3D models, still images and GIF, `ar://`) waits for the whole work as above.

The player host connects to `<offline cache root>/.stream.sock`, names one source and hands the connected descriptor to the media worker, which has no network. The only requests on it are "offset, length" about that file, and only bytes from blocks that hash to the CID are sent (`offlinecache/streamserver.go`). The artwork sandbox's network rules are unchanged. A read that fails after playback started fails the work on screen.

The prefix is a fixed size, not a rate estimate: a link slower than the video
freezes until the read catches up.


## A playlist that is still being read

The opening work holds the display command; the rest are read in play order. When playback reaches a work whose record is not on disk yet, the player moves to the next one without spending its retries and comes back to it on the next round; a paused or one-item playlist reports the failure instead. With the offline cache feature off, device-local records share a 512 MiB store, so a long playlist of large works keeps only what fits.

## Files a running work asks for

While an artwork runs, a `GET` for `/ipfs/<cid>` on any host, or for `<cid>.ipfs.<host>`, is first offered to controld over `.stream.sock` (`ff-fetch 1 <url>`). controld reads and verifies the file, stores it, and answers with its device-local source; the player serves the request from the store. controld maps such links only with `ipfs.readGatewayLinks` on; otherwise, and on any failure, the request goes where it was going. The player waits for at most 8 of these at a time, and a cached reply larger than 32 MiB falls back to the original request.
