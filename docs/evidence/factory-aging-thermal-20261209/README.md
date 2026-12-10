# Thermal measurements of one FF1 in a Morefine case, 2026-12-09

Reference data for the factory aging test's thermal measurement and for
any later work on runtime thermal control. One unit, one room, one
afternoon. **These numbers describe this unit in this case; they
are not a standard and not a prediction for a unit in a Toko** (another
enclosure, another airflow, and the panel's backlight heating the same box).

## The unit and the room

| | |
|---|---|
| Unit | FF1-8EVTK3RE, on a desk, in its Morefine case, not in a Toko |
| Board / BIOS | Win Element W07 M700, BIOS `BPRM05V12_0.ch151_V01` (2025-07-31) |
| SoC | AMD Ryzen 7 7735U (8 cores, 16 threads), Radeon graphics on the same die |
| Memory | one DDR5 SO-DIMM, 16 GB; its SPD hub sensor (`spd5118`) gives `temp1_max` 55 °C, `temp1_crit` 85 °C |
| NVMe | `temp1_max` 89.85 °C, `temp1_crit` 94.85 °C |
| Display | an outside 3840 × 2160 monitor at 60 Hz over HDMI: no panel backlight in the case |
| Fan | controlled by the board; the OS sees no speed and has no control |
| Image | FF OS 3.2.4 (staging), kernel 6.18.38-2-lts, mesa 26.1.4; `amd-pstate-epp`, governor `powersave`, EPP `balance_performance` |
| Room | about 26.5 °C (the owner's reading; not logged) |
| Before the first load | on for 10 minutes, playing normally: Tctl 49 °C, GPU 48 °C, DIMM 48 °C, NVMe 42 °C, SoC 4 W |

The kiosk and the watchdog were stopped for the measurements and started
again after them.

## How it was measured

- `tools/tlog.sh`, as root, one line a second: k10temp Tctl, amdgpu edge,
  NVMe composite, the DIMM sensor, amdgpu `power1_input` (PPT), package
  power from RAPL, GPU clock, GPU and decoder busy %, mean and maximum CPU
  frequency, CPU busy %, and the name of the load running.
- `tools/thr.py`, one line a second from amdgpu's `gpu_metrics` (revision
  2.1, 120 bytes): the throttler word, the GPU and SoC temperatures, the
  hottest core, socket power, the power of the rail the cores and the GPU
  share, the mean core clock.
- `tools/seq.sh` showed each load and went on to the next when it had
  settled: the mean of the last 30 s of Tctl and of the DIMM within 0.3 °C
  of the mean 90 s earlier, after at least 180 s; capped at 540 s (run 1)
  or 720 s (run 2). Its one-line summaries are the `*-settled*.txt` files.
- The loads are one HTML page (`tools/stress-run1.html`,
  `tools/stress-run2.html`), shown in Cage. Run 1 used the image's
  `/usr/bin/chromium` (150); run 2 used the develop build of
  `feral-display --cef` (CI build of 046a22e8, Chrome 156, ANGLE on Vulkan,
  RADV), unpacked beside the installed one.
- The first CPU load was 16 × `sha256sum /dev/zero`, with no page.

`gpu_metrics` revision 2.1 as read here (little-endian, byte offsets):
temperatures of GPU and SoC at 4, of the 8 cores at 8 (0.01 °C); socket
power at 40, the SoC rail at 44, the shared core-and-GPU rail at 46 (mW);
per-core power at 48 (mW); core clocks at 88 (MHz); the throttler word at
108. Its bits, from the kernel's `smu13_driver_if_yellow_carp.h`: 0 SPL,
1 fast PPT, 2 slow PPT, 3 slow PPT (APU), 4 THM_CORE, 5 THM_GFX, 6 THM_SOC,
7 TDC_VDD, 8 TDC_SOC, 9 PROCHOT_CPU, 10 PROCHOT_GFX, 11 EDC_CPU, 12 EDC_GFX.
So `0xe` is the three power caps together and `0x2` the fast one alone.

## Results

Each row is the mean of the load's last 30 s. "Max" is over the whole load,
so it includes the moment of the change from the load before.

### Run 1: finding what the unit does (Chromium 150)

In the order run; each load began from the state the one before left.

| Load (tag) | What ran | Seconds | SoC W | Tctl | Tctl max | GPU | DIMM | DIMM max | NVMe | CPU MHz | GPU MHz | GPU busy | Ended |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| `idle` | normal playback | — | 4.5 | 49.1 | 49.4 | 48 | 47.9 | 48.0 | 41.7 | 1492 | — | — | — |
| `cpu16` | 16 × sha256 | 240 | 30.0 | 79.9 | 80.1 | 66 | 53.7 | 54.0 | 43.9 | 3536 | 200 | idle | fixed time, still rising |
| `gpu4` | shader, 4 passes, no workers | 55 | 29.4 | 77.0 | 77.9 | 76 | 56.0 | 56.8 | 44.6 | 1279 | 2018 | 100 % | fixed time, not settled |
| `both` | shader, 4 passes + 16 workers | 665 | 30.0 | 77.5 | 77.6 | 76 | 60.9 | 61.0 | 46.1 | 3372 | 1335 | 100 % | stopped by hand, settled |
| `cpu16` | 16 workers, no GPU work | 420 | 30.0 | 81.5 | 83.5 | 67 | 54.0 | 61.0 | 44.2 | 4172 | 200 | 0 % | settled |
| `cpuheavy` | 16 workers + a light shader | 470 | 30.0 | 79.8 | 79.9 | 71 | 65.0 | 65.0 | 45.5 | 3895 | 666 | 81 % | settled |
| `gpumem` | texture fetches, no workers | 790 | 19.1 | 66.8 | 78.8 | 66 | 78.8 | 78.8 | 45.4 | 1428 | 2200 | 100 % | cap; DIMM still rising about 1 °C a minute |
| `all` | shader + fetches + 16 memory-copy workers | 706 | 30.0 | 78.6 | 78.8 | 73 | 80.2 | 80.2 | 47.8 | 3815 | 1623 | 100 % | cap; DIMM flat for 3 minutes |
| `allcpu` | the same, lighter shader | 190 | 29.9 | 78.4 | 78.9 | 72 | 80.2 | 80.2 | 47.6 | 3757 | 1650 | 100 % | settled (began settled) |

The `gpumem` and `all` rows each include an idle stretch that is not load:
see "What went wrong" below. Their last-30-s means are of the load.

### Run 2: the three phases meant for the factory aging test (`feral-display --cef`)

| Phase (tag) | What ran | Seconds | SoC W | Tctl | Tctl max | GPU | DIMM | NVMe | CPU MHz | GPU MHz | Decoder busy | Ended |
|---|---|---|---|---|---|---|---|---|---|---|---|---|
| `full` | shader at 1920² + fetches at 768² + 16 workers + the HEVC clip | 321 | 30.0 | 80.5 | 80.9 | 71 | 80.2 | 46.9 | 3295 | 1306 | 23 % | settled |
| `memory` | fetches at 1024² + the clip, no workers | 220 | 19.1 | 67.2 | 80.0 | 67 | 79.8 | 46.7 | 1554 | 2200 | 33 % | settled (began hot) |
| `cooldown` | nothing drawn | 120 | 3.0 | 52.1 | 66.6 | 51 | 58.3 | 45.2 | — | — | 0 | settled |

Before these, three short tries of other mixes ran under the tags
`cef-both`, `mem-a` and `tune`; they are in the raw file and were not held
until settled.

The page showed 5.7 frames a second in `full` and 5.6 in `memory`.

Cooling, from `raw/run2-cef-tlog.csv` (`cooldown`), seconds after the load
stopped:

| Seconds | Tctl | DIMM | SoC W |
|---|---|---|---|
| 0 | 66.6 | 79.8 | 9.7 |
| 20 | 58.5 | 73.8 | 3.1 |
| 41 | 55.9 | 68.5 | 2.7 |
| 61 | 54.0 | 64.2 | 2.8 |
| 82 | 53.1 | 61.2 | 3.1 |
| 103 | 52.1 | 58.5 | 2.7 |

### The throttler word

Samples of the word over each whole run, one a second:

| Run | Samples | None (`0x0`) | Fast PPT (`0x2`) | Three power caps (`0xe`) | With SPL too (`0xf`) | TDC or EDC (`0x8e`, `0x800`) | Any thermal bit or PROCHOT |
|---|---|---|---|---|---|---|---|
| 1 | 3225 | 1002 | 305 | 1870 | 46 | 2 | **0** |
| 2 | 1028 | 418 | 159 | 450 | 0 | 1 | **0** |

The hottest core read 87.2 °C at most (run 1) and 86.5 °C (run 2), both in
the first seconds after a load began. Socket power read 48.7 W at most, for
a second, at the start of a load; held loads sat at 30.0 W.

### The firmware's own limits

Read from the SoC's power-management table (SMU table version 0x450005,
BIOS `BPRM05V12_0.ch151_V01` of 07/31/2025), by a second reader and read
again the same day with the same result. The table's core temperature
equalled k10temp's Tctl at each read, which is what says the offsets are
right.

| Limit | Value |
|---|---|
| Sustained power (STAPM) | 30 W |
| Fast PPT | 30 W |
| Slow PPT, and slow PPT of the APU | 30 W |
| Core thermal limit | 90 °C |
| The two thermal limits after it in the table | 90 °C |
| Skin-temperature limits | 0 (not used) |

So the 30 W the runs settled at is a BIOS setting, and the firmware starts
holding the chip back at 90 °C, 5 °C under AMD's 95 °C maximum. The hottest
settled reading of these runs (81.5 °C) left 8.5 °C to that limit, in a room
at 26.5 °C. These are settings of this BIOS: another BIOS may set others.

Reading the table needs root, raw SMU commands through the root complex's
PCI configuration space, and a throwaway kernel module because `/dev/mem`
refuses the address (`tools/pmtable/`). It is a bench method, not something
for a shipped image.

## What it showed

1. **The SoC is held at 30 W** whatever the load: CPU alone, GPU alone and
   both together all sat at 30.0 W, with the power caps set in the throttler
   word. For a few seconds after a load starts it draws more (to 48.7 W).
2. **The chip never reached a thermal limit.** No THM or PROCHOT bit in
   4253 samples. The hottest settled reading was Tctl 81.5 °C, with all
   30 W in the cores.
3. **The same 30 W reads differently by where it goes**: 81.5 °C with the
   cores alone, 77.5 °C shared with the GPU.
4. **The DIMM runs hottest of all against its own limits**: 54 °C with the
   CPU alone, 61 to 65 °C with any GPU work, 78.8 °C with texture fetches
   at only 19 W, 80.2 °C with everything. Its sensor's `temp1_max` is 55 °C
   and its `temp1_crit` 85 °C. This SoC's GPU has no memory of its own.
5. **The fan does not follow or help the DIMM.** By ear (the owner's): slow
   during `gpumem`, with the chip at 67 °C and the DIMM at 78.8 °C; clearly
   faster during `all`, with the DIMM at 80.2 °C.
6. **The DIMM cools fast**: 21 °C in 100 s once the load stops.
7. **Each load settled in 5 to 9 minutes**, except the DIMM under `gpumem`.

## Run 3: the firmware holds its thermal limit, and a correction

Run 3 (`raw/run3-firmware-limit.csv`, `tools/thmtest.py`) checked that the
firmware holds Tctl at the limit in its table. Under
16 × `sha256sum /dev/zero`, the limit was left at 90 °C, lowered to 70 °C,
and put back:

| Phase | Seconds | Limit | Tctl, last 30 s | Tctl max | SoC W, last 30 s | CPU MHz | Throttler words seen |
|---|---|---|---|---|---|---|---|
| A | 100 | 90 °C | 79.3 | 79.8 | 29.7 | 3528 | `0x2`, `0xe` |
| B | 120 | 70 °C | 70.0 | 72.2 | 21.3 | 2988 | `0x0`, `0x2` |
| C | 80 | 90 °C | 79.9 | 80.0 | 30.2 | 3520 | `0x2`, `0xe` |

Tctl was at 70.1 °C six seconds after the limit was lowered and stayed
within 0.1 °C of it. All three thermal limits in the table moved together,
and read 90 °C again after the run. Changing the limit is a write to the
firmware that lasts until reboot.

**Correction to "The throttler word" and to point 2 of "What it showed".**
While the firmware was holding Tctl at its thermal limit (phase B), the
throttler word showed no thermal bit in any of 120 samples: it read `0x0`,
or `0x2` for moments. So on this unit the word does not show thermal
limiting, and "no THM or PROCHOT bit in 4253 samples" is not evidence that
the chip was never thermally limited. What does stand: Tctl never came
within 6 °C of the 90 °C limit in runs 1 and 2. A power cap can be told
from the word; a thermal limit can only be told from Tctl sitting at the
limit with power below its cap.

Run 4 (`raw/run4-throttler-word-50hz.txt`, `tools/thmword.py`) looked for
why, under the same load, reading the word 50 times a second:

| Limit | Samples | Tctl | Fast PPT value | `0x0` | `0x2` | `0xe` | Other | Any thermal bit or PROCHOT |
|---|---|---|---|---|---|---|---|---|
| 90 °C | 484 | 75.8 | 29.8 W | 0 | 346 | 138 | 0 | 0 |
| 70 °C | 725 | 70.0 | 21.6 W | 683 | 40 | 0 | `0x82`, `0x1002` once each | **0** |
| 60 °C | 722 | 60.0 | 9.3 W | 710 | 8 | 0 | `0x82`, `0x1000` twice each | **0** |

What this rules out:

- **The sampling rate.** No thermal bit in 1447 samples at 50 Hz while
  limited.
- **The depth of the limit.** At 60 °C the firmware cut the SoC to about
  9 W and the bits still stayed clear.
- **The kernel.** In Linux 6.18, `yellow_carp_get_gpu_metrics` copies the
  firmware's 16-bit `ThrottlerStatus` into `gpu_metrics` unchanged, and
  `smu13_driver_if_yellow_carp.h` numbers the bits as this file does.
- **A thermal feature that is off.** The firmware's feature mask
  (`0x149fe1fdebfffdff`, from `amdgpu_pm_info`) has THERMAL, PROCHOT,
  STAPM, PPT, TDC and EDC all on.

So the firmware (PMFW 69.63.0) regulates temperature without setting those
bits. Why is inside the firmware and was not found.

## What went wrong, and is in the data

- **The first page sized its canvas before Cage had sized the window**:
  `both` and `gpu4` drew at 1873 × 2011. Power and temperatures are those of
  a GPU at 100 %; the frame rates of those two loads compare with nothing.
  Later pages draw into targets of a fixed size.
- **A GPU reset.** The first `gpumem` (4 passes of 96 fetches a pixel at
  2560², one draw each) made amdgpu time out: `ring gfx_0.0.0 timeout`,
  then `Ring gfx_0.0.0 reset succeeded`, and the page's context was lost.
  The page went on counting 60 frames a second with the unit at 3 W.
  In `raw/run1-tlog.csv` this is the `gpumem` rows from t = 1908 to about
  2140: about 10 s of load, then idle, then the load again with the draws
  cut into tiles. The DIMM fell to 49.5 °C in that idle stretch.
- **A load that never started.** After `gpumem`, the runner started the
  next browser before the last had gone; `all` shows idle rows from
  t = 2684 to about 2830 (DIMM from 78.8 down to 54.5 °C) before the load.
- **The clip did not decode in run 1** (decoder busy 0 to 23 %, mostly 0);
  it did in run 2.
- **Low frame rates**: 0.2 to 0.7 frames a second in the run 1 loads with
  texture fetches. Heat does not depend on it; a person watching does.
- The first samples of the throttler log used wrong offsets and were
  thrown away; the file starts at the corrected read, about 6 minutes into
  run 1.
- The ACPI thermal zone (`acpitz`) read a constant 20 °C throughout. Its
  critical trip (110 °C) therefore cannot fire on this unit.

## Files

| File | What |
|---|---|
| `raw/run1-tlog.csv` | run 1, one line a second: `t` (s since the logger started), `tctl`, `gpu`, `nvme`, `dimm` (°C), `ppt_w` (amdgpu), `rapl_w` (package), `sclk_mhz`, `gpu_busy`, `vcn_busy` (%), `f_avg`, `f_max` (CPU MHz), `cpu_util` (%), `tag` |
| `raw/run1-throttler.csv` | run 1 from about minute 6: `t` (its own clock), `thr` (the word), `tgfx`, `tsoc`, `tcore_max` (°C), `sock_w`, `gfx_w` (the shared core-and-GPU rail, not the GPU alone), `coreclk` (MHz) |
| `raw/run1-settled-a.txt`, `-b.txt` | the runner's summary lines for run 1 |
| `raw/run2-cef-*.csv`, `.txt` | the same three for run 2 |
| `tools/tlog.sh`, `thr.py` | the two loggers |
| `tools/seq.sh`, `cef.sh` | the settle-then-next runner (as last used, for run 2) and a single-load launcher |
| `tools/stress-run1.html`, `stress-run2.html` | the load pages; their query parameters are in their first lines |
| `tools/pmtable/` | the reader of the firmware's limit table (root, bench only) |
| `raw/run3-firmware-limit.csv` | run 3: `t`, `phase`, `tctl`, `dimm` (°C), `sock_w`, `thr` (the word), `cpu_mhz`; lines starting `#` are the limit table before, during and after |
| `tools/thmtest.py` | run 3's runner; it loads the module built from `tools/pmtable/` |
| `raw/run4-throttler-word-50hz.txt` | run 4: per limit, the firmware table's first 64 values and the count of each throttler word |
| `tools/thmword.py` | run 4's runner; the same module |
| `tools/tjson.py`, `cdp.py`, `gm.py` | the on-screen readout's feed, a one-shot DevTools evaluate, a one-shot `gpu_metrics` dump |

The tools are what was run, kept so a measurement can be repeated on the
same footing. They are not the factory test and nothing ships them.
