# Playback plan for feral-file/feral-file#3651

Controld resolves publisher semantics at admission. Display executes the saved
result without fetching publisher data or asking controld to advance. The
public controller API is unchanged.

## Ownership

| Decision | Owner | Observable contract |
| --- | --- | --- |
| Admit, verify, expand dynamic works and resolve publisher semantics | controld | Original document identity and existing valid/invalid/unsigned verdict stay together. Verification remains informational. Never verify a rewritten plan as the original. |
| Choose content and constraints | controld | Ordered work slots with source, replay binding, activation, duration, authored values, override permissions and resolved card. Publisher metadata is retained for status and rollback. |
| Execute intent | display | Persist before acknowledging, advance on local time, apply permitted local adjustments, enforce isolation, choose CEF or libmpv and compose the card. No per-transition RPC. |
| Observe presentation | display | Preserve selected and presented occurrence IDs separately. Keep outgoing frame and card until composition succeeds. Report failure against the incoming occurrence. |
| Reconcile and report | controld | On reconnect read the snapshot, reconcile by occurrence, and use existing controller responses. A command receipt cannot prove presentation. |

A slot identifies a position in one immutable plan. Repeating that slot creates
another occurrence. Neither a URL nor a slot identifies a presentation.
Keep the original identity separate from the digest of the executable plan.
A refresh with different text must invalidate the card cache even for the same URL.

The [replay contract](../docs/OFFLINE.md#replay-instructions) binds the current
offline resources to that source at occurrence start. Controld publishes the
online and offline actions with the resource table. Display reports dependencies,
executes the actions, and enforces isolation without a controller round trip.

## Playback plan v1

The display advertises `playback.plan.v1` in hello. On that connection,
`playback.replace`, `playback.update`, `schedule.set` and `boot.set` can carry
`params.playbackPlan` alongside the existing playlist or refresh items.
These fields form one atomic command. The existing ordered items carry source,
MIME type, content rating, optional observed route and verified capsule digest.
`activationTimes` carries UTC milliseconds or null per slot. The projection
below supplies the remaining execution fields in exactly that order. A client
must send the same item count. Repeated URLs can have different policies.

Example `params.playbackPlan` for a single work without an original document

```json
{"version":1,"exhibition":"Living Code","qrUrl":"https://example.org/episode?x=1&y=2","items":[{"title":"Transparent Grit","artists":"Dmitri Cherniak","showExhibition":true,"duration":30,"display":{"userOverrides":false,"overridePermissions":{"scaling":true},"margin":12}}]}
```

The optional `original` object has three required strings. `id` is the
admitted playlist ID or the empty string. `sha256` is the lowercase digest
of the bytes passed to verification before hydration. `verification` is
`valid`, `invalid`, `unsigned` or `unchecked`. The last value covers disabled
DP-1 verification and separately authenticated archives. The capsule digest
still binds replay independently. Omit `original` when only an unverifiable
cached projection survives. Never infer a successful verdict from it.

Duration is in seconds, zero holds a work. Go selects item duration, override
duration, then playlist defaults. It merges authored display fields in order
from defaults, inline manifest, resolved manifest, override and item. A blanket
`userOverrides` value resets earlier exceptions. Later per-field permissions
merge into `overridePermissions`. Display fills unset values from device settings
and applies allowed adjustments and framing. It validates the stored legacy
fields for history and rollback but never uses them to fill a planned card
or recompute publisher precedence.

Empty title suppresses the card, empty QR suppresses
the code, and false suppresses the heading. QR is independent of curation.
Controld selects the first usable HTTP(S) link up to 512 serialized bytes.
The host validates types, version, item count and text bounds before mutation.
It binds each work plan to its original item as `ffWorkV1` before timed filtering.
The document stores the heading and URL once under `ffPlanV1`. Refresh
replaces both parts. A deferred refresh retains the previous occurrence's
document. The document digest participates in the raster cache key.

The two reserved fields cannot be supplied by a publisher. Socket admission
strips them before binding. The SQLite state records the digests of documents
with resolved plans outside the playlist in `planDocuments`. On restore,
unmarked older documents lose any conflicting extensions. The projection
changes the native document digest. It is never a substitute for the original
signed document or its verification verdict.

## Compatibility

Controld omits the parameter for older displays and for values that would
exceed the native item or document size budget or carry embedded NULs.
Display retains the legacy resolver for absent plans and older saved rows.
An explicit empty field never falls back to publisher metadata. A malformed
explicit plan fails the command.

The existing framed JSON transport keeps these changes independent of
snapshot version negotiation. Protobuf would still require semantic validation
and mixed-peer tests. Measure codec cost on representative FF1 workloads
before adding a second encoding.

## Verification

Run `go test ./playercontrol` and `FF_NATIVE_CORE=/absolute/path/to/ff-player-core go test ./playerlink`
in feral-controld. The latter checks real socket admission, duplicate sources,
malformed plans and restart. The Linux device UI suite compares raster output
with conflicting publisher metadata. The on-device checks include
a controller restart during handoff, a failed replacement, online and offline
legacy captures and an offline reboot with an isolated signed capsule.
