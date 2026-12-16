# `ar://` — prototype (feral-file#3599)

Status: **experiment, working, not proposed for merge.** Built 2026-12-16 on a
local branch cut from `origin/develop` (`94a05427`); not pushed, no PR (owner:
"try implementing a client for ar://"). It is the third device-local scheme
after onchfs (ffos-user#427) and web3 (ffos-user#481), and follows the same
seam (`contentpath/devicelocal.go`, five places).

**There is nothing for it to play today.** A scan of the production catalog
(61 channels, 10,133 items, 2026-12-16) found 0 items whose playable source is
`ar://` or an Arweave gateway URL. The only Arweave ids in it (two zips in the
"objkt labs" descriptions) are data items of 73 and 85 MB, over the cap. The
fixtures here are public uploads found for the experiment, not Feral File works.

## 1. What a read does

Package `components/feral-controld/arweave`. An `ar://<id>` names either a
layer-1 transaction or an ANS-104 bundled data item; the reader asks
`GET /tx/<id>` first and takes the item path (§1.1) when the node answers 404.
For a layer-1 transaction:

```
header  = GET /tx/<id>            VerifyHeader:
            id == base64url(SHA-256(signature))
            RSA-PSS(SHA-256, any salt length) valid for `owner` over
              DeepHash[ "2", owner, target, quantity, reward, last_tx,
                        [[tag name, tag value]…], data_size, data_root ]
          refuse by signed facts, before any chunk: Bundle-Format tag,
            manifest Content-Type, data_size == 0, data_size > MaxWorkBytes
end,size = GET /tx/<id>/offset    size must equal the signed data_size
for cur = 0; cur < data_size:
  GET /chunk/<end - size + 1 + cur>
  VerifyChunk: data_path must prove the chunk under data_root, starting at
    exactly `cur`, whose leaf hash is SHA-256(chunk) and whose length is the
    proven range. cur = proof.Right
```

### 1.1 A bundled data item (owner decision 2026-12-16: supported)

```
fields = POST /graphql   transaction(id) { signature anchor recipient
                          owner{key} data{size} tags{name value} }
data   = GET /raw/<id>   the item's data only, capped at MaxWorkBytes
VerifyItem:
  id == base64url(SHA-256(signature))
  signature type from the owner's and signature's lengths (below)
  signature valid over DeepHash[ "dataitem", "1", type, owner, target,
    anchor, avro(tags), data ]
```

**The item alone proves its bytes.** The id is the hash of the item's own
signature and that signature covers the whole data, so no bundle and no
layer-1 transaction is needed to show "these bytes are what this id names",
and none is fetched. What is *not* shown: that the item was ever put in a
bundle that was mined. That is the same caveat as for a layer-1 transaction.

**No measured gateway serves an item's binary encoding.** `GET /raw/<id>` is
the data alone, so the other fields come from GraphQL and each is checked by
the signature. A field GraphQL cannot carry exactly (a tag that is not UTF-8,
tags encoded in another legal Avro layout) makes the item fail verification:
refused, never served unverified. An alternative that reads the real bytes
exists on turbo-gateway.com (`x-ar-io-root-*` headers on `HEAD /raw/<id>` give
the bundle transaction and the item's offset in it, readable as chunks); it is
gateway-specific, was absent on ar-io.dev for the same ids, and is not used.

| Signature type | Key / signature | Verified as | Status |
|---|---|---|---|
| 1 Arweave | RSA-4096, 512 B | RSA-PSS SHA-256, any salt length | supported (stdlib) |
| 2 ed25519 | 32 / 64 B | ed25519 over the deep hash | supported (stdlib) |
| 3 Ethereum | 65 / 65 B | secp256k1, EIP-191 `personal_sign` of the deep hash | supported (`decred/secp256k1`, already in the module as an indirect dependency; now direct) |
| 4 Solana | 32 / 64 B | ed25519 over the hex text of the deep hash, or the raw hash | supported |
| any other (multi-signature Aptos, typed Ethereum, …) | other lengths | — | refused, `ErrUnsupported` naming the lengths |

Types 2 and 4 have the same key shape and GraphQL does not say which an item
is, so both are tried; only the type whose signature verifies is accepted, and
the type number is part of what was signed.

A claimed size over the cap (GraphQL `data.size`) is that node's unverified
word: the next node is asked, and the read ends `ErrTooLarge` only if none does
better. The bytes actually read are capped whatever the node claimed.

Every node is untrusted; the reader asks them in order, cools one that fails
for a minute, and treats a verification failure as the node lying (logged at
warn). `GET /<id>` (whole file) is never used: it carries no proof.

### What verification proves, and does not

Proves: the bytes served are the bytes whose merkle root the owner signed
under this id. A node cannot substitute a header (id = hash of the signature),
a different data root (the signature covers it), a different size, different
tags (also signed), nor a different chunk (merkle proof).

Does **not** prove the transaction is mined. That needs block headers and
proof of work, which the device does not follow. A transaction signed and never
broadcast would verify if a node served it. The device's guarantee is "these
are the bytes this id names"; "the network keeps them" is the node's word.
This is the same line onchfs draws (inode hash chain, not chain finality), and
is why `ar://` sits between onchfs (every inode verified by hash against a
root the chain holds) and web3 (no address at all) in the trust comparison.

### How a node serving wrong bytes is detected

Tested with fake nodes serving **real recorded transactions, tampered**
(`arweave_test.go`): a flipped chunk bit, a truncated chunk, a corrupted proof
path, one transaction's chunk served for another, a chunk served at the wrong
offset, an offset size that disagrees with the signed size, and a header with
any of data_size / data_root / reward / a tag changed or served under another
id. Each ends `ErrBadProof`; with a second honest node the read still succeeds
from it. This is not measured against a *live* lying gateway (none was found).

## 2. Decisions

| # | Decision | Why |
|---|---|---|
| D1 | `ar://<43-char id>[?q][#f]` only. `ar://<id>/<path>` and `ar://<name>` (ArNS) are **refused at parse** (`contentpath.ParseArweave` ok=false), so the item stays an unmapped `ar://` source the kiosk cannot load. | A path means something only on a path manifest, which is gateway logic, not data: dropping it silently would show the wrong thing. ArNS is a lookup in a second trusted system, as web3 refuses ENS. |
| D2 | A transaction tagged as a manifest (`Content-Type: application/x.arweave-manifest+json`) is refused with `ErrUnsupported` even without a path. | Its bytes are an index, not a work. |
| D3 | A transaction tagged `Bundle-Format` is refused (`ErrUnsupported`). | Its bytes are a bundle, not a work. |
| D4 | **ANS-104 bundled data items are supported** (owner decision, 2026-12-16; the first draft refused them). Verified from the item alone (§1.1). | Most recent uploads are bundled (§3), and both Arweave ids in the production catalog are data items. |
| D5 | Transaction format 1 and non-RSA-4096 owners are refused (`ErrUnsupported`). | Format 1 signs a different byte string and predates 2019; not implemented. Non-RSA keys: none observed. |
| D6 | **Content type is the transaction's own `Content-Type` tag**, else `text/html`. Not the extension. | Tags are covered by the signature, so this is the one source of a type that is itself verified, which a node cannot change. It is still the owner's word, as an origin's header is. An extension rule is moot: there is no path. The first Content-Type tag wins; the protocol text read does not say what a second means. A value that does not parse as a media type, or carries a control byte, is ignored. |
| D7 | `MaxWorkBytes = 16 MiB`, whole work in memory, checked against the **signed** `data_size` before any chunk is fetched. | web3-like. Larger works stay on the gateway path. |
| D8 | Query and fragment are carried verbatim into the source URL, as onchfs does. Host = `<base32(32-byte id)>.arweave.invalid`: one origin per transaction. | The id is the whole identity, so the origin root is this work's own and may be stored as an alias (web3 cannot: its origin is shared by every work on a contract). |
| D11 | Item header fields come from GraphQL, its data from `/raw/<id>`; inclusion in a bundle is not proven. | No measured gateway serves the item binary; proving inclusion adds nothing to "bytes match the address" and needs a gateway-specific locator. |
| D9 | Defaults `turbo-gateway.com`, `arweave.net`; override with `"arweave": {"nodes": […]}`. | Fastest first as measured (§3). |
| D10 | RSA-PSS salt length is **left to the verifier**. | The first draft pinned 32 (measured on two transactions) and refused a real one, `KCkhmQYX…`, whose salt differs; it is now a fixture. A signature is still only valid under RSASSA-PSS for the owner's key. |

## 3. Measured (2026-12-16, from one Mac on a home network, not an FF1)

### Endpoints

Fixture tx `wbxjJ0Ef…` (778 B), `x-AnoR9a…` (458,687 B), bundled item `GU9GX_vc…`.

| Host | `/info` | `/tx/<id>` | `/tx/<id>/offset` | `/chunk/<offset>` | `/tx/<bundled item>` | whole-file `/<id>` |
|---|---|---|---|---|---|---|
| arweave.net | 200 | 200 | 200 | 200 (0.3–12 s over 4 samples) | 404 | 302 to a per-id subdomain, then 200 |
| turbo-gateway.com | 200 | 200 | 200 | 200 (~1.5 s ×3) | 404 | 302, then 200 |
| ar-io.dev | 200 | 200 | 200 | 200 (1.7 s ×1) | 404 | 302, then 200 (not 402 for a 778-byte file; the 2026-11-06 402 was not reproduced and its cause is unknown) |
| g8way.io, permagate.io, arweave.dev, ar-io.net | connection failed (HTTP code 000) | | | | | |

Whole-file answers redirect (302) to `<base32 id>.<gateway>`; the reader does not
follow redirects and does not use that path.

### Verified end to end (every chunk proved), one run each

| Tx | Size | arweave.net | turbo-gateway.com | ar-io.dev |
|---|---|---|---|---|
| `wbxjJ0Ef…` | 778 B, 1 chunk | 1.7 s | 1.8 s | 1.7 s |
| `x-AnoR9a…` | 458,687 B, 2 chunks | 4.8 s | 2.6 s | 2.4 s |
| `R2xab_cB…` | 2,065,712 B, 8 chunks | 16.0 s | 5.0 s | 6.2 s |
| `3ilsIn_E…` | 4,445,204 B, 17 chunks | 46.3 s | 14.0 s | 9.9 s |
| `GU9GX_vc…` (bundled item) | n/a | `ErrNotFound` (0.7 s) | `ErrNotFound` | `ErrNotFound` |

Time is dominated by one round trip per chunk, fetched **sequentially**
(~1–3 s each; arweave.net up to 12 s). A bounded parallel prefetch would cut it
by the parallelism; not built.

**Cost of verification itself**, Apple M2 Pro (`go test -bench . ./arweave`):
header (SHA-256 + deep hash + RSA-4096 verify) 178 µs; one 256 KiB chunk
(proof + SHA-256) 106 µs. For 16 MiB: 64 chunks ≈ 7 ms + 0.2 ms. **FF1-class
CPU is not measured**; an estimate is that a core 20–50× slower than an M2 Pro
(no SHA instructions) still verifies 16 MiB in well under a second, which is
small beside the network time. That is an estimate.

### Data items: how many verify

240 ids sampled 2026-12-16 from arweave.net GraphQL: the 20 newest and 20
oldest per `Content-Type` for image/png, image/jpeg, text/html, image/gif,
video/mp4, image/svg+xml (duplicates removed). This is a sample by type and by
both ends of history, **not a random sample** of Arweave; several uploads
repeat the same bytes. 232 were data items and 8 layer-1 transactions.

| Outcome, data items (232) | Count |
|---|---|
| verified on the first pass | 199 |
| verified on a retry (first pass: `POST /graphql` on arweave.net answered HTTP 574 and turbo-gateway.com had no record) | 15 |
| still failing: the same node errors | 2 |
| over 16 MiB (`ErrTooLarge`) | 16 |
| signature did not verify / type refused | 0 |

So **214 of 216 items within the cap verified (99%)**, and every failure was a
node's, not a proof's. Verified items by owner key: RSA-4096 (142), 32-byte
Ed25519/Solana (37), 65-byte Ethereum (7) on the first pass; the retries are
not broken down. Which of the 32-byte items are type 2 and which type 4 was not
recorded.

Layer-1 (8): 1 verified, 1 refused by the salt bug above (fixed), 6 are format
1 (`ErrUnsupported`, all from the oldest end of the sample).

Time per verified item (n=200, mixed sizes, median 28 KB, max 10 MB, one home
connection): median 6.2 s, p90 22 s, max 55 s. That is three round trips per
node tried (`/tx` 404, GraphQL, `/raw`), more when the first node has no
record; 117 came from turbo-gateway.com and 83 from arweave.net.

**Verification CPU** (M2 Pro): a 16 MiB item's deep hash and Ed25519 check
takes 23 ms. FF1 is not measured; scaled by the same 20–50× guess it is
0.5–1.2 s at the cap, an estimate.

**402 / 429:** neither was seen in any run here. Both are handled as that
node's failure (next node, one-minute cooldown). The 2026-11-06 ar-io.dev 402
was not reproduced.

**GraphQL differs by gateway** (observed): arweave.net answers `bundledIn{id}`
as `""`; turbo-gateway.com rejected a tag search as too expensive and answered
`null` for one real item arweave.net knows; arweave.net answered HTTP 574
intermittently; ar-io.dev did not know the two test items at all. So the node
list matters, and ar-io.dev is not a useful item source.

### Observed, not contracted

- Of 189 data-carrying layer-1 transactions in 26 consecutive recent blocks
  (heights 2063541–2063566), **0 were not bundles**; direct layer-1 uploads of
  works are now uncommon and the usable fixtures came from a GraphQL tag
  search. A real `ar://` work today will most likely be a layer-1 upload from
  before bundling became the default, or one of the few direct uploaders.
- `GET /chunk/<offset>` answers the chunk containing that weave byte; asking at
  `end - size + 1 + cur` (start-forward) works, as does the documented
  end-backward walk.
- A chunk answer is about 350 KB of JSON for a 256 KiB chunk.
- All the paths above work with no authentication or API key.

## 4. Contracts read

What the code relies on from outside this repo, and the line that promises it.
"Observed" means no protocol text was found for it; the fact was **checked by
running it against real transactions** (every recorded transaction verifies),
which shows the implementation agrees with the network, not that the network
promises it. Sources read: `docs.arweave.org/developers/arweave-node-server/http-api`
(HTTP API page) and ANS-104 (`ArweaveTeam/arweave-standards` `ans/ANS-104.md`),
both read 2026-12-16. The transaction-format page, the yellow paper and the
node/`arweave-js` source were **not** read.

| Fact | Owner | Source |
|---|---|---|
| `GET /tx/<id>/offset` returns the absolute end offset and size; chunks are fetched with `GET /chunk/<offset>` | Arweave node | HTTP API page: "Get the absolute end offset and size of the transaction … Start with the end offset and fetch a chunk via GET /chunk/<offset>" |
| `GET /tx/<id>` returns a transaction by id; 404 when absent, 202 when pending | Arweave node | HTTP API page, "Get a transaction by its ID" (status codes 200/202/400/404 listed; the text for 202 was not read) |
| An id is the SHA-256 of the signature; the signature is by the owner's key over a deep hash | Arweave 2.0 transactions | ANS-104 §DataItem: data items are built "in a manner similar to Arweave 2.0 transaction signing … The id … is the SHA256 digest of this signature" — a statement about data items by analogy. For layer-1 **observed** |
| Field list and order of the format-2 signature data (`format, owner, target, quantity, reward, last_tx, tags, data_size, data_root`), strings as decimal text, tags as raw name/value pairs, `format` as the text "2" | Arweave transactions | **Observed**: reproduced the signature of two real transactions |
| RSA-PSS, SHA-256, salt length not fixed; public exponent 65537; owner is a 512-byte modulus | Arweave | **Observed** (salt 32 on most, not on `KCkhmQYX…`) |
| Deep hash definition (SHA-384; `"blob"+len`, `"list"+n`) | Arweave | ANS-104 names and links the reference implementations (`arweave-js` deepHash.ts, `ar_deep_hash.erl`); the algorithm itself is **observed** to produce valid signatures |
| `data_root` is the root of a SHA-256 merkle tree; a chunk's `data_path` is: branch = `left(32) right(32) note(32)`, leaf = `dataHash(32) note(32)`; ids `H(H(l)‖H(r)‖H(note))` / `H(H(data)‖H(note))`; notes are 32-byte big-endian offsets; chunks ≤ 256 KiB | Arweave | **Observed**: proofs of 1- and 2-chunk real transactions validate; trees of 1–8 chunks built locally also validate (self-consistency only) |
| A data item's id is `SHA-256(signature)`; the signature is over a deep hash | ANS-104 | ANS-104 §2 and §2.1 |
| The message is `["dataitem","1", signature type, owner, target, anchor, raw Avro tag bytes, data]` | ANS-104 implementations | **Observed, and differs from the spec's text**, which lists no signature type and lists tags as pairs. This form verified real items |
| Tags' Avro layout: one positive block then 0; none is empty | ANS-104 §1.3.1 | the spec allows other layouts; the single block is what was **observed** to verify |
| Signature type numbers 1–4 and their key and signature lengths | ANS-104 reference implementation | **Observed**: the spec page read gives no table |
| A Solana signer signs the hex text of the message | wallets | **Observed** on a real type-4 item |
| `GET /raw/<id>` returns an item's data alone; `POST /graphql` `transaction(id)` returns `signature anchor recipient owner{key} data{size} tags{name value}` | each gateway | **Observed**. The HTTP API page read does not promise either. Gateway behaviour, not protocol |
| A layer-1 transaction tagged `Bundle-Format` holds an ANS-104 bundle; a data item's id is not a layer-1 transaction | ANS-104 | ANS-104: "`Bundle-Format` … `binary`"; the data item's own id/signature section above |
| Path manifest `Content-Type` is `application/x.arweave-manifest+json` | Arweave path manifests | **Observed from memory of the convention, not read in a document here, and not tested** (no manifest fixture). The refusal is by prefix `application/x.arweave-manifest` |
| Tags are covered by the signature | Arweave | **Observed**: changing one tag of a real header fails verification |

## 5. Where the code goes

- `arweave/item.go` — the data item: fields, Avro tags, the signed message,
  the signature types.
- `arweave/` — `arweave.go` (errors, types, content type, refusals),
  `verify.go` (header, deep hash, merkle path, chunk), `node.go` (HTTP node),
  `resolver.go` (node order, cooldown, read). `live_test.go` is behind the
  `arweave_live` build tag and is the only code that dials the network.
- `contentpath/arweave.go` — `ArweaveTx`, `ParseArweave`,
  `SourceURL`/`ParseArweaveSourceURL` inverse pair, round-trip checked on parse;
  `SchemeArweave` and its case in `contentpath/devicelocal.go`, and
  `deviceLocalSchemes`.
- `offlinecache/arweave.go` + `ArweaveTxResolver`, `DeviceLocalMaterializerConfig.Arweave`,
  the `resources` case; `ClassArweave` (a name only).
- `dp1/arweave.go` and the three raw-URI helpers and `deviceLocalItemSource` in `dp1/devicelocal.go`.
- `config.Config.Arweave` / `ArweaveTuning` (salvage-not-reject, as `Web3Tuning`) and
  the block in `main.go`; kill switch `"arweave": {"disabled": true}`.
- No hub, router or mediahealth edit: predicate-driven, as the seam promised.

## 6. Not done / unknown

- Chunks are fetched sequentially. Parallel prefetch is the obvious change if
  this ships; the proof checks do not depend on order.
- No live lying gateway was found; wrong-bytes detection is proven with
  tampered real fixtures only.
- Inclusion of a data item in a mined bundle is not proven (§1.1).
- No path-manifest or `Bundle-Format` **real** fixture; those refusals are
  tested with synthetic RSA-4096 transactions signed in the test (which share
  `DeepHash` with the verifier, so they show the refusal logic, not the hash).
- The two "objkt labs" zips in the catalog are data items of 73 and 85 MB, so
  they are refused as too large (`ErrTooLarge`) and were not verified.
- Rebased merkle trees and ECDSA/other signature types: not seen, not handled.
- Not run on a device; no FF1 touched.
