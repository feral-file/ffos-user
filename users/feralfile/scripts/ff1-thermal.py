#!/usr/bin/env python3
"""ff1-thermal.py: the thermal sampler of the factory test.

ff1-burnin.sh starts it beside the loopback server and it runs for the whole
session. Two menu items are measurements (KINDS below): the stress test, an
hour of fixed load in three phases, and the artwork load, one real work.
Each is recorded once a second, so that a standard can later be set on the
records server from what units really do. This process owns all of it:

  - the run: its clock and phases. The page asks for a run and for its end
    (RUN_DIR/thermal.want, written by ff1-burnin-server.py from the page's reports)
    and then only follows WWW/thermal.json, which is rewritten every second;
  - the record: thermal.csv (one line a second) and thermal-<run>.json (the
    summary, rewritten when each phase ends) in the session folder, and one
    line a minute in thermal-minutes.csv for aging outside a run;
  - the protective stops: the only place the unit acts on a temperature;
  - the latches only it can see (a load that stopped, the chip past its limit);
  - the QR text of a run, which the page draws (burnin.js thermalPage).

The unit does not judge temperatures, power or rates: they are what the
record is for, and the standard is the server's to set. So nothing here is a
number from a unit we measured. A limit is the part's own, read from its
sensor, or its maker's.

Why a process of its own: ff1-burnin.sh's sample_loop sleeps 5 s after work
that can take seconds, and bash cannot hold a binary table; the page dies on
a browser restart and keeps no history.
"""

import argparse
import glob
import json
import os
import re
import struct
import sys
import time

# The kinds of run and the phases of each, in order. A run is of one kind:
# the page names it with the run it wants (burnin.js RUN_KINDS), and a record
# says which by its load version (--load-versions, burnin.js LOAD_VERSIONS:
# the QR has no other field for it, and needs none). burnin.js holds each
# phase's load (the test compares the names). Lengths are here only: the page
# is told the phase and the seconds left.
#   stress    menu item 10: the load pushed as far as it goes.
#     full      everything at once: where the whole unit settles, and how
#               long that takes.
#     memory    memory traffic with the CPU idle: the DIMM when the chip is
#               not the hot part.
#     cooldown  no load: how fast the unit sheds heat.
#   artwork   menu item 11: what a unit does showing a real work, as a
#             collector's unit plays it (burnin.js ARTWORKS says why this one).
#     grit      the work.
#     cooldown  as above.
KINDS = {
    "stress": (("full", 2400), ("memory", 900), ("cooldown", 300)),
    "artwork": (("grit", 1800), ("cooldown", 300)),
}
LOADED = ("full", "memory", "grit")   # the phases a protective stop can end
AGING_SCREENS = ("boot-aging", "item-9", "item-10", "item-11")
REPORT_FRESH = 15                    # s: an older screen or load report proves nothing
POINT_SECONDS = 15                   # one point of the QR series
MIN_RECORD_SECONDS = 60              # a shorter run is not worth showing
SYNC_SECONDS = 30                    # a power pull loses at most this of thermal.csv

# Protective stops. A stop needs STOP_SAMPLES in a row at or over the limit:
# one misread table or one momentary overshoot ends nothing.
STOP_SAMPLES = 3
HOLD_RELEASE_C = 10                  # outside a run the load comes back this far under the limit
# AMD's maximum junction temperature for the FF1's SoC (Ryzen 7 7735U) is
# 95 C, and the firmware holds the chip at or under it by itself: the board's
# BIOS sets where (90 C and 30 W in the SMU table of the bench unit, read
# 2026-12-09; a BIOS setting, so not relied on here, and the record names the
# BIOS). A chip held at its limit is working as made and is not stopped: how
# often that happens is what the record counts. 5 C over the maker's
# maximum, the firmware is not holding (no contact with the heat sink, a
# dead fan): a fault.
CHIP_LIMIT_C = 100.0
PART_FALLBACK_C = 85.0               # a DIMM or NVMe whose sensor gives no limit

# The throttler word of gpu_metrics on this SoC (the kernel's
# smu13_driver_if_yellow_carp.h): bits 0-3 are power caps (SPL, fast PPT, slow
# PPT, slow PPT APU), 4-6 thermal limits (core, GFX, SoC), 9-10 PROCHOT.
# The bits are recorded as the firmware gives them, and they are not equal
# witnesses. The power caps show: a loaded bench unit read 0x2 nearly every
# second. The thermal bits do NOT show on the firmware measured (PMFW
# 69.63.0, docs/evidence/factory-aging-thermal-20261209 runs 3 and 4): with
# the chip held at its thermal limit, no thermal bit in 1447 samples at
# 50 Hz. So a zero here is no proof that a unit was never thermally limited.
# What shows thermal limiting in a record is the chip flat at the firmware's
# limit while power sits under its cap and the power-cap seconds fall away.
THERMAL_BITS = 0x670
POWER_BITS = 0x00F

# A layer of the load that reports nothing for this long has stopped. Frames
# are different: a GPU held back hard for heat draws almost nothing and is
# still busy, which is a measurement, so frames count as stopped only while
# the GPU is not busy either.
LOAD_SILENT_SECONDS = 30
GPU_IDLE_PERCENT = 50
LAYERS = {"full": ("frames", "loops", "clip"), "memory": ("frames", "clip"), "grit": ("frames",), "cooldown": ()}
# A work's frames are counted by the factory page, as the animation frames
# the work's window is given, and a window is given them whether or not the
# work draws: a work that never got a WebGL context, threw in its loop or
# was an error page counts on at the panel's rate. So for these phases the
# GPU is the witness on its own: the works named here keep it busy for as
# long as they draw (burnin.js ARTWORKS), and one that leaves it idle for
# LOAD_SILENT_SECONDS has stopped. A unit with no GPU reading cannot tell.
GPU_WITNESSED = ("grit",)

# QR text: whole numbers in two characters of this alphabet (43 x 43 = 1849
# steps). It is the QR alphanumeric set without the space and the colon: a
# space at a page's end would not survive a trim, and the colon separates the
# prefix the page adds. MISSING is "no reading"; a value past its range is
# clamped to CLAMP. No deltas: a page decodes without its neighbors.
ALPHABET = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ$%*+-./"
MISSING = len(ALPHABET) ** 2 - 1
CLAMP = MISSING - 1
QR_FORMAT = 1
# A page is at most 970 characters (a version 20 code at level M) with the
# prefix burnin.js thermalPage adds, which is at most 42 (a 6-character run,
# two-digit page numbers, a total under 10^7 s).
PAGE_PAYLOAD = 928
SERIES = ("hot", "hot_max", "dimm", "nvme", "power", "limiter", "frames", "loops")
ENDED = ("complete", "key", "restart", "replaced", "chip", "shutdown")
PHASE_STATES = ("ran", "stopped", "skipped", "not-reached", "cut")
PARTS = ("dimm", "nvme", "chip")


def read_text(path):
    try:
        with open(path, encoding="ascii", errors="replace") as f:
            return f.read().strip()
    except OSError:
        return None


def read_milli(path):
    """A sysfs value in thousandths (temperatures) as a float, or None."""
    text = read_text(path)
    try:
        return int(text) / 1000.0
    except (TypeError, ValueError):
        return None


def write_whole(path, text):
    tmp = path + ".tmp"
    with open(tmp, "w", encoding="utf-8") as f:
        f.write(text)
    os.replace(tmp, path)


def parse_gpu_metrics(table):
    """amdgpu's gpu_metrics, revision 2.1 only -> readings, or None.

    The layout depends on the revision in the header, so any other one is
    refused rather than guessed: the sampler then records the hwmon readings
    and a null throttler word. 0xFFFF is the kernel's "not available".
    """
    if table is None or len(table) < 112:
        return None
    size, fmt, content = struct.unpack_from("<HBB", table, 0)
    if fmt != 2 or content != 1 or size > len(table):
        return None

    def u16s(offset, count):
        return [None if v == 0xFFFF else v for v in struct.unpack_from(f"<{count}H", table, offset)]

    cores = [v / 100.0 for v in u16s(8, 8) if v is not None]
    core_mw = [v for v in u16s(48, 8) if v is not None]
    socket = u16s(40, 1)[0]
    return {
        "cores": cores,
        "power": None if socket is None else socket / 1000.0,
        "cores_w": sum(core_mw) / 1000.0 if core_mw else None,
        "throttler": struct.unpack_from("<I", table, 108)[0],
    }


class Sensors:
    """Every reading tolerates its own failure: a file that is not there, or
    stops answering, is a missing value and never an exception."""

    def __init__(self, hwmon, cpufreq):
        self.hwmon = hwmon
        self.cpufreq = cpufreq

    def by_name(self):
        found = {}
        for d in sorted(glob.glob(os.path.join(self.hwmon, "hwmon*"))):
            name = read_text(os.path.join(d, "name"))
            if name:
                found.setdefault(name, []).append(d)
        return found

    def limits(self):
        """The parts' own limits, read once: [(max, crit)] per DIMM, the
        NVMe's stop limit, and whether each sensor is there at all."""
        names = self.by_name()
        dimms = []
        for d in names.get("spd5118", []):
            crit = read_milli(os.path.join(d, "temp1_crit"))
            dimms.append({"max": read_milli(os.path.join(d, "temp1_max")),
                          "crit": PART_FALLBACK_C if crit is None else crit})
        nvme = None
        for d in names.get("nvme", [])[:1]:
            nvme = read_milli(os.path.join(d, "temp1_crit"))
            if nvme is None:
                nvme = read_milli(os.path.join(d, "temp1_max"))
            if nvme is None:
                nvme = PART_FALLBACK_C
        return {"dimms": dimms, "nvme": nvme}

    def sample(self):
        names = self.by_name()
        s = {"cores": [], "gpu": None, "dimms": [], "nvme": None, "power": None, "cores_w": None,
             "throttler": None, "cpu_mhz": None, "gpu_mhz": None, "gpu_busy": None, "vcn_busy": None,
             "metrics": False}
        tctl = None
        for d in names.get("k10temp", [])[:1]:
            tctl = read_milli(os.path.join(d, "temp1_input"))
        for d in names.get("amdgpu", [])[:1]:
            s["gpu"] = read_milli(os.path.join(d, "temp1_input"))
            micro = read_text(os.path.join(d, "power1_input"))
            if micro and micro.isdigit():
                s["power"] = int(micro) / 1e6
            hz = read_text(os.path.join(d, "freq1_input"))
            if hz and hz.isdigit():
                s["gpu_mhz"] = int(hz) / 1e6
            for key, name in (("gpu_busy", "gpu_busy_percent"), ("vcn_busy", "vcn_busy_percent")):
                v = read_text(os.path.join(d, "device", name))
                if v and v.isdigit():
                    s[key] = int(v)
            try:
                with open(os.path.join(d, "device", "gpu_metrics"), "rb") as f:
                    metrics = parse_gpu_metrics(f.read())
            except OSError:
                metrics = None
            if metrics:
                s["metrics"] = True
                s["cores"] = metrics["cores"]
                s["throttler"] = metrics["throttler"]
                s["cores_w"] = metrics["cores_w"]
                if metrics["power"] is not None:
                    s["power"] = metrics["power"]
        for d in names.get("spd5118", []):
            s["dimms"].append(read_milli(os.path.join(d, "temp1_input")))
        for d in names.get("nvme", [])[:1]:
            s["nvme"] = read_milli(os.path.join(d, "temp1_input"))
        khz = []
        for path in glob.glob(self.cpufreq):
            v = read_text(path)
            if v and v.isdigit():
                khz.append(int(v))
        if khz:
            s["cpu_mhz"] = sum(khz) / len(khz) / 1000.0
        # The hottest point of the chip: the cores of gpu_metrics, and Tctl
        # (which carries no offset on this SoC) when the table is not there.
        chip = [v for v in s["cores"] + [tctl] if v is not None]
        s["hot"] = max(chip) if chip else None
        live = [v for v in s["dimms"] if v is not None]
        s["dimm"] = max(live) if live else None
        return s


class Debounce:
    """True once the test has held STOP_SAMPLES samples in a row. A missing
    value breaks the row."""

    def __init__(self):
        self.row = 0

    def feed(self, over):
        self.row = self.row + 1 if over else 0
        return self.row >= STOP_SAMPLES


def over_limit(sample, limits):
    """-> the parts at or over their own limit in this sample."""
    parts = []
    for value, lim in zip(sample["dimms"], limits["dimms"]):
        if value is not None and value >= lim["crit"]:
            parts.append("dimm")
            break
    if sample["nvme"] is not None and limits["nvme"] is not None and sample["nvme"] >= limits["nvme"]:
        parts.append("nvme")
    if sample["hot"] is not None and sample["hot"] >= CHIP_LIMIT_C:
        parts.append("chip")
    return parts


def released(sample, limits, part):
    """True once the held part is HOLD_RELEASE_C under its limit (a part that
    stopped answering releases too: its stop cannot be watched)."""
    if part == "dimm":
        pairs = [(v, lim["crit"]) for v, lim in zip(sample["dimms"], limits["dimms"]) if v is not None]
        return all(v <= crit - HOLD_RELEASE_C for v, crit in pairs)
    if part == "nvme":
        return sample["nvme"] is None or limits["nvme"] is None or sample["nvme"] <= limits["nvme"] - HOLD_RELEASE_C
    return False  # the chip: a fault, held for the rest of the session


# --- the summary of a run ------------------------------------------------------
def mean(values):
    values = [v for v in values if v is not None]
    return sum(values) / len(values) if values else None


def window(rows, start, end):
    return [r for r in rows if start <= r["t"] < end]


def phase_summary(rows, limits):
    """One phase's rows -> its summary. Durations are sums of the measured
    time between samples (dt), never counts of lines: a sample can be late."""
    if not rows:
        return {"seconds": 0}
    end = rows[-1]["t"] + 1e-6
    out = {"seconds": round(rows[-1]["t"] - rows[0]["t"] + rows[0]["dt"], 1)}
    for key in ("hot", "dimm", "nvme", "power"):
        last = mean(r[key] for r in window(rows, end - 60, end))
        before = mean(r[key] for r in window(rows, end - 300, end - 240))
        values = [r[key] for r in rows if r[key] is not None]
        out[key] = {
            "last_minute": None if last is None else round(last, 2),
            "max": max(values) if values else None,
            # How far from settled the phase still was: the last minute against
            # the minute five minutes before its end.
            "rise_5min": None if last is None or before is None else round(last - before, 2),
        }
    known = [r for r in rows if r["throttler"] is not None]
    out["thermal_seconds"] = round(sum(r["dt"] for r in known if r["throttler"] & THERMAL_BITS), 1)
    out["power_cap_seconds"] = round(sum(r["dt"] for r in known if r["throttler"] & POWER_BITS), 1)
    out["no_limiter_seconds"] = round(sum(r["dt"] for r in known if not r["throttler"]), 1)
    out["throttler_seconds"] = round(sum(r["dt"] for r in known), 1)
    onsets, was = 0, False
    for r in known:
        now = bool(r["throttler"] & THERMAL_BITS)
        onsets += now and not was
        was = now
    out["thermal_onsets"] = onsets
    for name in ("max", "crit"):
        total = 0.0
        for r in rows:
            pairs = [(v, lim[name]) for v, lim in zip(r["dimms"], limits["dimms"]) if v is not None and lim[name] is not None]
            if any(v >= lim for v, lim in pairs):
                total += r["dt"]
        out[f"dimm_over_{name}_seconds"] = round(total, 1)
    return out


# --- the QR text ---------------------------------------------------------------
def code(value):
    if value is None:
        value = MISSING
    value = int(max(0, min(CLAMP, value))) if value != MISSING else MISSING
    return ALPHABET[value // len(ALPHABET)] + ALPHABET[value % len(ALPHABET)]


def temp_code(c):
    """0.1 C from -20 C."""
    return None if c is None else round((c + 20) * 10)


def unit_for(values, steps=1800):
    """The step of a series whose range no one can know beforehand (a rate):
    the smallest whole step that keeps this run's largest value in range. It
    travels in the header, so the decoder follows."""
    top = max([v for v in values if v is not None] or [0])
    return max(1, -(-int(top + 0.999) // steps))


def points(rows, started, interval=POINT_SECONDS):
    """A run's rows -> one point every interval seconds from its start."""
    if not rows:
        return []
    count = int((rows[-1]["t"] - started) // interval) + 1
    # A last stretch of under half an interval is no point of its own
    # (samples run a little late, so an hour is a moment over its length): it
    # joins the point before it. Its rows are never left out, because a stop
    # ends a run on the very readings that explain it.
    if count > 1 and rows[-1]["t"] - (started + (count - 1) * interval) < interval / 2:
        count -= 1
    out = []
    for k in range(count):
        end = float("inf") if k == count - 1 else started + (k + 1) * interval
        part = window(rows, started + k * interval, end)
        known = [r for r in part if r["throttler"] is not None]
        hot = [r["hot"] for r in part if r["hot"] is not None]
        # A rate is over the seconds that have a count: the first seconds of
        # a phase have none while its page loads, and are not zeros.
        def rate(key):
            counted = [r for r in part if r[key] is not None]
            span = sum(r["dt"] for r in counted)
            return None if not span else sum(r[key] for r in counted) / span
        out.append({
            "hot": mean(r["hot"] for r in part),
            # The maximum as well: a chip held at its limit swings within
            # seconds, and a mean hides that.
            "hot_max": max(hot) if hot else None,
            "dimm": mean(r["dimm"] for r in part),
            "nvme": mean(r["nvme"] for r in part),
            "power": mean(r["power"] for r in part),
            # (See THERMAL_BITS: on the firmware measured the thermal count
            # stays 0 even while the chip is thermally limited.)
            # Seconds of the point with a thermal bit set, and with a power
            # cap set: when a unit reaches its limit and how often, not only
            # for how long in all.
            "thermal": None if not known else min(15, round(sum(r["dt"] for r in known if r["throttler"] & THERMAL_BITS))),
            "cap": None if not known else min(15, round(sum(r["dt"] for r in known if r["throttler"] & POWER_BITS))),
            "frames": rate("frames"),
            "loops": rate("loops"),
        })
    return out


def version_parts(version):
    m = re.match(r"^(\d+)\.(\d+)\.(\d+)", version or "")
    return [int(g) for g in m.groups()] if m else [None, None, None]


def bios_date_parts(text):
    """DMI's MM/DD/YYYY -> [years after 2000, month, day]. The SoC's power
    and thermal limits are BIOS settings, so the server must be able to tell
    records of one BIOS from another's; a date is a number, a version is not."""
    m = re.match(r"^(\d{2})/(\d{2})/(\d{4})$", text or "")
    if not m:
        return [None, None, None]
    year, month, day = int(m.group(3)), int(m.group(1)), int(m.group(2))
    # A board that reports no real date (00/00/0000) has none: the decoder
    # refuses a date that cannot be, and the whole record with it.
    if not (2000 <= year <= 2099 and 1 <= month <= 12 and 1 <= day <= 31):
        return [None, None, None]
    return [year - 2000, month, day]


def qr_text(record, pts):
    """A run's record and its points -> the whole QR text.

    The header (fixed part, then one group per phase, then a count of stops
    and one group per stop, so a decoder knows where the series begin), then
    each series in SERIES order, every point of one before the next. What a
    decoder can work out from the series (means, maxima, seconds at a limit)
    is not repeated here; thermal-<run>.json on the unit has it to the second.
    """
    frames_unit = unit_for([p["frames"] * 100 if p["frames"] is not None else None for p in pts])
    loops_unit = unit_for([p["loops"] for p in pts])
    start = record["start"]
    lim = record["limits"]
    dimm = lim["dimms"][0] if lim["dimms"] else {"max": None, "crit": None}
    head = [QR_FORMAT, record["load_version"], POINT_SECONDS, len(SERIES), len(pts),
            *version_parts(record["version"]), *bios_date_parts(record["bios_date"]), ENDED.index(record["ended"]),
            temp_code(start["hot"]), temp_code(start["dimm"]), temp_code(start["nvme"]),
            start["uptime"] // 10, None if start["since_last_run"] is None else start["since_last_run"] // 10,
            record["brightness"], temp_code(dimm["max"]), temp_code(dimm["crit"]), temp_code(lim["nvme"]),
            1 if record["gpu_metrics"] else 0, frames_unit, loops_unit, len(record["phases"])]
    for ph in record["phases"]:
        head += [ph["planned"] // 10, round(ph["seconds"] / 10), PHASE_STATES.index(ph["state"])]
    head.append(len(record["stops"]))
    for st in record["stops"]:
        head += [PARTS.index(st["part"]), st["phase"], round(st["second"] / 10)]
    text = "".join(code(v) for v in head)

    def series(name):
        if name in ("hot", "hot_max", "dimm", "nvme"):
            return [temp_code(p[name]) for p in pts]
        if name == "power":       # 0.05 W, to 92 W: the cap is a firmware setting, not ours to assume
            return [None if p["power"] is None else round(p["power"] * 20) for p in pts]
        if name == "limiter":
            return [None if p["thermal"] is None else p["thermal"] * 16 + p["cap"] for p in pts]
        if name == "frames":      # frames a second, in steps of frames_unit hundredths
            return [None if p["frames"] is None else round(p["frames"] * 100 / frames_unit) for p in pts]
        return [None if p["loops"] is None else round(p["loops"] / loops_unit) for p in pts]

    for name in SERIES:
        text += "".join(code(v) for v in series(name))
    return text


def pages_of(text):
    return [text[i:i + PAGE_PAYLOAD] for i in range(0, len(text), PAGE_PAYLOAD)] or [""]


# --- the sampler -----------------------------------------------------------------
class Sampler:
    def __init__(self, args, sensors, clock=None):
        self.a = args
        self.sensors = sensors
        self.clock = clock or self.uptime
        self.limits = sensors.limits()
        self.bad = []                 # latched reasons, for the rest of the session
        self.hold = None              # the part a stop holds the load for
        self.stop = {p: Debounce() for p in PARTS}
        self.run = None
        self.ended = set()            # runs begun this session: none is begun twice
        self.records = self.newest_on_disk()   # kind -> the run its item shows
        self.last_end = None
        self.last_t = None
        self.minute = None
        self.csv = None
        self.synced = 0.0

    def uptime(self):
        try:
            with open(self.a.uptime, encoding="ascii") as f:
                return float(f.read().split()[0])
        except (OSError, ValueError, IndexError):
            return time.monotonic()

    # -- what the page and the script left for us --
    def wanted(self, now):
        """The run the page wants now: (fresh, id or None, its kind).

        The page states what it wants, it does not send commands: every
        /state report (on each change of screen and every 5 s) carries the
        run of the measured item showing and its kind, or none, and
        ff1-burnin-server.py writes the latest to
        RUN_DIR/thermal.want. Only the latest matters, so reports that
        overwrite each other, arrive within one tick or arrive out of order
        lose nothing: the next one says it again. Start and stop commands in
        files of their own did lose each other (PR #577 review F3, F4)."""
        text = read_text(os.path.join(self.a.run_dir, "thermal.want"))
        try:
            run_id, kind, at = text.split()
            if not 0 <= now - float(at) < REPORT_FRESH:
                return False, None, None
            if not re.fullmatch(r"[a-z0-9]{6}", run_id) or kind not in KINDS:
                return True, None, None
            return True, run_id, kind
        except (AttributeError, ValueError):
            return False, None, None

    def screen(self, now):
        text = read_text(os.path.join(self.a.run_dir, "screen"))
        try:
            name, at = text.split()
            return name if 0 <= now - float(at) < REPORT_FRESH else None
        except (AttributeError, ValueError):
            return None

    def load_report(self, now):
        """The load page's counters since its start (it posts them every
        second), or None when there is no fresh report of this run and
        this phase. The phase is the page's own: for a moment after a phase
        changes the page of the one before is still posting, and its work
        must not be counted in the new phase."""
        text = read_text(os.path.join(self.a.run_dir, "thermal.report"))
        try:
            run, phase, frames, loops, clip, lost, at = text.split()
            current = self.run["phases"][self.run["phase"]]["name"]
            if run != self.run["id"] or phase != current or not 0 <= now - float(at) < REPORT_FRESH:
                return None
            return {"frames": int(frames), "loops": int(loops), "clip": int(clip), "lost": lost == "1", "at": float(at)}
        except (AttributeError, ValueError):
            return None

    def latch(self, reason):
        key = re.sub(r"[0-9.]+", "#", reason)
        if all(re.sub(r"[0-9.]+", "#", b) != key for b in self.bad):
            self.bad.append(reason)

    # -- a run --
    def begin(self, run_id, kind, now, sample):
        self.ended.add(run_id)
        self.run = {
            "id": run_id, "kind": kind, "started": now, "phase": 0, "phase_started": now, "rows": [],
            "seen": now, "counters": None, "advance": {}, "stops": [],
            "phases": [{"name": n, "planned": s, "state": "not-reached", "seconds": 0} for n, s in self.a.phases.get(kind, KINDS[kind])],
            "start": {"hot": sample["hot"], "dimm": sample["dimm"], "nvme": sample["nvme"], "uptime": int(now),
                      "since_last_run": None if self.last_end is None else int(now - self.last_end)},
        }
        self.enter_phase(now)

    def enter_phase(self, now):
        """Start the phase at run["phase"], skipping what cannot be run."""
        run = self.run
        while run["phase"] < len(run["phases"]):
            ph = run["phases"][run["phase"]]
            # No DIMM sensor: the memory phase is built to heat the part that
            # would then be unwatched, so it is skipped and recorded as such.
            if ph["name"] == "memory" and not self.limits["dimms"]:
                ph["state"] = "skipped"
                run["phase"] += 1
                continue
            ph["state"] = "cut"       # until it ends by itself
            run["phase_started"] = now
            run["advance"] = {layer: now for layer in LAYERS.get(ph["name"], ())}
            run["counters"] = None    # the new phase's page counts from its own start
            run["seen"] = now         # and has its own 15 s to post its first report
            for d in self.stop.values():
                d.row = 0
            return
        self.end("complete", now)

    def close_phase(self, state, now):
        run = self.run
        ph = run["phases"][run["phase"]]
        ph["state"] = state
        ph["seconds"] = round(now - run["phase_started"], 1)
        run["phase"] += 1
        self.save_record(run, None, now)

    def end(self, how, now):
        run = self.run
        if run["phase"] < len(run["phases"]):
            ph = run["phases"][run["phase"]]
            ph["seconds"] = round(now - run["phase_started"], 1)
        self.save_record(run, how, now)
        self.run = None
        self.last_end = now
        # The session folder goes to the results stick now, so the stick holds
        # the record without the unit checks being run again. The main loop
        # of ff1-burnin.sh does the copy: one mount point, one at a time.
        try:
            write_whole(os.path.join(self.a.run_dir, "copy.request"), "thermal\n")
        except OSError:
            pass

    def save_record(self, run, ended, now):
        """thermal-<run>.json: rewritten when each phase ends and when the
        run ends, so a finished hour followed by a power pull at any later
        time has its whole summary on disk."""
        rows = run["rows"]
        record = {
            "run": run["id"].upper(), "session": os.path.basename(self.a.results),
            "kind": run["kind"],
            "version": self.a.version, "load_version": self.a.load_versions[run["kind"]], "kernel": self.a.kernel,
            "bios": self.a.bios, "bios_date": self.a.bios_date,
            "gpu_metrics": any(r["metrics"] for r in rows), "brightness": self.a.brightness,
            "limits": self.limits, "chip_limit": CHIP_LIMIT_C,
            "start": run["start"], "ended": ended or "shutdown", "seconds": round(now - run["started"], 1),
            "complete": ended == "complete" and all(p["state"] in ("ran", "skipped", "stopped") for p in run["phases"]),
            "stops": run["stops"], "phases": [],
        }
        for k, ph in enumerate(run["phases"]):
            record["phases"].append({**ph, "summary": phase_summary([r for r in rows if r["phase"] == k], self.limits)})
        pts = points(rows, run["started"])
        record["qr"] = pages_of(qr_text(record, pts))
        try:
            write_whole(os.path.join(self.a.results, f"thermal-{record['run']}.json"), json.dumps(record, indent=1) + "\n")
        except OSError:
            pass
        if ended and self.better(record, self.records.get(record["kind"])):
            self.records[record["kind"]] = record

    @staticmethod
    def better(new, old):
        """Which run of a kind its item shows: the newest complete run; when there is
        none, the newest that recorded at least a minute. A second run started
        by a stray Enter and ended two minutes later does not take the place
        of a finished hour. A run the chip stop ended does: it is the one
        fault the unit itself declares, and it must leave the unit by QR
        even when an older clean hour is on disk."""
        if new["seconds"] < MIN_RECORD_SECONDS:
            return False
        return old is None or new["complete"] or not old["complete"] or new["ended"] == "chip"

    def newest_on_disk(self):
        """A unit aged, moved and powered on again still shows its record: it
        is in an older session folder, and says when it ran."""
        found = []
        for path in glob.glob(os.path.join(self.a.log_root, "*", "thermal-*.json")):
            try:
                with open(path, encoding="utf-8") as f:
                    record = json.load(f)
                # Every field publish() reads, so a record of another
                # schema is passed over and cannot stop the sampler.
                if any(k not in record for k in ("run", "qr", "complete", "ended", "seconds", "session", "stops", "phases")):
                    continue
                if not isinstance(record["qr"], list):
                    continue
                # Oldest first: session folders are named by their start
                # time, and within one the uptime at the run's start orders
                # the runs. Never the file name, which is a random run id.
                found.append(((str(record["session"]), float(record["start"]["uptime"])), record))
            except (OSError, ValueError, KeyError, TypeError):
                continue
        best = {}
        for _, record in sorted(found, key=lambda item: item[0]):
            # A record made before there were kinds is the stress test's:
            # it was the only measured load.
            kind = record.setdefault("kind", "stress")
            if kind in KINDS and self.better(record, best.get(kind)):
                best[kind] = record
        return best

    # -- one second --
    def tick(self):
        now = self.clock()
        dt = 1.0 if self.last_t is None else max(0.0, min(5.0, now - self.last_t))
        self.last_t = now
        sample = self.sensors.sample()
        screen = self.screen(now)

        # The run follows what the page wants. A fresh report that names no
        # run, or another one, ends this one (its item was left). A report
        # gone stale ends nothing here: the load page's own silence does,
        # as a fault. A run is begun once: when its hour is over the page
        # still names it, and it must not start again.
        fresh, want, kind = self.wanted(now)
        if self.run and fresh and want != self.run["id"]:
            self.end("key", now)
        if want and not self.run and want not in self.ended and self.hold != "chip":
            self.begin(want, kind, now, sample)

        over = over_limit(sample, self.limits)
        fired = [p for p in PARTS if self.stop[p].feed(p in over)]
        if "chip" in fired and self.hold != "chip":
            self.latch(f"chip {sample['hot']:.0f} C, over its limit")
            self.hold = "chip"
            if self.run:
                run = self.run
                run["stops"].append({"part": "chip", "phase": run["phase"], "second": round(now - run["started"])})
                # The reading that fired the stop belongs in the record: it
                # is the run's last row, written before the run is closed.
                row = {**sample, "t": now, "dt": dt, "phase": run["phase"], "frames": None, "loops": None, "clip": None}
                run["rows"].append(row)
                self.write_csv(run, run["phases"][run["phase"]], row, now)
                self.end("chip", now)

        if self.run:
            self.tick_run(now, dt, sample, fired)
        else:
            self.tick_idle(now, sample, screen, fired)
        self.publish(now)

    def tick_run(self, now, dt, sample, fired):
        run = self.run
        # A phase is [start, start + planned): the second that completes it
        # opens the next one, so no sample is counted in two phases.
        if now - run["phase_started"] >= run["phases"][run["phase"]]["planned"]:
            self.close_phase("ran", now)
            self.enter_phase(now)
            if not self.run:
                return None
        ph = run["phases"][run["phase"]]
        report = self.load_report(now)
        if report:
            run["seen"] = report["at"]
        elif now - run["seen"] >= REPORT_FRESH:
            # The load page is gone. Latched here and not left to the
            # browser-restart count: a frame that stopped posting while the
            # browser lives would otherwise drop the run under a green dot.
            self.latch("thermal load stopped: no report")
            return self.end("restart", now)
        delta = {"frames": None, "loops": None, "clip": None}
        if report and run["counters"]:
            for key in delta:
                step = report[key] - run["counters"][key]
                delta[key] = step if step >= 0 else None   # a reloaded load page counts from 0 again
        if report:
            run["counters"] = report
            if report["lost"]:
                self.latch("thermal load: GPU context lost")
        for layer in LAYERS.get(ph["name"], ()):
            if delta[layer]:
                run["advance"][layer] = now
            elif now - run["advance"][layer] >= LOAD_SILENT_SECONDS:
                gpu_busy = mean(r["gpu_busy"] for r in window(run["rows"], now - LOAD_SILENT_SECONDS, now + 1))
                if layer != "frames" or (gpu_busy is not None and gpu_busy < GPU_IDLE_PERCENT):
                    self.latch(f"thermal load stopped: no {layer} in {ph['name']}")
        if ph["name"] in GPU_WITNESSED and now - run["phase_started"] >= LOAD_SILENT_SECONDS:
            gpu_busy = mean(r["gpu_busy"] for r in window(run["rows"], now - LOAD_SILENT_SECONDS, now + 1))
            if gpu_busy is not None and gpu_busy < GPU_IDLE_PERCENT:
                self.latch(f"thermal load stopped: the GPU is idle in {ph['name']}")
        row = {**sample, "t": now, "dt": dt, "phase": run["phase"], **delta}
        run["rows"].append(row)
        self.write_csv(run, ph, row, now)

        stopped = [p for p in fired if p != "chip"] if ph["name"] in LOADED else []
        if stopped:
            run["stops"].append({"part": stopped[0], "phase": run["phase"], "second": round(now - run["started"])})
            self.close_phase("stopped", now)
            self.enter_phase(now)
        return None

    def tick_idle(self, now, sample, screen, fired):
        """Outside a run the stops still hold on every aging screen: boot
        aging and item 9's loop. What that loop does to a unit
        in its enclosure was never measured, and a unit may be left on it
        overnight. The load stops until the part is well under its limit."""
        aging = screen in AGING_SCREENS
        if self.hold and self.hold != "chip" and released(sample, self.limits, self.hold):
            self.hold = None
        if aging and not self.hold:
            for part in fired:
                if part != "chip":
                    self.hold = part
                    self.minute_line(now, sample, f"stop:{part}")
                    break
        if not aging:
            self.minute = None
            return
        m = self.minute or {"at": now, "hot": None, "dimm": None, "nvme": None, "power": None}
        for key in ("hot", "dimm", "nvme", "power"):
            if sample[key] is not None and (m[key] is None or sample[key] > m[key]):
                m[key] = sample[key]
        self.minute = m
        if now - m["at"] >= 60:
            self.minute_line(now, m, self.hold or "")
            self.minute = None

    def minute_line(self, now, values, note):
        """One line a minute while an aging screen shows outside a run: the
        maxima of that minute. A day is about 100 kB."""
        path = os.path.join(self.a.results, "thermal-minutes.csv")
        try:
            new = not os.path.exists(path)
            with open(path, "a", encoding="ascii") as f:
                if new:
                    f.write("uptime,hot_max,dimm_max,nvme_max,soc_w_max,note\n")
                f.write(",".join([f"{now:.0f}", *(fmt(values.get(k)) for k in ("hot", "dimm", "nvme", "power")), note]) + "\n")
        except OSError:
            pass

    def write_csv(self, run, ph, row, now):
        try:
            if self.csv is None:
                path = os.path.join(self.a.results, "thermal.csv")
                new = not os.path.exists(path)
                self.csv = open(path, "a", encoding="ascii")  # noqa: SIM115 (kept open for the session)
                if new:
                    self.csv.write("uptime,run,phase,phase_s,hot," + ",".join(f"core{k}" for k in range(8)) +
                                   ",gpu,dimm0,dimm1,nvme,soc_w,cores_w,throttler,cpu_mhz,gpu_mhz,gpu_busy,vcn_busy,frames,loops,clip\n")
            cores = (row["cores"] + [None] * 8)[:8]
            dimms = (row["dimms"] + [None, None])[:2]
            thr = "" if row["throttler"] is None else f"0x{row['throttler']:x}"
            cells = [f"{now:.2f}", run["id"].upper(), ph["name"], f"{now - run['phase_started']:.0f}", fmt(row["hot"]),
                     *(fmt(c) for c in cores), fmt(row["gpu"]), *(fmt(d) for d in dimms), fmt(row["nvme"]),
                     fmt(row["power"]), fmt(row["cores_w"]), thr, fmt(row["cpu_mhz"], 0), fmt(row["gpu_mhz"], 0),
                     fmt(row["gpu_busy"], 0), fmt(row["vcn_busy"], 0), fmt(row["frames"], 0), fmt(row["loops"], 0), fmt(row["clip"], 0)]
            self.csv.write(",".join(cells) + "\n")
            self.csv.flush()
            if now - self.synced >= SYNC_SECONDS:
                os.fsync(self.csv.fileno())
                self.synced = now
        except OSError:
            self.csv = None

    def publish(self, now):
        """WWW/thermal.json, every second, whatever the screen. `at` moves
        even when nothing else does, so the page can tell a live sampler from
        a dead one; `hold` and `bad` are always there; `run` while one is
        going; `records` holds, by kind, the run that kind's item shows."""
        out = {"at": round(now, 1), "session": os.path.basename(self.a.results), "hold": self.hold,
               "bad": self.bad, "run": None, "records": {}}
        if self.run:
            ph = self.run["phases"][self.run["phase"]]
            out["run"] = {"id": self.run["id"], "kind": self.run["kind"], "phase": ph["name"],
                          "left": max(0, round(ph["planned"] - (now - self.run["phase_started"]))),
                          "elapsed": round(now - self.run["started"])}
        for kind, r in self.records.items():
            out["records"][kind] = {"run": r["run"], "pages": r["qr"], "complete": r["complete"], "ended": r["ended"],
                                    "seconds": r["seconds"], "session": r["session"],
                                    "stops": [s["part"] for s in r["stops"]],
                                    "omitted": [p["name"] for p in r["phases"] if p["state"] == "skipped"]}
        try:
            write_whole(os.path.join(self.a.www, "thermal.json"), json.dumps(out))
        except OSError:
            pass


def fmt(value, digits=1):
    return "" if value is None else f"{value:.{digits}f}"


def parse_phases(text):
    """--phases: "<kind>:<phase>=<seconds>,..." for a bench run with other
    lengths than KINDS."""
    kind, _, rest = text.partition(":")
    if kind not in KINDS:
        raise argparse.ArgumentTypeError(f"unknown kind {kind!r}")
    return kind, tuple((name, int(seconds)) for name, seconds in (part.split("=") for part in rest.split(",")))


def parse_load_versions(text):
    """--load-versions: "stress=1,artwork=2", one for every kind."""
    out = {kind: int(version) for kind, version in (part.split("=") for part in text.split(","))}
    if set(out) != set(KINDS):
        raise argparse.ArgumentTypeError(f"needs a version for each of {', '.join(KINDS)}")
    return out


def brightness_percent(path):
    """The panel's brightness as the unit checks left it, in percent, from
    their "ship:" line. The backlight heats the same box as the board."""
    m = re.search(r"ship: brightness (\d+) of \d+ \(max (\d+)", read_text(path) or "")
    return round(int(m.group(1)) * 100 / int(m.group(2))) if m and int(m.group(2)) else None


def main():
    p = argparse.ArgumentParser()
    p.add_argument("--run-dir", required=True)
    p.add_argument("--www", required=True)
    p.add_argument("--results", required=True, help="the session folder")
    p.add_argument("--log-root", required=True, help="where every session folder is")
    p.add_argument("--version", default="")
    p.add_argument("--load-versions", type=parse_load_versions, required=True, help="burnin.js LOAD_VERSIONS")
    p.add_argument("--hwmon", default="/sys/class/hwmon")
    p.add_argument("--cpufreq", default="/sys/devices/system/cpu/cpu[0-9]*/cpufreq/scaling_cur_freq")
    p.add_argument("--uptime", default="/proc/uptime")
    p.add_argument("--phases", type=parse_phases, action="append", default=[])
    a = p.parse_args()
    a.phases = dict(a.phases)
    a.kernel = os.uname().release
    # The SoC's power and thermal limits are BIOS settings: a record is only
    # comparable with records of the same BIOS.
    a.bios = read_text("/sys/class/dmi/id/bios_version")
    a.bios_date = read_text("/sys/class/dmi/id/bios_date")
    a.brightness = brightness_percent(os.path.join(a.results, "ship-settings.log"))
    sampler = Sampler(a, Sensors(a.hwmon, a.cpufreq))
    # Paced on the monotonic clock: the wall clock may be stepped on this boot.
    due = time.monotonic()
    said = None
    while True:
        try:
            sampler.tick()
        except Exception as e:  # noqa: BLE001 (a sampler that dies leaves the unit unwatched)
            # Once per kind of error: the same one every second for days
            # would fill the log.
            if repr(e) != said:
                said = repr(e)
                print(f"ff1-thermal: {said}", file=sys.stderr, flush=True)
        due += 1.0
        time.sleep(max(0.0, due - time.monotonic()))
        if time.monotonic() - due > 5:
            due = time.monotonic()


if __name__ == "__main__":
    main()
