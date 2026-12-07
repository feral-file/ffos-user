# Plan: Wi-Fi and Bluetooth floors set in the admin page, judged on the phone

Owner request (2026-12-07): the Wi-Fi and Bluetooth signal floors of the
hardware test (item 7) must be adjustable from the QC admin page, so the
line can tune them without an image release. The owner chose "judge on the
phone" over the unit fetching floors online or reading them from a USB stick.

## 1. Current state

- **Unit (ffos-user, factory test boot).**
  - Item 7 runs `unit-checks.sh record` and `wifi-reading.sh record`.
  - Wi-Fi: `ff1-burnin.sh wifi_line` judges the station AP `FF-QC` against
    `WIFI_FLOOR_24_DBM=-36` and `WIFI_FLOOR_5_DBM=-36` (#554). It uses the
    best per-BSS median over 3 scans per band; a band where FF-QC is not
    heard fails.
  - Bluetooth: `unit-checks.sh check_bluetooth` fails when the strongest
    device is under `BT_FLOOR_DBM=-70`.
  - The result card shows the PASS/FAIL lines and has no QR. The operator
    reads the card and ticks four OK / not OK answers in the app (spec §0.5:
    "The hardware test is ticked by a person, four items; no QR carries it").
- **The unit is offline in the test boot.** It has no credentials and its
  network is deliberately isolated (factory-burnin.md R3/R5). Its only
  channel out is a QR the phone scans: `FFT1|id|<deviceID>` and
  `FFT1|aging|<deviceID>|<seconds>`. The phone refuses an aging QR whose
  device ID is not the open unit's.
- **Phone app (ff-factory-qc/app).** It is local-first and works offline
  (rule 3). Item 7 is a `checklist` form, data
  `{"brightness"|"speakers"|"wifi"|"bluetooth": "ok"|"not_ok"|null}`.
  `evaluate` gives done when all four are answered and NG when any is
  not_ok. Scans are camera-only (rule 5).
- **Server (Worker, D1).** It has no settings store. `/v1` is additive-only
  (rule 9). The admin page is one HTML file (rule 8), and every admin
  change is logged in `admin_log`.

## 2. Constraints and invariants

- Floors live in one place, the server, set from the admin page and logged.
  Neither the image nor the APK carries a floor that is used for judging.
  The APK carries no floors at all.
- The phone judges offline: it caches the last floors it fetched, and every
  record carries the floors it was judged by, so a later change never
  silently re-judges an old record.
- The unit reports readings, not a verdict, for Wi-Fi and Bluetooth. What
  the unit judges itself stays on the unit: no adapter, a card that took no
  scans, an adapter that is not discovering. Those are hardware faults that
  no floor can tune, so they stay FAIL there.
- The QR is camera-scanned and carries the device ID: a scan from the unit
  next to it is refused, as with aging.
- Rule 9: the `wifi` and `bluetooth` keys keep their meaning
  ("ok"/"not_ok"/null). Readings and floors are added beside them, so
  released apps, the admin page and the CSV still read what they read.
- The station AP name `FF-QC` stays in the image. It is a property of the
  station, not a tuning knob.

## 3. Design

**Unit (ffos-user).**
- `wifi_line` keeps measuring FF-QC per band, the same as today. Its line
  becomes `== Wi-Fi READ FF-QC 2.4GHz -31 dBm, 5GHz not heard. Room: ...`.
  A hardware fault is still a `FAIL`.
- `check_bluetooth` becomes `READ strongest -64 dBm, N devices` (`FAIL`
  when the adapter fails or nothing is heard). Nothing heard stays FAIL: it
  is a fault, not a level.
- The result card shows a QR,
  `FFT1|hw|<deviceID>|<brightness>|<wifi24>|<wifi5>|<bt>`.
  - Brightness is the unit's own verdict: `ok` | `fail` | `noddc` | `skip`.
    The unit judges it over DDC/CI and no floor tunes it, so it rides in the
    QR and nobody ticks it (owner, 2026-12-07).
  - The readings are whole dBm, or `-` for not heard / not measured.
  - Example: `FFT1|hw|FF1-AB12CD34|ok|-31|-|-64`.
  - The card's text becomes "Scan the QR with the app; tick the speakers".
- **The payload is made by the script, not parsed by the page.**
  `run_hardware` already holds every value; it writes the finished payload
  into status.json's `hardware` object (`hardware.qr`), and the page only
  draws it. Nothing regexes the `== ` text lines, which are for people.
  - Readings: `floor` of the median, as a whole dBm. `floor` keeps today's
    verdict exactly for whole-number floors (floor(x) >= F if and only if
    x >= F); rounding would pass -36.5 against -36. A test pins -36.5.
  - Brightness is mapped in the script: PASS → `ok`, FAIL → `fail`,
    NO-DDC → `noddc`, SKIP → `skip`, and a line that never printed (the
    script died) → `-`, which is not_ok.
- **The card's colour stops meaning PASS.** It is red only for a hardware
  fault (a FAIL line). Otherwise it is neutral and says the verdict is on
  the phone, so the operator never sees two verdicts.
- The card names the app it needs: "needs FF Factory QC 1.0.4 or later
  (Settings shows the version)".
- The floor constants and #554's FAIL-on-floor branches are deleted from
  the image.

**Server (ff-factory-qc/server).**
- Migration `0004_floors.sql`: a one-row table `floors(wifi_24_dbm,
  wifi_5_dbm, bt_dbm, updated_at)`, seeded with -36 / -36 / -70. Who changed
  it is `admin_log`'s `floors.set` line (email, time, old and new), not a
  second column.
- `GET /v1/floors` → `{wifi_24_dbm, wifi_5_dbm, bt_dbm, updated_at}`
  (phone token).
- `GET /admin/api/floors`, and `PUT /admin/api/floors {wifi_24_dbm,
  wifi_5_dbm, bt_dbm}`: whole numbers in -100..-10, `Origin` checked, logged
  as `floors.set` with the old and new values.
- Admin page: a "Floors" section with three number inputs and Save. It
  shows when the floors were last changed; who changed them is in the log
  view.
- The CSV needs no change: its `hardware_data` column is the revision's JSON,
  readings and floors included.

**App (ff-factory-qc/app).**
- `qr.dart`: `HardwareQr(deviceId, brightness, wifi24, wifi5, bt)`, strict
  as the other codes: brightness is one of the four words or `-`, and each reading
  is a whole number in -127..0, or `-`.
- Floors: fetched right after enrollment, on start, on resume and when item
  7 opens. They are kept in `key_value_store` with their `updated_at`. The
  APK carries no floors: a phone that holds none (the fetch has never
  succeeded) refuses the scan with "connect once to get the floors" and
  records nothing. Enrollment and the 1.0.4 update both need the network,
  so in practice this case is rare.
- Item 7 form:
  - Only the speakers are ticked: a person has to listen.
  - Brightness, Wi-Fi and Bluetooth are filled by scanning the unit's
    hardware QR, not by ticks. "Scan" opens the camera, the device ID must
    match, and the readings and the verdicts are shown.
- `brightness` is `ok` only when the QR says `ok`. `fail`, `noddc`,
  `skip` and `-` are `not_ok`. `noddc` means no DDC/CI display was found: a bench
  monitor reads that way, but on the art panel it is a failure.
- `wifi`/`bluetooth` are set from the scan:
  - Wi-Fi is `ok` when both bands are heard at or above their floors.
  - Bluetooth is `ok` when heard at or above its floor.
  - Not heard is `not_ok`.
- Data, additive:
  `"readings": {"brightness", "wifi_24_dbm", "wifi_5_dbm", "bt_dbm",
  "scanned_at"}` (brightness as the unit said it) and
  `"floors": {"wifi_24_dbm", "wifi_5_dbm", "bt_dbm", "updated_at"}`.
  The NG rule is unchanged: any of the four not_ok.
- A rescan replaces the readings and is judged with the floors held now.
- An item 7 recorded before the cutover (ticks, no `readings`) is shown as
  stored, marked "entered by hand, no readings"; scanning replaces it.

## 4. Risks and unknowns

- **Transition: one cutover, no manual path** (owner, 2026-12-07). A manual
  path would be a floor bypass on every unit: the app cannot tell an
  old-image unit from a new one (both show the same `FFT1|id`). So:
  - App 1.0.4 completes brightness, Wi-Fi and Bluetooth only by scanning.
  - The app is released on the day the new factory ISO reaches the line.
  - Units still being tested on the current image are reflashed with it.
  - There is no `entry: manual` marker and no 1.0.5 follow-up.
- **A floor changed while units are mid-line.** Records keep the floors
  they were judged by. The admin page can list units whose stored floors
  differ from the current ones. That is deferred, because we don't build
  it until asked.
- **A phone offline for days** judges with stale floors. The record shows
  `updated_at`, so this is visible.
- **QR scan of a dense card.** The payload is ~40 characters, far smaller
  than the aging QR's neighbours, so this is not a real risk.
- **Rule 5 (camera-only)** holds: the hardware QR is not accepted from a
  picture.

## 5. Test and verification plan (first)

- **Unit:**
  - `test-ff1-burnin.sh`: the `wifi_line` READ/FAIL lines; that the line
    carries no floor; the hardware QR payload for heard / not heard / not
    measured.
  - `test-unit-checks.sh`: BT READ/FAIL.
  - `hardware.qr` from `run_hardware`: every brightness word, `-` for a
    missing line, `floor` of -36.5 → -37, `-` for a band not heard.
  - Page test: the card draws `hardware.qr` only for its own run, when
    done.
- **Server:**
  - Migration seeds the defaults.
  - `/v1/floors` needs a token.
  - Admin GET/PUT: range validation, `Origin` check, logging.
- **App:**
  - `parseQr` hw cases (bounds, `-`, wrong count, wrong device).
  - Floor judging table (at, above, below, not heard; each band).
  - Floor cache (server → cache; none held → scan refused).
  - Legacy item 7 (ticked by hand before the cutover, no `readings`): the
    form shows the stored verdicts marked "entered by hand, no readings",
    does not throw, and a scan replaces them (widget test with legacy data).
  - `evaluate` unchanged for old data.
  - Widget: scan fills the readings and the verdicts.
  - Rule 5: a widget test pins the hw `ScanPage` at `pictures: false`
    (AGENTS.md: "a test pins each other scan").
  - No floors held → the scan is refused and nothing is recorded.
- **Bench:**
  - A unit at the station shows the QR, and the phone scans and judges.
  - Change the floor in admin, resume the app, rescan: the verdict follows.
  - Phone offline: the cached floors are used.

## 6. Staged rollout

1. Server: migration, `/v1/floors`, the admin API and page. Deploy
   (`deploy.yml`). Harmless on its own.
2. App 1.0.4: the hardware QR scan, the floors cache and the judging. Built
   and merged after step 1; released only on cutover day (step 4).
3. Image: the READ lines and the QR; the floors are deleted. It ships on the
   full-image rail (factory ISO). Built and merged, but not yet on the line.
4. Cutover day, a human step, in this order:
   1. Release app 1.0.4.
   2. Confirm that every enrolled phone shows 1.0.4 or later. The server
      cannot see a phone's version, and a phone left on 1.0.2 would show
      four ticks against a card that gives no verdict.
   3. Put the new factory ISO on the line.
   4. Units in progress:
      - A unit whose item 7 is already recorded keeps the current image and
        needs no reflash. If its item 7 must be tested again (say, an NG
        Wi-Fi after the antenna lead is reseated), it is treated like the
        units below first: app 1.0.4 has no manual path, and the old image
        shows no QR.
      - Any other unit is reflashed. Before the reflash, scan its aging QR
        (item 9) on the current image. A reinstall erases
        `/var/log/ff1-burnin/aging_seconds`, so without that scan the total
        so far would be lost.
      - After the reflash the aging total starts again from 0. A later item
        9 scan replaces the record with that smaller total, so either finish
        aging before the reflash, or know that the newest scan is the part
        after it.
   (The device ID survives the reflash: it is derived from the NIC's
   permanent MAC.)

Spec updates in the same PRs: ff-factory-qc spec §0.5 (owner decision
changed 2026-12-07: the unit's QR carries brightness, Wi-Fi and Bluetooth,
and a person ticks only the speakers), §4 QR payloads, §5.2 item 7, §5.3, §6.3, §6.4. ffos-user
factory-test-menu §4.4.
