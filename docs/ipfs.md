# Reading `ipfs://` on the FF1

Status: draft for Hieu and Sang, 2026-12-17. Nothing here is built.
Issues: feral-file/feral-file#3599 (the rule), #3661 (the failure). Replaces ffos-user#601, closed.

## The requirement

Sean, #3599: an IPFS address is the hash of the file, and that address should be enough. No gateway is written
anywhere, in a playlist or in FF OS. FF OS finds the file wherever it is at that moment and checks it against the
hash. Take away any one third party, and every work whose file still exists displays. Robust and fast.

## The design in short

1. **The FF1 runs its own IPFS node**: Kubo, unmodified, as a separate local service. It looks up who holds a
   file, fetches it from them, and checks every block against the hash.
2. **controld copies the verified file into the existing offline store.** The player opens it from there at
   `https://<cid>.ipfs.invalid/…`, the path `onchfs://` and `web3://` works already take.
3. **Any `https://<host>/ipfs/<cid>…` in a playlist is read as `ipfs://<cid>…`.** The host is ignored, so playlists
   already shared work too.
4. **Works are fetched before they are needed and then kept.** This is where "fast" comes from: the network is
   not fast enough to load a work as it is shown (measured below).
5. **The IPFS gateway lists are deleted**: `uarewrite`, and the IPFS list in `mediahealth`.

## What we measured

A throwaway node on a Mac in Vietnam, 2026-12-17, with an empty cache and no gateway configured. 84 works: 34 of the
35 in S01:E01 (Haristory's address was not available), 25 random hic et nunc tokens and 25 random fxhash tokens.

**Can the files be found without a gateway?** Yes. There are two public ways to ask who holds a file:

| Lookup | What it is | Found a holder for |
|---|---|---|
| DHT | The peer-to-peer directory. Nobody runs it. | 83 of 84 |
| IPNI | A public index at `cid.contact`. Big pinning services announce here. | 83 of 84 |
| Either | | 84 of 84 |

83 of the 84 had at least two separate holders announced. The exception is Winter Home 2, announced only by Pinata. An
announcement is not proof that the holder will serve the file.

**Can they be fetched?** Two transports, both checking the hash:

| Set | Peer-to-peer, complete | HTTPS from the announced holder, complete | Either, complete |
|---|---|---|---|
| S01:E01 (34) | 24 | 24 | 29 |
| hic et nunc (25) | 19 | 24 | 25 |
| fxhash (25) | 25 | 5 | 25 |

- **Neither transport is enough alone.** Pinata's copies did not arrive peer-to-peer. The likely cause is our test
  client, Kubo 0.26 from January 2024, failing to connect to Pinata's secure WebSocket endpoint. HTTPS refused most
  fxhash files.
- **The five S01:E01 works not completed.** RAM v2-dv1 (23 MB) was still arriving at the 3-minute limit. RGB 129, 157
  and 106 resolve to folders holding `1x.gif`, `2x.gif` and others, so we lack their exact file paths. Winter Home 2
  failed both ways.
- **No fetched block failed its hash check.**

**How fast?**

| Peer-to-peer, time to first byte | Median | 90th percentile | Worst |
|---|---|---|---|
| S01:E01 | 16 s | 101 s | 116 s |
| hic et nunc | 7 s | 52 s | 156 s |
| fxhash | 2 s | 6 s | 11 s |

HTTPS was not clearly faster: the median S01:E01 work took 31 s in full and the slowest 190 s. Works were up to 98 MB.

**Does it depend on the standard IPFS entry servers?** Not after the first run. With all of them removed and 12
previously seen peers in their place, the node rejoined and fetched 11 of 11 works, in 1 to 10 s each.

**Cost:** 150 to 260 MB of memory.

**Limits of this test:** one network, one old client, not an FF1. Phase 0 repeats it on a device.

## How it works

```
playlist ── dp1: any /ipfs/<cid> URL or ipfs:// ──► https://<cid>.ipfs.invalid/<path>?<query>
                                                              │
controld: DeviceLocalMaterializer ── unix socket ──► feral-ipfs (Kubo)
   │  streams verified files                             ├─ find:  DHT + IPNI, at the same time
   ▼                                                     ├─ fetch: peers + HTTPS from announced holders
offline store (existing, 80 GB budget) ──► player        └─ check: every block against its hash
```

### 1. The node: `feral-ipfs`

Kubo, pinned to one version and packaged by `ffos`, running as its own systemd service.

| Setting | Value | Why |
|---|---|---|
| Finding | DHT client and IPNI in parallel | Either can disappear |
| Fetching | Bitswap and HTTPS from announced holders | Neither was enough alone |
| Network config | Shipped in the image, no automatic download | No hidden dependency on one config host |
| Entry peers | Standard list, saved peers, and our node | Rejoins when any of them is gone |
| Serving and announcing | Off | The FF1 is not a server on someone's home network |
| API | Unix socket, controld only. Gateway port off | Nothing new listens on the LAN |
| Private addresses | Never dialed | A hostile record cannot aim the FF1 at the owner's router |
| Limits | 512 MB memory, low CPU and I/O priority, capped connections | Artwork rendering comes first |
| Its own cache | Small, collected freely | The offline store holds the lasting copy |

The exact config keys must be confirmed against the pinned version in Phase 0. In the test, a limit of 60 connections
still let the node reach 341 peers, so this needs the resource manager and not only the connection manager.

**Why a separate process:** controld owns recovery for the whole device and is the component where `AGENTS.md` warns
most strongly about sprawl. A peer-to-peer stack must be able to crash, leak or be upgraded without touching it.

### 2. The address

A new parser, `contentpath/ipfs.go`, accepts:

- `ipfs://<cid>/<path>?<query>#<fragment>`, and the common mistake `ipfs://ipfs/<cid>`
- `https://<any host>/ipfs/<cid>/…`
- `https://<cid>.ipfs.<any host>/…`

It maps all of them to `https://<cid, v1 base32>.ipfs.invalid/<path>?<query>#<fragment>`.

- One origin per CID, so one work's storage never reaches another's.
- The query is kept byte for byte, because fxhash works read their seed from it.
- The mapping happens after signature checks, as it does for onchfs.
- A CID too long for a DNS label (over 63 characters, for example sha2-512) is refused with a clear error.

The five places a new scheme must be registered are listed in `contentpath/devicelocal.go`.

### 3. What gets fetched

| Source is | Fetch |
|---|---|
| A single file (image, video, 3D model) | That file only, even inside a large folder |
| An HTML page | The whole folder under the root CID, since the page's scripts and images are there |
| A folder over the size limit | The page and what it names, then the rest on request (section 6) |

Limits apply on total bytes, file count and depth, so a hostile or broken address cannot fill the disk. File type comes
from the extension, then from the first bytes, because many addresses have no extension.

### 4. Changes to the materializer

It was built for small on-chain works. Four things do not fit IPFS:

| Today | Needed |
|---|---|
| Holds a whole work in memory (onchfs caps it at 64 MB) | Stream to disk. We saw 98 MB works |
| Stops a job after 2 minutes | Stop only when no bytes arrive for 60 s. Healthy fetches took over 3 minutes |
| Re-fetches a work near its 30-day expiry | Re-check the stored bytes and extend. Otherwise a good copy can lapse because its holders are gone |
| 3 jobs at once, shared by all schemes | A separate limit for IPFS, so slow files do not delay on-chain works |

The third row is also a risk for onchfs works today.

### 5. Making it fast

- **On display:** fetch the opening work first, then the rest in play order, then keep them.
- **Opening work not ready:** keep the current art on screen and show that the new work is being fetched. The existing
  15 s wait stays. After that, start with the first work that is ready.
- **Later work not ready:** skip it without using up its retries, and return to it on the next round.
- **Known programs:** fetch a scheduled playlist or exhibition days ahead. S01:E01 could be on disk before January 2.
- **Once fetched:** no network is needed, and offline playback comes with it.

The honest limit: **the first time an uncommon work is sent, it can take from seconds to a few minutes.** A gateway that
already has the file would usually win that race. We trade that for a work that keeps playing.

### 6. Works that load other IPFS files while running

Some pages request `https://ipfs.io/ipfs/<another cid>` from script. The player should catch any `/ipfs/<cid>` request, on
any host, and ask controld for it. controld fetches it through the same path and answers with the stored file. This needs
a new request on the player socket. Until it ships, these requests go to the named host, as they do today, so that
part of a work can still fail.

### 7. What gets deleted

- `uarewrite`, with its host list, replacement gateway and User-Agent rule
- `sources.gateway`, `gatewayHosts` and `ffObservedGateway` on the player socket, and `gateway.cpp`'s routing. Arweave
  uses `ffObservedGateway` too, so that part stays until Arweave has its own design
- The IPFS lists in `mediahealth`, and the `ipfsGateways` default in the `ffos` image workflows

In media health, an IPFS work becomes device-held, like onchfs. The player's two checks for `.onchfs.invalid` should
become one check for any device-local host. `media_kind.cpp` and `artwork_cache.cpp` name only onchfs today.

## Take away any one third party

| Gone | What happens |
|---|---|
| ipfs.io, Rarible, any public gateway | Nothing. None is used |
| Filebase or Pinata | Found from another holder, if one exists |
| `cid.contact` | The DHT still finds most works. Those announced only to IPNI are lost, if not already stored |
| The DHT, or a network that blocks it | IPNI over HTTPS still works |
| The standard entry servers | Saved peers and our node take over |
| Feral File | The FF1 never needs us to play a work |
| Every holder of a file | It plays only if already stored. No design can fix this |

**The gap we have to close ourselves:** a file can exist and not be findable, because its only holder does not announce
it, or it can have one holder, as Winter Home 2 does. So our archive node (prod-02, `ipfs.feralfile.com`) should pin
**and announce** everything Feral File publishes. It then becomes one more holder, not a dependency. It is Brandon's
production node, so this goes through Brandon.

## Alternatives considered

| Option | Why not |
|---|---|
| An ordered gateway list (#601) | Still a list of hosts |
| Only our own gateway | Makes Feral File the single point of failure |
| Point the player at a gateway inside the FF1 | Least work, but a stalled fetch then freezes art mid-play, and files live in two stores. Worth keeping in mind for very large video |
| IPFS libraries inside controld | Puts a peer-to-peer stack in the riskiest daemon |
| Our own small fetcher | Less memory, but we would own the protocol code. Revisit if Kubo is too heavy |

## Risks

| Risk | Answer |
|---|---|
| Slow first display | Section 5. Phase 0 sets the target numbers |
| Home router strain from many connections | Hard connection cap, checked in Phase 0 on a consumer router |
| Privacy: peers and the index see the device's IP address and the files it asks for | A gateway sees the same today, but this is more parties. The FF1 announces nothing. Sean should know |
| Networks that allow only port 443 | IPNI and HTTPS holders work there. Test it |
| Kubo security fixes | Pinned version, tracked each release. It reaches devices only with a full image |
| More bandwidth and disk | Whole works are fetched, under the 80 GB budget, least recently played removed first |

## Plan

| Phase | Repo | Delivers |
|---|---|---|
| 0. Prove it on a device | none | Current Kubo on the office FF1, same 84 works plus 4K video. Memory, frame rate, router load, speed |
| 1. The service | `ffos`, `ffos-user` | Packaged Kubo, systemd unit, limits |
| 2. Read and store | `ffos-user` controld | Parser, fetcher, the four materializer changes, playlist mapping behind a config switch |
| 3. Play | `ffos-user` player | Device-local host check, the waiting state, skip and return |
| 4. Files requested while running | both | Section 6 |
| 5. Delete | `ffos-user`, `ffos` | Section 7, and the switch |
| 6. Publish `ipfs://` | `ff-source-resolver-service`, `ff-app`, `ff-sequence` | No gateway in new playlists |

Phase 6 comes last on purpose: older FF OS cannot read `ipfs://`. Until the fleet has updated, publishers keep sending
`https://<host>/ipfs/<cid>`, which new devices read by its CID.

**Stop after Phase 0 if** fewer than 95% of the sample completes within 5 minutes, rendering drops frames during a
fetch, or memory stays above 512 MB. Then we revisit the smaller fetcher. These thresholds are proposals.

## Done when

On a release FF1, with each of these blocked in turn at the router (Rarible, Filebase, Pinata, `cid.contact`, the IPFS
entry servers, every Feral File host), and its stored files cleared before each run:

1. One work addressed `ipfs://`, one on `ipfs.io` and one on Rarible's gateway all display.
2. trāma #41 runs with its own seed.
3. The S01:E01 list plays through, except a work whose only announced holder is the blocked one.
4. With the network then unplugged, the list keeps playing.
5. A search of FF OS finds no IPFS gateway host.

## Decisions needed

1. **Is HTTPS from an announced holder acceptable?** Recommended: yes. Filebase and Pinata answer it from gateway
   servers, but no host is written in FF OS, the lookup finds them, and every block is checked. In the test, 11
   of the 84 works completed only over HTTPS, and 6 of those never started peer-to-peer. A newer Kubo may fix that by
   reaching Pinata peer-to-peer, which is untested. If the answer is no, Phase 0 must
   prove that first.
2. **What covers January 2?** Phases 0 to 3, an image and its rollout all have to land first, which is a real risk.
   The smallest cover is ff-sequence#2, removed when this ships. Sean's call, since he asked to hold it.
3. **Does prod-02 pin and announce everything we publish?** Recommended: yes. Brandon's call.
