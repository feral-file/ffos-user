# Factory aging: the thermal measurement

Menu item 9 of the factory test (`docs/plans/factory-test-menu.md`) opens
with a measured hour. This page says what it does and what the other
repositories rely on. The reference measurements behind it are in
`docs/evidence/factory-aging-thermal-20261209/`.

## What it is for

No aging standard exists yet: nobody knows what a healthy FF1 in its
enclosure does under load. So the unit **measures and does not judge**. It
runs a fixed load, records it, and hands the record to the factory app as QR
codes. The records server (`ff-factory-qc`) keeps and shows them, and a
standard is set there later, from real units.

One rule follows: nothing on the unit rests on numbers measured on one unit
in one case. No temperature, power or frame rate is a pass line here. A limit
the unit acts on is the part's own (read from its sensor) or its maker's.

## Flow

Item 9, after Enter:

| Phase | Load | Length | What it shows |
|---|---|---|---|
| `full` | GPU compute and memory passes, a worker on every CPU thread, the 4096 × 4096 clip | 40 min | where the whole unit settles, and how long that takes |
| `memory` | GPU memory traffic and the clip, CPU idle | 15 min | the DIMM when the chip is not the hot part (the fan follows the CPU only) |
| `cooldown` | none | 5 min | how fast the unit sheds heat |

Then the aging loop of today, until a key; then the summary. Boot aging (the
first ten minutes of a session) is unchanged.

## Who owns what

- `users/feralfile/scripts/ff1-thermal.py`, started by `ff1-burnin.sh`, runs
  for the whole session. It owns the run's clock and phases, the record, the
  protective stops, the latches only it can see, and the QR text. It writes
  `thermal.json` every second for the page.
- `users/feralfile/burnin/load/thermal/index.html` is the load. It posts its
  counters (frames, worker loops, decoded clip frames, a lost GPU context)
  every second; the sampler takes the differences.
- `users/feralfile/burnin/index.html` names the run it wants in every
  `POST /state` report while item 9 shows (and none after it is left),
  shows the phase `thermal.json` names, and draws the record's QR pages.
  The sampler follows the latest report: a state said again every 5 s, not
  a start and a stop that could overwrite each other.
  `burnin.js` holds each phase's load (`PHASE_PARAMS`) and `LOAD_VERSION`.

**`LOAD_VERSION` must be raised with any change to the load** (the load page
or `PHASE_PARAMS`). It is in every record, so records made under different
loads are never compared as one.

## The record

In the session folder (`/var/log/ff1-burnin/<session>/`), copied to the
results stick when a run ends:

- `thermal.csv`: one line a second of every reading (eight core
  temperatures, GPU, DIMM, NVMe, SoC power, the SoC's throttler word, clocks,
  GPU load, the load's counters).
- `thermal-<run>.json`: the summary (per phase: last-minute means, maxima,
  rise over the last five minutes, seconds at a thermal limit and at a power
  cap, seconds the DIMM was over its own limits), rewritten when each phase
  ends, so a power pull after a finished hour loses nothing.
- `thermal-minutes.csv`: one line a minute of maxima while an aging screen
  shows outside a run.

The SoC's throttler word comes from amdgpu's `gpu_metrics` (revision 2.1
only; another revision is refused, and the record then has no throttler
data). Its power-cap bits can be trusted: a loaded unit shows them nearly
every second. **Its thermal bits cannot.** On the firmware measured, the
chip held at its thermal limit set none of them (evidence runs 3 and 4), so
"0 seconds at a thermal limit" proves nothing. A record shows thermal
limiting another way: the chip's temperature flat at the firmware's limit
(90 °C in the bench unit's BIOS), SoC power under its cap, the power-cap
seconds falling toward zero, and the work rates (frames, loops) dropping,
all while the load is still on. The thermal bits stay in the record as the
firmware gave them, in case another firmware sets them.

The summary shows the newest complete run on disk, also one from an earlier
session, so a unit that was aged, moved and powered on again can still be
scanned. A run under a minute never replaces it.

## Verdict

Removed: the three temperature limits (CPU 95, GPU 100, NVMe 80 °C).

Red, latched for the session:

- the chip at or over 100 °C for three samples (below);
- the load stopped: a layer silent for 30 s (frames only while the GPU is
  not busy either), the load page no longer reporting, the GPU context
  lost, or no thermal sampler;
- everything red before this change (kernel faults, browser restarts, lost
  adapters, frame rate of the judged segments).

## Protective stops

The only place the unit acts on a temperature. Each needs three samples in a
row.

| Part | Limit | Then |
|---|---|---|
| DIMM | its sensor's `temp1_crit` (85 °C when it gives none) | not red |
| NVMe | its `temp1_crit` (then `temp1_max`, then 85 °C) | not red |
| Chip | 100 °C: AMD's 95 °C maximum junction temperature plus 5 | red; no load for the rest of the session |

In a run, a DIMM or NVMe stop ends the loaded phase and the run goes on to
the next one. Outside a run (boot aging, the loop after the hour) the load
is cut, a dark field names the part, and the load returns once the part is
10 °C under its limit. A unit with no DIMM sensor does not run `memory`,
which would heat a part nobody watches; the record says so.

A chip held at its limit by its firmware is working as made: that is
counted in the record, not stopped. Where the firmware holds it is a BIOS
setting (90 °C and 30 W on the bench unit), so each record names the BIOS.

## The QR pages

    FFT2:TH:<deviceID>:<run>:<page>/<pages>:<aging total, s>:<payload>

Alphanumeric mode, at most 970 characters a page (a version 20 code at level
M). The number of pages follows the data: five for a full hour. The payload
is the sampler's (`qr_text` in `ff1-thermal.py`, which documents every
field): values of two characters in a 43-character alphabet, a header, then
eight series with one point every 15 s. The page adds the prefix when it
draws, because the aging total goes on growing.

The app stores the pages as scanned; the server decodes them
(`ff-factory-qc` `docs/spec.md`). `scripts/testdata/ff1-thermal-qr-v1.json`
is the vector both repositories test against: a change to the text needs a
new `QR_FORMAT` and the vector updated in both.

Release order: the records server, then the app, then the factory image. An
app older than this cannot read the pages.

## Not done here

Runtime thermal control. On the bench unit the SoC was held at 30 W by its
firmware (the BIOS sets 30 W and 90 °C) and stayed at least 6 °C under that limit, while the DIMM, which the fan
does not answer, ran close to its critical temperature. Fielded units run
24 × 7 and the watchdog acts on the CPU temperature alone. What to publish
(`feral-sys-monitord`) and what to act on (`feral-watchdog`) should be
decided from the records of real units in their enclosure, which is what
this measurement collects.
