# Frame pacing on homelab

Measured on 2026-11-18. This is an isolated performance increment, not
whole-player or physical-panel acceptance. The production CEF pin remains
Chromium 156.0.8078.96. The matching-engine experiment uses CEF
156.0.15+gcf671c0 and Chrome for Testing, both Chromium 156.0.8078.80. The official
Chrome for Testing index has no .96 build; known .96 Chrome package URLs also
returned 404. Do not silently substitute a different Chrome engine or deploy the
older benchmark CEF as the production security pin.

## Reproduction

Engine URLs and archive hashes are in `evidence/pacing/engines.json`. Unpack CEF
into a separate directory and configure the same source with `-DCEF_ROOT=...`;
use a separate CMake build and DESTDIR installation. Follow the normal README for
sandbox ownership, runtime resources and private media dependencies. Do not copy
an uninstalled executable: its build RPATH differs from its install RPATH.

Download Transparent Grit from the source URL in `evidence/pacing/fixture.json`.
Run `tools/prepare-grit-benchmark.py SOURCE.html OUTPUT/grit-fixed.html`. The
script asserts exactly one canvas-sketch random seed-selection call, replaces it
with an explicit constant, and writes the original/fixture SHA256 values. This
is a benchmark-only modified document; it is not an offline/original-origin
fidelity test and is never used for normal playback. Both engines receive the
same fixture bytes from `tools/test-media-server.py` on loopback port 18990.

Start only one test arm at a time, under a user systemd service with MemoryMax=6G,
TasksMax=512, RuntimeMaxSec=900 and TimeoutStopSec=8. Both use Cage/Wayland,
`AMD_DEBUG=nodcc`, `--ozone-platform=wayland`, `--use-angle=gl-egl`, and
`--autoplay-policy=no-user-gesture-required`. Chrome additionally uses a separate
profile, kiosk and no-first-run. `--test-type=gpu` suppresses the Chrome for
Testing banner: without it, the artwork viewport was only 1920x1864. This behavior
is explicit in the matching Chromium tag's
[infobar utility](https://chromium.googlesource.com/chromium/src/+/refs/tags/156.0.8078.80/chrome/browser/ui/startup/infobar_utils.cc).
The native tombstone is off for this comparison. Native runs additionally use
`--diagnostic-presentation-timing=/home/feralfile/ff-native-pacing/timing.json`;
the artifact is written at graceful shutdown, outside the timing window. Existing device services remain
running in both arms. Compilation and failure tests are outside timing windows.

Run `tools/benchmark-matched.mjs CDP-ENDPOINT SSH-HOST TEST-UNIT FIXTURE.json OUTPUT.json 6`.
It refuses mismatched engine, source hash, seed, viewport, canvas, visibility or
WebGL backend; warms up for 20 seconds; then samples six ten-second windows,
covering repeated complete artwork animation cycles. It collects cgroup CPU and
memory plus renderer rAF intervals. A narrow Chromium trace collects only display
feedback events. Native CEF offscreen display events are not output presentation:
the native host separately collects Wayland presentation-time feedback. Filter
its bounded timestamp ring to the remote monotonic start/end clock in each run.
Neither Wayland feedback nor screenshots prove that physical pixels appeared.

## Experiments

- Baseline: blocking host swap, callback-local synchronized GPU copies, external
  BeginFrames tied to host progress.
- Nonblocking swap: remove the second display wait on CEF's UI thread, cap host
  composition and external BeginFrames at 60 Hz, retain callback-local GPU copy
  completion. The compositor owns vsync; the host does not request tearing.
- Rejected internal-clock variant: independent CEF BeginFrames appeared reasonable
  in rAF but accumulated GPU work. Wayland new-frame intervals averaged 813 ms,
  control calls reached 1.67 seconds, and copy waits averaged 408 ms. Its sources
  are not retained as a runtime option.

CEF's Linux accelerated paint handles remain borrowed only until callback return.
A `glFinish` after the GPU copy preserves this constraint; this change does not
claim zero-copy or repair CEF's NVIDIA producer-fence issue. Browser/GPU failures
still need external watchdog recovery. Native playback/input/status remain owned
by the host.


## Measured result

The implementation is in `786b476f`, with additional regression tooling in
`07fb9d85`. Both are on `codex/native-player`; no PR or activation was created.
The binary hashes and exact base Chromium/V8/WebKit revision are retained in
`evidence/pacing/engines.json` and each run's JSON.

The initial order was Chrome/native/native/Chrome, each with a fresh process,
20-second warmup and six ten-second windows. An exposure/remap invalidation fix
was then rebuilt for both engines; the final native binary was measured twice
again (`native-final-3/4`). The comparison below uses those final native runs
and `chrome-final-1/2`. The exposure change does not alter steady-state cadence;
its earlier runs remain separately identified, not silently relabeled.

| Metric | Pure Chrome, Chromium .80 | Native, Chromium .80 |
|---|---:|---:|
| Mean compositor interval, pooled | 55.39 ms | 58.74 ms |
| Effective output cadence | 18.05 fps | 17.02 fps |
| Median compositor interval | 50.0 ms | 66.7 ms |
| p95 compositor interval, both runs | 66.7 ms | 66.7 ms |
| p99 compositor interval, per-run range | 66.7 ms | 66.7–83.3 ms |
| Intervals above 100.5 ms | 0 / 2,250 | 14 / 2,119 |
| Mean CPU, percent of one core | 14.16% | 19.15% |
| Process-tree PSS, separate 20-second warm snapshot | 394.8 MiB | 598.3 MiB |

Source: `evidence/pacing/qualified-summary.json`, reproduced by
`tools/summarize-pacing.py` from the four raw runs and the native timing artifacts.
The summarizer requires matching engine, V8/WebKit revision, fixture hash/seed,
viewport and graphics backend, plus native timestamps covering the sampled window.
Chrome's `Display::FrameDisplayed` trace event explicitly uses the presentation
feedback timestamp in the
[matching source tag](https://chromium.googlesource.com/chromium/src/+/refs/tags/156.0.8078.80/components/viz/service/display/display.cc).
Native output uses Wayland presentation feedback, not CEF's offscreen compositor
feedback. Recorded native flags were 15 (vsync, hardware clock/completion and
compositor zero-copy presentation); the CEF-to-host GPU copy still exists.

This matches Chrome's p95, but **does not establish full performance parity**.
Native mean intervals are 6.0% longer, it consumes about five additional percent
of one CPU core, and rare long intervals remain. The first two native runs also
matched p99; the final rebuilt runs exposed the tail variation above. No run was
dropped from the evidence. MemoryCurrent includes cgroup/shared-page accounting
and varied substantially across Chrome launches; it is not a reliable memory-win
claim. Separate read-only `/proc/*/smaps_rollup` snapshots of every process in
each isolated test cgroup, after 20 seconds of Grit warmup, measured 394.8 MiB
Chrome versus 598.3 MiB native PSS. Those single snapshots are not a peak or soak
measurement, but show that this implementation has not matched Chrome memory
use. The retained `measure-tree.py`, `chrome-pss.json` and `native-pss.json` make
the process membership and sums auditable. Device-wide VRAM/GTT counters are in the clock samples, and must not be
mistaken for per-player GPU allocation.

The fair pre-optimization native baseline had rAF timestamp intervals averaging
62.72 ms, p95 102.8 ms and CPU 26.25%. The final runs averaged 58.34 ms rAF,
p95 63.1–65.4 ms and CPU 18.86–19.44%. These renderer observations demonstrate an
improvement, but are not substituted for compositor timing in the table. One
rejected internal-clock experiment made this distinction concrete: rAF averaged
57 ms while actual host output averaged 813 ms because GPU work queued up.

## Regression checks and limits

Both the matched .80 build and unchanged production .96 pin passed all 12 Linux
CTest groups; the macOS core passed all 10. Build logs and binary hashes are
retained. Production .96 device checks passed:

- Original-URL Transparent Grit, two distinct same-URL occurrences, continued
  animation and 186 native control calls: median 69.1 ms, p95 181.6 ms, maximum
  499.1 ms. The two compositor captures differ; the first was visually reviewed
  with native artist/title/exhibition label visible.
- Five input checks: dragging, double-click/scroll, physical keys versus Unicode
  text, held-key/button release on disconnect, stale-occurrence rejection.
- Static-artwork compositor pixel checks for cursor movement and five-second
  expiry, label settings and thirty-second label expiry. Artist animation cannot
  conceal a missing native redraw in this test.
- Twelve setup narration/state checks and compositor captures; the synthetic
  pairing QR screen was visually reviewed. No real pairing secret was captured.
- Thirteen libmpv media checks, including VA-API 4K, 4096-square software fallback,
  seek/pause/resume/EOS, HLS VOD, AAC/MP3 output and mute/volume; five decoder
  recovery checks. Audio output connection is not an audibility claim.
- Synthetic image orientation, animation, alpha and aspect-ratio pixel checks;
  three GLB/Draco/KTX2 decode/input checks.
- Active CEF renderer SIGKILL: the same host and playback generation recovered
  to a new occurrence in 1.79 seconds. Browser/GPU death still needs external
  recovery; this does not test survival of the host's own process death.

The fixed-seed fixture changes only benchmark seed selection and adds a marker.
It does not validate original artist HTTP headers or offline origin fidelity;
the separate original-URL regression covers live loading. Screenshots and
Wayland feedback are not physical-panel photographs. Display hotplug/exposure,
other rotations/scales, overnight behavior, whole-portfolio frame pacing and
security-update qualification are not completed by these short tests. The full
controld/FFOS migration remains incomplete.


The simple full-display 2D animation fixture remained at 60 fps: renderer rAF
mean 16.6666 ms in Chrome and 16.6702 ms in native; native compositor mean
16.6666 ms, p95 16.667 ms and p99 16.688 ms over 914 sampled intervals.
This verifies that heavy-artwork pacing changes did not impose a 50 fps cap on
light content. Raw artifacts are `*-light.json` and `native-light-timing.json`.
Both heavy final runs and this light run recorded zero CPU artwork copies.

CI [44205900548](https://github.com/feral-file/ffos-user/actions/runs/44205900548)
passed the clean container build, host/CEF-wrapper/libmpv compilation, 12 tests, schema check,
installation and artifact upload at `07fb9d85`. The independent final review
reported no material findings and `Verdict: accept`; its scope and limitations
are recorded in `REVIEWS.md`. No PR, publishing workflow or device activation
was performed. All isolated test services were stopped and signed `sleepNow`
returned `currentState=overrideState=sleeping` for homelab. The established kiosk,
controld and watchdog services remained running.

A local wakeNow request arrived 14 seconds after the first cleanup sleep. The
existing Home Assistant integration can send that command; the exact caller was
not established and no unrelated automation was changed. Sleep was reissued at
00:31:02 UTC; panel DDC standby was logged and a later signed device-status read
confirmed current/override state sleeping. `final-sleep.json` retains both events.


The 2026-11-18 FF1-SKYZ2E3A 4K/Vulkan follow-up is in OFFICE-PACING.md.
It qualifies neither the older homelab numbers nor whole-player parity: the
current offscreen host remains slower; a native Views diagnostic is measured
separately. The source/input commits 3d0734a6 and 9ad0b05a passed clean Linux CI
runs 44226732243 and 44228336255 respectively.

## Host loop wait, 2026-12-03 (FF1-8EVTK3RE, 3840×2160, 60 Hz)

A web work shown through the host (every work after the first in a playlist
with a transition) ran at about 47 fps even when it rendered in time. The
host imported its buffers without a copy (`directTextureImports` 1965,
`gpuCopies` 0). The loss was the host loop's fixed 4 ms sleep: a frame waits
for Cage to report the previous presentation and then for the browser to
commit, and each hand-over waited for the next pass.

Measured with bench-only switches on a build of `develop`, composited path,
60 to 70 s per run, intervals from `waylandPresentation.changedFrameIntervals`:

| Loop wait | Light WebGL page | *Transparent Grit* | `state.get` median |
| --- | --- | --- | --- |
| 4 ms sleep | p50 16 ms, p95 33 ms, mean 24.7 ms | p50 83 ms, p95 100 ms | 3.3 ms |
| 1 ms sleep | p50 16 ms, p95 16 ms, p99 16 ms, mean 19.6 ms | p50 83 ms, p95 100 ms | 1.4 ms |
| 4 ms sleep, no draw clock | p50 16 ms, p95 33 ms | p50 83 ms, p95 100 ms | 3.3 ms |
| 4 ms sleep, two submissions (`--diagnostic-browser-render-ahead`) | p50 16 ms, p95 16 ms | p50 83 ms, p95 166 ms | 4.7 ms |

The means include the load at the start of each run. The draw clock was not
the cause, and a second submission in flight repeated the uneven heavy-work
pacing recorded in HOMELAB-PARITY.md.

The loop now waits in `loop_wait` (`include/ff/loop_wait.hpp`): it wakes when
Cage's connection or a nested browser compositor is readable, at most once per
millisecond, and otherwise runs every 4 ms as before. One build with a switch
for the wait, same works and run length, host CPU over 30 s of playback:

| Loop wait | Light WebGL page | *Transparent Grit* | Host CPU, light / Grit | `state.get` median |
| --- | --- | --- | --- | --- |
| 4 ms sleep | p50 16 ms, p95 33 ms | p50 83 ms, p95 100 ms, p99 100 ms | 12.1% / 9.5% of a core | 3.2 ms |
| 1 ms sleep | p50 16 ms, p95 16 ms | p50 83 ms, p95 100 ms, p99 166 ms | 15.4% / 20.0% | 1.6 ms |
| Event wait, run 1 | p50 16 ms, p95 16 ms, p99 33 ms | p50 83 ms, p95 100 ms, p99 166 ms | 14.7% / 10.3% | 3.4 ms |
| Event wait, run 2 | p50 16 ms, p95 16 ms, p99 16 ms | p50 83 ms, p95 100 ms, p99 100 ms | 14.5% / 10.3% | 3.5 ms |

The event wait gives the light page the 1 ms sleep's pacing at about the 4 ms
sleep's CPU on the heavy work. The heavy work's p99 moved between 100 and
166 ms across runs of every wait, the 4 ms sleep included in the earlier
table's runs (116 ms), so about 500 frames do not resolve it. Command latency
is unchanged: the command socket is not one of the watched descriptors.

An earlier build that woke on the same two descriptors (`e0e915e9`,
HOMELAB-PARITY.md) measured *Transparent Grit* slower than the build before it
and was reverted to the fixed sleep. That build carried other changes and had no
floor between passes; on this build and device the heavy work's p50 and p95 did not move.

### Direct browser path removed, 2026-12-03

With the event wait a web work drawn through the host holds 60 fps on the
light page (p50 and p95 16 ms above), which was the direct path's only
purpose. That path sent a fullscreen browser's buffers to Cage through a
filtered Wayland relay, and it restarted the browser, reloading the work,
whenever a panel, the thermal or service notice or a display change needed
host composition. With `transitionMs` 0 the second and later direct works
also covered the host's overlay toplevel, so the pointer and the label did
not appear (observed on the FF1). Every web work is now drawn through the
host. The relay (`libff_wayland.so`), the overlay toplevel and the
`presentationPath` and `presentedFrames` fields of a browser's media status
are gone. A libmpv worker still presents its own output when the host has
nothing to draw over it.

Checked on the FF1 at 3840x2160 with a work that is the first after the
player starts, which used to be direct:

| Check | Result |
| --- | --- |
| Light WebGL page, 4274 frames | p50, p95 and p99 16 ms, longest 50 ms; host 14.0% of a core |
| *Transparent Grit*, 1558 frames | p50 83 ms, p95 100 ms, p99 100 ms, longest 166 ms; host 9.9% of a core; 1564 direct imports, no copies |
| Pairing panel shown and hidden | same occurrence and browser processes |
| Background colour changed | same browser processes |
| Margin changed from 0 to 10 | browser reopened 2.2 s later |
| `transitionMs` 0, three works | pointer drawn on each work |

The margin row is not what this change intended. The CEF window kept its
fullscreen buffer after the resize, so the resize fallback in
`PublicBrowser::update` reopened it after 2 s. The direct path
reopened the browser on a margin change as well, at once; a work that followed
another already took this fallback. A margin change that keeps the document is
still open.
