# IPFS works on the FF1

The FF1 reads an IPFS work by its address alone (feral-file/feral-file#3599, #3661). The address is the hash of the
content, so the device finds whoever holds it now, checks every block against the hash, keeps the result, and plays it
from disk. No gateway is written in FF OS, and the one named in a playlist is ignored.

Always on. There is no setting.

```
playlist item: source = https://ipfs.io/ipfs/<cid>/…     (never changed)
      │
feral-controld ── adds ffLocalSource = https://<cid>.ipfs.invalid/…
      ├─► DeviceLocalMaterializer ── unix socket ──► feral-ipfs (Kubo)
      │        │ whole, checked work                  find:  DHT + public index, together
      │        ▼                                      fetch: peers only, block by block
      │   offline store                               check: every block against its hash
      ▼        │
   feral-display ◄──┘  waits, or plays something else, until the work is there
```

## Parts

| Part | Where | Job |
|---|---|---|
| Node | `users/feralfile/scripts/start-ipfs.sh`, `feral-ipfs.service` | Kubo, from the image's `kubo` package. Finds, fetches, checks |
| Address | `feral-controld/contentpath/ipfs.go` | Every spelling of one address becomes one device-local source |
| Reader | `feral-controld/ipfs` | What a work needs, its limits, its file types, staging on disk |
| Store | `feral-controld/offlinecache/ipfs.go` | Queue in play order, retries, the stored record |
| Player | `feral-display/src/playback.cpp`, `public_main.cpp` | Opens the local copy, waits, moves on |

## Rules that must hold

1. **The item's `source` never changes.** The app matches works by it and downloads are filed under it. The local address
   travels beside it as `ffLocalSource`. controld removes any value a sender supplies: it could name another work's files.
2. **A `.ipfs.invalid` request never reaches the network.** A file the store does not hold fails.
3. **Nothing half-read or unchecked is shown.** A work is staged whole, then published in one step.
4. **The node can die at any time.** Stored works play without it, and it has a memory limit of its own.
5. **An untrusted address cannot hurt the device.** Sizes, file counts and depth are bounded, 5 GB of disk stays free, and file
   names in the content never reach the file system.

## Behavior

**Addresses read.** `ipfs://<cid>/…`, `https://<any host>/ipfs/<cid>/…`, `https://<cid>.ipfs.<any host>/…`. The query is kept
byte for byte. Left as before: HLS and DASH playlists, which open their segments while they run.

**What is fetched.** One file for an image, video or model. The whole folder under the CID for a page, because its scripts
and images are there and nothing lists them. An SVG brings its folder only when it names another file. Limits: 4 GB for a file; 1 GB, 8,192 paths and 16 levels for a folder.

**File types.** By extension, then by the first bytes, as an IPFS gateway does it, since that is how artists saw their work served.

**Order.** Three at a time, in play order from the work on screen. Jumping in a long list reorders the queue. A new playlist
drops what was still queued for the old one.

**Failure.** A read ends after 60 s without a byte; a slow one that keeps arriving does not. It is tried again after 15 s, 1 min,
5 min, then every 30 min while the work is on the playlist. A work over the limits, or with nothing to open, is not retried.

**Keeping.** Records do not expire: the bytes cannot change, and reading them again could fail once the holders are gone. Space is
reclaimed by least recent play.

**On screen while waiting.** The current art stays, uncovered. After 15 s the player goes to the next work that is ready, and comes
back on the next round. If nothing at all is ready for five minutes it says so, and starts the work when it arrives.

**Network while playing.** On, so a page can load a library from a CDN. `onchfs://` works still run with none.

**Downloads.** A work the user downloaded keeps its own copy under its own source and plays from there.

**Health.** Media health treats these works as held by the device: there is no host to judge. `ipfs_work_fetches_total{result}` counts
reads. It carries no CID, so it does not say what anyone has on the wall.

## The node

Every setting and its reason is in `start-ipfs.sh`. In short: peers only (no HTTPS retrieval), nothing served, announced or
listened on, private addresses never dialed, network settings written in the image and never downloaded, and at most 160
connections. Its repository is a disposable cache. Peers and the index see the device's address and the CIDs it asks for, as
a gateway would; there are more of them.

## If one third party goes away

| Gone | What happens |
|---|---|
| Any gateway | Nothing. None is used |
| Filebase, Pinata, or any one holder | Another holder serves it, if there is one |
| The public index (`cid.contact`) | The DHT finds most works |
| The DHT | The index still names holders |
| The standard entry servers | Kubo rejoins through peers it has saved. A new device needs one that answers |
| Feral File | Nothing |
| Every holder | It plays only if already stored |

A file whose only holder does not announce it cannot be found. Our archive node should announce what we publish.

## Known limits

- **The first play of an uncommon or large work can take minutes.** See the measurements.
- **A page that loads another CID by a gateway address** still goes to that gateway, as before this change.
- **Downloading a work from the app** still captures it from the address in its source, so it needs that host to answer.
- **A list larger than the disk budget** shows the works that fit.
- The old gateway code (`uarewrite`, `mediahealth`'s IPFS gateways, the player's routing) still serves those cases. It goes when
  they do. Arweave uses part of it.

## Measured

Office FF1, 2026-12-17, Kubo 0.43.2 limited to 512 MB, 84 works (993 MB: 34 from S01:E01, 25 hic et nunc, 25 fxhash), an empty
cache each time.

| | Peers + HTTPS | Peers only | Peers + HTTPS, again |
|---|---|---|---|
| Arrived in full | 84 | 84 | 84 |
| Median | 3.1 s | 2.7 s | 3.3 s |
| 90th percentile | 25.8 s | 24.9 s | 34.3 s |
| Slowest | 203 s | 146 s | 139 s |

- Kubo used up to 357 MB and about 70% of one of 16 cores, and did not restart.
- The one animated work measured under load kept its 20 frames a second.
- HTTPS made no clear difference, so it is off.
- Not measured: 4K video during a fetch, a home router, other networks, and this code on a device.

## Choices

| Not this | Because |
|---|---|
| An ordered gateway list (#601) | Still a list of hosts |
| Replacing `source`, as onchfs and web3 do | Breaks matching in installed apps and loses downloads |
| A gateway inside the FF1 for the player | A stalled fetch would freeze the art mid-play |
| IPFS libraries inside controld | A peer-to-peer stack in the service that owns recovery |
