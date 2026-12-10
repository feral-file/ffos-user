// burnin.js: the logic of the factory test page (index.html), kept free of
// the DOM so scripts/test-ff1-burnin.sh can run it in node. One boot entry
// opens the page (docs/plans/factory-test-menu.md): the device QR, ten minutes
// of aging, then a menu of eleven tests that all return to the menu.
//
// The page is served by ff1-burnin.sh's loopback HTTP server, next to
// /status.json, which the script rewrites every few seconds: the unit-check
// results, the aging total, and the system sample (temperatures, kernel
// errors, adapters, Chromium restarts). The page adds what only it can
// measure: frame rate per segment and the video's dropped frames. Everything
// here is a pure function of its arguments.
'use strict';

// "Aging" is this load loop, in a new random order each round (boot aging
// and menu item 9). slides is the display-check page's assembly set, whose
// slide lengths sum to SLIDES_SECONDS (the test pins the sum).
const SLIDES_SECONDS = 102;
// ready is a selector that matches in the segment's document only once its
// test content runs: the display-check page has put a slide on its stage,
// evolved has compiled its shaders and written the formula, p5 has made its
// canvas. An error page or a work that failed to start matches nothing.
const SEGMENTS = [
  { id: 'slides', seconds: SLIDES_SECONDS, src: '/display-check/index.html', ready: '#stage > *', judged: true },
  { id: 'evolved', seconds: 60, src: '/burnin/load/evolved/index.html', ready: '#overlay:not(:empty)', judged: false },
  { id: 'uneasy', seconds: 60, src: '/burnin/load/uneasy-dream/index.html', ready: 'canvas', judged: false },
  { id: 'video', seconds: 60, video: '/burnin/load/clip-4096sq30-hevc10.mp4', judged: true },
];
// A segment that is not ready, or a clip that has not started playing, within
// this long is a failure; the loop moves on to the next segment.
const START_SECONDS = 15;
const CLIP_FPS = 30;          // the clip's frame rate (4096 × 4096 at 30 fps decodes as many pixels a second as 4K at 60)
const REFRESH_SECONDS = 8;    // the panel rate is measured for this long on a still card (the QR, the menu)
const WARMUP_SECONDS = 3;     // frames of a segment's first seconds are not judged

// Red, once any of these is crossed, for the rest of this boot. No
// temperature is among them: what a unit's temperatures should be is not
// known until units have been measured, so the unit records them
// (ff1-thermal.py) and the records server is where a standard will be set.
// The parts are still protected, by that sampler's stops. The WebGL
// works are GPU-bound at 4K and may run below the panel rate on a healthy
// unit, so their frame rate is shown but never judged (judged: false above).
const LIMITS = {
  minFps: 50,            // slides and video, until the panel rate is measured
  minShare: 0.83,        // slides and video: share of the panel rate (50 of 60, 25 of 30)
  maxDropShare: 0.01,    // video: dropped / decoded frames, per pass
  staleSeconds: 90,      // status.json older than this: the sampler stopped
};

function emptyStats() {
  return { fps: {}, dropped: 0, decoded: 0, bad: [], refresh: null };
}

// withRefresh(stats, fps) -> stats judged against the panel's own rate,
// measured on a still card (a station at 4K@30 or 50 Hz would otherwise read
// red on every healthy unit).
function withRefresh(stats, fps) {
  return fps > 0 ? { ...stats, refresh: fps } : stats;
}

function minFps(stats) {
  return stats.refresh ? stats.refresh * LIMITS.minShare : LIMITS.minFps;
}

// recordSegment(stats, id, frames, seconds, judged) -> stats with the
// segment's average frame rate folded in (the worst pass is kept).
function recordSegment(stats, id, frames, seconds, judged) {
  const fps = seconds > 0 ? frames / seconds : 0;
  const prev = stats.fps[id];
  const out = { ...stats, fps: { ...stats.fps, [id]: prev === undefined ? fps : Math.min(prev, fps) } };
  if (judged && fps < minFps(stats)) out.bad = addBad(out.bad, `${id} ${fps.toFixed(1)} fps`);
  return out;
}

// dropAllowance(stats) -> the share of the clip's frames that may drop. A
// panel slower than the clip cannot show every frame, and Chromium counts the
// ones it never showed as dropped (one in six of them at 25 Hz).
function dropAllowance(stats) {
  const r = stats.refresh;
  return LIMITS.maxDropShare + (r && r < CLIP_FPS ? 1 - r / CLIP_FPS : 0);
}

// recordVideo(stats, dropped, decoded) -> stats with one pass of the clip.
function recordVideo(stats, dropped, decoded) {
  const out = { ...stats, dropped: stats.dropped + dropped, decoded: stats.decoded + decoded };
  // Nothing decoded in a whole segment: the clip did not play at all.
  if (decoded === 0) out.bad = addBad(out.bad, 'video decoded 0 frames');
  else if (dropped / decoded > dropAllowance(stats)) {
    out.bad = addBad(out.bad, `video dropped ${dropped}/${decoded}`);
  }
  return out;
}

// shuffled(list, rand) -> a copy of list in random order (rand: () -> [0, 1)).
function shuffled(list, rand = Math.random) {
  const out = list.slice();
  for (let k = out.length - 1; k > 0; k--) {
    const m = Math.floor(rand() * (k + 1));
    [out[k], out[m]] = [out[m], out[k]];
  }
  return out;
}

// fail(stats, reason) -> stats with reason latched for the rest of the session.
function fail(stats, reason) {
  return { ...stats, bad: addBad(stats.bad, reason) };
}

// Staleness is measured on the page's monotonic clock: how long since a read
// last brought a new updated_at. Not wall time minus updated_at: timesyncd
// steps the clock on this boot, and a step of minutes or hours (an RTC kept
// in local time) would read as a stopped sampler on a healthy unit.
// trackFreshness(fresh, updatedAt, monoSeconds) -> fresh, restarted when
// updatedAt changed; staleFor(fresh, monoSeconds) -> seconds without change.
function trackFreshness(fresh, updatedAt, monoSeconds) {
  return updatedAt !== fresh.seen ? { seen: updatedAt, at: monoSeconds } : fresh;
}
function staleFor(fresh, monoSeconds) {
  return monoSeconds - fresh.at;
}

// latchStatus(stats, staleSeconds) -> stats with a stale status latched: a
// sampler that stopped and came back must stay on the record.
function latchStatus(stats, staleSeconds) {
  return staleSeconds > LIMITS.staleSeconds ? fail(stats, 'status sampler stopped') : stats;
}

// The latched reasons are a set: the same fault again (with other numbers)
// does not grow the list, and the first occurrence is kept.
function addBad(bad, reason) {
  const key = r => r.replace(/[0-9.\/]+/g, '#');
  return bad.some(r => key(r) === key(reason)) ? bad : bad.concat(reason);
}

// verdict(status, stats, staleSeconds) -> { ok, reasons }: red if anything has
// failed this session. This is the verdict of aging and of the system under
// it (frame rate, faults, adapters, and what the thermal sampler latched). The unit checks of menu
// item 7 are not part of it: their result has its own screen, a person ticks
// it, and a failed Wi-Fi reading must not turn a clean aging run red. status may be null (not read yet); staleSeconds is
// staleFor() of the reads so far (0 when unknown).
function verdict(status, stats, staleSeconds = 0, thermal = null) {
  const reasons = [...stats.bad];
  if (!status) return { ok: reasons.length === 0, reasons };
  const s = status.sys || {};
  if (s.kernel_errors > 0) reasons.push(`kernel errors ${s.kernel_errors}`);
  if (s.restarts > 0) reasons.push(`Chromium restarts ${s.restarts}`);
  if (s.wifi === 'lost') reasons.push('Wi-Fi adapter gone');
  if (s.bt === 'lost') reasons.push('Bluetooth adapter gone');
  if (staleSeconds > LIMITS.staleSeconds) reasons.push('status sampler stopped');
  // What only the thermal sampler can see (the chip past its limit, a load
  // that stopped): it latches them for the session and thermal.json carries
  // them on every screen, so they survive a browser restart.
  if (thermal && Array.isArray(thermal.bad)) reasons.push(...thermal.bad);
  const unique = [...new Set(reasons)];
  return { ok: unique.length === 0, reasons: unique };
}

// hms(seconds) -> "h:mm:ss" (hours not capped: a run can last days).
function hms(seconds) {
  const t = Math.max(0, Math.floor(seconds));
  const h = Math.floor(t / 3600), m = Math.floor(t / 60) % 60, s = t % 60;
  return `${h}:${String(m).padStart(2, '0')}:${String(s).padStart(2, '0')}`;
}

// The corner the status dot sits in for aging segment n: it moves every
// segment, so no pixel holds the same content for long.
const CORNERS = ['top-left', 'top-right', 'bottom-right', 'bottom-left'];
function cornerFor(pass) {
  return CORNERS[pass % CORNERS.length];
}

// The page's estimate of the unit's uptime: the sampled /proc/uptime plus
// the page's monotonic time since. advanceUptime(clock, sampled, mono) moves
// it on a read: only when the sampled value changed (the same file is read
// more than once between samples), and never backwards, so the running time
// on screen never repeats or reverses a second. uptimeAt(clock, mono) reads
// it (null while no sample has arrived).
function advanceUptime(clock, sampled, mono) {
  if (typeof sampled !== 'number') return clock;
  if (clock && clock.sampled === sampled) return clock;
  const est = uptimeAt(clock, mono);
  return { sampled, up: est === null ? sampled : Math.max(sampled, est), mono };
}
function uptimeAt(clock, mono) {
  return clock ? clock.up + (mono - clock.mono) : null;
}

// running(status, uptimeNow) -> seconds this session has run, on the monotonic
// uptime (null while unknown).
function running(status, uptimeNow) {
  if (!status || status.started_uptime === null || status.started_uptime === undefined || uptimeNow === null) return null;
  return Math.max(0, uptimeNow - status.started_uptime);
}

// --- the flow -----------------------------------------------------------------
// The menu. Numbers and names are the same as in the phone app
// (ff-factory-qc docs/spec.md §5.2): change both together.
const ITEMS = [
  { n: 1, en: 'White: edge light leak', zh: '白场：屏边漏光' },
  { n: 2, en: 'White: center point', zh: '白场：中心点亮度' },
  { n: 3, en: 'White: box', zh: '白场：方框' },
  { n: 4, en: 'White: nine points', zh: '白场：九点均匀度' },
  { n: 5, en: 'Black: light leak', zh: '黑场：漏光压白' },
  { n: 6, en: 'Black: box', zh: '黑场：方框' },
  { n: 7, en: 'Hardware test', zh: '硬件测试' },
  { n: 8, en: 'Black/gray loop', zh: '黑灰循环' },
  { n: 9, en: 'Aging', zh: '老化测试' },
  { n: 10, en: 'Stress test', zh: '压力测试' },
  { n: 11, en: 'Artwork load', zh: '作品负载测试' },
];
const HARDWARE_ITEM = 7, AGING_ITEM = 9, STRESS_ITEM = 10, ARTWORK_ITEM = 11;
// The two measured items and the kind of thermal run each asks the sampler
// for (ff1-thermal.py KINDS). Item 9 is plain playback and asks for none.
const RUN_KINDS = { [STRESS_ITEM]: 'stress', [ARTWORK_ITEM]: 'artwork' };
// The warm-up: the unit must have been on this long before the menu opens.
// It is counted from the start of the session, when the QR first shows, so
// the time a unit sits on the QR counts and boot aging only plays what is
// left. bootAgingLeft(seconds the session has run) -> seconds still to play.
const BOOT_AGING_SECONDS = 600;
function bootAgingLeft(sessionSeconds) {
  const run = typeof sessionSeconds === 'number' && sessionSeconds > 0 ? sessionSeconds : 0;
  return Math.max(0, BOOT_AGING_SECONDS - run);
}
// The one way past the warm-up: the letters of SKIP_WORD typed in order, on
// the QR or during boot aging. It is for whoever debugs a unit and is shown
// on no screen: the line must not skip the warm-up, since the panel readings
// that follow need a warm panel. typedAfter(typed, key) keeps the last keys;
// isSkip(typed) says whether they spell the word.
const SKIP_WORD = 'skip';
function typedAfter(typed, key) {
  if (typeof key !== 'string' || key.length !== 1) return '';
  return (typed + key.toLowerCase()).slice(-SKIP_WORD.length);
}
function isSkip(typed) {
  return typed === SKIP_WORD;
}
// The screens whose time counts as aging. ff1-burnin.sh keeps the same list
// (AGING_SCREENS); the test compares the two.
// A measured item loads the unit as aging does, so its time counts too.
const AGING_SCREENS = ['boot-aging', `item-${AGING_ITEM}`, `item-${STRESS_ITEM}`, `item-${ARTWORK_ITEM}`];

// initialState(status) -> where the page starts. A Chromium restart after
// boot aging goes back to the menu; before it, or with no status, to the QR.
function initialState(status) {
  return { screen: status && status.boot_aging_done ? 'menu' : 'qr', cursor: 1, busy: false };
}

// step(state, event) -> the next state; the same object when nothing changes.
//   { type: 'key', key, repeat, left }  a key went down; left is bootAgingLeft() now
//   { type: 'aged' }              the warm-up is over
//   { type: 'skip' }              SKIP_WORD was typed
//   { type: 'checks-done' }       the unit checks of the open hardware test ended
//   { type: 'run-over' }          the thermal run of the open measured item is over
// Rules a later edit must keep:
//   - a held key (auto-repeat) does nothing anywhere;
//   - no key leaves boot aging (only SKIP_WORD does), and none leaves the
//     hardware test while its checks run (busy): the brightness check must
//     put the panel back;
//   - the QR goes straight to the menu once the warm-up is already over;
//   - every item returns to the menu with the cursor on the next one;
//   - a measured item (RUN_KINDS) ends on its record, by a key or by itself
//     when its run is over, so a finished run waits there to be scanned.
function step(state, ev) {
  const menu = cursor => ({ screen: 'menu', cursor, busy: false });
  if (ev.type === 'aged') return state.screen === 'boot-aging' ? menu(1) : state;
  if (ev.type === 'checks-done') {
    return state.screen === `item-${HARDWARE_ITEM}` && state.busy ? { ...state, busy: false } : state;
  }
  if (ev.type === 'run-over') {
    const open = itemOf(state.screen);
    return RUN_KINDS[open] ? { ...state, screen: `record-${open}`, page: 0 } : state;
  }
  if (ev.type === 'skip') return state.screen === 'qr' || state.screen === 'boot-aging' ? menu(1) : state;
  if (ev.type !== 'key' || ev.repeat) return state;
  const s = state.screen;
  if (s === 'qr') return ev.left === 0 ? menu(1) : { ...state, screen: 'boot-aging' };
  if (s === 'boot-aging') return state;
  if (s === 'menu') {
    if (ev.key === 'ArrowUp') return state.cursor > 1 ? { ...state, cursor: state.cursor - 1 } : state;
    if (ev.key === 'ArrowDown') return state.cursor < ITEMS.length ? { ...state, cursor: state.cursor + 1 } : state;
    if (ev.key === 'Enter') return { ...state, screen: `item-${state.cursor}`, busy: state.cursor === HARDWARE_ITEM };
    return state;
  }
  if (s === 'aging-summary') return menu(Math.min(AGING_ITEM + 1, ITEMS.length));
  const shown = recordOf(s);
  if (shown !== null) {
    // Left and Right turn the pages of the thermal record's QR (ev.pages of
    // them); any other key leaves, as on every screen.
    const page = state.page || 0, pages = ev.pages || 0;
    if (ev.key === 'ArrowRight') return page + 1 < pages ? { ...state, page: page + 1 } : state;
    if (ev.key === 'ArrowLeft') return page > 0 ? { ...state, page: page - 1 } : state;
    return menu(Math.min(shown + 1, ITEMS.length));
  }
  const n = itemOf(s);
  if (n === null || state.busy) return state;
  if (n === AGING_ITEM) return { ...state, screen: 'aging-summary' };
  if (RUN_KINDS[n]) return { ...state, screen: `record-${n}`, page: 0 };
  return menu(Math.min(n + 1, ITEMS.length));
}

// itemOf('item-4') -> 4; null for any other screen.
function itemOf(screen) {
  const m = /^item-(\d{1,2})$/.exec(screen);
  return m && ITEMS.some(it => it.n === Number(m[1])) ? Number(m[1]) : null;
}
// recordOf('record-10') -> 10, the measured item whose record shows; null
// for any other screen.
function recordOf(screen) {
  const m = /^record-(\d{1,2})$/.exec(screen);
  return m && RUN_KINDS[Number(m[1])] ? Number(m[1]) : null;
}

// --- the patterns ---------------------------------------------------------------
// Fractions of the panel, so another panel needs no change. The two the bench
// may tune (plan R2, R3) are DIAMETER and LINE.
const GEOMETRY = {
  CENTERS: [0.1, 0.5, 0.9], // circle centers, of the width and of the height (the line's nine-point sheet)
  DIAMETER: 0.12,           // of the shorter side: the luminance meter's aperture
  ZONE: 0.8,                // the box: Zone A of FF Acceptance & Packing Spec §2
  LINE: 2,                  // px, circle outline and box line
  LABEL: 0.02,              // label height, of the shorter side
};

// pattern(n, width, height) -> what item n draws on a width × height panel, in
// panel pixels, or null for an item that is not a pattern (7 and up):
//   { bg, fg, line, labelPx,
//     circles: [{ label, cx, cy, r }],   r is the clear radius: the outline goes outside it
//     box: { x, y, w, h } | null }       the clear zone: the line goes just outside it
// A measured field carries no text; only the nine-point labels, under their circles.
function pattern(n, width, height) {
  const side = Math.min(width, height);
  const point = k => {
    const row = Math.floor(k / 3), col = k % 3;
    return {
      label: `P${k + 1}`,
      cx: Math.round(GEOMETRY.CENTERS[col] * width),
      cy: Math.round(GEOMETRY.CENTERS[row] * height),
      r: (GEOMETRY.DIAMETER * side) / 2,
    };
  };
  const zone = () => {
    const w = Math.round(GEOMETRY.ZONE * width), h = Math.round(GEOMETRY.ZONE * height);
    return { x: Math.round((width - w) / 2), y: Math.round((height - h) / 2), w, h };
  };
  const base = { line: GEOMETRY.LINE, labelPx: Math.round(GEOMETRY.LABEL * side), circles: [], box: null };
  const white = { ...base, bg: '#fff', fg: '#000' }, black = { ...base, bg: '#000', fg: '#fff' };
  switch (n) {
    case 1: return white;
    case 2: return { ...white, circles: [point(4)] };
    case 3: return { ...white, box: zone() };
    case 4: return { ...white, circles: [0, 1, 2, 3, 4, 5, 6, 7, 8].map(point) };
    case 5: return black;
    case 6: return { ...black, box: zone() };
    default: return null;
  }
}

// blackGrayAt(seconds) -> the field of item 8 that many seconds after it
// opened: black (0,0,0) 15 s, gray (128,128,128) 15 s, looping (FF Panel
// Check, acceptance spec §1).
const BLACK_GRAY_SECONDS = 15;
function blackGrayAt(seconds) {
  return Math.floor(Math.max(0, seconds) / BLACK_GRAY_SECONDS) % 2 === 0 ? 'rgb(0,0,0)' : 'rgb(128,128,128)';
}

// --- the two QR codes -----------------------------------------------------------
// Plain text, "|" separated, version first. The phone app parses exactly
// these (ff-factory-qc docs/spec.md §4) and refuses anything else, so the
// device ID's form is part of the contract: ffos auto-install.sh writes
// FF1- and 8 characters of 0-9 A-Z as the hostname. A unit whose hostname is
// not of that form (no MAC address at install) is told so on the QR screen.
const DEVICE_ID_RE = /^FF1-[0-9A-Z]{8}$/;
function idPayload(deviceId) {
  return `FFT1|id|${deviceId}`;
}
// The device ID lets the phone refuse a scan from the unit next to it.
function agingPayload(deviceId, totalSeconds) {
  return `FFT1|aging|${deviceId}|${Math.max(0, Math.floor(totalSeconds))}`;
}

// --- the measured items (menu items 10 and 11) ---------------------------------------
// Each is a run of phases, run and recorded by scripts/ff1-thermal.py, which
// owns the clock, the record and the protective stops (its KINDS has the
// phases and their lengths). The page asks for a run of the item's kind,
// shows the phase thermal.json names, and draws the QR pages of the record.
// Each phase's load is here.
//
// LOAD_VERSIONS goes into every record and is what tells the two kinds
// apart there (the QR has no other field for it): the two numbers must stay
// different, and each must be raised with any change to its load
// (PHASE_PARAMS and load/thermal/index.html for stress; ARTWORKS and the
// works' files for artwork), or records made under different loads would be
// compared as one. The records server names the phases by this number
// (ff-factory-qc docs/spec.md). One line, in this form: ff1-burnin.sh reads it.
const LOAD_VERSIONS = { stress: 1, artwork: 2 };
const THERMAL_CLIP = '/burnin/load/clip-4096sq30-hevc10.mp4';
const PHASE_PARAMS = {
  // Everything at once: compute and memory passes on the GPU, a worker on
  // every thread, the 4096 x 4096 clip decoding.
  full: { c: 1, res: 1344, m: 1, mres: 544, taps: 6, cpu: 16, video: THERMAL_CLIP },
  // Memory traffic with the CPU idle: the DIMM when the chip is not the hot
  // part, which the fan (it follows the CPU) does not answer.
  memory: { c: 0, m: 1, mres: 1024, taps: 6, cpu: 0, video: THERMAL_CLIP },
  // No load: how fast the unit sheds heat.
  cooldown: { c: 0, m: 0, cpu: 0 },
};
// The work of the artwork load, a phase of its name: a real work as a
// collector's unit shows it (why this one: docs/factory-aging-thermal.md).
// A work posts no counters, so the page counts its frames (index.html
// countWork). Another work is another entry here and a phase in
// ff1-thermal.py KINDS.
const ARTWORKS = {
  // Transparent Grit, Dmitri Cherniak (three.js, fragment shaders): the GPU
  // busy and the SoC near its power cap whatever the panel's size. It draws
  // a new variation on every load; the work done does not change with it
  // (docs/factory-aging-thermal.md), so the file is the published one.
  grit: { src: '/burnin/load/transparent-grit/index.html' },
};
// thermal.json is rewritten every second for the whole session; older than
// this on the page's clock, the sampler is dead.
const THERMAL_STALE_SECONDS = 15;
function thermalSrc(phase, runId) {
  if (ARTWORKS[phase]) return ARTWORKS[phase].src;
  const params = PHASE_PARAMS[phase];
  if (!params) return null;
  const q = Object.entries(params).map(([k, v]) => `${k}=${encodeURIComponent(v)}`).join('&');
  return `/burnin/load/thermal/index.html?${q}&phase=${phase}&run=${runId}`;
}
// newRunId(random) -> six characters of 0-9 a-z (random is Math.random).
function newRunId(random) {
  let id = '';
  for (let k = 0; k < 6; k++) id += '0123456789abcdefghijklmnopqrstuvwxyz'[Math.floor(random() * 36) % 36];
  return id;
}
// thermalPage(deviceId, record, page, totalSeconds) -> the text of one QR
// page of a run's record, or null when there is none:
//   FFT2:TH:<device id>:<run>:<page>/<pages>:<aging total, s>:<payload>
// Colons and upper case only, so the code is made in alphanumeric mode
// (5.5 bits a character against 8). The payload is the sampler's, opaque
// here; the prefix is added at draw time because the aging total goes on
// growing after the record is made, and one writer of each is enough. The
// phone stores the pages as scanned and the server decodes them
// (ff-factory-qc docs/spec.md).
function thermalPage(deviceId, record, page, totalSeconds) {
  const pages = record && Array.isArray(record.pages) ? record.pages : [];
  if (!deviceId || page < 0 || page >= pages.length) return null;
  return `FFT2:TH:${deviceId}:${record.run}:${page + 1}/${pages.length}:${Math.max(0, Math.floor(totalSeconds))}:${pages[page]}`;
}

const api = {
  LOAD_VERSIONS, PHASE_PARAMS, ARTWORKS, THERMAL_STALE_SECONDS, thermalSrc, newRunId, thermalPage,
  SLIDES_SECONDS, SEGMENTS, shuffled, START_SECONDS, REFRESH_SECONDS, WARMUP_SECONDS, LIMITS,
  emptyStats, fail, trackFreshness, staleFor, latchStatus, withRefresh, minFps, dropAllowance, recordSegment, recordVideo, verdict, hms, cornerFor, running, advanceUptime, uptimeAt,
  ITEMS, HARDWARE_ITEM, AGING_ITEM, STRESS_ITEM, ARTWORK_ITEM, RUN_KINDS, recordOf, BOOT_AGING_SECONDS, bootAgingLeft, SKIP_WORD, typedAfter, isSkip, AGING_SCREENS, initialState, step, itemOf,
  GEOMETRY, pattern, BLACK_GRAY_SECONDS, blackGrayAt, DEVICE_ID_RE, idPayload, agingPayload,
};
if (typeof module !== 'undefined') module.exports = api;
else window.Burnin = api;
