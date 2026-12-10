# Factory test: one boot entry, one menu

Status: draft rev 1 (2026-12-04), not reviewed. Supersedes rev 3 of
`factory-burnin.md` (three boot entries) where the two differ; the boot
isolation of that plan (§2, §4.1, risks R2–R7, R10, R11) stands unchanged.
Spans ffos-user and ffos. The phone app and the records server that go with
it are specified in the `ff-factory-qc` repo, `docs/spec.md`.

## 0. Context for whoever builds this

**Sources read for this plan (2026-12-04).** Read them before changing a
rule here.

| What | Where |
|---|---|
| The boot isolation, the page, the sampler: how it works today and why | `docs/plans/factory-burnin.md` (this repo) |
| The code this plan changes | `users/feralfile/burnin/{index.html,burnin.js,qrcode.js}`, `users/feralfile/scripts/{ff1-burnin.sh,unit-checks.sh,wifi-reading.sh}`, `scripts/test-ff1-burnin.sh` |
| The load segments' slides | `users/feralfile/display-check/index.html` (a copy; its source is `feral-file/toko-batch-2` `factory/assembly-check/`, not changed by this plan) |
| Boot entries, target, service, pins | ffos `archiso-ff1/airootfs/root/scripts/ff1-boot-options.sh`, `etc/systemd/system/ff1-burnin.{target,service}`, `scripts/verify.sh`, `docs/BOOT_DISPLAY_AND_CONSOLE.md` |
| Zone A, the black/gray fields, what the line must record | Canon `ops/hardware/art-panel/ffp-acceptance-packing-spec.md` |
| How each factory test is run today | Canon `ops/hardware/art-panel/first-article-tests.md` |
| The phone app that scans the two QR codes | `ff-factory-qc` `docs/spec.md` |

**Decisions made by the product owner (Brandon, 2026-12-04).** Not open:

1. One flow: device QR, any key, aging until the unit has been on ten
   minutes, then the menu; every item returns to the menu on any key.
2. The nine items, their order and what each shows, as in §4.2.
3. The nine points are circles P1–P9 as on the line's sheet (centers at
   10/50/90 %), not the crosses at 1/6, 1/2, 5/6.
4. The hardware test shows its result and a QR of brightness, Wi-Fi and
   Bluetooth, which the phone judges against the floors in its admin page; a
   person ticks only the speakers (owner, 2026-12-07, replacing "no QR";
   `factory-hw-floors.md`).
5. Item 8 is the black/gray loop left on any key, filmed for a few seconds.
6. Item 9 loops aging with the timer moving between the four corners, then
   shows the total and a QR of it. No minimum aging time.
7. The panel is 1920 × 1920; the box is the centered 1536 × 1536.
8. English and Simplified Chinese together on the unit.

**Proposed by the plan's author, not yet confirmed by the owner.** Ask
before building on these if they look wrong:

- "The aging video" is the existing load loop, not a new ten-minute file
  (the 12 MB budget).
- The warm-up runs again on every boot. Its only skip is typing `skip`
  (§4.3), shown on no screen.
- The aging total counts boot aging too.
- The QR payload format `FFT1|…`.
- The cursor moves to the next item after a return.
- Added while building (2026-12-04): the device ID form
  `^FF1-[0-9A-Z]{8}$` as part of the QR contract, with a warning on the QR
  screen when the hostname is not of that form; the hardware run's id
  (§4.5); the hardware test failing open after 15 minutes with no answer.

## 1. Goal

The line tests each Toko from one screen flow and records the result on a
phone. Today the three tests are three boot entries, each ended by pulling
the power, so a full test is three power cycles and three trips through the
boot menu. After this change one entry runs everything: a device QR, ten
minutes of aging, then a menu of eleven tests that all return to the menu.

The unit stays offline for the test. The screen is the only channel from the
unit to the phone: three QR codes (the device ID, the hardware result, the
aging total).

## 2. Current behavior (ffos-user and ffos `develop`, 2026-12-04)

- ffos `ff1_write_boot_set` writes three entries, `ff1_factory_{panel,
  hardware,fields}.conf`, each booting `ff1-burnin.target` with
  `ff1.burnin ff1.factory=<test>`.
- `ff1-burnin.sh` reads the word, starts a static loopback server
  (`python3 -m http.server`, 127.0.0.1:8180), the sampler (`status.json`
  every 5 s, `last.json` every minute) and the page in cage + Chromium.
  - `panel`: load segments in random order until 10 minutes of uptime, then
    the black/gray loop until the power is pulled.
  - `hardware`: `unit-checks.sh` and `wifi-reading.sh` once at boot, then a
    result card with a text QR, held until the power is pulled.
  - `fields`: the display-check page's `fields` set, one slide per key.
- The device ID is the installed hostname, `FF1-xxxxxxxx`.

## 3. Constraints and invariants

- Everything in `factory-burnin.md` §2 holds: a normal boot is untouched, no
  OTA or controld or watchdog during the test, nothing written that a normal
  boot reads, fail open, one writer of boot entries, the 12 MB asset budget.
- The panel is 1920 × 1920. Every pattern is drawn by the page at the
  panel's own resolution, in CSS or canvas, never a scaled image.
- A measured field carries no text. Instructions live on the menu.
- Nothing on a test screen stays in one place for hours except the patterns
  the operator chose to hold.
- Text on the menu and on cards is English and Simplified Chinese together.
  There is no language switch on the unit.

## 4. Design

### 4.1 Flow

```
boot entry → device QR → (any key) → aging, until 10 min on → (automatic) → menu
menu → item N → (any key) → menu, cursor on item N+1
```

| Screen | Shows | Leaves on |
|---|---|---|
| Device QR | QR `FFT1\|id\|<deviceID>`, the device ID as text, the image version | any key |
| Boot aging | the load loop (§4.3) | the unit on for 600 s since the QR first showed; keys ignored, `skip` typed opens the menu |
| Menu | items 1–11, device ID, version, aging total | Up/Down move, Enter opens |

A held key (auto-repeat) is ignored everywhere, as the fields set does today.

The device ID is the installed hostname: `FF1-` and 8 characters of `0-9
A-Z` (`^FF1-[0-9A-Z]{8}$`, ffos `auto-install.sh`). The phone app refuses any
other form, so a unit whose hostname is not of it (no MAC address at install)
says so on the QR screen.

### 4.2 Menu items

Numbers and names are the same as in the phone app, from one list.

| # | Name | Screen | Leaves on |
|---|---|---|---|
| 1 | White: edge light leak 白场：屏边漏光 | white | any key |
| 2 | White: center point 白场：中心点亮度 | white, circle P5 | any key |
| 3 | White: box 白场：方框 | white, black box | any key |
| 4 | White: nine points 白场：九点均匀度 | white, circles P1–P9 | any key |
| 5 | Black: light leak 黑场：漏光压白 | black | any key |
| 6 | Black: box 黑场：方框 | black, white box | any key |
| 7 | Hardware test 硬件测试 | the unit checks, then their result (§4.4) | any key, once the checks are done |
| 8 | Black/gray loop 黑灰循环 | black (0,0,0) 15 s, gray (128,128,128) 15 s, looping | any key |
| 9 | Aging 老化测试 | the load loop (§4.3), then the aging summary | any key ends the loop; any key leaves the summary |
| 10 | Stress test 压力测试 | a measured hour of fixed load, then its record as QR pages (`docs/factory-aging-thermal.md`) | the run's end or any key shows the record; Left / Right turn its pages, any other key leaves |
| 11 | Artwork load 作品负载测试 | a measured 35 minutes showing a real work, then its record as QR pages (same document) | as 10 |

Geometry, as fractions so another panel needs no change:

- **Circles.** Centers at 10 %, 50 % and 90 % of the width and of the
  height; diameter 12 % of the side (about 230 px on 1920); 2 px black
  outline; label `P1`…`P9` under each, row by row from the top left. Source:
  the nine-point sheet the line measures from. Item 2 draws P5 alone.
- **Box.** A centered square of 80 % of the side (1536 × 1536 on 1920): Zone
  A of FF Acceptance & Packing Spec §2. 2 px line, black on white, white on
  black, drawn just outside the zone so the zone itself is clear.

The page draws these itself. The display-check page's `fields` set (crosses
at 1/6, 1/2, 5/6) is no longer opened by the unit.

### 4.3 Aging

- "Aging" is the existing load loop: the display-check slides, the two WebGL
  works and the HEVC clip (4096 × 4096, 30 fps, 10-bit: an excerpt of
  Refik Anadol Studio's *Machine Hallucinations — Coral — Emergence #1*, square
  like the panel), in a new random order each round, judged as
  today. No new video is added; the asset budget stays.
- The corner dot stays: green or latched red, the running time in it, a
  different corner each segment.
- **The warm-up is ten minutes of the unit being on** (owner, 2026-12-04),
  counted from the start of the session, when the QR first shows. Boot aging
  plays what is left of it after the key on the QR; a unit that sat on the QR
  for the ten minutes goes straight to the menu. The count is the session's,
  so a Chromium restart does not start it again.
- **Skipping the warm-up.** Typing the letters `skip` on the QR or during
  boot aging opens the menu at once. It is for whoever debugs a unit and is
  shown on no screen: the panel readings need a warm panel, so the line does
  not use it.
- **Aging total** is the seconds the load loop has been on screen across all
  boots of this unit, boot aging included. It is kept in
  `/var/log/ff1-burnin/aging_seconds`, written whole then renamed, every
  30 s. A power pull loses at most 30 s.
- **Item 9 is plain playback** (owner, 2026-12-10): the load loop and
  nothing else. The measured hour it opened with for a day (owner,
  2026-12-09) is menu item 10 now, and item 11 measures a real work; the
  time either is on screen counts toward the aging total as item 9's does.
  `docs/factory-aging-thermal.md` describes both.
- **Aging summary** (item 9, after the key): the total as `h:mm:ss`, this
  session's part, the latched verdict (of aging and the system under it:
  frame rate, kernel faults, adapters, restarts, and what the thermal
  sampler latched; the hardware test's result is not part of it), and
  `FFT1|aging|<deviceID>|<total seconds>` as a QR. The device ID in the
  code lets the phone refuse a scan from the unit next to it.
- There is no minimum aging time.
- **Aging plays music** (owner, 2026-12-07): the speaker-test clip
  (`burnin/speaker-test/`, 20 s, #557) loops on both speakers through boot
  aging and items 9 to 11, at 40 % (quieter than the hardware test's 63 %: a line
  of units ages side by side). It is not judged; a person on the line hears
  a unit that plays nothing, or one that buzzes. `ff1-burnin.sh` starts
  `unit-checks.sh aging-sound` when the reported screen is an aging one and
  stops it, volume put back, when it is not, and before the hardware test,
  which holds it off until done (`hardware.busy` under a lock: a late
  sampler start cannot play over the speaker check, PR #560 review F1).

### 4.4 Hardware test

- Opening item 7 runs `unit-checks.sh record` and `wifi-reading.sh record`
  now, as the `hardware` entry did at boot, and shows each result line as it
  arrives. Opening it again runs them again.
- The result is held until a key. Keys are ignored while the checks run, so
  a check is never cut mid-way (the brightness check must leave the panel
  at its shipping level).
- The brightness check leaves every unit at one level, 95 % of the panel's
  range (`SHIP_BRIGHTNESS`). Nothing else sets brightness before the owner
  moves the slider in the app, so this is the brightness a unit ships at. The
  line says the level it was found at. The same check puts the contrast at
  50 %, the board's own speaker volume at 100 % and its mute off
  (`SHIP_CONTRAST`, `SHIP_PANEL_VOLUME`, `SHIP_MUTE`: what both batch 2 units
  held), and fails on a setting the board answers for and will not take. The
  unit's own volume needs nothing here: FF OS sets it at every boot.
- **The same settings go on first, before the page opens** (`unit-checks.sh
  ship`, run by `ff1-burnin.sh` before the screen starts): items 1-6 measure
  the white and black fields before item 7 in the menu, and the acceptance
  spec asks for readings at the settings a unit ships with (PR #565 review
  F2). Its line, with the brightness and contrast the board was found at, is
  `ship-settings.log` in the session folder; since the panel is already at
  its shipping level by item 7, item 7's "found at" reads that level. Item 7
  stays the verdict: it sets and checks the same values again.
- The brightness line ends with the panel's other settings as the unit leaves
  the check: contrast, color preset, the red, green and blue gain, and the
  board's volume and mute (VCP 12, 14, 16, 18, 1A, 62, 8D). The color preset
  and the gains are read and never set. The line and the saved record say what state a unit was
  measured and shipped in; a unit whose white looks wrong is first compared
  with these.
- **The result carries a QR** (`factory-hw-floors.md`):
  `FFT1|hw|<deviceID>|<brightness>|<wifi 2.4GHz>|<wifi 5GHz>|<bluetooth>`.
  - Brightness is the unit's own verdict: `ok`, `fail`, `noddc`, `skip`,
    or `-` when the check never reported.
  - The readings are the station access point `FF-QC` on each band and the
    strongest Bluetooth device, as whole dBm (the median's floor), or `-`
    when not heard.
  - `ff1-burnin.sh` makes it from the records (`hw_qr`). The page only draws
    it.
  - The phone judges brightness, Wi-Fi and Bluetooth against the floors
    set in the factory app's admin page. A person listens and ticks only
    the speakers.
- **The unit judges no level.** The Wi-Fi and Bluetooth lines are READ, and
  the card is red only for a fault no floor can tune; it is never green.
  These faults still FAIL on the unit:
  - a card that took no scans;
  - no access point at all;
  - nothing heard on Bluetooth;
  - no adapter.
- **The station has its own access point, and a unit is tested where it
  sits on the line.** A batch is tested in place, many units at once, so no
  unit is carried to one spot. The antenna is proved by how strongly it
  hears, not by hearing something: an antenna shut in the rear box still
  hears a little.
  - Wi-Fi reads only the station's `FF-QC`, so another network, however
    strong, counts for nothing. The access point stays where it is: every
    floor is a reading taken with it there.
  - The Wi-Fi floors are what a good unit reads at the weakest position on
    the line, less 6 dB for the scan-to-scan wander. They are moved in the
    admin page. At Senda on 2026-12-08 a panel read -57, -56 and -56 dBm
    on 2.4 GHz and -45, -48 and -48 on 5 GHz in three runs at the far end
    of the line (-40 and -31 under the access point), and the floors were
    set to -63 and -54.
  - A floor set at the weakest position catches less near the access
    point, where a unit about 20 dB down still passes. The reading under
    the access point, against an FF1 there (-26 on both bands at Senda on
    2026-12-07), is the one that measures an antenna design.
  - The operator's phone, Bluetooth on, stays within 1 m of the unit. The
    Bluetooth floor is the weakest such reading less 6 dB: -72 dBm, from
    -46, -62 and -66 in the same three runs. It proves the radio and its
    lead; the 2.4 GHz Wi-Fi line is what proves the antenna.
  - No credentials are needed. The Wi-Fi reading takes 3 scans.
- The session folder and the copy to a results stick stay as they are.

### 4.5 Page and script

- **One page, one state machine.** `burnin/index.html` loses `?mode=`; its
  states are `qr`, `boot-aging`, `menu`, `item-1`…`item-11`, `aging-summary`,
  `record-10`, `record-11`.
  The transitions are a pure function in `burnin.js`, tested in node.
- **The loopback server gains two POSTs.** `python3 -m http.server` is
  replaced by a small script in `users/feralfile/scripts/`, same bind
  (127.0.0.1:8180), same static tree, plus:
  - `POST /state {screen}`: the page reports its screen on every change and
    every 5 s. The script writes it to `RUN_DIR/screen` with the uptime of
    the report, so freshness never depends on the wall clock.
  - `POST /run/hardware {id}`: writes the page's id to
    `RUN_DIR/hardware.request`. `status.json` carries
    `hardware: {id, state, run}`; the result is the page's own run once it
    reads its id with `state: "done"`, and keys are ignored until then. With
    no answer in 15 minutes, or a status that stopped updating, the screen
    says so and a key leaves (fail open).
- **`ff1-burnin.sh`** no longer reads `ff1.factory=`. Its main loop waits
  for `hardware.request` and runs the checks; the sampler adds the time since
  its last sample (at most 15 s) to the aging total while the reported
  screen is an aging one and the report is fresh (under 15 s old). The total
  is saved every 30 s, and at once when aging stops. `status.json` gains
  `screen`, `aging_total`, `aging_session`, `boot_aging_done` and `hardware`.
- **The panel's refresh rate**, which the slides and the clip are judged
  against, is measured on the first still card that stays up 8 s (the QR,
  the menu). When none did, aging measures it on a black screen for 8 s
  before its first segment, so no segment is judged against a guess.
- **Keys never reach a segment's page.** The test page takes every key of
  the frame in the capture phase: display-check's own key handler would
  otherwise stop its slides on a key the test ignores.
- **The pointer never shows, mouse or no mouse** (owner, 2026-12-07). A
  clear layer over the whole page (`#shield`, `cursor: none`) takes every
  pointer event, so no iframe sets its own pointer and nothing is clicked;
  `ff1-burnin.sh` gives cage a theme of clear pointers (`blank_cursors`)
  for the moment before the page is up.
- **A Chromium restart resumes.** The page reads `status.json` first and
  goes to the menu when `boot_aging_done` is set, otherwise to the QR.
  `boot_aging_done` lives in `RUN_DIR` (RAM): each boot ages again. The
  sampler sets it once the page reports any screen after boot aging.

### 4.6 Boot entry (ffos)

`ff1_write_boot_set` writes one test entry, `ff1_factory.conf`, titled
"FF1 - Factory test (factory use only)", with
`systemd.unit=ff1-burnin.target ff1.burnin`. An older saved boot set
(restored by a factory reset) still carries the three entries with their
`ff1.factory=` word; the script ignores the word, so all three open the same
menu.

### 4.7 What is deleted

- ffos: the three-entry loop in `ff1_write_boot_set`, their rows in
  `BOOT_DISPLAY_AND_CONSOLE.md` and `SNAPSHOT_SYSTEM_V2_FLOW.md`, their pins
  in `verify.sh`.
- ffos-user: `factory_mode`, `page_url`, the `?mode=` branches, the panel
  mode's end state, the hardware result's QR and `qrText` with its tests.
- `qrcode.js` stays: the two QR codes use it.

## 5. Risks and unknowns

| # | Risk | How it is closed |
|---|---|---|
| R1 | Nothing in the factory test has run on a Toko yet. | The bench list in §6 runs on the first article. |
| R2 | The circle diameter must match the luminance meter's aperture. | Confirm with Senda on the first article; one constant. |
| R3 | The 2 px box line may read too faint or too heavy at arm's length. | First article; one constant. |
| R4 | Writing the aging total every 30 s for days. | About 2,900 small writes a day to the `@log` subvolume: negligible wear. |
| R5 | The short black/gray clip of item 8 cannot be scored by `ffp_uniformity_score.py` (no powered-off tail). | Accepted by the product owner (2026-12-04). The spec §1 Panel Check capture is outside this flow. |
| R6 | A key pressed by accident during a long aging run ends it. | The summary shows the total; opening item 9 again continues the same total. |

## 6. Verification

**Now (CI):**

- `scripts/test-ff1-burnin.sh`: the state machine's transitions (any key,
  held key ignored, Up/Down/Enter on the menu, cursor on the next item after
  a return, keys ignored during boot aging and during running checks); the
  aging total's accounting from stubbed screen reports (stale report adds
  nothing, a restart keeps the total); both QR payloads; the geometry
  constants (10/50/90 %, 80 %); the server's two POSTs and its loopback
  bind; the asset budget.
- ffos `scripts/verify.sh`: exactly `arch.conf`, `factory_reset.conf` and
  `ff1_factory.conf`; the entry's options.

**Bench (first article):**

1. Boot entry → QR → key → menu at 10 minutes from the QR first showing,
   with no single key able to skip; a QR left up 10 minutes goes straight to
   the menu; typing `skip` opens it at once; killing Chromium mid boot aging
   plays only the remainder.
2. Every item opens and returns; the cursor moves on.
3. The box measures 1536 px and sits centered; circles sit at 10/50/90 %.
4. Item 7 run twice gives two results; the panel is left at its shipping brightness both times.
   A unit started away from its shipping brightness or contrast is already
   at them when the menu opens (`ship-settings.log` says where it was found).
5. The aging total survives a power pull within 30 s and keeps counting.
6. Both QR codes scan with the factory app on a factory phone.
7. A normal boot after the test: kiosk up, owner state unchanged.

## 7. Tasks

1. ffos-user: the loopback server script and its test.
2. ffos-user: `burnin.js` state machine, patterns, menu, aging accounting;
   `ff1-burnin.sh` trigger loop and status fields; tests.
3. ffos: the single entry, docs, `verify.sh` pins.
4. Bench on the first article; set the two constants (R2, R3).

Tasks 1–3 land as one PR pair to `develop` and ride one full-image version.
