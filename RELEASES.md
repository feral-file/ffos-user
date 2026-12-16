# Release ledger

Every release is a full image built in the `ffos` repo; there is no
package-only release (AGENTS.md "Release guardrail: one shipping path"). An
entry names the version and the exact `ffos` image-build dispatch. Newest
first. Entries up to 3.2.5 were written when a separate package rail existed
and a CI check required an entry for a diff touching both `components/**` and
`users/**`; their "why full-image" and "cross-rail" wording refers to that.

The dispatch itself is a human step. Coding agents must never dispatch a
`release`/Production run of any `ffos` publishing workflow and may dispatch a `staging` one only after
explicit user confirmation (AGENTS.md "Release guardrail: ISO image builds",
enforced by `scripts/agent-iso-build-guard.sh`).

Once the update is available on its release channel, follow the
[post-release device health check](docs/post-release-health-check.md) and record
the results in the private issue tracker.

## Next release (version to be chosen) — full-image Staging build request

After `develop` is promoted to `staging` in BOTH repositories, the release
operator dispatches `feral-file/ffos` workflow `build-image-to-cf.yml` on
`staging`. No agent dispatches it.

| Input | Value |
| --- | --- |
| version | to be chosen by the release operator (3.2.2 is on `release`; the development qualification images used 3.2.4 and 3.2.5) |
| environment | Staging |
| ffos_user_ref | staging (the SHA after promotion, recorded here once known) |
| pacman_snapshot | 2026/07/13 |
| dev_iso | false |
| update_min_version | true |
| update_required_version | false |
| update_recovery_version | false |

- **Why full-image.** The diff against `release` (3.2.2) touches both rails:
  `components/**` (feral-controld, feral-display, feral-watchdog,
  feral-sys-monitord) and `users/feralfile/**` (`ff1-burnin.sh` and
  `migrate-legacy-playback.py`, both moved from system Chromium to
  `feral-display --cef`; the factory test's measured items, `ff1-thermal.py`
  and its load pages). `ffos` changes too (ffos #202, #203, #205) and must
  be promoted in the same step: its image drops the `chromium` package, and its
  image-build guard refuses a Chromium-free image built from an `ffos-user`
  ref without the matching CEF callers.
- **Contents.** Every browser task on the bundled CEF and no system Chromium
  (#570, ffos #202), on the in-house CEF 158 SDK (#580); live HTML/JS works
  saved offline from the real player, and Keep cycling through the player with
  an overlay (#583, #585, #587); the offline Wi-Fi join QR shown for one minute
  then cleared (#582); the automatic-update device setting
  (#584, ffos #205) and the explicit signed OTA image URL (ffos #203); series
  and `displayAt` selection before expansion (#559); DP-1 v1.2.0
  `contract.chainId` (#579); LAN-open input to the work on screen (#575); the
  DIMM thermal hold and hwmon temperatures (#578); first play and WebGL video
  across seeks (#581); the factory test's stress test and artwork load,
  measured, as menu items 10 and 11 (#577); DDC panel mute removed from
  controld and the factory check, because VCP 0x8D is a different function on
  the Toko board: `ddcPanelControl` `mute` now fails as an unknown action
  (ff-cli `panel --mute` too), `ddcPanelStatus` and the factory record no
  longer carry `mute`, and units no longer get 8D written to 2 (#591); the
  Feral File indexer client removed with the indexer's shutdown: a playlist
  carrying the legacy `dynamicQueries` array now fails with "indexer dynamic
  queries are no longer supported" and no request is made (this PR); a
  playlist can no longer make controld call loopback or the LAN: `playlistUrl`,
  `dynamicQuery` and catalog fetches go through the source guard, so a
  playlist hosted on a LAN address is now refused, and dynamicQuery responses
  are capped at 16 MiB; the source guard and feral-display's egress proxy now
  admit 198.18.0.0/15, the fake-IP pool of Clash/sing-box/Surge routers
  (feral-file#3623).
- **Update flags.** `update_min_version: true` matches the earlier Staging
  builds. The Production request keeps all three `false`.
- **Before promoting to `release`.** Bench the Staging image:
  - a 3.2.2 → this-version OTA, and confirm `chromium` is gone and
    `controld.json` names `/usr/bin/feral-display`;
  - a 3.0.1 or 3.1.x → this-version OTA with a cast saved: the legacy playback
    import now reads the old profile with CEF 158 instead of Chromium, and no
    bench has run that path yet. Expect "Legacy playback migration: active" in
    the `btrfs-subvolume-manager` journal and the cast resuming;
  - Keep on a live HTML/JS work that this device has already played, then play
    it with the WAN unplugged;
  - automatic updates switched off, then the nightly timer: no update runs,
    and "Update now" still updates;
  - a heavy WebGL work in a Toko for an hour, watching for the DIMM thermal
    hold ("Cooling down") cycling.
  - a cast by `playlistUrl` and a dynamicQuery playlist still play, and the
    default playlist loads after a reboot (feral-file#3623 moved those fetches
    onto the source guard).

## 3.2.2 — full-image Staging build request

After `develop` is promoted to `staging`, the release operator dispatches
`feral-file/ffos` workflow `build-image-to-cf.yml` on `staging`. No agent
dispatches it. `ffos` has no change since 3.2.1 (`develop` equals `staging`).

| Input | Value |
| --- | --- |
| version | 3.2.2 |
| environment | Staging |
| ffos_user_ref | staging (the SHA after promotion, recorded here once known) |
| pacman_snapshot | 2026/07/13 |
| dev_iso | false |
| update_min_version | true |
| update_required_version | false |
| update_recovery_version | false |

- **Why full-image.** The diff against `release` (`f2991a03`, 3.2.1) touches
  both rails: `components/**` (feral-controld) and `users/feralfile/**`
  (factory burn-in page, `ff1-burnin.sh`, `unit-checks.sh`, the speaker-test
  clip).
- **Contents.** `web3://` works read by contract call, and one device-local
  seam for onchfs and web3 (#481, feral-file#3599); the factory hardware
  test's Wi-Fi and Bluetooth reading, the speaker-test music, the aging
  music and the hidden pointer (#554, #557, #560, #561).
- **Update flags.** `update_min_version: true` matches the 3.2.1 Staging
  build. The Production request keeps all three `false`.
- **Before promoting to `release`.** Bench the Staging image:
  - a 3.2.1 → 3.2.2 OTA;
  - an onchfs work still displays;
  - both measured `web3://` works display (Digital Soul,
    `web3://0x4f32740cf412d647a622ba27c36fa4b76f71601f:1/artpiece`, and an
    Art Blocks `getTokenHtml` work), and play again with the WAN unplugged.
    For the Art Blocks read, check in the controld log which node answered
    and which confirmed it. A node that refuses the call for its gas cap
    fails the read with a disagreement only if it words the refusal as a
    revert; any other error just skips that node, so the work can play
    with no node having confirmed it.

## 3.2.1 — full-image Production release request

The Production run of the Staging build below, after `staging` is promoted to
`release` in both repositories (ffos-user #552, ffos #200). The release
operator dispatches `feral-file/ffos` workflow `build-image-to-cf.yml` on
`release`. No agent dispatches it.

| Input | Value |
| --- | --- |
| version | 3.2.1, or the version of the last benched Staging image if fixes required a rebuild |
| environment | Production |
| ffos_user_ref | the `release` SHA after promotion, recorded here once known (not the `develop` default) |
| pacman_snapshot | 2026/07/13 |
| dev_iso | false |
| update_min_version | false |
| update_required_version | false |
| update_recovery_version | false |

- **Why full-image.** The diff against `release` touches both rails:
  `components/**` (feral-controld, feral-display, feral-watchdog) and
  `users/feralfile/**` (factory burn-in page and server, `ff1-burnin.sh`,
  `unit-checks.sh`, `wifi-reading.sh`), paired with the ffos factory boot
  entry (`ff1-burnin.service`/`.target`, `ff1-boot-options.sh`).
- **Contents.** Everything merged since `release` `968471ba`
  (`git log 968471ba..` on `staging`): fast bounded casts, authenticated
  display cache clearing, player protocol version 2 with playlist references,
  status summary and `itemIdsDigest`, and the step 3 limits and socket
  receipts (#519–#525, #527); 3.1.0-player parity for the native display
  (#534–#537, #541–#545); phone-pointer input (#539, #540); playlists up to
  10,000 items and 16 MiB with readable version 1 status (#546, #547, #551);
  the OTA legacy-settings import fix (#528); and the factory test menu and
  radio checks (#549, #550).
- **First image with the idle default-playlist fix.** The 3.2.0 Production
  image was built from `331dcf92`. The #531 fix (`98094dc2`) reached
  `release` after that run, so 3.2.1 is the first image that carries it.
- **Update flags.** The Staging builds below ran with the form default
  `update_min_version: true`. Production keeps all three `false`, as 3.2.0
  did: raising `min_runtime_version` sends every unclaimed device below 3.2.1
  through the pre-claim OTA gate at once. Raise one only in a separate,
  deliberate run.
- **Before dispatch.** Bench the Staging image with a 3.2.0 → 3.2.1 OTA and a
  3.1.0 → 3.2.1 OTA, with a cast over 1 MiB saved. `feral-updater.sh` only
  OTAs to a different version, so a device already on a 3.2.1 Staging image
  needs a reflash or a new version.

## 3.2.1 — full-image Staging build

Dispatched by the release operator on `feral-file/ffos` `staging`
(`build-image-to-cf.yml`). The latest run is the candidate.

| Input | Value |
| --- | --- |
| version | 3.2.1 |
| environment | Staging |
| ffos_user_ref | staging (resolved `87a0b614c693a8529bebac24ff36fa3157648b76`) |
| pacman_snapshot | 2026/07/13 |
| dev_iso | false |
| update_min_version | true |
| update_required_version | false |
| update_recovery_version | false |

[Staging build, December 4](https://github.com/feral-file/ffos/actions/runs/47312416665).

## 3.2.0 — full-image Production release request

The Production run of the release above, after `staging` is promoted to
`release` in both repositories. The release operator dispatches
`feral-file/ffos` workflow `build-image-to-cf.yml` on `release`. No agent
dispatches it.

| Input | Value |
| --- | --- |
| version | 3.2.0, or the version of the last benched Staging image if fixes required a rebuild |
| environment | Production |
| ffos_user_ref | the `release` SHA after promotion, recorded here once known (not the `develop` default) |
| pacman_snapshot | 2026/07/13 |
| dev_iso | false |
| update_min_version | false |
| update_required_version | false |
| update_recovery_version | false |

- **Update flags.** `update_min_version` defaults to `true` in the form. Left
  at the default, it raises `min_runtime_version` to this release, and the
  pre-claim OTA gate then sends every unclaimed 3.0.x/3.1.x device through
  the native migration at once. Keep all three `false` so the existing
  thresholds stay. Raise one only in a separate, deliberate run.
- **Before dispatch.** Confirm the current Production `min_upgradeable_version`
  is at least 3.0.1. 3.0.1 is the oldest version qualified for the hop to the
  native player. Confirm the Production download host serves
  `release/native/os/x86_64/`, the package path the 3.2.0 image polls.
- **Bench a Staging image first.** Run the 3.1.0 → 3.2.0 OTA on an FF1 with
  each of the following saved:
  - a shuffled cast;
  - a cast whose works are all blocked by its content policy;
  - a playlist over 1 MiB;
  - a display-at-boot cast over 1 MiB;
  - a boot playlist whose works are all blocked by the content policy;
  - a downloaded website artwork.
  The device must upgrade every time. The cast, the boot playlist or an idle
  screen takes over, and the update never returns to the old root.
  `feral-updater.sh` only OTAs to a different version, so a Staging device
  that already runs a 3.2.0 image needs a reflash or a new version.

## 3.2.0 — full-image Staging build request

The `feral-display` package replaces the native development player in the full image. Its matching daemons and session scripts ship together.
After promoting both repositories from `develop` to `staging`, the release
operator dispatches `feral-file/ffos` workflow `build-image-to-cf.yml` on
`staging` with these inputs.

| Input | Value |
| --- | --- |
| version | 3.2.0 |
| environment | Staging |
| ffos_user_ref | staging |
| pacman_snapshot | 2026/07/13 |
| dev_iso | false |
| update_min_version | false |
| update_required_version | false |
| update_recovery_version | false |

The three update flags preserve the existing runtime, upgrade and recovery
thresholds when publishing this staging candidate.

## 3.1.4 — full-image Development rebuild after merging develop

The November 28 rebuild reuses the Development download URL from the
November 27 qualification below. Identify the two images by their build
runs and checksums. The earlier on-device OTA result applies to the
November 27 image.

| Development dispatch parameter | Value |
| --- | --- |
| Repository and workflow | feral-file/ffos, build-image-to-cf.yml |
| Branch | codex/native-player |
| ffos revision | 3e432cde645564412fc2a011cd94b5bb27a19219 |
| ffos_user_ref | 301232351b87a84714a2e957f404bbba70fff568 |
| version | 3.1.4 |
| environment | Development |
| pacman_snapshot | 2026/07/13 |
| dev_iso | true |
| update_min_version, update_required_version, update_recovery_version | false, false, false |

The downloaded ISO verified against the FF1 release public key. Its SHA-256 is
`dc579f68a0c2b4416e3f10b6d129947d6668b4236cc668366b80f309c07e17cf`.
[November 28 Development build](https://github.com/feral-file/ffos/actions/runs/46096555726).

## 3.1.4 — full-image Development OTA qualification (November 27)

On FF1-BJT8ZQP9, the production 3.0.1 updater installed the signed Development
image from the branch feed. A two-work playlist cast after the updater took
its snapshot survived the upgrade. The native player displayed the second
work on first boot and again after an ordinary reboot. The OTA health check
confirmed playback three times and rejected a different playlist receipt.

| Development dispatch parameter | Value |
| --- | --- |
| Repository and workflow | feral-file/ffos, build-image-to-cf.yml |
| Branch | codex/native-player |
| ffos revision | caaa9f0954b38c62de1fada3176335630b7eb79d |
| ffos_user_ref | b789339cfddfd85969fde8e7c38117717e70bcb5 |
| version | 3.1.4 |
| environment | Development |
| pacman_snapshot | 2026/07/13 |
| dev_iso | true |
| soak-test | false |
| update_min_version, update_required_version, update_recovery_version | false, false, false |

The downloaded ISO matched the published SHA-256
`8ca27187d3c1fb866b13dc758f8f1ec99f76be1268e12607640144baf465b6d0`
and verified against the FF1 release public key.
[Development build](https://github.com/feral-file/ffos/actions/runs/45978716773) ·
[Signed Development image](https://ffosdev.feralfile.com/archlinux/codex/native-player/FF1-dev-3.1.4.iso).

## 3.1.0.native.20261121.11 — full-image Development trial

This image pairs the native kiosk session with its socket-only daemons. Native
images poll the branch's `native/os/$arch` package index. Existing legacy
images stay on their original index until a full-image update installs the new
session and pacman configuration.

| Development dispatch parameter | Value |
| --- | --- |
| Repository and workflow | feral-file/ffos, build-image-to-cf.yml |
| Branch | codex/native-player |
| ffos revision | 30ff01607b3abf692955c26927ad55528695f8e0 |
| ffos_user_ref | a10199351137c576efe341df14ba8cb3196d818e |
| version | 3.1.0.native.20261121.11 |
| environment | Development |
| pacman_snapshot | 2026/07/13 |
| dev_iso | true |
| soak-test | false |
| update_min_version, update_required_version, update_recovery_version | false, false, false |

The workflow extracted the finished ISO and checked its installed packages,
kiosk startup and package index. SHA-256 is `05333758ac1caff2aeec1c1c8b108cf7bdcbbfb22ba65d2cb26904f27209cd39`.
[Development build](https://github.com/feral-file/ffos/actions/runs/44883887023) ·
[Signed Development image](https://ffosdev.feralfile.com/archlinux/codex/native-player/FF1-dev-3.1.0.native.20261121.11.iso).

Homelab retained its existing OS. Its in-place trial used the signed player,
controld and watchdog packages from the same workflow. The isolated pacman
upgrade replaced `feral-player` with `ff-player-native`.

## 3.1.0.native.20261121.3 — full-image Development trial

The kiosk session, native player package, controld and watchdog change together.
The player hosts codec-enabled CEF 156 and libmpv under Cage. The image builds
the runtime from the selected ffos-user revision or consumes its tested artifact.
The image verification step checks the selected native package in the ISO filesystem.

| Development dispatch parameter | Value |
| --- | --- |
| Repository and workflow | feral-file/ffos, build-image-to-cf.yml |
| Branch | codex/native-player |
| ffos revision | b95fc0ab44d6472682ebfa240a2bc9dc35aec9c2 |
| ffos_user_ref | 8fe7305b28c8e58da7ce3ae695cf148b9410c0d7 |
| version | 3.1.0.native.20261121.3 |
| environment | Development |
| pacman_snapshot | 2026/07/13 |
| dev_iso | true |
| soak-test | false |
| update_min_version, update_required_version, update_recovery_version | false, false, false |

The homelab trial stages files directly and has a separate rollback backup.
[Development workflow run](https://github.com/feral-file/ffos/actions/runs/44879156913).

## 3.1.0 — full-image (cross-rail; paired with the ffos release)

Everything on `develop` since `v3.0.1`: what #496 promoted (develop
`1c635ae0`), then #495, #498 and the pointer cap (#499), promoted by a second
`develop -> staging` PR together with this entry; ffos `staging` `e615792`
(develop `22d41de`, ffos#188). The ffos-user diff touches both `components/**` and `users/**`,
so `check-release-rail.sh` requires this entry; the release is also the
rollout lever for off-LAN first-owner setup (`min_runtime_version`, below),
and ff-player#347 must ride in the same image as #493.

ffos-user, package rail (`components/**`):

- **Off-LAN first owner (#493, feral-file#3649).** A two-slot first-owner
  invitation with a 120 s life, rotated with 60 s left and voided on use or
  takedown, admitted on every route (LAN and both relay v2 channels); the
  claim QR carries the invitation expiry, the device keys and, on a private
  or link-local IPv4, the LAN host. One plaintext "show your code" request
  is admitted on relay v2 for a claimed, ownerless (`legacy`) device, at
  most 3 gate runs per controld process, the QR down after 10 minutes. The
  device dials a keyed relay channel next to the device-ID channel, which it
  keeps dialing in every state (old ff-app, ff-cli and Play keep working).
  No `.state/control` format change. Spec §13 (`docs/ff1-control-v1.md`)
  holds the accepted residuals.
- **Pairing.** Scanning the code on screen is the only path to a first
  owner (#473); mint pairing follows the broker's expiry (#470) and asks the
  owner from the site's announced request (#375).
- **DP-1.** dp1-go v0.9.0 (#488, #494); the conformance work that stops
  dropping or inventing document members (#490), then a refusal (#495):
  `dp1.CheckPlayable` refuses, as `playlistInvalid` with JSON pointers only,
  a document that fails the DP-1 schema on every path that plays one
  (inline `dp1_call`, fetched `playlistUrl`, replay, offline cached copy,
  persisted inline `displayAt` source); a repeated member name in any object
  is refused; empty `items` only beside `dynamicQuery` (#498); inline
  documents keep a temporary ff-app allowance (a non-UUID `id`, a `created`
  with no offset, a title over 200 characters, empty `items` beside the
  legacy `dynamicQueries`);
  series editions and indexer items that fail are dropped one by one;
  `signatureStatus` is `valid` only with a feed or curator signature; each
  refusal pointer is cut to 256 bytes and at most 10 are named (#499); the signature role
  held to the §7.1 enum, report-only (#489); a display request carries the
  whole resolved dynamic list (#491), paging bounded by discarded items.
  The device-side Raster wallet walk is removed (#479): a
  `raster/tokensOwned` dynamicQuery now answers unsupported (it already
  failed since #457 removed the key).
- **Offline cache.** The replay scope is restored at boot with no internet
  and dropped when it returns (#469); keep what is displayed,
  `downloadPlaylistItem {displayed}` (#483, feral-file#3633); a bare-CID
  work requested slashed replays offline (#485); an onchfs `startItem`
  opens on its work (#482).
- **Other.** Setup narration carries the installed version (#471, #472,
  one `ff1config` reader shared with the OTA gate); relay v2 requests
  dropped before dispatch are logged, rate-limited (#480); portal pages
  embed their styles (#377); "cast" wording swept to "display" (#442: log
  and error text only, no wire, config, metric or state key renamed).

ffos-user, image rail (`users/**`), live ISO only (nothing runs on an
installed FF1; the files arrive with the rsync and stay inert):

- Factory check (#476): DDC/CI brightness, a tone on each speaker,
  Bluetooth discovery (`unit-checks.sh`), lines in English and Simplified
  Chinese under kmscon; `.file_permissions.sh` marks the new scripts.
- Display check (#492): `display-check.sh` and `display-check/`, from the
  factory ISO's entries; and one bounded, fail-open pass after each Factory
  check reading (#497, ffos#189).

`ffos`, image rail only:

- `build-image-to-cf.yml` input `factory_check` (ffos#184, #186), refused on
  every device channel by `factory-branch-guard`; this release sets it
  `false`. The normal ISO's Factory check entry is retitled; the Display
  check entries live on the factory ISO only.
- `resolve-container.yaml` pins `2026/07/13` to
  `archlinux:base-20260712.0.555161` (ffos#187). 3.0.1 was built on
  `archlinux:latest`, which no longer builds this snapshot (OpenSSL 4). The
  ISO's packages and build tools still come from the snapshot.
- `python` listed directly, `reflector` dropped (nothing calls it); the Arch
  package Actions cache (Development builds only) and the three-attempt
  build-dependency install retry (every build) (ffos#184); Tailscale key-expiry copy (ffos#176).

Player: ff-player `main` `150071e7` (since 3.0.1's `73a1fe9b`): the claim
panel without the same-Wi-Fi line (#347, required with #493), the pairing
panel's scan-the-code copy (#342, the player half of #473), text artworks
no longer blank and IPFS artwork seeds kept (#333), the setup
version label (#340), repeat kept across displays (#339), the saved work
shown with no network and the join code cleared after a minute (#338), DP-1
conformance (#345, #348, and the signed playlist kept unchanged while
shuffled, `2a62676d`), title cards (#343), the HEAD-and-GET source check
(#337, already in 3.0.1).

### Before dispatch

- **Recorded after the first promotion.** #496 merged into `staging` with
  "Full-image rail evidence" failing (no entry yet), and S1 (run
  45861014876, 2026-11-26) was built from it, without #495. The owner then
  added #495 to 3.1.0. This entry, #495, #498 and #499 reach `staging` by
  the ordinary `develop -> staging` PR, opened only after #499 and this
  entry are merged into `develop`, and right after: anything else that
  lands on `develop` first is added to this entry before the promotion. S2
  rebuilds 3.1.0 from it.
- **S2 is a rebuild of the same version.** `feral-updater.sh` only OTAs to
  a different version, so a Staging device that already took S1 never
  receives S2. Before S2: confirm which Staging devices run S1, and reflash
  every bench device from the S2 ISO (or move it with a manual update);
  bench only on S2. Dispatch S2 outside the nightly update window (03:00
  updater, 05:30 recovery): it overwrites the ISO, its signature, every
  component package at the same pkgver and the staging repo db.
- **Player.** S1 used `ff_player_ref=main`, which resolved to
  `150071e7cc1d191240b657b2ccece889e1f70e67`. S2 and Production pin that
  SHA, not `main`. (3.0.1's runs used `main` too, resolved to `73a1fe9b`,
  not the `978266e` that entry pinned.)
- **Client order (plan §5).** No client release precedes this image: the
  released ff-app (1.9.35), ff-cli (4.3.0) and `@feralfile/display` (0.6.2)
  keep working against it over the LAN and the device-ID channel; their
  cost is the 120 s code (§13). The client releases follow it (After the
  Production run).
- **Bench a Staging image on an FF1**, with a release-mode app:
  - 3.0.1 → 3.1.0 OTA of an `enrolled` device: the owner is kept, the
    journal shows `v2_channel=keyed` and `v2_channel=device`,
    `relay_v2_connected=1`, `getMediaHealth` answers, the setup screen shows
    `3.1.0`.
  - First owner with the phone on mobile data (an ff-app build with #1371):
    enroll over the keyed channel, the QR comes down; a second phone with
    the same code is refused; a code older than 120 s is refused; a code
    scanned just before a repaint still enrolls.
  - Released ff-app 1.9.35: first owner on the LAN, then control off it.
  - Claimed, ownerless device off the LAN: "show your code" paints the QR;
    a repeat while it shows answers `{"ok":true}`; the QR comes down after
    10 minutes; the 4th gate run answers `rate_limited`; an `enrolled`
    device answers `envelope_required`.
  - Scan distance of the denser claim QR on a real panel; no "same Wi-Fi"
    line.
  - A kept work on screen: reboot with the WAN unplugged, the kept copy
    plays; bring the WAN back, it keeps playing. A bare-CID IPFS work too.
  - A large series document by URL (8.9 MiB) plays; a dynamicQuery
    playlist over 50 items arrives whole; a signed playlist reports
    `signatureStatus: valid`; an onchfs `startItem` deep in a wallet list
    opens on it.
  - Captive portal styled on iOS and Android.
  - A text artwork renders (not blank); an IPFS work that takes a seed
    keeps it (ff-player#333).
  - #495 with the released ff-app 1.9.35: display an address playlist,
    Favorites, a user playlist with a title over 200 characters, a single
    work from search and a series from its page; the journal shows no
    `refusing it`. ff-cli `play` of an agent-signed playlist is accepted
    with `signatureStatus` `invalid` (`no feed or curator signature`).
  - #495 cost on the FF1: display the largest Feral File series by URL
    (about 9 MB) and time it against S1; send a 4 MiB non-conforming inline
    document over the hub and a 16 MiB `playlistUrl` while art plays:
    controld RSS, playback, `/api/status` and SoftAP stay responsive; a
    legitimate display sent while 3-4 of those are in flight lands within a
    few seconds; a refusal's reply and journal line stay short.
  - A 3.0.1 device with offline-downloaded URL playlists and History
    records: OTA, go offline, the cached playlist plays by URL and History
    items replay; reboot with a persisted inline dynamic `displayAt`
    schedule, it restores and boot time is unchanged.
  - Normal ISO: Auto Install onto a test unit boots to the kiosk with no
    tty1 autologin; its Factory check entry runs English-only, writes
    nothing to the NVMe, and its readings go on after each Display check
    pass.
- **Factory ISO** (not part of this release's dispatches): built with
  `factory_check=true` on a branch no device follows, `ffos_user_ref` at or
  after this release. Its own bench: brightness returns to the original
  level, L/R tones on the right sides, Bluetooth, the Display check
  entries, and the pass after each reading returns to the kmscon reading
  screen within about 130 s. Pull power only after the Brightness line shows (a panel keeps
  a test level in its NVRAM).

| Input | S1 Staging (dispatched, superseded) | S2 Staging (rebuild) | Production |
|---|---|---|---|
| `version` | `3.1.0` | `3.1.0` | `3.1.0` |
| `soak-test` | `false` | `false` | `false` |
| `factory_check` | `false` | `false` | `false` |
| `environment` | `Staging` | `Staging` | `Production` |
| `pacman_snapshot` | `2026/07/13` | `2026/07/13` | `2026/07/13` |
| `ffos_user_ref` | `staging` (`4445b424`) | `staging` (with #495) | `release` |
| `ff_player_ref` | `main` (resolved `150071e7cc1d191240b657b2ccece889e1f70e67`) | `150071e7cc1d191240b657b2ccece889e1f70e67` | same |
| `dev_iso` | `false` | `false` | `false` |
| `update_min_version` | `true` | `true` | `true` (plan §5: raises `min_runtime_version` to 3.1.0) |
| `update_required_version` | `false` | `false` | `false` |
| `update_recovery_version` | `false` | `false` | `false` |

- `update_min_version` on Production moves `min_runtime_version` to
  3.1.0, so every claimed device takes 3.1.0 at boot or overnight; that is
  the gate for the ff-app and ff-cli releases below. Uncheck it only if the
  operator wants a watch period first; raising it later then takes a
  rebuild dispatch.
- `recovery_version` stays 3.0.0 (Production, G3). A factory-reset device
  boots 3.0.0 and its pre-claim gate updates it to 3.1.0 before any claim
  QR paints. Moving it to 3.1.0 is a separate decision that needs the S2
  reset bench (3.0.0 entry).
- S1 was the first normal ISO built on the pinned container; its log
  shows `archlinux:base-20260712.0.555161`. S2 and the Production run must
  show the same.

Agents never dispatch a Production run, and dispatch a Staging one only
after explicit in-session confirmation (`scripts/agent-iso-build-guard.sh`).
After the Production run, tag `v3.1.0` on the ffos-user
`staging -> release` merge commit.

### After the Production run (human, in this order)

1. Watch the fleet version panel until devices below 3.1.0 are at or near
   zero.
2. ff-app force-updated release with #1371 (off-LAN setup starts working
   here) and #1342; raise `app_update.ios.required_version` and
   `app_update.android.required_version` to it; set
   `features.offline_cache.displayed_min_ffos_version` = `"3.1.0"`.
3. ff-cli release with #173 and remote config `cli_update.required_version`.
4. `@feralfile/display` release with ff-send#42 (keyed channel first; gates
   nothing).
5. Close feral-file#3649 and #3633.

### Known risks (accepted)

- Sight of the screen is the whole first-owner credential: a photo of the
  code works from anywhere for up to 120 s (spec §13).
- Anyone with a device ID can make a claimed, ownerless device show its
  code (3 runs × 10 minutes per controld process); whoever sees the screen
  then takes owner tier. A stranger can spend the budget, blocking off-LAN
  Secure until controld restarts (spec §13).
- A device on the released app's 120 s code ends up claimed without an
  owner more often until the ff-app release.
- `relay_v2_connected` (gauge and LAN status) now means either channel is
  up.
- #495 runs the DP-1 schema synchronously on the display path inside
  dp1-go's process-wide validation lock: about 3x the CPU per hostile
  document of S1 (M3: 1.3 s for 4 MiB inline, 4.7 s for a 16 MiB
  `playlistUrl`; FF1 2-3x slower), peak memory per document unchanged, and a
  display may wait behind up to about four such passes. Bounded by the
  command gate (1/s, burst 3 per command type, 4 heavy at once); hub and
  SoftAP do not take the lock.
- `playlistInvalid` is not mapped to a message in ff-app 1.9.35: a refused
  display shows the generic failure; a schema-refused inline download
  answers `resolve_failed`, `retryable:true`.
- A History record written by 3.0.1 for a non-conforming item no longer
  replays (`playlistInvalid`); every feed document sampled conforms.
- An inline download with a forged `id` of `noid-<sha256>` can overwrite
  an id-less `playlistUrl`'s offline record, breaking its offline fallback
  (no content injection: the strict check refuses the forged record).
- An agent-only signature (ff-cli's default role) reports `invalid`;
  nothing acts on it today, a future badge would mislabel ff-cli displays.
- `provenance.contract.seriesId` at most 2^53-1 is re-emitted as a JSON
  number (ff-player and ff-app accept both).
- A dynamicQuery resolver that ignores `{{offset}}` and keeps returning
  valid pages is walked without bound on the refresher path (as in 3.0.1).
- Up to one refresher pass (5 minutes) with no replay after internet
  returns on an offline boot that ran no sync.
- A device-created mint pairing has no absolute lifetime while a joined
  browser keeps the broker channel busy.

### Release notes (must say)

- Set up an Art Computer from the code on its screen, on or off its Wi-Fi
  (with the next Feral File app).
- Keep the work on screen for offline play, even when another phone sent
  it; a kept work plays after a reboot with no internet.

## 3.0.1 — full-image (paired with the ffos release)

Everything on `develop` since `v3.0.0`. The ffos-user diff touches only
`components/**`, so `check-release-rail.sh` would pass a package-only
release; it is cut on the full-image rail anyway, because its ffos half has
no package path: the generated `controld.json` pins the media-health
switches and gateway lists and drops the `raster` block (ffos#178, #181),
and the OTA carry of `.state/media-health` is an image-rail script
(ffos#178). A package-only release would run media health on code defaults
(L1 and the wall frame off) and lose the store on every OTA.

ffos-user, package rail (`components/**`):

- **Media health (#392).** L0 source probes at display and ahead of play
  (#438), the nightly L1 render (#443), the wall's own frame and a render
  negative as play evidence (#450, `renderConclusive` off), `lastObservedAt`
  (#451), the probe sends the kiosk's User-Agent (#456), onchfs sources never
  feed play outcomes (#464). A per-device bbolt store at
  `/home/feralfile/.state/media-health/store.db`.
- **onchfs works on the device (#427).** The chain reader (#428) and the
  on-device materializer and replay (#461); `onchfs://` is no longer
  rewritten to the dead fxhash gateway.
- **Playlists.** Series playback on every live-display path (#446, #447,
  #454), series-group identity through the offline cache (#459), a
  `displayPlaylist` `startItem` passed to the player (#462).
- **Control.** Display grants may read the screen orientation (#449); a
  read-only mint pairing session probe, owner tier (#463).
- The device Raster API key is gone (#457).
- **Pre-staging review fixes** (this entry's PR):
  - A damaged media-health store is replaced by a fresh one instead of crash-looping or
    hanging controld before SoftAP and the hub start; at most one restart
    (`mediahealth/store_open.go`).
  - A render-only verdict no longer refuses a display request of that work with
    `sourceUnreachable`.
  - A display request waits for onchfs only when the work it opens on is onchfs.
  - A malformed `mediaHealth` block keeps an explicit `disabled:true`.
  - A series whose catalog editions are onchfs works keeps their
    device-local sources on the 5-minute refresh; the refresher's re-narrow
    (#459) sent the raw `onchfs://` URI to the player.

`ffos`, image rail only: the controld.json media-health pins (L0 on, L1 and
the wall frame on, `renderConclusive:false`, `arweave.net` alone as the
Arweave fallback) and the `raster` block dropped (ffos#178, #181); the
best-effort OTA carry of `.state/media-health` (ffos#178). The carry first
runs on the update AFTER this one: a 3.0.0 device updates to 3.0.1 with
3.0.0's scripts, so its store starts empty on 3.0.1, which costs one
re-probe cycle.

Player: ff-player `main` `978266e` (#323-#336): the default-playlist host,
image rendering, autoplay and video rendering, the progress-aware load
watchdog, a declared load failure for a silent content-type check, the
media-health contract (hints, skips, the outcome ring), refreshed-playlist
moves, `startItem`.

### Before dispatch

- **Merge order.** This entry merges into `develop` before the
  `develop -> staging` promotion PR, in both repos.
- **Player.** `ff_player_ref` pinned to
  `978266e9b62109ae3ae52b4221df67e71c84bc39` in every run of this release.
- **Recovery (3.0.0 P2).** If 3.0.0's P2 has not run, this release is the
  preferred carrier: its Staging run sets `update_recovery_version=true` and
  repeats the 3.0.0 S2 bench (reset onto it, first-owner claim, relay v2 off
  the LAN) before its Production run. The release operator decides.
- **Bench a Staging image on an FF1** before the Production run:
  - 3.0.0 → 3.0.1 OTA; controld up, `getMediaHealth` answers.
  - Media health on a real wall: an IPFS work with many subresources and an
    Arweave video (the UA interceptor now pauses every `/ipfs/` and
    `arweave.net` request); a heavy 4K WebGL work while the wall frame is
    captured; a cold IPFS CID (its HEAD may outlive the player's 10 s, see
    Known risks).
  - The `docs/onchfs.md` verification bench (an Ethereum and a Tezos work,
    the second play with the WAN unplugged), plus a mixed IPFS + onchfs
    playlist that opens on the IPFS work: the display request does not wait.
  - Series playback: display a `seriesRegistry` playlist and change the mode.
  - A damaged store: stop controld, write garbage over `store.db`, start
    it; the hub answers, the journal logs "damaged store deleted" and
    `getMediaHealth` answers from an empty store.

| Input | Staging | Production |
|---|---|---|
| `version` | `3.0.1` | `3.0.1` |
| `soak-test` | `false` | `false` |
| `environment` | `Staging` | `Production` |
| `pacman_snapshot` | `2026/07/13` | `2026/07/13` |
| `ffos_user_ref` | `staging` | `release` |
| `ff_player_ref` | `978266e9b62109ae3ae52b4221df67e71c84bc39` | same |
| `dev_iso` | `false` | `false` |
| `update_min_version` | `true` | `true` |
| `update_required_version` | `false` | `false` |
| `update_recovery_version` | see "Recovery" above | see "Recovery" above |

Agents never dispatch a Production run, and dispatch a Staging one only
after explicit in-session confirmation (`scripts/agent-iso-build-guard.sh`).
After the Production run, tag `v3.0.1` on the ffos-user
`staging -> release` merge commit.

### Known risks (accepted)

- A content-type HEAD that outlives the player's 10 s budget
  (`detect/unreachable`) counts as a failed play by design (ff-player#329).
  Two such plays conclude the work broken and the wall skips it for 24 h;
  a cold IPFS CID or a saturated link can do this to a healthy work. A display request
  of that work alone still plays it (the render-verdict fix above).
- A series mode set on a `playlistUrl` display reverts to `full` at the next
  periodic refresh (#453, #455).
- Every `/ipfs/` and `arweave.net` request in the kiosk makes a CDP round
  trip through controld while the UA rewrite is on (bench item above).
- A wrongly blank wall frame can turn one later transient failure into a
  24 h skip while `renderConclusive` is off.
- onchfs: no negative cache (an unreachable work is re-read on every
  refresher pass and display); an RPC answer may be up to ~129 MiB before the
  tree budget is charged.
- All display grants share one `getDeviceStatus` rate budget.
- A develop build before this release could write an offline-cache
  series-segments sidecar with raw `onchfs://` editions; offline, the
  refresher's cached fallback replays it until the next display request rewrites it.
  Bench and dev devices only (3.0.0 writes no sidecar).

### Release notes (must say)

- The Art Computer now notices artworks that no longer load and steps past
  them, and plays fxhash works stored on chain (onchfs) directly from the
  chain.

## 3.0.0 — full-image (cross-rail; paired with the ffos release)

The first control-enabled production release (feral-file#3551: controller
authorization, relay v2, and G3 "keeps working when the legacy relayer is
gone"). Everything on `develop` since `v2.0.11` ships. The ffos-user diff
touches both `components/**` and `users/**`, so `check-release-rail.sh`
requires this entry, and the ffos half (OTA control-state carry, the
relayV2 build check) has no package path either.

The version is 3.0.0 rather than 2.0.12: 2.0.12 and 2.0.13 were used by
Development builds (see 2.0.11 "Version numbers"), and once a device runs
this release it refuses to OTA to an image without the control marker
(spec §8.1), so it cannot be downgraded except by a factory reset.

ffos-user, package rail (`components/**`):

- **Controller authorization (feral-file#3551).**
  - LAN containment and the control protocol: owners and controllers hold
    grants, commands are sealed, the LAN hub refuses plaintext from a
    phone once the device is `enrolled` (#412; it reopens #410, which was merged into `develop` by mistake
    and removed by a hand reset of `develop`).
  - The generic v2 carrier wired to the control authority (#408).
  - Display grants for Play sites over relay v2 (#414).
  - `releaseOwnership` for the app's Forget I exist (#417).
  - G3: the device keeps working when the legacy relayer is gone; a
    permanent legacy error latches it retired while v2 and the LAN hub keep
    running (#420). #415 was reverted by #416; neither ships.
  - LAN-open (#444): on the
    device's own network anyone may run the controller tier (what the next
    command can undo), in `legacy` and, while the owner's switch is open
    (`setLanControl`, `.state/control/lan.json`, default open), in
    `enrolled`; owner-tier plaintext is refused on the LAN in every state.
    `shutdown` moved to the owner tier, `uploadLogs` to the controller
    tier. The hub serves local sources only (`403 lan_only`). The phase-0
    topic gate (`X-FF1-Topic`) and the `enforced` state with its boot purge
    are deleted. Spec §7.2, §8, §9, §11, §13, §15.4.
- **Hub and player.**
  - Browser-originated requests refused on every hub route (#376).
  - Relayer connectivity in the LAN status (#397).
  - A controller's display request wakes a sleeping player (#409).
  - Device-local origins for on-chain data (#418, cross-rail: controld
    plus `serve-feral-player.sh`, below); the player contract fixture
    resynced (#419).
- **Playlists.**
  - The Raster wallet walk ff-app sends is resolved on the device (#413).
  - A `seriesRegistry` item expands into the series' editions (#421), and
    the series playback mode is resolved in controld, not the player
    (#426, merged 2026-11-02, after the G3 bench rounds).
  - Automatic playback captures stay out of cache reports (#424).

ffos-user, image rail (`users/**`):

- Wi-Fi reading and factory check scripts (#406): `factory-check.sh`,
  `wifi-reading.sh`, `.file_permissions.sh`.
- `serve-feral-player.sh` serves the device-local works origin (#418, with
  ff-player#313).

`ffos`, image rail only:

- OTA carry of the control state (`ota-control-state.sh`) and the controld
  capability marker (ffos#174; it reopens ffos#172, merged by mistake and
  removed by a hand reset of `develop`).
- The image build refuses a ref with the v2 relay client and no
  `relayV2.endpoint`; the reset target version is recorded; the OTA online
  check is TCP 443 with a mainland fallback (ffos#175).
- Factory check boot entry (ffos#171).

### Before dispatch

- **The LAN-open steps below come first**; where they name a later app,
  ff-cli or Play release than the bullets here, theirs wins.
- **App first** (spec §15.1). Publish the G3 app (ff-app 1.8.44 or later:
  #1166, #1193, #1194) to App Store and Google Play production and finish
  the rollout before S1: it lists display rows (since ff-app #1151, 1.8.34),
  and §15.1 puts the app, like ff-cli below, ahead of any FF OS with §5.7,
  Staging included. Then, before P1, raise remote config
  `app_update.ios.required_version` and `app_update.android.required_version`
  to it: a released app older than G3 cannot send commands on the LAN to an
  `enrolled` device.
- **ff-cli first, too** (spec §15.1: the app and ff-cli that list display
  rows ship before any FF OS with §5.7, which #414 brings). The latest
  ff-cli release, 3.0.0 (2026-10-23), predates ff1-cli#140 (display
  grants) and #146 (G3); it predates the control protocol client (#135)
  too, so it cannot control an `enrolled` device at all. Publish ff-cli
  4.0.0 from `main` before S1: Staging is a floor-gated customer channel,
  and S1 is the first FF OS with §5.7 there. #146 also counts toward
  Gate A later.
- **Remote config `features.secure_control.min_ffos_version` = `"3.0.0"`.**
  It is fail-closed and applies on `release`, `staging` and `demo`: without
  it a release-mode app never offers Secure or enrolls a first owner, and
  3.0.0 devices stay legacy-claimed. Set it before the Staging bench. Debug
  app builds bypass it (`kDebugMode`), so the bench uses a release-mode app
  (TestFlight / Play internal).
  `features.browser_pairing.display_grants_min_ffos_version` gates both the
  display rows on Paired sites and the approval copy that promises a site
  direct access (ff-app `ff1_paired_sites_provider`,
  `mint_pairing_approval_dialog`). Decided with the LAN-open steps: set it
  to `"3.0.0"` (remote-config#22) once Play 0.6.0 is published.
- **Image secrets** (`FERAL_CONTROLD_CONFIG_JSON`, Development, Staging and
  Production), confirmed by the release operator: `relayV2.endpoint` =
  `wss://relayer.feralfile.io`; `control.enabled` = JSON `true`; **no
  `relayer` block** (LAN-open step 5 below; until that step the block was
  kept for pre-G3 controld).
- **Build log of each run:** "keeping .control as configured", no
  "forcing del(.control)", and no "`.relayV2.endpoint` is empty" error
  (the check prints nothing when it passes; it fails the build otherwise).
- **Player.** `ff_player_ref` pinned to `da3662b4` (ff-player `main` on
  2026-11-02, ff-player#319) in S1, S2 and P1, so all three build the same
  player; P2 follows its own release.
- **Bench a Staging image on an FF1** before the Production run, with a
  release-mode app:
  - 2.0.11 → 3.0.0 on a legacy-claimed device: `control.state` `legacy`,
    the Secure banner, Secure on the same Wi-Fi, then control over relay v2
    off the LAN.
  - A fresh first-owner claim, and a second FF1 in the same app.
  - An OTA of an `enrolled` device keeps its grants: passed on a develop
    image (2026-11-02); not repeatable on Staging, since `feral-updater.sh`
    only OTAs to a different version. 3.0.1 repeats it as 3.0.0 → 3.0.1.
  - Factory reset onto the Staging recovery (2.0.0), then the boot gate
    update to 3.0.0 (the 2.0.11 round could not join the 2.0.0 portal from
    a phone); afterwards `reset_target_version_info` reads `2.0.0` (the
    3.0.0 recovery updater writes it; `unknown` before that).
  - Series playback (#426, merged after the G3 bench rounds): display a
    `seriesRegistry` playlist, then change the series playback mode
    (`setSeriesPlayback` / `getSeriesPlayback`).
  - iOS (not covered by the develop bench rounds).
- **Order of the version-API flags (decided).** Each `update_*` flag sets
  its server value to that dispatch's own `version`; an unchecked flag keeps
  the existing value. `recovery_version` is what a factory reset boots
  (`feral-recovery-update.sh` installs it daily as `@recovery_candidate`);
  Production's is 2.0.1, pre-protocol. Moving it ties the last way out of
  a broken install to that image, so it moves only after 3.0.0 has been
  seen to be stable, and is tested on Staging first. `min_runtime_version`
  moves with it. `update_required_version` stays `false` throughout (it
  moves `min_upgradeable_version`; below it a device needs a USB reflash).
- **Merge order.** This entry merges into `develop` before the
  `develop -> staging` promotion PR, or `check-release-rail.sh` fails on
  that PR.

### LAN-open steps (human, in this order)

The LAN-open change (above) ships in this same full-image release. S1 (a
rebuild, if 3.0.0 was already built on Staging) runs only after steps 1-5
(spec §7.2, §15.4).

1. The ffos-user LAN-open PR (#444) is merged into `develop`.
2. Play `@feralfile/display` 0.6.0 is published (it pairs both firmware
   generations: a display grant from 3.0.0, a relayer session from 2.0.x),
   and ff3 is deployed on 0.6.0. Both precede the Staging image; they
   change nothing for 2.0.x devices.
3. The ff-app LAN-open release is published, the force-update floor
   (`app_update.ios.required_version`, `app_update.android.required_version`)
   is raised to it, and remote config
   `features.browser_pairing.display_grants_min_ffos_version` = `"3.0.0"`.
4. The ff1-cli LAN-open release is published.
5. The release operator deletes the `relayer` block from
   `FERAL_CONTROLD_CONFIG_JSON` in Development, Staging and Production
   (Development too, so `develop` benches match the release), keeping
   `control.enabled=true` and `relayV2.endpoint`. 3.0.0 controld reads a
   missing block as "no legacy relayer"; a topic a device holds is inert
   after its OTA. **Rule from this step on: never build an image from an
   ffos-user ref older than the LAN-open merge.** A pre-3.0 controld
   dereferences the missing block and crash-loops.
6. The Staging rebuild of 3.0.0 (S1, inputs below) and its bench, the
   Staging bench above plus:
   - from a laptop on the same Wi-Fi, without credentials, against an
     owned device: plaintext `displayPlaylist` plays and `getDeviceStatus`
     answers; `/api/status` has no `topic_id`; `sshAccess`, `factoryReset`,
     `startWifiSetup` and `shutdown` are refused;
   - after `setLanControl {open:false}`: `displayPlaylist` refused, status
     `control.lan:"closed"`; that survives a reboot and an OTA and is gone
     after a factory reset;
   - from a non-local source (a VPS through a port forward, or an injected
     source): every hub route refused `lan_only`;
   - a phone without a grant joins on the LAN, displays and gets LAN status
     pushes; off the LAN it sees the controller prompt; after show-code it
     works off the LAN;
   - a `legacy` device after the OTA from 2.0.11: plaintext playback on the
     LAN, owner rows hidden, Secure works, a topic-holding phone has no
     remote route;
   - the ff3 button against a 2.0.11 FF1 (session) and a 3.0.0 FF1 (grant)
     from one browser; after the 2.0.11 FF1 OTAs, its stored session gives
     "Pair again?" and re-pairing yields a grant;
   - an unclaimed 2.0.x with the legacy host blocked (nft): the app's update
     action starts an OTA.
7. Then S2, P1 and P2 as below, unchanged: `recovery_version` and
   `min_runtime_version` move in P2, after the fleet watch. A factory reset
   onto 2.0.1 meanwhile is fine while the legacy worker exists: that image
   keeps its own `relayer` block, gets a topic, and its pre-claim gate
   updates it to 3.0.0. P2 lands before Gate B and the worker deletion
   (spec §15.4). Shelf stock is reflashed as below. The legacy worker
   deletion stays on the spec §15.4 gates; before the Cloudflare account is
   deleted, confirm the version API (`ffos.feralfile.io`) is not in it.

### Release action (human)

Four dispatches of `build-image-to-cf.yml` in `ffos`, in this order. S1
and S2 run on `ffos` `staging` after both repos have promoted
`develop -> staging`; P1 and P2 run on `ffos` `release` after both Staging
benches (S1's and S2's) pass and both repos have promoted
`staging -> release`.

| Input | S1 Staging | S2 Staging (recovery) | P1 Production | P2 Production (later) |
|---|---|---|---|---|
| `version` | `3.0.0` | `3.0.0` | `3.0.0` | the release it rides on (see below) |
| `soak-test` | `false` | `false` | `false` | `false` |
| `environment` | `Staging` | `Staging` | `Production` | `Production` |
| `pacman_snapshot` | `2026/07/13` | `2026/07/13` | `2026/07/13` | as that release |
| `ffos_user_ref` | `staging` | `staging` | `release` | `release` |
| `ff_player_ref` | `da3662b4a006927a8726842f3ac51382991613cb` | same | same | as that release |
| `dev_iso` | `false` | `false` | `false` | `false` |
| `update_min_version` | `true` | `true` | **`false`** (uncheck: the form defaults to `true`) | `true` |
| `update_required_version` | `false` | `false` | `false` | `false` |
| `update_recovery_version` | `false` | **`true`** | `false` | **`true`** |

- **S1, then the Staging bench above.**
- **S2** rebuilds 3.0.0 with only the recovery flag added. Preconditions,
  as for a P2 rebuild below: the `staging` heads of ffos and ffos-user and
  the player pin are unchanged since S1 (if a head moved, rerun the S1
  bench items, or bump the version), and the dispatch is outside the
  nightly update window. Bench: after the
  next `feral-recovery-update` run, `reset_target_version_info` reads
  `3.0.0`; a factory reset boots a fresh 3.0.0; a release-mode app claims
  it as first owner and controls it over relay v2 off the LAN. This path
  (reset onto G3, then a first-owner claim) has not been run before, and it
  is the one every reset and new device takes once the legacy relayer is
  gone. Rebuilding a version is a new build published in place: it
  overwrites the ISO and its signature, re-uploads every component package
  at the same pkgver to `{branch}/os/x86_64/`, and regenerates that
  branch's pacman repo db. A device downloading at that moment fails
  verification and retries the next night.
- **P1**, then watch the fleet for about a week: OTA success, controld
  restarts, `control_state`, Secure completions.
- **P2** moves `min_runtime_version` and `recovery_version` to G3, before
  Gate B is evaluated (§15.4: running and reset-target versions at G3 or
  later). Two ways:
  - **Preferred: ride on 3.0.1.** Its own version becomes both values, so
    3.0.1 becomes the recovery image: its Staging run carries
    `update_recovery_version=true` too, and repeats the S2 bench (reset
    onto it, first-owner claim, relay v2 off the LAN) before its Production
    run.
  - **Otherwise rebuild 3.0.0** on `release` with P1's inputs and these two
    flags. That replaces the fleet's ISO, packages and repo db with a fresh
    build, not the image watched for a week: first confirm the ffos
    `release` head, the ffos-user `release` head and the player pin are
    unchanged since P1, and dispatch outside the nightly update window
    (03:00 updater, 05:30 recovery).

After P1, tag `v3.0.0` on the ffos-user `staging -> release` merge commit,
as every prior tag. Agents never dispatch a Production run, and dispatch a
Staging one only after explicit in-session confirmation
(`scripts/agent-iso-build-guard.sh`).

### Release notes (must say)

- An Art Computer can now be secured: the first phone to set it up becomes
  its owner, and once secured, other phones and computers need the
  owner's permission to control it. One set up before this release keeps
  working as before until it is secured from "Secure this Art Computer",
  on the same Wi-Fi.
- Once updated, the Art Computer cannot go back to an earlier version
  except by a factory reset.

### After the Production run

- P2 (above) before Gate B.
- Reflash shelf stock with 3.0.0.
- Play integrators move to `@feralfile/display` 0.6.0 (published in
  LAN-open step 2). A site still on Play 0.4 stops working against 3.0.0
  devices (no legacy relayer there); on 2.0.x it keeps its session.
- Watch `control_state`, `relay_v2_connected`, `relayer_legacy_retired`,
  OTA success and controld restarts on the fleet gauges.
- Legacy shutdown is a later, separate step (spec §15.4): Gate A and
  Gate B, then delete `tv-cast-coordination` (disable its `deploy.yml`
  first: ff-relayer docs, ff-relayer#32), then set
  `features.ff1.legacy_relayer_retired` to JSON `true`. The images
  without a `relayer` block (LAN-open step 5, P2 as `recovery_version`)
  replace the empty-endpoint release; they reach the fleet before the
  Cloudflare account is deleted.
- Also before that account is deleted: ff-player's built-in default
  playlist (`src/constants.ts`, in this release's `da3662b4`) and ff-cli's
  default feed (`src/config.ts`) still name
  `dp1-feed-operator-api-prod.autonomy-system.workers.dev`, a worker
  already deleted (HTTP 404). Devices read `display.json`
  (`feed.feralfile.com`) first, but once the zone can be registered again
  that name would serve playlists and feeds. Move both to
  `feed.feralfile.com` in a later player/CLI release.

## 2.0.11 — full-image (ffos-user single-rail, paired with ffos#166)

Everything on `develop` since `v2.0.10` (2.0.10 staging PR #373), promoted
in staging PR #396, shipped together with `ffos` staging PR #166.

ffos-user, package rail (`components/**`):

- **Watchdog.**
  - Chromium fallback reboots are capped across boots, then the watchdog
    parks on the fallback screen (#378, #254). The count persists in
    `/home/feralfile/.state/watchdog-chromium-fallback.json`.
  - Recovery is deferred while `feral-updater.sh` holds
    `/run/feral-updater.lock` (#380, ffos#124). The watchdog reads
    `/proc/locks`.
  - A `cdp_stuck` report latched before Chromium first answers no longer
    restarts the kiosk on that first answer (#401, from the
    #396 review).
- **controld.**
  - Sustained CDP-stuck is reported to the watchdog over D-Bus (`cdp_stuck`,
    #386, #356), and the watchdog restarts the kiosk on it.
  - The boot OTA gate no longer stops and starts the watchdog (#380).
  - Shared overlay controller for setupui and mint pairing (#385).
  - `overlay` field on `player_status` / `checkStatus` (#388, #389).
  - Automatic playback artwork cache (#391). It is on wherever
    `offlineCache.enabled` is, which the image config sets.
  - Portal scan reads never go live (#393, #261).
  - Mint-pairing approval channel liveness (#394, #332).
  - cdphealth re-confirmations at Debug, the mediator drops controld's own
    signals, and `offlinecache` builds on darwin again (#398).
- Agent guard scoping (#395). No device impact.

#396's head is `develop`, so anything merged into `develop` before #396 merges
also ships in 2.0.11. #398 and #399 (this entry) did. #401 is open against
`develop` and must merge before #396 to ship; if it does not, drop its three
mentions in this entry.

`ffos` #166, image rail only:

- OTA free-space precheck (ffos#161, issue ffos#124).
- Opt-in owner access over Tailscale (ffos#162). Adds the `tailscale` package
  and owner units, and changes `factory_reset.sh`, `nftables.conf` and the
  `btrfs-rollback` initramfs hook.
- `ota-download.sh` restarts from zero when the server refuses a resume
  (ffos#164, issue ffos#141).
- CI package prefetch retry (ffos#164, issue ffos#163).
- Agent guard scoping (ffos#165).

### Why full-image, although this diff is single-rail

The ffos-user diff touches no `users/**` file, so `check-release-rail.sh`
does not require this entry. It is declared anyway, for two reasons.

**1. The ffos half only ships in an image.** The precheck, owner access and
the factory-reset/initramfs changes have no package path. If only the
packages moved, ffos#166 would not ship at all.

**2. controld and watchdog must never ship apart.** Never build either one
alone with `manual-build-components.yaml` (as 2.0.9 option 2 allowed).

- New controld + old watchdog:
  - The boot OTA gate no longer stops the watchdog (#380).
  - The old watchdog has no update gate.
  - Result: a disk or Chromium-ladder reboot can kill a boot OTA.
- Old controld + new watchdog:
  - No `cdp_stuck=false` ever arrives.
  - The #378 reboot counter is never cleared by healthy operation.
  - Result: the next unrelated Chromium incident parks the device with no
    self-heal reboot.

### Before dispatch

- **Fix PRs.** ffos#167 and #398 merged into their `develop` branches on
  2026-10-14 and ride with ffos#166 / #396; #401 is open:
  - ffos#167: a pending Tailscale login or a failed revoke stalled or aborted
    a factory reset. The FF1 reproduced the bug on 2026-10-14 (a reset was
    blocked 2m45s and rebooted the device after controld's 2 min latch had
    already released); the fix passed the bench the same day.
  - ffos-user#398: cdphealth logged Info about every 90 s on every healthy
    device; controld logged an "Unknown signal" Warn for its own signals.
  - ffos-user#401: a `cdp_stuck` latched during a slow Chromium
    cold start (or a headless re-affirmation landing in the display
    hot-plug grace) restarted the kiosk on its first healthy check.
- **Known risks, decide before the Production run** (from the #396 review).
  The first two are new-feature follow-ups; the third lowers a budget 2.0.10
  shipped:
  - The automatic playback cache (#391) re-downloads every expired playlist
    item, not only what is about to play. Items are cached only when fresh
    for at least 1 h, so the worst case is one full re-download of the
    playlist per hour on media served with `max-age` near that floor.
    `offlineCache.automaticPlaybackDisabled` is the kill switch.
  - The #254 reboot cap is forgiven by the first healthy `cdp_stuck=false`
    confirmation, so a Chromium that comes up and then hangs within the
    minute every boot still reboots forever (as before #378).
  - On upgrade the cache budget becomes `maxDiskPercent` (default 50 %,
    about 63.75 GB on an FF1) capped by the image's 80 GB `maxDiskBytes`,
    not the flat 80 GB 2.0.10 shipped. A device holding more than that in
    explicit downloads loses the oldest on its first boot after the upgrade
    (`enforceDiskLimit` runs at start), and the app's `getOfflineCacheStatus`
    shows the new limit.
- **Bench a Staging image on an FF1 before the Production run:**
  - **Old recovery → 2.0.11.** Factory-reset onto the recovery root, then let
    the boot gate update it:
    - The staging recovery is 2.0.0, so a reset FF1 comes back on 2.0.0 in
      SoftAP setup. On 2026-10-14 a phone could not join that portal; the
      bench recovered over ethernet.
    - Production's recovery is 2.0.1.
    - 2.0.0 → 2.0.10 over this path passed on 2026-10-14. 2.0.x → 2.0.11 has
      not been run.
  - Retest B1 on hardware with ffos#167.
  - Free-space precheck refusal.
  - Slow-link resume.
  - Five quick `systemctl reboot`s must not arm the factory-reset gesture.
- **Version numbers.** 2.0.12 and 2.0.13 were already used by Development
  builds of `feat/owner-tailscale` (`ffos` runs 37578400509, 38064438854).
  - The updater compares its branch's `latest` by inequality, not ordering,
    so Staging and Production devices are unaffected.
  - Development bench devices on those builds poll `feat/owner-tailscale`,
    the branch baked into `ff1-config.json`, not `develop`. Reflash them, or
    dispatch a Development build on that branch, to move them.
- **Merge order.** Done: this entry merged into `develop` via #399 before
  #396, so it reaches `staging` with the release.

### Release action (human)

Two dispatches of `build-image-to-cf.yml` in `ffos`. Inputs are the ones
2.0.10 used, except `version`.

1. **Staging run**, on `ffos` `staging`, after ffos#166 and ffos-user#396
   have merged:
   - `version=2.0.11`, `soak-test=false`, `environment=Staging`
   - `pacman_snapshot=2026/07/13`, `ffos_user_ref=staging`,
     `ff_player_ref=main`, `dev_iso=false`
   - `update_min_version=true`, `update_required_version=false`,
     `update_recovery_version=false`
2. **Production run**, on `ffos` `release`, after the bench round passes and
   both repos have promoted `staging -> release`. Same inputs, except:
   - `environment=Production`, `ffos_user_ref=release`
   - `update_min_version=false`

`ff_player_ref=main` is resolved at dispatch time, as in 2.0.9 and 2.0.10.
Since 2.0.10's `52c9995` (2026-10-02), `ff-player` `main` has gained only
docs: `aa17e5d` (#292) and `ff3320f` (#279). Re-check before dispatching, or
pin `ff_player_ref` to one SHA in both runs, so the two runs build the same
player.

After the Production run, tag `v2.0.11` on the ffos-user `staging -> release`
merge commit, as every prior tag. Agents never dispatch the
Production run. They dispatch the Staging one only after explicit in-session
confirmation (`scripts/agent-iso-build-guard.sh`).

## 2.0.10 — full-image (recorded after the fact)

**Contents.** 2.0.9 plus #368: mint-pairing join channel, controld only (plus
docs). Staging PR #373, release PR #374, tag `v2.0.10` (`7345a2b`). `v2.0.9`
is an ancestor.

**Rails.** The `v2.0.9..v2.0.10` diff touches only
`components/feral-controld/**` and `docs/**`. It is single-rail, so no
declaration was required, and this entry was not written at the time.

**This resolves the 2.0.9 off-flow hazard.** #368, held back from 2.0.9,
shipped here through the ordinary `develop -> staging` promotion.

**Shipped** as a full image on 2026-10-02. Both runs used the same `ffos`
SHAs as 2.0.8 and 2.0.9, so the `ffos` half is unchanged since 2.0.8. The
player is whatever `ff-player` `main` was at each dispatch: `52c9995` for
2.0.10 (inferred from dispatch time; the run logs do not print it).

- `ffos` run 36982696059: Staging, on `staging` `82fcbe0`.
- `ffos` run 36991328458: Production, on `release` `7ed99fb`.

Inputs:

| input | Staging | Production |
|---|---|---|
| `version` | `2.0.10` | `2.0.10` |
| `soak-test` | `false` | `false` |
| `environment` | `Staging` | `Production` |
| `pacman_snapshot` | `2026/07/13` | `2026/07/13` |
| `ffos_user_ref` | `staging` | `release` |
| `ff_player_ref` | `main` | `main` |
| `dev_iso` | `false` | `false` |
| `update_min_version` | `true` | `false` |
| `update_required_version` | `false` | `false` |
| `update_recovery_version` | `false` | `false` |

The runs log the recovery version each channel serves: `2.0.0` on Staging,
`2.0.1` on Production.

## 2.0.9 — package-rail only (off-flow cut: v2.0.8 + #370, without #368; shipped full-image)

**Shipped (recorded 2026-10-14):** option 1, full image, on 2026-09-30.
`ffos` runs 36695675292 (Staging, `staging` `82fcbe0`) and 36698827508
(Production, `release` `7ed99fb`). `ff_player_ref=main` was used, not the
pinned `24a0f95` recommended below, so the player drifted as the pin was
meant to prevent: `main` had gained `0780590` (2026-09-28) by then. The run
logs do not print the player SHA, so this is inferred from timing. The
"next promotion WILL carry #368" hazard was resolved by 2.0.10.

Hotfix for objkt works rendering black on FF1 after `ipfs.io` retired:
#370 (controld `uarewrite` redirects retired-gateway CID requests to a
working IPFS gateway; merged into `develop` 2026-09-27, verified on
Birchview). `develop` at that point also carried #368 (mint-pairing join
channel, merged 2026-09-26), which is not ready to ship, so this release was
deliberately NOT promoted `develop -> staging`.

Branch `hotfix/2.0.9-retired-gateway-fix` is cut from `develop` commit
`4672094` (the tree the v2.0.8 staging merge #366 was taken from) plus a
`-x` cherry-pick of the #370 merge (`e3990bf`). Its diff against `v2.0.8`
is exactly the #370 diff plus this entry; it contains no line of #368.
Cherry-pick applied without conflicts; `go build`, `go vet`, `gofmt`, and
`go test ./...` pass on the branch (the one local failure,
`hub.TestHandlePlayerLogsBrowserContract`, is a port-8080-in-use bench
artefact that fails identically on `develop`).

**Single-rail.** The diff touches only `components/feral-controld/**` (and
this file). No `users/**` change, so no full-image declaration is required
and a package-only rollout is permitted; the three-copy DRM predicate and
the headless startup invariants are untouched.

### Off-flow hazards

- The promotion `hotfix/2.0.9-retired-gateway-fix -> staging -> release` is
  a human step outside the `develop -> staging` rule (AGENTS.md "Branch flow
  guardrail"). Agents prepared the branch and must not open or merge those
  PRs.
- The next ordinary `develop -> staging` promotion WILL carry #368. Do not
  cut 2.1.0 (or whatever follows) until mint pairing is ready, or cut it the
  same way this one was.
- Tag `v2.0.9` on the `staging -> release` merge commit, as every prior tag.
- After tagging, open `hotfix/2.0.9-retired-gateway-fix -> develop` (an
  agent-permitted base) so this entry and the cherry-pick land on `develop`.
  It merges clean today (`git merge-tree origin/develop HEAD`; the #370
  hunks are identical on both sides, only `RELEASES.md` is one-sided).
  Without it `develop` has no 2.0.9 record, and the next `develop ->
  staging` promotion conflicts in `RELEASES.md` because the next entry
  written on `develop` lands at the same newest-first position.

### Release action (human)

The ffos-user diff is single-rail, so either rail is permitted. Only the
package rail ships exactly "v2.0.8 + #370": an image build also re-resolves
the `ffos` branch it runs on and `ff_player_ref` at dispatch time, so the
full-image option carries whatever those have gained since 2.0.8. Both use
the same inputs as 2.0.8/2.0.7 except `version` and `ffos_user_ref`.

1. Full image (matches the usual staging bench + release flow).
   **Precondition:** the 2.0.8 runs (`ffos` 35980202732 Staging,
   35986510652 Production) built from `ffos` `staging` `82fcbe0`, `ffos`
   `release` `7ed99fb`, and `ff-player` `main` `24a0f95` (2026-09-23).
   All three are still at those SHAs as of this entry (2026-09-30). Before
   dispatching, confirm they have not moved; if any has, either review what
   moved or take option 2. Pin `ff_player_ref=24a0f95` rather than `main`
   so the player half cannot drift between the two runs.
   `build-image-to-cf.yml` in `ffos`, Staging run on `ffos` `staging` with
   `version=2.0.9`, `ffos_user_ref=staging` (after the hotfix branch is
   merged into ffos-user `staging`), then the Production run on `ffos`
   `release` with `ffos_user_ref=release`. All other inputs as in the 2.0.7
   tables (`pacman_snapshot=2026/07/13`, `ff_player_ref=24a0f95`,
   `dev_iso=false`, `update_min_version` true on Staging / false on
   Production, `update_required_version=false`, `update_recovery_version=false`).

2. Package only (no image rebuild; devices pick it up on the next
   `feral-service-update.sh` run, which does `pacman -Sy` of the three
   daemons and reboots): `manual-build-components.yaml` with
   `component=feral-controld`, `version=2.0.9`,
   `ffos_user_ref=hotfix/2.0.9-retired-gateway-fix` (or `v2.0.9`),
   `pacman_snapshot=2026/07/13`, `maintainer=Feral File`,
   `description=Feral File Controld Service` (what the image rail passes;
   the workflow defaults differ only in package metadata), dispatched on `ffos` `staging` /
   `environment=Staging` for the bench and on `ffos` `release` /
   `environment=Production` for the fleet; then `manual-push-pacman-repo.yaml`
   on the same branch/environment so the repo database lists the new
   package. The upload prefix is the `ffos` branch the run is dispatched on.

Agents never dispatch the `release`/Production runs and dispatch the
Staging ones only after explicit in-session confirmation
(`scripts/agent-iso-build-guard.sh`).

## 2.0.7 — full-image

Everything on `develop` since the `v2.0.6` staging merge (staging PR #355):
DP-1 signature verification and per-device verification mode (#339, #344),
the player signature toast (#346), the console-less kiosk session
(#351, ffos#126), history replay + device content policy (#349), and
controld log streaming to Cloudflare (#352).

### Cross-rail changes

Image rail (`users/**`) — the kiosk half of ffos#126, which only ships here:

- `scripts/start-kiosk.sh`: launches `cage -s` (VT switching allowed) and
  waits in `wait_for_vt1` until tty1 is the active VT before starting cage.
  seatd hands a starting cage whichever VT is active, so a kiosk restart
  would otherwise steal a developer's `Ctrl+Alt+F2` console. Fails open with
  a logged line when no VT state is readable.
- `systemd-services/chromium-kiosk.service`: tolerant
  `ExecStartPre=-/usr/bin/sudo -n /usr/bin/systemctl stop feral-kiosk-fallback.service`
  — the plymouth "Something went wrong…" screen holds DRM master, so every
  kiosk start must clear it first.
- `.bash_profile`: comment recording that the tty1 branch is now only a
  fallback for images without `feral-kiosk-startup.service`.

Package rail (`components/**`): controld (signature verification, verification
mode, toast dispatcher, content policy, history replay, log streaming) and
feral-watchdog (developer-console gate + fallback-screen hold before reboot).

### Companion image change

The other half of ffos#126 is `ffos` PR #151 (`fix/126-kiosk-session`, merged
into `ffos` `develop` on 2026-09-15): it removes the tty1 autologin shell,
moves cage to seatd, and adds `feral-kiosk-fallback.service` plus the sudoers
entry the `ExecStartPre` above depends on. **The image must be built from an
`ffos` ref that contains it** — an image without it has no fallback unit and
no seatd session, and the kiosk half here is inert or wedged.

### Release action

Two dispatches of `build-image-to-cf.yml` in the `ffos` repo, both a human
step (agents must never dispatch the Production one, and may dispatch the
Staging one only after explicit in-session confirmation). Every input is
listed; the values are the ones the 2.0.6 release used (runs
`ffos` 34590636630 Staging and 34594792824 Production), changed only where
2.0.7 differs.

**Precondition.** Both runs must be dispatched from an `ffos` branch that
already contains ffos#151 (merged into `ffos` `develop` 2026-09-15), so
`ffos` `develop -> staging` must be promoted before the Staging run and
`staging -> release` before the Production run. See "Companion image change".

1. Bench validation — run on the `ffos` `staging` branch:

   | input | value |
   |---|---|
   | `version` | `2.0.7` |
   | `soak-test` | `false` |
   | `environment` | `Staging` |
   | `pacman_snapshot` | `2026/07/13` |
   | `ffos_user_ref` | `staging` |
   | `ff_player_ref` | `main` |
   | `dev_iso` | `false` |
   | `update_min_version` | `true` |
   | `update_required_version` | `false` |
   | `update_recovery_version` | `false` |

2. Fielded release — run on the `ffos` `release` branch, after the bench
   round passes:

   | input | value |
   |---|---|
   | `version` | `2.0.7` |
   | `soak-test` | `false` |
   | `environment` | `Production` |
   | `pacman_snapshot` | `2026/07/13` |
   | `ffos_user_ref` | `release` |
   | `ff_player_ref` | `main` |
   | `dev_iso` | `false` |
   | `update_min_version` | `false` |
   | `update_required_version` | `false` |
   | `update_recovery_version` | `false` |

`ffos_user_ref` is a branch name, matching what 2.0.6 actually dispatched —
NOT the `v2.0.7` tag the 2.0.3 entry below describes. Both name the same tree
at dispatch time, and the operator may pin `ffos_user_ref=v2.0.7` instead
once the tag exists; recorded as branches here because that is the dispatch
this ledger is evidence for.

`update_min_version=true` on Staging and `false` on Production is deliberate
and carried over from 2.0.6: the bench round moves `min_runtime_version` so
bench devices are forced onto the new image, while the fielded rollout leaves
the floor alone and lets devices update on the normal cadence. Raising the
floor on a Production run strands every device below it.

### Why package-only is NOT permitted

The `cage -s` + `wait_for_vt1` kiosk change, the fallback-screen
`ExecStartPre`, and the ffos-side session rework ship ONLY on the full-image
rsync rail, and the new watchdog escalation path calls the unit they install.
A package-only bump would put a watchdog that stops the kiosk and starts
`feral-kiosk-fallback.service` on a device whose image has neither that unit
nor the sudoers entry, and would leave the old autologin/cage session in
place — the console-less kiosk fix would be silently absent while the
watchdog's new reboot path runs against units that do not exist.

## 2.0.3 — full-image

Everything on `develop` since the previous staging merge — four PRs
(#287, #290, #294, #295; staging PR #299):

- **Wake-on-LAN at startup** (#287) — the cross-rail change forcing the
  full-image rail.
- **WAN-outage observability, stages 0–2** (#290): connectivity gauges
  (`netmetrics`), an in-memory flight recorder with a probe ladder
  (`netlog`), outage classification (`status`), and diagnosis egress via
  the log-upload bundle (controld + sys-monitord).
- **dp1-go v0.6.0 bump** (#294) so `inlineManifest` survives to the player.
- **Screenshot API** (#295): bounded native capture in controld.

### Cross-rail changes

Image rail (`users/**`):

- NEW `enable-wake-on-lan.service` (timeout-bounded oneshot,
  `TimeoutStartSec=15`) and `scripts/enable-wake-on-lan.sh`: arms magic-packet
  wake on Ethernet adapters that support it (ethtool + PCI wake source) and
  persists `802-3-ethernet.wake-on-lan magic` on NetworkManager Ethernet
  profiles; Wi-Fi profiles and wireless interfaces are deliberately left
  untouched.
- `.start-services.sh`: starts the unit with `--no-block` right after
  `feral-controld.service`, best-effort, so a wedged NIC/NetworkManager/sudo
  call cannot delay the rest of FF OS startup.
- `.file_permissions.sh`: marks the new helper executable.

The helper's contract is pinned CI-side by `scripts/test-enable-wake-on-lan.sh`
(run via `make verify-scripts`).

Package rail (`components/**`): the controld/sys-monitord changes listed
above (#290, #294, #295).

### Release action

Dispatch `build-image-to-cf.yml` in the `ffos` repo with `version=2.0.3` and
`ffos_user_ref` pointing at the `v2.0.3` tag (the staging merge of this
release).

### Why package-only is NOT permitted

The Wake-on-LAN unit, helper script, and startup-script hook ship ONLY on the
full-image rsync rail. A package-only bump would roll out the new binaries
while silently dropping the entire Wake-on-LAN feature on fielded devices —
no unit file, no helper, nothing starting it.

## 2.0.0 — full-image

Everything since `v1.0.21`: 317 commits on `develop` (319 counting the two
staging merge commits; the trees are identical), PRs #221–#285. **Supersedes the
1.1.0 declaration below**, which was written for the setupd merge (PR #232)
but never cut — no `v1.1.0` tag exists — and the staging bundle has since
grown well past a minor bump. Everything 1.1.0 declared ships here.

Major version because the device's provisioning surface is replaced, not
extended: BLE is gone, two components are deleted, and the kiosk's entry
point changes.

> Not to be confused with the **FF1 communication API v2** documents added in
> this release (`docs/ff1-v2-api-contract.md`, `ff1-v2-controller-authentication.md`,
> `ff1-v2-migration.md`). Those are design drafts whose own target contract
> version is also `2.0.0`, and they say so explicitly: they are *not*
> conformance-ready and nothing in this release implements them. The
> firmware version here and that contract version are unrelated numbers.

### Cross-rail changes

Package rail (`components/**`) and image rail (`users/**`, `scripts/**`) both
move, so this MUST be a full-image release.

Image rail:

- `feral-setupd.service` DELETED.
- `feral-controld.service`: `StartLimitBurst`/`StartLimitIntervalSec=600`
  replaced by `StartLimitIntervalSec=0`. controld is now the device's ONLY
  provisioning path, so fast repeated crashes must degrade into slow
  `Restart=always` retries, never latch into a permanent `start-limit-hit`
  dead state that strands setup on an offline device.
- `start-kiosk.sh`: the kiosk entry point changes from
  `file:///opt/feral/ui/launcher/index.html?step=logo` to
  `http://127.0.0.1:8080/` (the player bundle) — launcher-ui no longer
  exists. Adds a Chromium-cache purge keyed to a content fingerprint of the
  player bundle, so a bundle swap cannot leave the wall on the previous app
  or a ChunkLoadError page (#234).
- `serve-feral-player.sh`: default-required `setupDisplay` player-contract
  gate (`FF_PLAYER_REQUIRE_SETUP_DISPLAY_CONTRACT=1`) — a bundle without it
  must fail readiness rather than leave a fresh offline device with no
  displayed setup credentials; plus a global `Cache-Control: no-cache` from
  darkhttpd behind a bounded, non-fatal `--header` support probe.
- `.start-services.sh`: controld started FIRST with `--no-block`, and every
  remaining start/enable made best-effort with a `WARN` breadcrumb. Under
  `set -euo pipefail` one failed unit previously aborted the rest of boot —
  no kiosk, no watchdog, and none of the update timers that are the device's
  only path to self-heal a bad version.
- `chromium-ready.target`: stale setupd references removed (it already pulls
  in no services).

Package rail — `components/feral-controld` absorbs the entire setup domain
and gains three new subsystems:

- **Setup/provisioning (the setupd merge).** `components/feral-setupd` (the
  Rust BLE provisioning daemon) and `components/launcher-ui` are DELETED; the
  repository contains no Rust. controld now owns SoftAP + captive-portal
  provisioning, `nmcli` scan/join, the OTA gate, claim QR, factory reset, log
  upload, and on-screen setup narration via ff-player's `setupDisplay` CDP
  contract (`softap`, `portal`, `provisioning`, `wifictl`, `otagate`,
  `setupui`, `devicectl`). Rationale in `docs/architecture.md`, "The setupd
  merge"; the flow itself in `docs/setup-flow.md`.
- **Network dead-end recovery.** Escape policy with bounded AP sessions, a
  recheck backoff ladder, a setup-incomplete episode, `setup_error`
  escalation, a `WiredLink` ethernet-only probe seam, a unified network
  health surface, and the app-triggered `startWifiSetup` command. AP raise is
  gated on confirmed *link* loss rather than internet loss, and NM
  autoconnect is suppressed across the rescan AP bounce.
- **Offline artwork cache** (`offlinecache`, `docs/offline-artwork-capture.md`):
  headless-Chromium capture of web-based DP-1 artworks and browser-free
  direct download for single-file mime types, keyed on item source URL, with
  a disk budget (`diskUsed`/`diskLimit`), startup GC, eviction, load-aware
  download scheduling, and CDP replay. Manifest-based streaming (HLS/DASH) is
  explicitly unsupported.
- **`displayAt` scheduling** (`playlistschedule`, `playlist-refresher`) and
  player-session recovery (`playersession`,
  `docs/player-session-recovery.md`), including `refreshArtwork` recovering a
  dead player page via `Page.reload`.
- **Boot hardening.** Boot-scoped OTA gate, parked boot player recovery until
  CDP connects, and a neutral `connecting` narration state so a reboot no
  longer flashes a false "Couldn't connect".
- **LAN hub.** `GET /api/v2/status`, mDNS TXT `api=2` as the discovery-side
  half of the same firmware gate, request bodies bounded at the middleware
  chokepoint, and unmatched paths routed through it.
- **Setup portal.** FF1-style redesign, brand/copy pass, PP Mori served from
  the binary, one shared `/setup.css`, manual entry collapsed behind "Other
  network…", and `no-store` on HTML pages.
- **Resilience.** D-Bus startup is non-fatal with background retry, a corrupt
  state file is survived instead of crash-looping, and the relayer is
  reconciled off the sys-monitord heartbeat.
- `feral-watchdog` and `feral-sys-monitord`: setupd dropped from the monitored
  service set; connectivity generation-swap races fixed.
- CI: Go component tests run under the race detector, `test-scripts.yaml`
  added for the shell contracts, setupd lint/test workflows removed.

### Release action

Dispatch `build-image-to-cf.yml` in the `ffos` repo with `version=2.0.0` and
`ffos_user_ref` pointing at the `v2.0.0` tag (the staging merge of this
release), on an `ffos` ref that includes feral-file/ffos#118 (build/image
manifests pruned of setupd/launcher-ui; captive-DNS + nftables portal
plumbing). The two ship together or not at all — an image whose manifests
still reference `feral-setupd`/`launcher-ui` will not build against this ref.

### Why package-only is NOT permitted

Old units would still try to start the deleted `feral-setupd.service` and
would still point the kiosk at the deleted launcher-ui bundle. A fielded
device that lost Wi-Fi would have NO provisioning surface at all: BLE is gone
with setupd, and the SoftAP/captive-portal path that replaces it only comes
up under the new units and scripts. The old `serve-feral-player.sh` would
also skip the `setupDisplay` contract gate, so setup credentials could fail
to reach the screen with nothing failing loudly.

### Verification

`make verify` (`verify-go` + `verify-scripts`). The cross-rail startup
invariants are pinned by `scripts/test-headless-startup-contract.sh` and
`scripts/test-serve-feral-player.sh`; the DRM display predicate remains in
lockstep across `start-kiosk.sh`, `feral-watchdog/display.go`, and
`feral-controld/drm/drm.go`.

## 1.1.0 — declared, never cut (superseded by 2.0.0)

Declared for the setupd merge (PR #232) and left here as the audit trail for
why the version was skipped: no `v1.1.0` tag was ever created, no image was
dispatched, and the staging bundle outgrew the minor bump before release. Its
full-image content is carried by the 2.0.0 entry above; nothing shipped under
this version.

## 1.0.21 — full-image

- Cross-rail changes: daemon behavior in `components/feral-controld`,
  `components/feral-setupd`, and `components/feral-watchdog` (headless
  operation, BLE-recovery independence, CDP/DDC resilience) paired with
  `users/feralfile/**` unit and session-script edits (`.start-services.sh`
  daemon-first ordering, `feral-setupd.service` decoupled from
  player/controld, `start-kiosk.sh` display wait, `chromium-ready.target`
  decoupling).
- Release action: dispatch `build-image-to-cf.yml` in the `ffos` repo with
  `version=1.0.21` and `ffos_user_ref` pointing at the `v1.0.21` tag (the
  staging merge of this PR), so the image carries these units/scripts together
  with the new binaries.
- A package-only 1.0.21 rollout is NOT permitted: it would run the new daemons
  under the old units/scripts, silently reverting the startup-ordering and
  headless-recovery guarantees this release exists to ship.
