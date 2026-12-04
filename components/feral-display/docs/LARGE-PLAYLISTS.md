# Large playlists on the native player

[Feral File #3597](https://github.com/feral-file/feral-file/issues/3597) records
five published series that exceeded the original 4 MiB limit. Its acceptance
case is the complete Crystalline Work SDK series cast by URL. On 2026-11-19 the
[published playlist](https://feralfile.com/series/crystalline-work-sdk/playlist.json)
returned 9,303,374 bytes, or 8,905,202 bytes after compacting JSON. It had 9,048
distinct sources and one inline manifest per item. A projection with only
`source` and `duration` still used 1,274,947 bytes.
Both signature entries verified against the downloaded document using the
current controld verifier on the development Mac.

| Boundary | Current behavior |
| --- | --- |
| Phone, web and CLI to controld | LAN bodies, legacy relayer messages and reassembled relay v2 messages remain capped at 4 MiB. The authenticated envelope also consumes space. A `playlistUrl` request already carries just a URL. The current FF-CLI fetches the document and sends it inline as `dp1_call`, even when the input was a URL. |
| Controld fetch and verification | The bounded URL fetch and signature verifier both allow 16 MiB. Verify the original bytes before deriving playback data. The 255-item series expansion limit applies to registry expansion. The Crystalline document supplies flat entries directly. |
| Controld to player | `playercontrol.Native` serializes the complete playback document into a `playback.replace` request. The Go/C++ Unix socket frame limit is 4 MiB in each direction. |
| Native validation and storage | `Playback::validate_playlist` caps each playlist at 1 MiB and 4,096 items. The 4 MiB SQLite state JSON limit also covers history, schedules and other durable state. The selected and presented occurrences retain separate playlist copies. |
| Status | Hello, snapshot reads and state events include full current and presented playlists, and may also carry a scheduled playlist. Raising the write ceiling alone can still break reads and reconnect. |

Since protocol version 2 (feral-file/feral-file#3597, step 1), a caller that
negotiates it receives playlist references in hello, snapshot reads and state
events, and fetches a document once with `playlist.get`. The "Status" row above
describes version 1. The caps, the saved-state layout and the frame limit are
unchanged by that step.

Socket intake was itself a limit. The server read one 16 KiB `recv` per pass of
the frame loop, about 1 MB/s at 60 Hz: on an FF1 a 1 MiB frame took 1.15 s and
a 4 MB frame 4.55 s, so the 5 s partial-frame deadline cut off any frame over
about 4.4 MB. It now reads and writes until the socket would block, up to 4 MiB
per pass, and stops reading, rather than disconnecting, once a whole frame is
buffered. Receipts keep a digest of the request instead of its text. Both are
the first part of step 3 (feral-file/feral-file#3597).

A playlist document is now held once in memory, outside the playback state
(`ff::Documents`, `include/ff/documents.hpp`). The state, the boot entry, the
schedule, a pending refresh and the cohort plan hold a reference to it, and
each occurrence shares it. Before, every state change copied, compared,
serialized and rewrote the document: 0.31 s per change on an FF1 at 16 MiB,
two thirds of it the save. The saved layout is unchanged (one row, documents
inline), so a released player still reads it; a save splices in each document's
text, serialized once when it was admitted.

Admission no longer runs on the frame loop. A frame of 256 KiB or more goes to
a worker thread (`admit_frame`, `include/ff/protocol.hpp`), which parses it
and, for `playback.replace`, `schedule.set` and `boot.set`, validates,
serializes and hashes the playlist. The loop then runs the command with a
reference to that document. A smaller frame takes the same steps inline, so
a request behaves the same at any size. Measured on a Mac with the caps lifted, the loop's
share of a 16 MiB cast fell from 708 ms to 73 ms. `playback.update` carries
items only, so its frame is parsed off the loop but its document is still
built on it.

The caps are 10,000 items and 16 MiB (`include/ff/json.hpp`), in a 24 MiB
frame, and hello reports them as `limits`. feral-controld advertises what it
reads there. Why these numbers: at 10,000 items, 16 MiB fits 99.3% of the
feed's playlists by average item size (12 MiB fits 92%), and 16 MiB is also
where controld's URL fetch and signature check stop.

A document over what a released player accepted (1 MiB or 4,096 items) is
saved in the reference layout (`include/ff/store.hpp`): the state row holds
its digest and the document is written once, to its own table. A state change
then writes a few kilobytes at any playlist size. The row a released player
reads is left as it was, because that player refuses to start on a document
it cannot validate; after a downgrade it resumes from that row. A superseded
document is freed on the socket server's worker thread, not the frame loop:
freeing 16 MiB took most of what was left of a cast's time there.

Measured on a Mac at 16 MiB after all of the above: a state change 0.6 ms
(99 ms before), the frame loop's share of a cast 47 ms (697 ms before).

An isolated core test submitted a 143,419-byte request with 4,097 items and
received `At most 4096 items are allowed`. A separate 1,124,024-byte request with
1,000 items received `Playlist exceeds 1 MiB`. Both were below the socket frame
ceiling. No transport or playlist limit changed in the transition port.

## Proposed sequence

1. Send published playlists by URL from FF-CLI and the web Display button on
   devices that advertise support. Resolve and verify the original document
   inside controld under its existing fetch quota. Keep inline casts for small,
   private documents. Supporting a large private document without publishing
   it would require a separate authenticated upload and receipt contract.
2. Separate the verified source from the playback plan. Store an immutable
   plan containing order, occurrence identity, effective display settings,
   timings, and the metadata needed for playback and labels. Retain provenance
   and the signed source behind its digest when they are needed. Avoid
   reserializing or embedding the source document in each item or occurrence.
   Keep trust decisions in controld and bind the verdict to the admitted plan.
3. Add a bounded local playlist import outside the command loop. For example,
   controld can stage the immutable plan in a private inbox and pass a digest
   and expected byte count. The player validates and imports items off the
   presentation thread, then activates the completed revision in one SQLite
   transaction. The command carries a plan ID and start occurrence. Reject
   corrupt, interrupted, expired or over-budget imports before activation.
   Preserve the current playlist on failure. Use a fixed private inbox with
   digest-addressed lookup rather than accepting filesystem paths from callers.
4. Separate list reads from state. Return playlist identity, revision, item
   count, current index and the selected/presented occurrence in status and
   reconnect messages. Page items by immutable revision under explicit byte
   and item limits. Keep existing small-list responses for old clients and
   negotiate larger-list reads with clients that need the full queue. Keep
   refresh, schedules, shuffle and restart recovery attached to stable plan
   revisions so items beyond the initial window remain playable.

Compacting JSON is useful for storage. It does not remove the item-count cap,
and compression alone would still leave parsing, persistence and snapshot
work proportional to the entire playlist. The reference-and-page design lets
the 4 MiB command limit stay in place.

Acceptance should exercise the published 9,048-item file on an FF1 using the
normal FF-CLI URL cast. Check first presentation, selection above index 4,096,
the last item, shuffle, refresh, schedule and restart recovery. Record command
latency and memory while fetching, verifying, importing and reading the list.
Include corrupted imports and stale pages. The large private-cast path has
separate upload, cancellation and quota acceptance criteria.
