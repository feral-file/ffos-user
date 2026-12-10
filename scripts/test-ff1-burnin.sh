#!/usr/bin/env bash
# Pins the factory test (docs/plans/factory-test-menu.md; its boot isolation
# is docs/plans/factory-burnin.md): ff1-burnin.sh's helpers and aging
# accounting, the loopback server (ff1-burnin-server.py), the page's logic
# (burnin.js, in node) and its assets. The boot side (entry, target, updater
# drop-ins) is pinned in ffos scripts/verify.sh.
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
burnin="$repo_root/users/feralfile/scripts/ff1-burnin.sh"
server="$repo_root/users/feralfile/scripts/ff1-burnin-server.py"
thermal="$repo_root/users/feralfile/scripts/ff1-thermal.py"
thermal_vector="$repo_root/scripts/testdata/ff1-thermal-qr-v1.json"
page_dir="$repo_root/users/feralfile/burnin"
display_page="$repo_root/users/feralfile/display-check/index.html"
tmp_dir="$(mktemp -d)"
server_pid=""
trap '[ -z "$server_pid" ] || kill "$server_pid" 2>/dev/null; rm -rf "$tmp_dir"' EXIT

fail() {
  echo "test-ff1-burnin: $*" >&2
  exit 1
}

grep -Fq "chmod +x /home/feralfile/scripts/ff1-burnin.sh" "$repo_root/users/feralfile/.file_permissions.sh" || \
  fail "device install does not make ff1-burnin.sh executable"

# The burn-in must leave nothing a normal boot reads: no owner/setup state, no
# NetworkManager connections, no systemctl enable/disable.
if grep -vE '^[[:space:]]*#' "$burnin" | grep -Eq '\.state|NetworkManager/system-connections|nmcli (c|con|connection) (add|modify|delete)|systemctl (enable|disable|mask)'; then
  fail "ff1-burnin.sh writes state a normal boot reads"
fi

# One flow: nothing reads the old entries' ff1.factory= word or a page ?mode=.
if grep -vE '^[[:space:]]*#' "$burnin" | grep -Eq 'ff1\.factory|/proc/cmdline|mode='; then
  fail "ff1-burnin.sh must not pick a test from the kernel command line"
fi
if grep -Eq "get\('mode'\)|mode=" "$repo_root/users/feralfile/burnin/index.html"; then
  fail "index.html must not branch on ?mode="
fi

# --- assets -------------------------------------------------------------------
# Everything the page loads exists, and the burn-in's share of the normal
# image stays within its budget (plan §4.4).
for f in index.html burnin.js qrcode.js load/evolved/index.html load/evolved/main.js \
  load/evolved/vertex.glslv load/evolved/x-zebradoorkijk.glslf load/uneasy-dream/index.html \
  load/uneasy-dream/p5.min.js load/uneasy-dream/sketch.js load/clip-4096sq30-hevc10.mp4 load/thermal/index.html load/transparent-grit/index.html; do
  [ -s "$page_dir/$f" ] || fail "burnin/$f is missing"
done
for ref in /display-check/index.html /burnin/load/evolved/index.html /burnin/load/uneasy-dream/index.html /burnin/load/clip-4096sq30-hevc10.mp4; do
  grep -Fq "'$ref'" "$page_dir/burnin.js" || fail "burnin.js no longer plays $ref"
done
budget=$((12 * 1024 * 1024))
size=$(du -sb "$page_dir" | cut -f1)
[ "$size" -le "$budget" ] || fail "burnin/ is $size bytes, over the 12 MB budget"
[ -s "$display_page" ] || fail "the display-check page the slides segment shows is missing"

# The panel is put at its shipping settings before the screen starts, so the
# measured fields (items 1-6, before the hardware test in the menu) are read
# at them (PR #565 review F2).
ship_line=$(grep -n 'unit-checks.sh" ship ' "$burnin" | cut -d: -f1 | head -n 1)
screen_line=$(grep -n '^screen_loop &' "$burnin" | cut -d: -f1 | head -n 1)
[ -n "$ship_line" ] && [ -n "$screen_line" ] && [ "$ship_line" -lt "$screen_line" ] || \
  fail "ff1-burnin.sh must run unit-checks.sh ship before the screen starts"

# A segment's frame counts as its own only with the query too: the
# display-check page is served with more than one ?set=.
grep -Fq 'doc.location.pathname + doc.location.search === srcFor(seg)' "$page_dir/index.html" || \
  fail "index.html's frameReady must compare the path and the query"

# The clip must keep playing for the whole segment (a freeze after it started
# is a failure), and a card too full for the panel shrinks rather than cuts.
grep -Fq "B.fail(stats, 'video stalled')" "$page_dir/index.html" || fail "index.html no longer watches the clip's progress"
grep -Fq 'fitCard();' "$page_dir/index.html" || fail "index.html no longer fits the card to the panel"
# The display-check page's own playback failures latch (it reports them in #stat).
grep -Fq "DID NOT PLAY|NO WEBGL" "$page_dir/index.html" || fail "index.html no longer collects display-check's playback failures"
grep -Fq "'VIDEO DID NOT PLAY'" "$display_page" || fail "display-check no longer reports a clip that did not play the way burnin collects it"
grep -Fq "pageFails.add('video stalled')" "$page_dir/index.html" || fail "index.html no longer watches a clip inside the frame"
# Session time and deadlines never come from the wall clock.
if grep -nE 'Date\.now\(\) */ *1000|now\(\) *- *(status|st)\.(started_at|checks_done_at)' "$page_dir/index.html"; then
  fail "index.html times the session with the wall clock"
fi

# --- ff1-burnin.sh helpers ----------------------------------------------------
# shellcheck source=/dev/null
source "$burnin"

# wifi_line: READ, the station's access point on each band, then the room.
# The level is the factory app's to judge against its admin page's floors
# (docs/plans/factory-hw-floors.md): no floor is in the image.
grep -Eq '^WIFI_STATION_SSID="FF-QC"$' "$burnin" || fail "the station access point must be FF-QC"
grep -q 'WIFI_FLOOR' "$burnin" && fail "a Wi-Fi floor is back in the image"
cat >"$tmp_dir/ok.json" <<'JSON'
{"scans": 3, "scans_taken": 3, "summary": [
  {"band": "2.4GHz", "ssid": "neighbor", "median_dbm": -30}, {"band": "2.4GHz", "ssid": "FF-QC", "median_dbm": -31.5},
  {"band": "5GHz", "ssid": "FF-QC", "median_dbm": -36}]}
JSON
got=$(wifi_line "$tmp_dir/ok.json")
[ "$got" = "== Wi-Fi      READ   FF-QC 2.4GHz -32 dBm, 5GHz -36 dBm; the app judges it. Room: 2.4GHz: 2 APs, best -30 dBm neighbor; 5GHz: 1 APs, best -36 dBm FF-QC" ] || fail "wifi_line ok: '$got'"
[ "$(wifi_dbm "$tmp_dir/ok.json")" = "-32 -36" ] || fail "wifi_dbm ok: $(wifi_dbm "$tmp_dir/ok.json")"
# The unit read at Senda with its antenna inside the box: both bands heard,
# at -72 dBm. Still READ here; the app judges it below the floor.
cat >"$tmp_dir/weak.json" <<'JSON'
{"scans": 3, "scans_taken": 3, "summary": [
  {"band": "2.4GHz", "ssid": "FF-QC", "median_dbm": -72}, {"band": "2.4GHz", "ssid": "neighbor", "median_dbm": -40},
  {"band": "5GHz", "ssid": "FF-QC", "median_dbm": -72}]}
JSON
got=$(wifi_line "$tmp_dir/weak.json")
[[ "$got" == "== Wi-Fi      READ   FF-QC 2.4GHz -72 dBm, 5GHz -72 dBm; "* ]] || fail "wifi_line weak: '$got'"
# Whole dBm is the floor of the median, never its rounding: -36.5 is -37, so
# it stays under a -36 floor in the app as it did on the unit.
cat >"$tmp_dir/weak5.json" <<'JSON'
{"scans": 3, "scans_taken": 3, "summary": [
  {"band": "2.4GHz", "ssid": "FF-QC", "median_dbm": -34}, {"band": "5GHz", "ssid": "FF-QC", "median_dbm": -36.5}]}
JSON
[ "$(wifi_dbm "$tmp_dir/weak5.json")" = "-34 -37" ] || fail "wifi_dbm must floor -36.5 to -37: $(wifi_dbm "$tmp_dir/weak5.json")"
# The station not heard on a band reads "not heard" ("-" in the QR), with other networks in the room.
echo '{"scans": 3, "scans_taken": 3, "summary": [{"band": "2.4GHz", "ssid": "FF-QC", "median_dbm": -30}, {"band": "5GHz", "ssid": "neighbor", "median_dbm": -40}]}' >"$tmp_dir/oneband.json"
got=$(wifi_line "$tmp_dir/oneband.json")
[[ "$got" == "== Wi-Fi      READ   FF-QC 2.4GHz -30 dBm, 5GHz not heard; "* ]] || fail "wifi_line one band: '$got'"
[ "$(wifi_dbm "$tmp_dir/oneband.json")" = "-30 -" ] || fail "wifi_dbm one band: $(wifi_dbm "$tmp_dir/oneband.json")"
# Faults no floor can tune still fail on the unit.
echo '{"scans": 3, "scans_taken": 2, "summary": []}' >"$tmp_dir/none.json"
got=$(wifi_line "$tmp_dir/none.json")
[ "$got" = "== Wi-Fi      FAIL   no access point seen in 3 scans: station needs its access point FF-QC on, else check the antenna leads" ] || fail "wifi_line none: '$got'"
[ "$(wifi_dbm "$tmp_dir/none.json")" = "- -" ] || fail "wifi_dbm none"
echo '{"scans": 3, "scans_taken": 0, "summary": []}' >"$tmp_dir/dead.json"
got=$(wifi_line "$tmp_dir/dead.json")
[ "$got" = "== Wi-Fi      FAIL   the Wi-Fi card took none of 3 scans" ] || fail "wifi_line dead: '$got'"
# Out of what the app accepts (-127..0) is clamped, not left to break the scan.
echo '{"scans": 3, "scans_taken": 3, "summary": [{"band": "2.4GHz", "ssid": "FF-QC", "median_dbm": -130}, {"band": "5GHz", "ssid": "FF-QC", "median_dbm": 3}]}' >"$tmp_dir/odd.json"
[ "$(wifi_dbm "$tmp_dir/odd.json")" = "-127 0" ] || fail "wifi_dbm clamp: $(wifi_dbm "$tmp_dir/odd.json")"
[ "$(wifi_dbm "$tmp_dir/missing.json")" = "- -" ] || fail "wifi_dbm missing file"

# hw_qr: the hardware QR from the two records, never from the text lines.
qr_checks() { # qr_checks <brightness status|-> <bluetooth strongest|null>
  jq -n --arg b "$1" --argjson bt "$2" '{checks: ((if $b == "-" then {} else {brightness: {status: $b}} end)
    + {bluetooth: {status: (if $bt == null then "FAIL" else "READ" end), strongest_dbm: $bt}})}'
}
BOARD=FF1-AB12CD34
qr_checks PASS -64 >"$tmp_dir/c.json"
[ "$(hw_qr "$tmp_dir/c.json" "$tmp_dir/ok.json")" = "FFT1|hw|FF1-AB12CD34|ok|-32|-36|-64" ] || fail "hw_qr: $(hw_qr "$tmp_dir/c.json" "$tmp_dir/ok.json")"
for pair in FAIL:fail NO-DDC:noddc SKIP:skip -:-; do
  qr_checks "${pair%%:*}" null >"$tmp_dir/c.json"
  [ "$(hw_qr "$tmp_dir/c.json" "$tmp_dir/oneband.json")" = "FFT1|hw|FF1-AB12CD34|${pair#*:}|-30|-|-" ] || \
    fail "hw_qr brightness ${pair%%:*}: $(hw_qr "$tmp_dir/c.json" "$tmp_dir/oneband.json")"
done
# No records at all (the checks died, no Wi-Fi interface): every field "-".
[ "$(hw_qr "" "")" = "FFT1|hw|FF1-AB12CD34|-|-|-|-" ] || fail "hw_qr without records: $(hw_qr "" "")"
grep -q 'hardware_json "$id" "done" "$n" "$lines"$'"'"'\\n'"'"'"$wifi" "$(hw_qr "$checks" "$saved")"' "$burnin" || \
  fail "run_hardware must hand the QR to the page with the done result"
grep -Eq '^SCANS=3 ' "$burnin" || fail "the factory reading must take 3 scans"
got=$(wifi_line "$tmp_dir/missing.json")
[[ "$got" == "== Wi-Fi      FAIL"* ]] || fail "wifi_line missing file: '$got'"

# result_lines keeps the English result lines only, and says so when none came.
got=$(result_lines $'noise\n== Brightness PASS   a\n-- 亮度 通过\n== Speakers   PLAYED b')
[ "$got" = $'== Brightness PASS   a\n== Speakers   PLAYED b' ] || fail "result_lines: '$got'"
[ "$(result_lines 'nothing')" = "== Checks     FAIL   did not run" ] || fail "result_lines empty"

# checks_json: the lines unit-checks.sh prints ("== %-10s %-6s %s").
got=$(checks_json "$(printf '== %-10s %-6s %s\n' Brightness PASS "50 -> 80 -> 50" Speakers PLAYED "" Bluetooth FAIL "no adapter")" | jq -c .)
[ "$got" = '[{"name":"Brightness","status":"PASS","detail":"50 -> 80 -> 50"},{"name":"Speakers","status":"PLAYED","detail":""},{"name":"Bluetooth","status":"FAIL","detail":"no adapter"}]' ] || \
  fail "checks_json: $got"

# temps: k10temp, amdgpu and nvme temp1, in whole °C; a missing one is null.
for s in "0 k10temp 71250" "1 amdgpu 64000" "2 acpitz 40000"; do
  read -r i name milli <<<"$s"
  mkdir -p "$tmp_dir/hwmon/hwmon$i"; echo "$name" >"$tmp_dir/hwmon/hwmon$i/name"; echo "$milli" >"$tmp_dir/hwmon/hwmon$i/temp1_input"
done
got=$(HWMON="$tmp_dir/hwmon" temps)
[ "$got" = "71 64 null" ] || fail "temps: '$got'"

# max treats null as no reading.
[ "$(max null 5)" = 5 ] && [ "$(max 7 null)" = 7 ] && [ "$(max 3 9)" = 9 ] && [ "$(max null null)" = null ] || fail "max"

# count_kernel_errors: faults count, ordinary driver chatter does not.
got=$(count_kernel_errors <<'LOG'
amdgpu 0000:03:00.0: amdgpu: SMU is initialized successfully!
amdgpu 0000:03:00.0: [drm:amdgpu_job_timedout [amdgpu]] *ERROR* ring gfx_0.0.0 timeout, signaled seq=1, emitted seq=2
amdgpu 0000:03:00.0: amdgpu: GPU reset begin!
nvme nvme0: I/O 12 QID 3 timeout, aborting
nvme0: Admin Cmd(0x6), I/O Error (sct 0x0 / sc 0x2)
rtw_8821ce 0000:02:00.0: firmware: direct-loading firmware rtw88/rtw8821c_fw.bin
mce: [Hardware Error]: Machine check events logged
LOG
)
[ "${got%%$'\t'*}" = 5 ] || fail "count_kernel_errors counted '${got%%$'\t'*}', want 5 (ring timeout, GPU reset, two NVMe, the machine check line)"
[ "$(count_kernel_errors </dev/null)" = $'0\t' ] || fail "count_kernel_errors on nothing"

# adapter_state: unseen until it appears, lost for good once it has gone.
mkdir -p "$tmp_dir/net"
st=unseen
st=$(adapter_state "$st" "$tmp_dir/net/wl*"); [ "$st" = unseen ] || fail "adapter_state before the adapter appears: $st"
mkdir "$tmp_dir/net/wlan0"
st=$(adapter_state "$st" "$tmp_dir/net/wl*"); [ "$st" = present ] || fail "adapter_state once present: $st"
rmdir "$tmp_dir/net/wlan0"
st=$(adapter_state "$st" "$tmp_dir/net/wl*"); [ "$st" = lost ] || fail "adapter_state once gone: $st"
mkdir "$tmp_dir/net/wlan0"
st=$(adapter_state "$st" "$tmp_dir/net/wl*"); [ "$st" = lost ] || fail "adapter_state must stay lost when it comes back: $st"

# prune_sessions keeps the newest N folders, whatever their mode.
mkdir -p "$tmp_dir/log/20260101-000000-panel" "$tmp_dir/log/20260102-000000-hardware" "$tmp_dir/log/20260103-000000-panel"
prune_sessions "$tmp_dir/log" 2
[ "$(find "$tmp_dir/log" -mindepth 1 -maxdepth 1 -printf '%f\n' | sort | tr '\n' ' ')" = "20260102-000000-hardware 20260103-000000-panel " ] || \
  fail "prune_sessions did not keep the newest two"

# status_json: the shape burnin.js reads.
RUN_DIR="$tmp_dir/run"; mkdir -p "$RUN_DIR"
# shellcheck disable=SC2034 # read by status_json
BOARD=FF1-TEST VERSION=3.1.0 STARTED_AT=1000 STARTED_UPTIME=300 AGING_TOTAL=4000 AGING_SESSION=700
hardware_json abc123 "done" 2 "$(printf '== %-10s %-6s %s\n' Brightness PASS "")" "FFT1|hw|FF1-TEST|ok|-30|-31|-60"
echo /var/log/ff1-burnin/x >"$RUN_DIR/where"; echo 2 >"$RUN_DIR/restarts"; : >"$RUN_DIR/boot_aging_done"
echo "612.34 1000.00" >"$tmp_dir/uptime"
# shellcheck disable=SC2034 # read by status_json
UPTIME="$tmp_dir/uptime"
got=$(status_json 70 60 null 75 61 null $'3\tGPU reset begin!' present lost item-9 | jq -c '[.board, .started_at, .hardware, .checks[0].status, .sys.cpu_max, .sys.nvme_max, .sys.kernel_errors, .sys.last_error, .sys.wifi, .sys.bt, .sys.restarts, .sys.uptime, .started_uptime, .screen, .aging_total, .aging_session, .boot_aging_done, (.updated_at > 0), has("mode")]')
[ "$got" = '["FF1-TEST",1000,{"id":"abc123","state":"done","run":2,"qr":"FFT1|hw|FF1-TEST|ok|-30|-31|-60"},"PASS",75,null,3,"GPU reset begin!","present","lost",2,612,300,"item-9",4000,700,true,true,false]' ] || fail "status_json: $got"
rm -f "$RUN_DIR/hardware.json" "$RUN_DIR/boot_aging_done"
got=$(status_json null null null null null null $'0\t' unseen unseen "" | jq -c '[.checks, .hardware, .sys.last_error, .screen, .boot_aging_done]')
[ "$got" = '[[],{"id":null,"state":"idle","run":0},null,null,false]' ] || fail "status_json before any check: $got"

# take_request: the page's id, once; the request is gone after it.
take_request >/dev/null && fail "take_request with no request"
echo "abc123" >"$RUN_DIR/hardware.request"
[ "$(take_request)" = abc123 ] || fail "take_request id"
[ ! -e "$RUN_DIR/hardware.request" ] || fail "take_request must remove the request"
printf '../x"; rm\n' >"$RUN_DIR/hardware.request"
[ "$(take_request)" = xrm ] || fail "take_request must cut the id to a-z0-9"

# run_hardware: one run per request, reported under the page's id. "done"
# under that id is what lets a key leave item 7, so a wrong id here is 15
# minutes of dead keys on every hardware test.
(
  SCRIPTS="$tmp_dir/stubs" RESULTS="$tmp_dir/hw"; mkdir -p "$SCRIPTS" "$RESULTS"
  cat >"$SCRIPTS/unit-checks.sh" <<'STUB'
echo "host label=$2 unit checks"
[ -e "$FF_TEST_RUN_DIR/hardware.busy" ] && echo held >"$FF_TEST_RUN_DIR/busy-seen"
printf '== %-10s %-6s %s\n' Brightness PASS "50 -> 80 -> 50" Speakers PLAYED "" Bluetooth FAIL "no adapter"
echo "-- 蓝牙 失败"
echo '{"checks": {"brightness": {"status": "PASS"}, "bluetooth": {"status": "FAIL", "strongest_dbm": null}}}' >"$4/checks-$2.json"
echo "saved $4/checks-$2.json"
exit 1
STUB
  cat >"$SCRIPTS/wifi-reading.sh" <<'STUB'
echo '{"scans": 10, "summary": [{"band": "2.4GHz", "ssid": "FF-QC", "median_dbm": -30}, {"band": "5GHz", "ssid": "FF-QC", "median_dbm": -33}]}' >"$6/wifi-$2.json"
echo "saved $6/wifi-$2.json"
STUB
  wait_for_wifi() { echo wlan0; }
  copy_to_stick() { :; }
  export FF_TEST_RUN_DIR="$RUN_DIR"
  run_hardware abc123
  [ -e "$RUN_DIR/busy-seen" ] || fail "the aging music must be held off while the checks run"
  [ -e "$RUN_DIR/hardware.busy" ] && fail "run_hardware must let the aging music start again when done"
  got=$(jq -c '[.id, .state, .run, (.checks | map(.name + " " + .status))]' "$RUN_DIR/hardware.json")
  [ "$got" = '["abc123","done",1,["Brightness PASS","Speakers PLAYED","Bluetooth FAIL","Wi-Fi READ"]]' ] || fail "run_hardware: $got"
  # The QR the phone scans comes with the done result, made from the records.
  [ "$(jq -r .qr "$RUN_DIR/hardware.json")" = "FFT1|hw|FF1-TEST|ok|-30|-33|-" ] || fail "run_hardware qr: $(jq -r .qr "$RUN_DIR/hardware.json")"
  [ "$(cat "$RUN_DIR/where")" = "$RESULTS" ] || fail "run_hardware must say where the results are"
  # Opening item 7 again runs again, under the new id, with its own logs.
  run_hardware def456
  [ "$(jq -c '[.id, .state, .run]' "$RUN_DIR/hardware.json")" = '["def456","done",2]' ] || fail "run_hardware second run"
  [ -s "$RESULTS/unit-checks.r1.log" ] && [ -s "$RESULTS/unit-checks.r2.log" ] && [ -s "$RESULTS/wifi-reading.r2.log" ] || fail "run_hardware must keep each run's logs"
  # No Wi-Fi interface: a FAIL line, and the run still ends.
  wait_for_wifi() { return 1; }
  run_hardware ghi789
  [ "$(jq -c '[.id, .state, (.checks[-1] | .name + " " + .status), .qr]' "$RUN_DIR/hardware.json")" = '["ghi789","done","Wi-Fi FAIL","FFT1|hw|FF1-TEST|ok|-|-|-"]' ] || fail "run_hardware with no Wi-Fi: $(cat "$RUN_DIR/hardware.json")"
) || exit 1
rm -f "$RUN_DIR/hardware.json" "$RUN_DIR/hardware.runs"
# The trigger loop: the main shell takes each request and runs it.
grep -Fq 'if id=$(take_request); then run_hardware "$id"; fi' "$burnin" || fail "the main loop must run the unit checks on request"

# --- aging accounting -----------------------------------------------------------
# read_count: a whole number, 0 for anything else.
echo 86400 >"$tmp_dir/n"; [ "$(read_count "$tmp_dir/n")" = 86400 ] || fail "read_count"
echo 0090 >"$tmp_dir/n"; [ "$(read_count "$tmp_dir/n")" = 90 ] || fail "read_count must not read a leading zero as octal"
echo "12x" >"$tmp_dir/n"; [ "$(read_count "$tmp_dir/n")" = 0 ] || fail "read_count garbage"
: >"$tmp_dir/n"; [ "$(read_count "$tmp_dir/n")" = 0 ] || fail "read_count empty"
[ "$(read_count "$tmp_dir/none")" = 0 ] || fail "read_count missing"

# screen_now: the reported screen while the report is under REPORT_FRESH old.
echo "item-9 1000" >"$RUN_DIR/screen"
[ "$(screen_now 1000)" = item-9 ] && [ "$(screen_now 1014)" = item-9 ] || fail "screen_now fresh"
[ -z "$(screen_now 1015)" ] || fail "screen_now must drop a report $REPORT_FRESH s old"
[ -z "$(screen_now 990)" ] || fail "screen_now must drop a report from the future (an older boot's file)"
echo "item-9" >"$RUN_DIR/screen"; [ -z "$(screen_now 1000)" ] || fail "screen_now with no uptime"
rm -f "$RUN_DIR/screen"; [ -z "$(screen_now 1000)" ] || fail "screen_now with no report"

# aging_step: the time since the last sample, on an aging screen only.
[ "$(aging_step boot-aging 5)" = 5 ] && [ "$(aging_step item-9 5)" = 5 ] && [ "$(aging_step item-10 5)" = 5 ] && [ "$(aging_step item-11 5)" = 5 ] || fail "aging_step on the aging screens"
[ "$(aging_step menu 5)" = 0 ] && [ "$(aging_step item-8 5)" = 0 ] && [ "$(aging_step aging-summary 5)" = 0 ] && [ "$(aging_step record-10 5)" = 0 ] && [ "$(aging_step "" 5)" = 0 ] || \
  fail "aging_step must add nothing off the aging screens"
[ "$(aging_step item-9 0)" = 0 ] && [ "$(aging_step item-9 -3)" = 0 ] || fail "aging_step non-positive"
[ "$(aging_step item-9 600)" = "$REPORT_FRESH" ] || fail "aging_step must cap one sample at REPORT_FRESH"

# blank_cursors: cage's theme, one clear pixel under every name it asks for,
# in the Xcursor format (a 16-byte header, one entry, one 1x1 image chunk).
blank_cursors "$tmp_dir/cursors" || fail "blank_cursors failed"
cur="$tmp_dir/cursors/default/cursors"
[ "$(od -An -v -tx1 "$cur/default" | tr -d ' \n')" = \
  "58637572100000000000010001000000""0200fdff180000001c000000""240000000200fdff180000000100000001000000010000000000000000000000""00000000""00000000" ] || \
  fail "the blank cursor is not a 1x1 clear Xcursor: $(od -An -v -tx1 "$cur/default")"
for name in left_ptr text pointer; do [ "$(readlink "$cur/$name")" = default ] || fail "blank cursor $name missing"; done
grep -q '^  XCURSOR_PATH="$RUN_DIR/cursors" XCURSOR_THEME=default XCURSOR_SIZE=24 \\$' "$burnin" || fail "cage must run with the blank cursor theme"
grep -q '^blank_cursors "$RUN_DIR/cursors"' "$burnin" || fail "the blank cursor theme must be made before the screen starts"

# The sampler itself, on a stubbed clock: each "sleep" moves the uptime on by
# SAMPLE_SECONDS and plays the next step of the plan (a screen the page
# reports then, or "-" for no report). The loop ends when the plan does.
run_sampler() {
  (
    # shellcheck disable=SC2034 # read by sample_loop and what it calls
    plan=("$@"); k=0; up=1000
    # shellcheck disable=SC2034
    WWW="$tmp_dir/www" RESULTS="$tmp_dir/results" AGING_FILE="$tmp_dir/aging_seconds" KERNEL_CURSOR=""
    # shellcheck disable=SC2034
    HWMON="$tmp_dir/nohwmon" NET="$tmp_dir/nonet" BLUETOOTH="$tmp_dir/nobt"
    mkdir -p "$WWW" "$RESULTS"; echo "$up.00 0" >"$UPTIME"
    sleep() {
      up=$((up + SAMPLE_SECONDS)); echo "$up.00 0" >"$UPTIME"
      [ "$k" -lt "${#plan[@]}" ] || exit 0
      [ "${plan[$k]}" = - ] || echo "${plan[$k]} $up" >"$RUN_DIR/screen"
      k=$((k + 1))
    }
    sample_loop
  )
}
aging() { jq -c '[.aging_total, .aging_session, .screen, .boot_aging_done]' "$tmp_dir/www/status.json"; }
# The aging music is a stand-in here that logs its start and its stop.
SCRIPTS="$tmp_dir/fake-scripts"; mkdir -p "$SCRIPTS"
export FF_TEST_SOUND_LOG="$tmp_dir/aging-sound.log"; : >"$FF_TEST_SOUND_LOG"
cat >"$SCRIPTS/unit-checks.sh" <<'EOS'
[ "$1" = aging-sound ] || exit 2
trap 'echo stop >>"$FF_TEST_SOUND_LOG"; exit 143' TERM
echo start >>"$FF_TEST_SOUND_LOG"
while :; do sleep 0.1; done
EOS
sound() { paste -sd' ' "$FF_TEST_SOUND_LOG"; }
echo 100 >"$tmp_dir/aging_seconds"; echo "boot-aging 1000" >"$RUN_DIR/screen"
# 5 s of boot aging, then the page stops reporting: its last report stays
# good for under 15 s (two more samples), and the fourth adds nothing.
run_sampler boot-aging - - -
# The music played while the report was good, once, and stopped with it.
[ "$(sound)" = "start stop" ] || fail "the aging music must play once through boot aging and stop with the report: $(sound)"
[ -e "$RUN_DIR/aging-sound.pid" ] && fail "a stopped aging music left its pid"
[ "$(aging)" = '[115,15,null,false]' ] || fail "a stale report must add nothing: $(aging)"
[ "$(cat "$tmp_dir/aging_seconds")" = 115 ] || fail "the total must be on disk once aging stops: $(cat "$tmp_dir/aging_seconds")"
# A restart keeps the total; the menu adds nothing and marks boot aging done;
# item 9 adds again.
echo "menu 1000" >"$RUN_DIR/screen"
: >"$FF_TEST_SOUND_LOG"
run_sampler menu item-9 item-9
# Off on the menu, on in item 9 and still on there; run_hardware's
# aging_sound_off stops it and waits until it has.
[ "$(sound)" = "start" ] || fail "the aging music must start in item 9, once: $(sound)"
aging_sound_off
[ "$(sound)" = "start stop" ] || fail "aging_sound_off must stop the music and wait for it: $(sound)"
aging_sound_off # nothing playing: nothing to do
# One that gives up (no sound output) is not restarted every sample.
# (Its own sampler run; the aging state the checks below read is put back.)
mkdir -p "$tmp_dir/keep"; cp -p "$tmp_dir/aging_seconds" "$tmp_dir/www/status.json" "$RUN_DIR/screen" "$tmp_dir/keep/"
cp "$SCRIPTS/unit-checks.sh" "$tmp_dir/aging-sound.real"
printf '%s\n' 'echo start >>"$FF_TEST_SOUND_LOG"; exit 1' >"$SCRIPTS/unit-checks.sh"
: >"$FF_TEST_SOUND_LOG"; echo "item-9 1000" >"$RUN_DIR/screen"
run_sampler item-9 item-9 item-9
[ "$(sound)" = "start" ] || fail "an aging music that gave up was started again: $(sound)"
aging_sound_off; mv "$tmp_dir/aging-sound.real" "$SCRIPTS/unit-checks.sh"
cp -p "$tmp_dir/keep/aging_seconds" "$tmp_dir/aging_seconds"; cp -p "$tmp_dir/keep/status.json" "$tmp_dir/www/status.json"; cp -p "$tmp_dir/keep/screen" "$RUN_DIR/screen"
grep -A5 '^run_hardware()' "$burnin" | grep -Fxq '  { flock 9; : >"$RUN_DIR/hardware.busy"; } 9>"$RUN_DIR/aging-sound.lock"' &&
  grep -A6 '^run_hardware()' "$burnin" | grep -q '^  aging_sound_off$' || fail "run_hardware must hold the music off, then stop it, before the speaker check"
# A sampler that decided on item 9 before the page reached item 7, and acts
# after run_hardware stopped the music, starts nothing (PR #560 review F1).
: >"$FF_TEST_SOUND_LOG"; : >"$RUN_DIR/hardware.busy"
RESULTS="$tmp_dir" aging_sound_on
[ -z "$(sound)" ] && [ ! -e "$RUN_DIR/aging-sound.pid" ] || fail "the aging music started during a hardware run: $(sound)"
rm -f "$RUN_DIR/hardware.busy"
# The player holds no lock: a hardware run can take it while music plays.
RESULTS="$tmp_dir" aging_sound_on
for _ in $(seq 50); do [ "$(sound)" = "start" ] && break; /bin/sleep 0.1; done # it starts in the background
[ "$(sound)" = "start" ] || fail "the aging music must start again after the run: $(sound)"
timeout 5 flock "$RUN_DIR/aging-sound.lock" true || fail "the aging music must not hold aging-sound.lock"
aging_sound_off
[ "$(aging)" = '[125,10,"item-9",true]' ] || fail "the total must carry over a restart and grow in item 9: $(aging)"
[ -e "$RUN_DIR/boot_aging_done" ] || fail "the menu must mark boot aging done"
# While aging runs the total reaches the disk every 30 s, not every sample:
# the 10 s of item 9 above were never saved (a power pull loses under 30 s),
# so this run starts from 115, and its sixth sample saves 115 + 30.
[ "$(cat "$tmp_dir/aging_seconds")" = 115 ] || fail "the total must not be written on every sample"
rm -f "$RUN_DIR/boot_aging_done"; echo "item-9 1000" >"$RUN_DIR/screen"
run_sampler item-9 item-9 item-9 item-9 item-9 item-9
[ "$(cat "$tmp_dir/aging_seconds")" = 145 ] || fail "the total must be saved every $AGING_SAVE_SECONDS s: $(cat "$tmp_dir/aging_seconds")"
# A total that cannot be read starts from 0 rather than stopping the test.
rm -f "$RUN_DIR/boot_aging_done"; echo "garbage" >"$tmp_dir/aging_seconds"; echo "qr 1000" >"$RUN_DIR/screen"
run_sampler qr
[ "$(aging)" = '[0,0,"qr",false]' ] || fail "an unreadable total: $(aging)"
grep -Eq '^AGING_SCREENS="boot-aging item-9 item-10 item-11"$' "$burnin" || fail "AGING_SCREENS changed: update burnin.js and this test"

# --- the loopback server --------------------------------------------------------
command -v python3 >/dev/null || fail "python3 is needed for the server tests"
command -v curl >/dev/null || fail "curl is needed for the server tests"
grep -Fq 'python3 "$SCRIPTS/ff1-burnin-server.py" --port "$BURNIN_PORT" --www "$WWW" --run-dir "$RUN_DIR" --uptime "$UPTIME"' "$burnin" || \
  fail "ff1-burnin.sh must start ff1-burnin-server.py on its default (loopback) bind"
if grep -vE '^[[:space:]]*#' "$burnin" | grep -Eq 'http\.server|--bind'; then
  fail "ff1-burnin.sh must not start another server or choose a bind address"
fi
python3 "$server" --port 1 --bind 0.0.0.0 --www "$tmp_dir" --run-dir "$tmp_dir" 2>/dev/null && fail "the server must refuse a bind that is not loopback"
port=$(python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])')
mkdir -p "$tmp_dir/srv/burnin"; echo page >"$tmp_dir/srv/burnin/index.html"
rm -f "$RUN_DIR/screen" "$RUN_DIR/hardware.request"
echo "1234.56 99.00" >"$tmp_dir/uptime"
python3 "$server" --port "$port" --www "$tmp_dir/srv" --run-dir "$RUN_DIR" --uptime "$tmp_dir/uptime" &
server_pid=$!
wait_for_port "$port" || fail "the server did not start"
base="http://127.0.0.1:$port"
post() { curl -s -o /dev/null -w '%{http_code}' -X POST -H 'Content-Type: application/json' --data-binary "$2" "$base$1"; }
[ "$(curl -s "$base/burnin/index.html")" = page ] || fail "the server must serve the static tree"
[ "$(post /state '{"screen":"item-9"}')" = 204 ] || fail "POST /state"
[ "$(cat "$RUN_DIR/screen")" = "item-9 1234" ] || fail "POST /state must write '<screen> <uptime>': $(cat "$RUN_DIR/screen")"
[ "$(screen_now 1240)" = item-9 ] || fail "the sampler must read what the server wrote"
for bad in '{"screen":"../x"}' '{"screen":"a b"}' '{"screen":5}' '{}' '[1]' 'not json' "{\"screen\":\"$(printf 'a%.0s' {1..33})\"}"; do
  [ "$(post /state "$bad")" = 400 ] || fail "POST /state must refuse $bad"
done
[ "$(cat "$RUN_DIR/screen")" = "item-9 1234" ] || fail "a refused report must change nothing"
[ "$(post /run/hardware '{"id":"abc123"}')" = 204 ] || fail "POST /run/hardware"
[ "$(take_request)" = abc123 ] || fail "POST /run/hardware must write the id the script takes"
[ "$(post /run/hardware '{"id":"../x"}')" = 400 ] && [ "$(post /run/hardware '{}')" = 400 ] || fail "POST /run/hardware must refuse a bad id"
[ ! -e "$RUN_DIR/hardware.request" ] || fail "a refused request must write nothing"
[ "$(post /nothing '{}')" = 404 ] || fail "an unknown POST path"
[ "$(post /state "{\"screen\":\"qr\",\"pad\":\"$(printf 'a%.0s' {1..2000})\"}")" = 400 ] || fail "an oversized body must be refused"
# Loopback only: the unit's other addresses do not answer.
for ip in $(hostname -I 2>/dev/null); do
  case "$ip" in 127.*|*:*) continue ;; esac
  curl -s -m 2 -o /dev/null "http://$ip:$port/burnin/index.html" && fail "the server answers on $ip: it must bind loopback only"
done
# The thermal sampler's three: a run asked for and ended, and the load's counters.
[ "$(cat "$RUN_DIR/thermal.want")" = "- - 1234" ] || fail "POST /state with no run must write '- - <uptime>' to thermal.want: $(cat "$RUN_DIR/thermal.want")"
[ "$(post /state '{"screen":"item-10","run":"abc123","kind":"stress"}')" = 204 ] && [ "$(cat "$RUN_DIR/thermal.want")" = "abc123 stress 1234" ] || fail "POST /state must write the wanted run and its kind"
[ "$(post /state '{"screen":"menu","run":"","kind":""}')" = 204 ] && [ "$(cat "$RUN_DIR/thermal.want")" = "- - 1234" ] || fail "POST /state with an empty run wants none"
for bad in '{"screen":"item-10","run":"abc123"}' '{"screen":"item-10","run":"abc123","kind":"Stress"}' '{"screen":"item-10","run":"abc123","kind":5}' '{"screen":"menu","kind":"stress"}'; do
  [ "$(post /state "$bad")" = 400 ] || fail "POST /state must refuse $bad"
done
[ "$(post /thermal/start '{"id":"abc123"}')" = 404 ] && [ "$(post /thermal/stop '{"id":"abc123"}')" = 404 ] || fail "there is no start or stop command"
[ "$(post /thermal/report '{"run":"abc123","phase":"full","frames":11,"loops":4000,"clip":30,"lost":false}')" = 204 ] || fail "POST /thermal/report"
[ "$(cat "$RUN_DIR/thermal.report")" = "abc123 full 11 4000 30 0 1234" ] || fail "POST /thermal/report must write '<run> <phase> <frames> <loops> <clip> <lost> <uptime>': $(cat "$RUN_DIR/thermal.report")"
[ "$(post /thermal/report '{"run":"abc123","phase":"full","frames":12,"loops":4000,"clip":30,"lost":true}')" = 204 ] && [ "$(cut -d' ' -f6 "$RUN_DIR/thermal.report")" = 1 ] || fail "a lost context must be reported"
for bad in ABC123 abc12 abc1234 ../x..; do
  [ "$(post /state "{\"screen\":\"item-10\",\"run\":\"$bad\",\"kind\":\"stress\"}")" = 400 ] || fail "POST /state must refuse the run $bad"
done
[ "$(post /state '{"screen":"item-10","run":5,"kind":"stress"}')" = 400 ] || fail "POST /state must refuse a run that is not text"
[ "$(cat "$RUN_DIR/thermal.want")" = "- - 1234" ] && [ "$(cat "$RUN_DIR/screen")" = "menu 1234" ] || fail "a refused report must change nothing"
for bad in '{"run":"abc123","phase":"full","frames":-1,"loops":0,"clip":0}' '{"run":"abc123","phase":"full","frames":"1","loops":0,"clip":0}' '{"run":"abc123","phase":"full","frames":1.5,"loops":0,"clip":0}' \
  '{"run":"abc123","phase":"full","frames":true,"loops":0,"clip":0}' '{"run":"abc123","phase":"full","frames":1}' '{"run":"x","phase":"full","frames":1,"loops":0,"clip":0}' \
  '{"run":"abc123","frames":1,"loops":0,"clip":0}' '{"run":"abc123","phase":"a b","frames":1,"loops":0,"clip":0}'; do
  [ "$(post /thermal/report "$bad")" = 400 ] || fail "POST /thermal/report must refuse $bad"
done
[ "$(cut -d' ' -f3 "$RUN_DIR/thermal.report")" = 12 ] || fail "a refused report must change nothing"
kill "$server_pid" 2>/dev/null; server_pid=""

# --- the thermal sampler (ff1-thermal.py) -----------------------------------------
# Started by ff1-burnin.sh after the panel is at its shipping level and before
# the screen; the main loop copies a finished record to the stick.
grep -Fq 'python3 "$SCRIPTS/ff1-thermal.py" --run-dir "$RUN_DIR" --www "$WWW" --results "$RESULTS" --log-root "$LOG_ROOT"' "$burnin" || \
  fail "ff1-burnin.sh must start the thermal sampler"
ship_at=$(grep -n 'unit-checks.sh" ship ' "$burnin" | cut -d: -f1 | head -n 1)
thermal_at=$(grep -n 'python3 "$SCRIPTS/ff1-thermal.py"' "$burnin" | cut -d: -f1 | head -n 1)
screen_at=$(grep -n '^screen_loop &' "$burnin" | cut -d: -f1 | head -n 1)
[ "$ship_at" -lt "$thermal_at" ] && [ "$thermal_at" -lt "$screen_at" ] || fail "the thermal sampler must start after the ship settings and before the screen"
grep -Fq 'if [ -f "$RUN_DIR/copy.request" ]; then' "$burnin" || fail "the main loop must copy a finished thermal record to the stick"
grep -Eq '^const LOAD_VERSIONS = \{ stress: [1-9][0-9]*, artwork: [1-9][0-9]* \};' "$page_dir/burnin.js" || fail "burnin.js LOAD_VERSIONS must be readable by ff1-burnin.sh"
grep -Fq -- '--load-versions "${LOAD_VERSIONS:-stress=0,artwork=0}"' "$burnin" || fail "ff1-burnin.sh must pass the load versions to the thermal sampler"
THERMAL="$thermal" VECTOR="$thermal_vector" python3 - <<'PY' || fail "ff1-thermal.py tests failed"
import importlib.util, json, os, struct, sys, tempfile, types

spec = importlib.util.spec_from_file_location("th", os.environ["THERMAL"])
th = importlib.util.module_from_spec(spec)
spec.loader.exec_module(th)

# gpu_metrics: revision 2.1 only; any other layout is refused, not guessed.
table = bytearray(120)
struct.pack_into("<HBB", table, 0, 120, 2, 1)
struct.pack_into("<8H", table, 8, 7000, 7100, 7250, 0xFFFF, 7000, 7000, 7000, 7000)
struct.pack_into("<H", table, 40, 30012)
struct.pack_into("<8H", table, 48, *[1500] * 8)
struct.pack_into("<I", table, 108, 0x41)
m = th.parse_gpu_metrics(bytes(table))
assert m["throttler"] == 0x41 and abs(m["power"] - 30.012) < 1e-9 and max(m["cores"]) == 72.5 and len(m["cores"]) == 7, m
assert abs(m["cores_w"] - 12.0) < 1e-9
struct.pack_into("<HBB", table, 0, 120, 2, 2)
assert th.parse_gpu_metrics(bytes(table)) is None, "another revision must be refused"
assert th.parse_gpu_metrics(None) is None and th.parse_gpu_metrics(b"\0" * 20) is None
assert th.THERMAL_BITS == 0x670 and th.POWER_BITS == 0xF and not th.THERMAL_BITS & th.POWER_BITS

# The QR alphabet: QR alphanumeric characters only, no space and no colon.
assert len(th.ALPHABET) == 43 and len(set(th.ALPHABET)) == 43
assert all(c in "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ $%*+-./:" for c in th.ALPHABET) and " " not in th.ALPHABET and ":" not in th.ALPHABET
assert th.code(None) == "//" and th.code(10 ** 9) == "/." and th.code(-5) == "00" and th.code(44) == "11"
assert th.PAGE_PAYLOAD + 42 <= 970, "a page with its prefix fits a version 20 code at level M"


def decode(text):
    """The decoder the records server has to match (ff-factory-qc)."""
    vals = [th.ALPHABET.index(text[i]) * 43 + th.ALPHABET.index(text[i + 1]) for i in range(0, len(text), 2)]
    vals = [None if v == th.MISSING else v for v in vals]
    it = iter(vals)
    names = ("format", "load_version", "interval", "series", "points", "major", "minor", "patch", "bios_year", "bios_month", "bios_day", "ended", "hot0", "dimm0", "nvme0",
             "uptime10", "since10", "brightness", "dimm_max", "dimm_crit", "nvme_limit", "metrics", "frames_unit", "loops_unit", "phases")
    head = {n: next(it) for n in names}
    head["phase"] = [(next(it), next(it), next(it)) for _ in range(head["phases"])]
    head["stop"] = [(next(it), next(it), next(it)) for _ in range(next(it))]
    rest = list(it)
    assert len(rest) == head["series"] * head["points"], (len(rest), head)
    series = {name: rest[k * head["points"]:(k + 1) * head["points"]] for k, name in enumerate(th.SERIES)}
    return head, series


class Fake:
    """Sensors with settable readings; one DIMM unless dimms is emptied."""
    def __init__(self):
        self.hot, self.dimm, self.nvme, self.thr, self.busy, self.dimms = 70.0, 50.0, 45.0, 0x1, 99, True

    def limits(self):
        return {"dimms": [{"max": 55.0, "crit": 85.0}] if self.dimms else [], "nvme": 94.85}

    def sample(self):
        return {"cores": [self.hot] * 8, "gpu": 60.0, "dimms": [self.dimm] if self.dimms else [], "nvme": self.nvme, "power": 30.0,
                "cores_w": 12.0, "throttler": self.thr, "cpu_mhz": 2800.0, "gpu_mhz": 1600.0, "gpu_busy": self.busy, "vcn_busy": 20,
                "metrics": True, "hot": self.hot, "dimm": self.dimm if self.dimms else None}


class Rig:
    def __init__(self, phases=None, root=None, session="s1", fake=None):
        self.d = root or tempfile.mkdtemp()
        for sub in ("run", "www", "log/" + session):
            os.makedirs(os.path.join(self.d, sub), exist_ok=True)
        self.a = types.SimpleNamespace(run_dir=self.d + "/run", www=self.d + "/www", results=self.d + "/log/" + session,
                                       log_root=self.d + "/log", version="3.2.0", load_versions={"stress": 1, "artwork": 2}, kernel="k", bios="b", bios_date="03/21/2026", brightness=95,
                                       uptime="/nonexistent", phases={"stress": phases} if phases else {})
        self.now, self.f = 1000.0, fake or Fake()
        self.s = th.Sampler(self.a, self.f, clock=lambda: self.now)
        self.counts = {"frames": 0, "loops": 0, "clip": 0}
        self.rates = {"frames": 11, "loops": 4000, "clip": 30}
        self.lost = 0
        self.want = "- -"
        self.page = None

    def start(self, run_id, kind="stress"):
        self.want = f"{run_id} {kind}"

    def leave(self):
        self.want = "- -"

    def step(self, n=1, report=True, screen="item-9"):
        for _ in range(n):
            self.now += 1
            open(self.a.run_dir + "/screen", "w").write(f"{screen} {self.now}")
            if self.want is not None:
                open(self.a.run_dir + "/thermal.want", "w").write(f"{self.want} {self.now}")
            if report and self.s.run:
                for k in self.counts:
                    self.counts[k] += self.rates[k]
                c = self.counts
                # The page of a phase: by default the one the sampler is in.
                phase = self.page or self.s.run["phases"][min(self.s.run["phase"], len(self.s.run["phases"]) - 1)]["name"]
                open(self.a.run_dir + "/thermal.report", "w").write(
                    f"{self.s.run['id']} {phase} {c['frames']} {c['loops']} {c['clip']} {self.lost} {self.now}")
            self.s.tick()

    def json(self):
        return json.load(open(self.a.www + "/thermal.json"))


# Outside a run thermal.json still moves: `at` is the heartbeat, hold and bad are always there.
r = Rig()
r.step(1, screen="menu"); first = r.json()
r.step(1, screen="menu"); second = r.json()
assert second["at"] > first["at"] and first["hold"] is None and first["bad"] == [] and first["run"] is None and first["records"] == {}

# A whole hour: three phases, a complete record, five pages, no latch.
r.start("abc123"); r.step(1)
j = r.json(); assert j["run"]["id"] == "abc123" and j["run"]["kind"] == "stress" and j["run"]["phase"] == "full" and 2390 <= j["run"]["left"] <= 2400, j
r.step(2400); assert r.json()["run"]["phase"] == "memory"
r.step(1205)
j = r.json(); rec = j["records"]["stress"]
assert j["run"] is None and j["bad"] == [] and rec["complete"] and rec["run"] == "ABC123" and rec["ended"] == "complete", j
assert len(rec["pages"]) == 5 and all(len(p) <= th.PAGE_PAYLOAD for p in rec["pages"]), [len(p) for p in rec["pages"]]
disk = json.load(open(r.a.results + "/thermal-ABC123.json"))
assert [(p["name"], p["state"]) for p in disk["phases"]] == [("full", "ran"), ("memory", "ran"), ("cooldown", "ran")]
full = disk["phases"][0]["summary"]
assert abs(full["power_cap_seconds"] - 2400) <= 2 and full["thermal_seconds"] == 0 and full["thermal_onsets"] == 0, full
assert full["hot"]["last_minute"] == 70.0 and full["hot"]["rise_5min"] == 0.0 and full["dimm_over_max_seconds"] == 0
assert os.path.exists(r.a.run_dir + "/copy.request"), "a finished run asks the main loop for the stick copy"
lines = open(r.a.results + "/thermal.csv").read().splitlines()
assert lines[0].startswith("uptime,run,phase,phase_s,hot,core0") and 3595 <= len(lines) - 1 <= 3605, len(lines)
head, series = decode("".join(rec["pages"]))
assert head["format"] == 1 and head["points"] == 240 and head["interval"] == 15 and head["ended"] == 0 and head["brightness"] == 95
assert (head["bios_year"], head["bios_month"], head["bios_day"]) == (26, 3, 21) and th.bios_date_parts("x") == [None] * 3 and th.bios_date_parts("00/00/0000") == [None] * 3 and th.bios_date_parts("13/01/2026") == [None] * 3
assert (head["major"], head["minor"], head["patch"]) == (3, 2, 0) and head["dimm_crit"] == 1050 and head["nvme_limit"] == 1148 and head["stop"] == []
assert [p[2] for p in head["phase"]] == [0, 0, 0] and [p[0] for p in head["phase"]] == [240, 90, 30]
assert series["hot"][5] == 900 and series["dimm"][5] == 700 and series["power"][5] == 600, (series["hot"][5], series["power"][5])
assert series["limiter"][5] == 15 and series["frames"][5] * head["frames_unit"] == 1100 and abs(series["loops"][5] * head["loops_unit"] - 4000) < head["loops_unit"]
# The shared vector: ff-factory-qc's decoder is tested against the same text.
vector = os.environ.get("VECTOR")
if vector and os.environ.get("WRITE_VECTOR"):
    json.dump({"pages": rec["pages"], "head": head, "series": series}, open(vector, "w"), indent=1)
if vector:
    want = json.load(open(vector))
    assert want["pages"] == rec["pages"], "the QR text changed: bump QR_FORMAT and update the vector in both repositories"

# A key in the first minute ends the run; too short to replace the finished hour.
r.start("short1"); r.step(20)
r.leave(); r.step(1)
j = r.json(); assert j["run"] is None and j["records"]["stress"]["run"] == "ABC123", "a stray Enter must not replace a finished hour"
assert json.load(open(r.a.results + "/thermal-SHORT1.json"))["ended"] == "key"
# Asked for and cancelled within one tick: no run, nothing latched.
r.start("quick1"); r.leave(); r.step(20, report=False)
assert r.json()["run"] is None and r.json()["bad"] == [] and not os.path.exists(r.a.results + "/thermal-QUICK1.json")
# Left, entered again and left again within one tick: the active run ends as a key, the new one never begins.
r.start("activ1"); r.step(30); r.leave(); r.start("newone"); r.leave(); r.step(20, report=False)
assert r.json()["run"] is None and r.json()["bad"] == [], r.json()
assert json.load(open(r.a.results + "/thermal-ACTIV1.json"))["ended"] == "key" and not os.path.exists(r.a.results + "/thermal-NEWONE.json")
# Entered again under a new id while another runs: the old one ends, the new one begins.
r.start("first1"); r.step(5); r.start("other1"); r.step(2)
assert r.json()["run"]["id"] == "other1" and json.load(open(r.a.results + "/thermal-FIRST1.json"))["ended"] == "key"
# The page's reports gone stale end nothing by themselves.
r.want = None; r.step(10); assert r.json()["run"]["id"] == "other1"
r.want = "other1 stress"
# The page gone (no report for 15 s): the run ends as a restart.
r.step(20, report=False)
assert r.json()["run"] is None and json.load(open(r.a.results + "/thermal-OTHER1.json"))["ended"] == "restart"
assert r.json()["bad"] == ["thermal load stopped: no report"], "a load page that stopped posting is red, browser restart or not"

# A power pull mid-run leaves the phases that ended on disk, and a new session shows the old complete run.
r2 = Rig(root=r.d, session="s2")
assert r2.json() if r2.step(1, screen="menu") else True
j = r2.json(); assert j["records"]["stress"]["run"] == "ABC123" and j["records"]["stress"]["session"] == "s1" and j["session"] == "s2", j

# Protective stops need three samples in a row; one bad read ends nothing.
r = Rig(); r.start("dimm01"); r.step(5)
r.f.dimm = 86.0; r.step(2); r.f.dimm = None; r.step(1); r.f.dimm = 86.0; r.step(2)
assert r.s.run["phases"][r.s.run["phase"]]["name"] == "full", "a missing value breaks the row"
r.step(1)
assert r.s.run["phases"][r.s.run["phase"]]["name"] == "memory" and r.s.run["stops"][0]["part"] == "dimm"
r.step(3)
assert r.s.run["phases"][r.s.run["phase"]]["name"] == "cooldown", "the memory phase is stopped too while the DIMM is still over"
r.step(3); j = r.json()
assert j["run"]["phase"] == "cooldown" and j["bad"] == [] and j["hold"] is None, "a DIMM stop is not red and cooldown is not stopped"
r.f.dimm = 50.0; r.step(300); rec = r.json()["records"]["stress"]
assert rec["complete"] and rec["stops"] == ["dimm", "dimm"], rec
head, _ = decode("".join(rec["pages"]))
assert [s[0] for s in head["stop"]] == [0, 0] and [p[2] for p in head["phase"]] == [1, 1, 0]

# The chip over its limit: a fault, latched; the run ends and none starts again this session.
r = Rig(); r.start("chip01"); r.step(5); r.f.hot = 100.0; r.step(2)
assert r.json()["hold"] is None
r.step(1); j = r.json()
assert j["hold"] == "chip" and j["run"] is None and any(b.startswith("chip") for b in j["bad"]), j
r.f.hot = 60.0; r.start("chip02"); r.step(5); j = r.json()
assert j["hold"] == "chip" and j["run"] is None and len(j["bad"]) == 1, "a chip stop holds for the session"
assert json.load(open(r.a.results + "/thermal-CHIP01.json"))["ended"] == "chip"
# The reading that fired the stop is in the record, not only the two before it.
r = Rig(); r.start("chip03"); r.step(70); r.f.hot = 100.0; r.step(2); r.f.hot = 110.0; r.step(1)
rec = json.load(open(r.a.results + "/thermal-CHIP03.json"))
_, series = decode("".join(rec["qr"]))
assert rec["ended"] == "chip" and max(v for v in series["hot_max"] if v is not None) == 1300, series["hot_max"]
assert open(r.a.results + "/thermal.csv").read().rstrip().splitlines()[-1].count(",110") >= 1, "the 1 Hz log has the reading too"
# A chip-stopped run of a minute or more replaces an older complete record: the fault leaves the unit by QR.
old = {"seconds": 3600, "complete": True, "ended": "complete"}
assert th.Sampler.better({"seconds": 70, "complete": False, "ended": "chip"}, old)
assert not th.Sampler.better({"seconds": 70, "complete": False, "ended": "key"}, old)
assert not th.Sampler.better({"seconds": 30, "complete": False, "ended": "chip"}, old)
# A record of another schema on disk is passed over.
# Across a restart the newest complete run is kept, whatever the random ids sort as.
r = Rig(phases=(("full", 40), ("cooldown", 30))); r.start("zzzzzz"); r.step(75); r.start("aaaaaa"); r.step(75)
assert r.json()["records"]["stress"]["run"] == "AAAAAA"
r8 = Rig(root=r.d); r8.step(1, screen="menu"); assert r8.json()["records"]["stress"]["run"] == "AAAAAA", r8.json()["records"]["stress"]["run"]
r = Rig(); r.start("chip01"); r.step(5); r.f.hot = 100.0; r.step(3)
os.makedirs(r.d + "/log/s0", exist_ok=True); json.dump({"qr": ["X"], "seconds": 9999, "complete": True}, open(r.d + "/log/s0/thermal-OLDONE.json", "w"))
r9 = Rig(root=r.d, session="s9"); r9.step(1, screen="menu"); assert r9.json()["records"] == {}

# Outside a run the stops hold on every aging screen and release 10 C under the limit.
r = Rig(); r.f.nvme = 95.0; r.step(5, screen="menu")
assert r.json()["hold"] is None, "no hold on a screen with no load"
r.step(3, screen="boot-aging"); assert r.json()["hold"] == "nvme"
r.f.nvme = 90.0; r.step(2, screen="boot-aging"); assert r.json()["hold"] == "nvme"
r.f.nvme = 84.0; r.step(1, screen="boot-aging"); j = r.json(); assert j["hold"] is None and j["bad"] == []
r.step(130, screen="item-9")
minutes = open(r.a.results + "/thermal-minutes.csv").read().splitlines()
assert minutes[0].startswith("uptime,hot_max") and any("stop:nvme" in m for m in minutes) and len(minutes) >= 4, minutes

# The page of the phase before goes on posting for a moment after a change: its work is not the new phase's.
r = Rig(phases=(("full", 30), ("memory", 60), ("cooldown", 30))); r.start("carry1"); r.step(31)
assert r.s.run["phases"][r.s.run["phase"]]["name"] == "memory"
r.page = "full"; r.step(3); r.page = None
assert all(row["loops"] is None and row["frames"] is None for row in r.s.run["rows"] if row["phase"] == 1), "a late report of the old page is not counted"
r.rates["loops"] = 0; r.step(100)
rec = json.load(open(r.a.results + "/thermal-CARRY1.json"))
_, series = decode("".join(rec["qr"]))
assert series["loops"][2] == 0 and series["frames"][2] == series["frames"][3], (series["loops"][:4], series["frames"][:5])
assert len(series["hot"]) == 8, "a run a moment over its length has no extra point"
# A short last stretch joins the point before it: the readings of a stop are never left out.
tail_rows = [dict(t=float(i + 1), dt=1.0, hot=101.0 if i >= 60 else 90.0, dimm=50.0, nvme=40.0, power=30.0, throttler=0, frames=None, loops=None) for i in range(63)]
tail = th.points(tail_rows, 0.0)
assert len(tail) == 4 and tail[-1]["hot_max"] == 101.0, (len(tail), tail[-1]["hot_max"])
# No DIMM sensor: the memory phase is skipped and the record says so.
f = Fake(); f.dimms = False
r = Rig(phases=(("full", 90), ("memory", 60), ("cooldown", 30)), fake=f); r.start("nodimm"); r.step(125)
rec = r.json()["records"]["stress"]; assert rec["complete"] and rec["omitted"] == ["memory"], rec

# A load that stopped: a silent layer latches after 30 s; a slow GPU that is still busy does not.
r = Rig(phases=(("full", 200), ("cooldown", 30))); r.start("slow01"); r.step(5)
r.rates["frames"] = 0; r.step(40); assert r.json()["bad"] == [], "no frames while the GPU is busy is a measurement, not a fault"
r.f.busy = 3; r.step(40); assert any("no frames" in b for b in r.json()["bad"]), r.json()["bad"]
r = Rig(phases=(("full", 200), ("cooldown", 30))); r.start("slow02"); r.step(5)
r.rates["loops"] = 0; r.step(29); assert r.json()["bad"] == []
r.step(3); assert any("no loops" in b for b in r.json()["bad"])
r.step(170); assert len(r.json()["bad"]) == 1 and r.json()["run"]["phase"] == "cooldown", "cooldown has no layer to stop"
r = Rig(); r.start("lost01"); r.step(3); r.lost = 1; r.step(2)
assert any("context lost" in b for b in r.json()["bad"])

# The artwork load: its own phases, its own load version, its own record beside the stress test's.
r = Rig(); r.start("stres1"); r.step(3605)
r.rates = {"frames": 11, "loops": 0, "clip": 0}
r.start("works1", "artwork"); r.step(1)
j = r.json(); assert j["run"]["kind"] == "artwork" and j["run"]["phase"] == th.KINDS["artwork"][0][0], j
r.step(sum(seconds for _, seconds in th.KINDS["artwork"]) + 5)
j = r.json(); assert j["run"] is None and j["bad"] == [], j
assert j["records"]["stress"]["run"] == "STRES1" and j["records"]["artwork"]["run"] == "WORKS1" and j["records"]["artwork"]["complete"], j["records"].keys()
disk = json.load(open(r.a.results + "/thermal-WORKS1.json"))
assert disk["kind"] == "artwork" and disk["load_version"] == 2 and [p["name"] for p in disk["phases"]] == [n for n, _ in th.KINDS["artwork"]]
head, series = decode("".join(disk["qr"]))
assert head["load_version"] == 2 and head["phases"] == len(th.KINDS["artwork"]) and series["frames"][5] * head["frames_unit"] == 1100
assert len(disk["qr"]) == 3 and head["points"] == 140, (len(disk["qr"]), head["points"])
# Every loaded phase can be ended by a protective stop, and every phase has its layers.
assert all(name in th.LAYERS for phases in th.KINDS.values() for name, _ in phases)
assert all(name in th.LOADED or name == "cooldown" for phases in th.KINDS.values() for name, _ in phases)
# A work that stopped drawing is a load that stopped. The page still counts
# the frames its window is given, so the idle GPU is what shows it, after
# 30 s; a busy GPU latches nothing however few the frames.
r = Rig(); r.start("works2", "artwork"); r.step(5); r.f.busy = 3; r.step(20); assert r.json()["bad"] == []
r.step(20); assert any("GPU is idle in grit" in b for b in r.json()["bad"]), r.json()["bad"]
r = Rig(); r.start("works3", "artwork"); r.rates["frames"] = 1; r.step(120); assert r.json()["bad"] == [], r.json()["bad"]
# The stress phases are not judged by the GPU alone: their page proves its own work.
r = Rig(); r.start("works4"); r.step(5); r.f.busy = 3; r.step(60); assert r.json()["bad"] == [], r.json()["bad"]
# A kind the sampler does not know begins nothing.
r = Rig(); r.start("nokind", "other"); r.step(5); assert r.json()["run"] is None and r.json()["bad"] == []
# A new session finds each kind's record; one made before there were kinds is the stress test's.
r = Rig(phases=(("full", 40), ("cooldown", 30))); r.start("oldone"); r.step(75)
old = json.load(open(r.a.results + "/thermal-OLDONE.json")); del old["kind"]; json.dump(old, open(r.a.results + "/thermal-OLDONE.json", "w"))
r2 = Rig(root=r.d, session="s2"); r2.step(1, screen="menu"); assert r2.json()["records"]["stress"]["run"] == "OLDONE"
assert th.parse_load_versions("stress=1,artwork=2") == {"stress": 1, "artwork": 2}
assert th.parse_phases("stress:full=40,cooldown=30") == ("stress", (("full", 40), ("cooldown", 30)))
PY

# results_stick: removable, unmounted, FAT/exFAT partitions, never on a disk
# that carries an iso9660 partition (an installer stick left plugged in).
mkdir -p "$tmp_dir/bin"
cat >"$tmp_dir/bin/lsblk" <<'STUB'
#!/usr/bin/env bash
# NAME TYPE RM PKNAME FSTYPE MOUNTPOINT. sdd is an installer stick: iso9660
# plus the ISO's FAT ESP, and comes first so a missing exclusion picks it.
printf '%s\n' "nvme0n1 disk 0   " "nvme0n1p1 part 0 nvme0n1 vfat /boot" "sdd disk 1   " "sdd1 part 1 sdd iso9660 " "sdd2 part 1 sdd vfat " \
  "sda disk 1   " "sda1 part 1 sda ext4 " "sdb1 part 1 sdb vfat /media/x" "sdc1 part 1 sdc exfat "
STUB
chmod +x "$tmp_dir/bin/lsblk"
got=$(PATH="$tmp_dir/bin:$PATH" results_stick) || fail "results_stick found none"
[ "$got" = /dev/sdc1 ] || fail "results_stick: '$got'"

# --- the page logic (burnin.js) ----------------------------------------------
command -v node >/dev/null || fail "node is needed for the page tests"
DISPLAY_PAGE="$display_page" PAGE_DIR="$page_dir" THERMAL="$thermal" VECTOR="$thermal_vector" node - <<'NODE' || fail "burnin.js tests failed"
const assert = require('assert');
const fs = require('fs');
const B = require(process.env.PAGE_DIR + '/burnin.js');
const qrcode = require(process.env.PAGE_DIR + '/qrcode.js');

// The slides segment lasts exactly one pass of the display-check assembly set.
const page = fs.readFileSync(process.env.DISPLAY_PAGE, 'utf8');
const ids = page.match(/^\s*assembly:\s*\[(.*)\]/m)[1].replace(/['\s]/g, '').split(',');
const sum = ids.reduce((a, id) => a + Number(page.match(new RegExp(`\\{ id: '${id}',\\s*s: *(\\d+)`))[1]), 0);
assert.strictEqual(B.SLIDES_SECONDS, sum, `SLIDES_SECONDS ${B.SLIDES_SECONDS} != assembly pass ${sum}`);

const now = 10000;
const good = { board: 'FF1-ABCDEFGH', version: '3.1.0', started_at: now - 3600, updated_at: now - 4, checks_done_at: now - 3000, started_uptime: 100,
  checks: [{ name: 'Brightness', status: 'PASS' }, { name: 'Speakers', status: 'PLAYED' }, { name: 'Wi-Fi', status: 'PASS' }],
  sys: { cpu_max: 80, gpu_max: 70, nvme_max: 50, kernel_errors: 0, restarts: 0, wifi: 'present', bt: 'present' } };

// Green when nothing failed; each fault turns it red with its reason.
let s = B.emptyStats();
assert.deepStrictEqual(B.verdict(good, s), { ok: true, reasons: [] });
assert.deepStrictEqual(B.verdict(null, s), { ok: true, reasons: [] });
const red = (patch, want) => {
  const st = JSON.parse(JSON.stringify(good)); patch(st);
  const v = B.verdict(st, s);
  assert.strictEqual(v.ok, false, want); assert.ok(v.reasons.some(r => r.startsWith(want)), `${want}: ${v.reasons}`);
};
// The unit checks (menu item 7) are not part of the aging verdict.
const hwFail = JSON.parse(JSON.stringify(good)); hwFail.checks[2].status = 'FAIL';
assert.strictEqual(B.verdict(hwFail, s).ok, true, 'a failed unit check does not turn aging red');
red(st => { st.sys.kernel_errors = 1; }, 'kernel errors');
red(st => { st.sys.restarts = 1; }, 'Chromium restarts');
red(st => { st.sys.bt = 'lost'; }, 'Bluetooth adapter gone');
// Not seen yet (the interface can take a minute at boot) is not a failure.
const unseen = JSON.parse(JSON.stringify(good)); unseen.sys.wifi = 'unseen';
assert.strictEqual(B.verdict(unseen, s).ok, true);
// No temperature is a verdict: the unit records them (ff1-thermal.py) and the
// standard is set on the records server. What the thermal sampler latched is.
const hot = JSON.parse(JSON.stringify(good)); hot.sys.cpu_max = 99; hot.sys.gpu_max = 105; hot.sys.nvme_max = 90;
assert.strictEqual(B.verdict(hot, s).ok, true, 'a temperature alone does not turn the unit red');
assert.ok(!('cpuC' in B.LIMITS) && !('gpuC' in B.LIMITS) && !('nvmeC' in B.LIMITS));
assert.deepStrictEqual(B.verdict(good, s, 0, { at: 1, hold: 'dimm', bad: [] }), { ok: true, reasons: [] }, 'a DIMM hold is not red');
assert.deepStrictEqual(B.verdict(good, s, 0, { at: 1, hold: 'chip', bad: ['chip 101 C, over its limit'] }).reasons, ['chip 101 C, over its limit']);
assert.deepStrictEqual(B.verdict(null, s, 0, { bad: ['x'] }).reasons, [], 'no status yet: nothing is judged');

// The thermal measurement: the phases the sampler runs each have a load here.
const thermalPy = fs.readFileSync(process.env.THERMAL, 'utf8');
const kinds = Object.fromEntries([...thermalPy.matchAll(/^    "([a-z]+)": \((\(.*\))\),$/gm)].map(m => [m[1], [...m[2].matchAll(/"([a-z]+)"/g)].map(n => n[1])]));
assert.deepStrictEqual(Object.keys(kinds), Object.keys(B.LOAD_VERSIONS), 'ff1-thermal.py KINDS and burnin.js LOAD_VERSIONS name the same kinds');
assert.deepStrictEqual(Object.values(B.RUN_KINDS).sort(), Object.keys(kinds).sort(), 'every kind has its menu item');
assert.strictEqual(new Set(Object.values(B.LOAD_VERSIONS)).size, Object.keys(kinds).length, 'a record tells its kind by its load version: no two alike');
assert.deepStrictEqual(kinds.stress, Object.keys(B.PHASE_PARAMS), 'the stress phases each have a load');
assert.deepStrictEqual(kinds.artwork, [...Object.keys(B.ARTWORKS), 'cooldown'], 'the artwork phases are the works, then cooldown');
for (const phases of Object.values(kinds)) for (const ph of phases) assert.ok(B.thermalSrc(ph, 'abc123'), `phase ${ph} has a page`);
for (const [name, work] of Object.entries(B.ARTWORKS)) {
  assert.strictEqual(B.thermalSrc(name, 'abc123'), work.src);
  assert.ok(fs.existsSync(process.env.PAGE_DIR + '/..' + work.src.split('?')[0]), `the work ${name} is in the image`);
}
assert.strictEqual(B.thermalSrc('full', 'abc123'),
  '/burnin/load/thermal/index.html?c=1&res=1344&m=1&mres=544&taps=6&cpu=16&video=%2Fburnin%2Fload%2Fclip-4096sq30-hevc10.mp4&phase=full&run=abc123');
assert.strictEqual(B.thermalSrc('cooldown', 'abc123'), '/burnin/load/thermal/index.html?c=0&m=0&cpu=0&phase=cooldown&run=abc123');
assert.strictEqual(B.thermalSrc('nothing', 'abc123'), null);
for (const p of Object.values(B.PHASE_PARAMS)) for (const k of ['res', 'mres']) assert.ok(p[k] === undefined || p[k] % 4 === 0, 'a target is a whole number of tiles');
assert.ok(fs.existsSync(process.env.PAGE_DIR + '/..' + B.PHASE_PARAMS.full.video.replace('/burnin', '/burnin')), 'the clip of the thermal load exists');
let seq = 0; const id6 = B.newRunId(() => (seq++ * 0.137) % 1);
assert.ok(/^[a-z0-9]{6}$/.test(id6), id6);
assert.ok(/^[a-z0-9]{6}$/.test(B.newRunId(() => 0.999999999)));
// A QR page: the prefix, then the sampler's payload untouched.
const vector = JSON.parse(fs.readFileSync(process.env.VECTOR, 'utf8'));
const record = { run: 'ABC123', pages: vector.pages };
assert.strictEqual(B.thermalPage('FF1-ABCDEFGH', record, 0, 4321.9), 'FFT2:TH:FF1-ABCDEFGH:ABC123:1/5:4321:' + vector.pages[0]);
assert.strictEqual(B.thermalPage('FF1-ABCDEFGH', record, 5, 0), null);
assert.strictEqual(B.thermalPage('', record, 0, 0), null);
assert.strictEqual(B.thermalPage('FF1-ABCDEFGH', null, 0, 0), null);
// Every page of a full hour, with the longest prefix, is one alphanumeric
// code of at most version 20 (97 modules) at level M.
for (let k = 0; k < vector.pages.length; k++) {
  const text = B.thermalPage('FF1-WWWWWWWW', record, k, 9999999);
  assert.ok(/^[0-9A-Z $%*+\-./:]+$/.test(text) && text.length <= 970, `page ${k + 1}: ${text.length} characters`);
  const qr = qrcode(0, 'M'); qr.addData(text, 'Alphanumeric'); qr.make();
  assert.ok(qr.getModuleCount() <= 97, `page ${k + 1} is ${qr.getModuleCount()} modules`);
}
// Item 9 ends on its summary, which any key leaves.
const sum9 = B.step({ screen: 'item-9', cursor: 9, busy: false }, { type: 'key', key: 'a' });
assert.deepStrictEqual(sum9, { screen: 'aging-summary', cursor: 9, busy: false });
assert.deepStrictEqual(B.step(sum9, { type: 'key', key: 'ArrowRight', pages: 5 }), { screen: 'menu', cursor: 10, busy: false });
// A measured item ends on its record, by a key or when its run is over.
// The record's pages: Left and Right turn them, any other key leaves.
for (const n of [B.STRESS_ITEM, B.ARTWORK_ITEM]) {
  const open = { screen: `item-${n}`, cursor: n, busy: false };
  let rec = B.step(open, { type: 'run-over' });
  assert.deepStrictEqual(rec, { screen: `record-${n}`, cursor: n, busy: false, page: 0 });
  assert.deepStrictEqual(B.step(open, { type: 'key', key: 'a' }), rec);
  assert.strictEqual(B.recordOf(rec.screen), n);
  assert.strictEqual(B.step(rec, { type: 'run-over' }), rec);
  assert.strictEqual(B.step(rec, { type: 'key', key: 'ArrowLeft', pages: 5 }), rec);
  rec = B.step(rec, { type: 'key', key: 'ArrowRight', pages: 5 }); assert.strictEqual(rec.page, 1);
  for (let k = 0; k < 9; k++) rec = B.step(rec, { type: 'key', key: 'ArrowRight', pages: 5 });
  assert.strictEqual(rec.page, 4, 'the last page is the end');
  assert.strictEqual(B.step(rec, { type: 'key', key: 'ArrowLeft', pages: 5 }).page, 3);
  assert.strictEqual(B.step({ ...rec, page: 0 }, { type: 'key', key: 'ArrowRight', pages: 0 }).screen, `record-${n}`, 'no record: the arrows do nothing');
  assert.deepStrictEqual(B.step(rec, { type: 'key', key: 'Enter', pages: 5 }), { screen: 'menu', cursor: Math.min(n + 1, B.ITEMS.length), busy: false });
}
for (const st of [{ screen: 'menu', cursor: 1, busy: false }, { screen: 'item-9', cursor: 9, busy: false }, sum9]) assert.strictEqual(B.step(st, { type: 'run-over' }), st, 'run-over is a measured item\'s');
assert.strictEqual(B.recordOf('record-9'), null); assert.strictEqual(B.recordOf('item-10'), null);


// Frame rate: judged segments latch red below the limit, the WebGL works never.
s = B.recordSegment(s, 'evolved', 20 * 57, 57, false);
assert.strictEqual(B.verdict(good, s).ok, true, 'a slow WebGL work is not a failure');
s = B.recordSegment(s, 'slides', 60 * 99, 99, true);
assert.strictEqual(B.verdict(good, s).ok, true);
s = B.recordSegment(s, 'slides', 30 * 99, 99, true);
assert.strictEqual(s.fps.slides, 30, 'the worst pass is kept');
assert.strictEqual(B.verdict(good, s).ok, false);
s = B.recordSegment(s, 'slides', 60 * 99, 99, true);
assert.strictEqual(B.verdict(good, s).ok, false, 'red stays red');
assert.strictEqual(s.bad.length, 1, 'the same fault does not grow the list');

// Judged against the panel's measured rate: 28 fps on a 30 Hz station is fine.
let r30 = B.withRefresh(B.emptyStats(), 30);
assert.strictEqual(B.minFps(r30), 30 * B.LIMITS.minShare);
r30 = B.recordSegment(r30, 'slides', 28 * 99, 99, true);
assert.strictEqual(B.verdict(good, r30).ok, true, '28 fps on a 30 Hz panel');
r30 = B.recordSegment(r30, 'slides', 20 * 99, 99, true);
assert.strictEqual(B.verdict(good, r30).ok, false, '20 fps on a 30 Hz panel');
assert.strictEqual(B.withRefresh(B.emptyStats(), 0).refresh, null, 'a failed measurement keeps the default');
// The 60 fps clip on a 30 Hz panel: half its frames are never shown and count
// as dropped; that is not a fault. Beyond that allowance it is.
let v25 = B.recordVideo(B.withRefresh(B.emptyStats(), 25), 600, 3600);
assert.strictEqual(B.verdict(good, v25).ok, true, '30 fps clip on a 25 Hz panel');
v25 = B.recordVideo(B.withRefresh(B.emptyStats(), 25), 900, 3600);
assert.strictEqual(B.verdict(good, v25).ok, false, 'too many drops even for 25 Hz');
assert.strictEqual(B.dropAllowance(B.withRefresh(B.emptyStats(), 30)), B.LIMITS.maxDropShare, 'a panel at the clip\'s rate gets no extra allowance');
assert.strictEqual(B.dropAllowance(B.withRefresh(B.emptyStats(), 75)), B.LIMITS.maxDropShare, 'a faster panel gets no extra allowance');

// Video: more than 1 % dropped, or nothing decoded, is red.
let v = B.recordVideo(B.emptyStats(), 30, 3600);
assert.strictEqual(B.verdict(good, v).ok, true);
v = B.recordVideo(v, 50, 3600);
assert.strictEqual(B.verdict(good, v).ok, false);
assert.deepStrictEqual([v.dropped, v.decoded], [80, 7200]);
assert.strictEqual(B.verdict(good, B.recordVideo(B.emptyStats(), 0, 0)).ok, false);

// A stale status latches: a fresh one afterwards does not clear it.
// Staleness is the page's monotonic time since updated_at last changed.
let fr = B.trackFreshness({ seen: undefined, at: 0 }, 1000, 0);
fr = B.trackFreshness(fr, 1000, 80);
assert.strictEqual(B.staleFor(fr, 80), 80, 'the same updated_at does not refresh');
fr = B.trackFreshness(fr, 1005, 85);
assert.strictEqual(B.staleFor(fr, 86), 1, 'a new updated_at refreshes');
// A wall clock stepped forward by hours, with samples still arriving: green.
fr = B.trackFreshness(fr, 1005 + 8 * 3600, 90);
assert.strictEqual(B.verdict(good, B.latchStatus(B.emptyStats(), B.staleFor(fr, 91)), B.staleFor(fr, 91)).ok, true, 'a clock step is not a stopped sampler');
assert.strictEqual(B.verdict(good, B.emptyStats(), 91).ok, false, 'no new sample for 91 s is');
let ls = B.latchStatus(B.emptyStats(), 100);
assert.strictEqual(B.verdict(good, ls, 0).ok, false, 'stale latched');
ls = B.latchStatus(ls, 0);
assert.strictEqual(B.verdict(good, ls, 0).ok, false, 'still red after the sampler came back');
assert.strictEqual(B.verdict(good, ls, 100).reasons.length, 1, 'latched and live stale count once');

// Segment failures latch; different faults of one segment are both kept.
let sf = B.fail(B.emptyStats(), 'slides did not load');
sf = B.recordSegment(sf, 'slides', 30 * 99, 99, true);
sf = B.recordSegment(sf, 'slides', 31 * 99, 99, true);
assert.deepStrictEqual(sf.bad, ['slides did not load', 'slides 30.0 fps']);
assert.ok(B.SEGMENTS.every(seg => seg.video || seg.ready), 'every frame segment has a ready selector');

const indexHtml = fs.readFileSync(process.env.PAGE_DIR + '/index.html', 'utf8');
// The page's own script parses: a syntax error there is a black panel at the
// factory, and nothing else in CI loads it.
const inline = indexHtml.match(/<script>([\s\S]*?)<\/script>/g).pop().replace(/<\/?script>/g, '');
assert.ok(inline.includes('B.step('), 'the inline script was not found');
new (require('vm').Script)(inline, { filename: 'index.html' });
// The running hardware card states what the station needs, in both languages:
// the unit where it sits on the line, FF-QC on and not moved, and the
// operator's phone within 1 m with Bluetooth on.
assert.ok(indexHtml.includes("Test the unit where it sits on the line. The station's access point FF-QC must be on (both bands) and stay where it is, and the operator's phone, Bluetooth on, stays within 1 m of the unit"), 'the hardware card must state the station requirement');
assert.ok(indexHtml.includes('机器在产线上原位测试，不用搬动。测试工位的 FF-QC 接入点必须开启（双频）且不能移动位置；操作员的手机打开蓝牙，放在机器 1 米以内'), 'the hardware card must state the station requirement in Chinese');
assert.ok(!indexHtml.includes('marked position') && !indexHtml.includes('标记位置'), 'the hardware card must not send the unit to one marked position');
// The hardware result: the QR ff1-burnin.sh made (hardware.qr), drawn only for
// this run; never a green card, since the verdict is the phone's
// (docs/plans/factory-hw-floors.md); the app version it needs is named.
assert.ok(inline.includes("const qr = mine && h.qr ? `<div id=\"qr\">${qrSvg(h.qr)}</div>` : '';"), 'the result card must draw hardware.qr for this run only');
assert.ok(inline.includes("bad ? 'bad' : 'wait');"), 'the hardware result card must not be green');
assert.ok(!/hwPayload|FFT1\|hw/.test(inline), 'the page must not build the hardware QR itself');
assert.ok(indexHtml.includes('FF Factory QC (version 1.0.4 or later'), 'the result card must name the app version it needs');
// The pointer never shows: a clear layer over everything, iframes included,
// with no pointer of its own (owner, 2026-12-07).
assert.ok(/#shield \{ position: fixed; inset: 0; z-index: 2147483647; cursor: none;/.test(indexHtml), 'the pointer shield must cover the page with cursor: none');
assert.ok(/<div id="shield"><\/div>\s*<script/.test(indexHtml), 'the pointer shield must be the last element, over the card and the frame');
// Keys of the frame are taken before the segment's page sees them, and aging
// never judges a segment before the panel's rate is measured.
assert.ok(inline.includes("contentWindow.addEventListener('keydown', onKey, true)"), 'frame keys must be taken in the capture phase');
assert.ok(/function onKey[^}]*stopImmediatePropagation/.test(inline), 'a key must not reach the segment page');
assert.ok(/async function aging\(t\) \{[^}]*?await measureRefresh\(t\);\s*while/.test(inline), 'aging must measure the refresh rate first');
// Each round is every load segment once, in an order that changes.
const order = B.shuffled(B.SEGMENTS, () => 0).map(seg => seg.id);
assert.deepStrictEqual([...order].sort(), B.SEGMENTS.map(seg => seg.id).sort());
assert.notDeepStrictEqual(order, B.SEGMENTS.map(seg => seg.id), 'rand 0 reorders');
assert.deepStrictEqual(B.shuffled([], Math.random), []);
// Running time and corners.
assert.strictEqual(B.hms(0), '0:00:00');
assert.strictEqual(B.hms(3 * 86400 + 3661), '73:01:01');
assert.deepStrictEqual([0, 1, 2, 3, 4].map(B.cornerFor), ['top-left', 'top-right', 'bottom-right', 'bottom-left', 'top-left']);
// Session time runs on the monotonic uptime: a wall clock stepped back by
// two hours does not change it.
const mg = { ...good, started_uptime: 100 };
assert.strictEqual(B.running(mg, 3700), 3600);
assert.strictEqual(B.running({ ...mg, started_at: now + 7200 }, 3700), 3600, 'wall clock ignored');
assert.strictEqual(B.running({ ...good, started_uptime: undefined }, 3700), null, 'no started_uptime: unknown');
// The uptime estimate never goes back: the same sample read again 3 s later
// leaves it running; a new sample that lags the estimate does not pull it back.
let uc = B.advanceUptime(null, 1000, 0);
assert.strictEqual(B.uptimeAt(uc, 1), 1001);
uc = B.advanceUptime(uc, 1000, 3);
assert.strictEqual(B.uptimeAt(uc, 3.5), 1003.5, 'a repeated sample does not reset the clock');
uc = B.advanceUptime(uc, 1004, 5);
assert.strictEqual(B.uptimeAt(uc, 5), 1005, 'a lagging new sample does not move it back');
uc = B.advanceUptime(uc, 1010, 6);
assert.strictEqual(B.uptimeAt(uc, 6), 1010, 'a newer sample moves it forward');
assert.strictEqual(B.uptimeAt(null, 9), null);
assert.strictEqual(B.advanceUptime(uc, undefined, 7), uc, 'no uptime in the sample: unchanged');

// --- the flow (docs/plans/factory-test-menu.md §4.1, §4.2) ---------------------
const key = (k, repeat = false) => ({ type: 'key', key: k, repeat });
const run = (st, ...evs) => evs.reduce((acc, ev) => B.step(acc, ev), st);
// The eleven items, numbered 1-11 in order: the phone app carries the same list.
assert.deepStrictEqual(B.ITEMS.map(it => it.n), [1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11]);
assert.deepStrictEqual(B.ITEMS.map(it => `${it.en} ${it.zh}`), [
  'White: edge light leak 白场：屏边漏光', 'White: center point 白场：中心点亮度', 'White: box 白场：方框',
  'White: nine points 白场：九点均匀度', 'Black: light leak 黑场：漏光压白', 'Black: box 黑场：方框',
  'Hardware test 硬件测试', 'Black/gray loop 黑灰循环', 'Aging 老化测试', 'Stress test 压力测试', 'Artwork load 作品负载测试']);
// Where the page starts: the QR; the menu once boot aging is done (a Chromium restart).
assert.deepStrictEqual(B.initialState(null), { screen: 'qr', cursor: 1, busy: false });
assert.strictEqual(B.initialState({ boot_aging_done: false }).screen, 'qr');
assert.strictEqual(B.initialState({ boot_aging_done: true }).screen, 'menu');
// QR: any key starts boot aging; a held key does not.
const qr0 = B.initialState(null);
assert.strictEqual(B.step(qr0, key('a', true)), qr0, 'a held key is ignored on the QR');
for (const k of ['a', ' ', 'Enter', 'Escape', 'ArrowUp', 'F5']) assert.strictEqual(B.step(qr0, key(k)).screen, 'boot-aging', `any key: ${k}`);
// The warm-up counts from the session's start: a QR left up for the ten
// minutes goes straight to the menu, and boot aging plays only what is left.
assert.strictEqual(B.bootAgingLeft(0), 600);
assert.strictEqual(B.bootAgingLeft(250.5), 349.5);
assert.strictEqual(B.bootAgingLeft(600), 0);
assert.strictEqual(B.bootAgingLeft(9999), 0);
for (const bad of [null, undefined, NaN, -5, '700']) assert.strictEqual(B.bootAgingLeft(bad), 600, `unknown session time: ${bad}`);
assert.strictEqual(B.step(qr0, { ...key(' '), left: 12 }).screen, 'boot-aging');
assert.deepStrictEqual(B.step(qr0, { ...key(' '), left: 0 }), { screen: 'menu', cursor: 1, busy: false });
assert.strictEqual(B.step(qr0, { ...key(' ', true), left: 0 }), qr0, 'a held key is ignored on a warm QR too');
// The skip word, typed in order, is the one way past the warm-up.
const type = (...keys) => keys.reduce(B.typedAfter, '');
assert.strictEqual(B.SKIP_WORD, 'skip');
assert.ok(B.isSkip(type('s', 'k', 'i', 'p')) && B.isSkip(type('x', 'S', 'K', 'I', 'P')) && B.isSkip(type('s', 's', 'k', 'i', 'p')));
for (const keys of [['s', 'k', 'i'], ['s', 'k', 'Enter', 'i', 'p'], ['s', 'k', 'Shift', 'i', 'p'], ['p', 'i', 'k', 's'], ['s', 'k', 'i', 'p', 'x'], []]) {
  assert.ok(!B.isSkip(type(...keys)), `not the skip word: ${keys}`);
}
const skipped = { screen: 'menu', cursor: 1, busy: false };
assert.deepStrictEqual(B.step(qr0, { type: 'skip' }), skipped);
assert.deepStrictEqual(B.step(B.step(qr0, key(' ')), { type: 'skip' }), skipped);
for (const st of [skipped, { screen: 'item-7', cursor: 7, busy: true }, { screen: 'item-9', cursor: 9, busy: false }, { screen: 'aging-summary', cursor: 9, busy: false }, { screen: 'item-10', cursor: 10, busy: false }, { screen: 'record-11', cursor: 11, busy: false, page: 0 }]) {
  assert.strictEqual(B.step(st, { type: 'skip' }), st, `skip means nothing on ${st.screen}`);
}
// Boot aging: no key leaves it; only the end of the warm-up does.
const ba = B.step(qr0, key(' '));
for (const k of ['a', 'Enter', 'Escape', 'ArrowDown', 'q']) assert.strictEqual(B.step(ba, key(k)), ba, `no key skips boot aging: ${k}`);
assert.strictEqual(B.step(ba, { type: 'checks-done' }), ba);
assert.strictEqual(B.BOOT_AGING_SECONDS, 600);
const menu = B.step(ba, { type: 'aged' });
assert.deepStrictEqual(menu, { screen: 'menu', cursor: 1, busy: false });
assert.strictEqual(B.step(qr0, { type: 'aged' }), qr0, 'aged means nothing off boot aging');
assert.strictEqual(B.step(menu, { type: 'aged' }), menu);
// Menu: Up/Down move within 1-11, Enter opens, nothing else does anything.
assert.strictEqual(B.step(menu, key('ArrowUp')), menu, 'the cursor stops at 1');
assert.strictEqual(run(menu, key('ArrowDown'), key('ArrowDown')).cursor, 3);
assert.strictEqual(run(menu, ...Array(20).fill(key('ArrowDown'))).cursor, 11, 'the cursor stops at 11');
assert.strictEqual(run(menu, key('ArrowDown'), key('ArrowUp')).cursor, 1);
assert.strictEqual(B.step(menu, key('ArrowDown', true)), menu, 'a held key is ignored on the menu');
assert.strictEqual(B.step(menu, key('Enter', true)), menu);
for (const k of ['a', ' ', 'Escape', 'ArrowLeft', '5']) assert.strictEqual(B.step(menu, key(k)), menu, `the menu ignores ${k}`);
// Every item opens from its row and returns to the menu on any key, with the
// cursor on the next item.
for (let n = 1; n <= B.ITEMS.length; n++) {
  const at = run(menu, ...Array(n - 1).fill(key('ArrowDown')));
  let it = B.step(at, key('Enter'));
  assert.strictEqual(it.screen, `item-${n}`);
  assert.strictEqual(B.itemOf(it.screen), n);
  assert.strictEqual(B.step(it, key('x', true)), it, `a held key is ignored in item ${n}`);
  if (n === B.HARDWARE_ITEM) {
    // The hardware test: keys do nothing while the checks run.
    assert.strictEqual(it.busy, true);
    for (const k of ['a', 'Enter', 'Escape']) assert.strictEqual(B.step(it, key(k)), it, 'no key cuts the running checks');
    it = B.step(it, { type: 'checks-done' });
    assert.strictEqual(it.busy, false);
  } else {
    assert.strictEqual(it.busy, false);
    assert.strictEqual(B.step(it, { type: 'checks-done' }), it);
  }
  let back = B.step(it, key('x'));
  if (n === B.AGING_ITEM || B.RUN_KINDS[n]) {
    // Item 9: the key ends the loop and shows the summary; 10 and 11: the
    // key ends the run and shows the record. The next key leaves it.
    assert.strictEqual(back.screen, n === B.AGING_ITEM ? 'aging-summary' : `record-${n}`);
    assert.strictEqual(B.step(back, key('x', true)), back);
    back = B.step(back, key('x'));
  }
  assert.deepStrictEqual(back, { screen: 'menu', cursor: Math.min(n + 1, B.ITEMS.length), busy: false }, `item ${n} returns with the cursor on the next`);
}
// Opening the hardware test again runs it again (busy again).
assert.strictEqual(run(menu, ...Array(6).fill(key('ArrowDown')), key('Enter'), { type: 'checks-done' }, key('x'), key('ArrowUp'), key('Enter')).busy, true);
assert.strictEqual(B.itemOf('menu'), null); assert.strictEqual(B.itemOf('item-12'), null); assert.strictEqual(B.itemOf('item-0'), null); assert.strictEqual(B.itemOf('item-11'), 11);
// The screens that count as aging: the page's list and the script's are one.
assert.deepStrictEqual(B.AGING_SCREENS, ['boot-aging', 'item-9', 'item-10', 'item-11']);
assert.ok(/^[a-z0-9-]{1,32}$/.test('aging-summary') && B.ITEMS.every(it => /^[a-z0-9-]{1,32}$/.test(`item-${it.n}`) && /^[a-z0-9-]{1,32}$/.test(`record-${it.n}`)), 'every screen name passes the server');

// --- the patterns (§4.2) ----------------------------------------------------------
assert.deepStrictEqual(B.GEOMETRY.CENTERS, [0.1, 0.5, 0.9]);
assert.strictEqual(B.GEOMETRY.ZONE, 0.8); assert.strictEqual(B.GEOMETRY.DIAMETER, 0.12); assert.strictEqual(B.GEOMETRY.LINE, 2);
const P = n => B.pattern(n, 1920, 1920);
assert.deepStrictEqual([1, 2, 3, 4, 5, 6].map(n => P(n).bg), ['#fff', '#fff', '#fff', '#fff', '#000', '#000']);
assert.deepStrictEqual([P(3).fg, P(6).fg], ['#000', '#fff'], 'black box on white, white box on black');
assert.ok(P(1).circles.length === 0 && P(1).box === null && P(5).circles.length === 0 && P(5).box === null, 'the leak fields are plain');
// The box is Zone A: the centered 1536 x 1536 on 1920 x 1920.
assert.deepStrictEqual(P(3).box, { x: 192, y: 192, w: 1536, h: 1536 });
assert.deepStrictEqual(P(6).box, P(3).box);
// Nine circles at 10/50/90 %, P1 top left, row by row; item 2 is P5 alone.
const nine = P(4).circles;
assert.deepStrictEqual(nine.map(c => c.label), ['P1', 'P2', 'P3', 'P4', 'P5', 'P6', 'P7', 'P8', 'P9']);
assert.deepStrictEqual(nine.map(c => [c.cx, c.cy]), [
  [192, 192], [960, 192], [1728, 192], [192, 960], [960, 960], [1728, 960], [192, 1728], [960, 1728], [1728, 1728]]);
assert.ok(nine.every(c => Math.abs(c.r * 2 - 230.4) < 1e-9), 'diameter 12 % of the side');
assert.deepStrictEqual(P(2).circles.map(c => [c.label, c.cx, c.cy]), [['P5', 960, 960]]);
// Everything drawn stays on the panel: circle, outline and label.
assert.ok(nine.every(c => c.cx - c.r - P(4).line >= 0 && c.cy + c.r + P(4).line + P(4).labelPx * 1.5 <= 1920), 'circles and labels fit');
// Fractions, so another panel needs no change.
assert.deepStrictEqual(B.pattern(3, 3840, 2160).box, { x: 384, y: 216, w: 3072, h: 1728 });
assert.deepStrictEqual(B.pattern(4, 3840, 2160).circles[8], { label: 'P9', cx: 3456, cy: 1944, r: 0.12 * 2160 / 2 });
assert.deepStrictEqual([7, 8, 9, 0].map(n => B.pattern(n, 1920, 1920)), [null, null, null, null]);
// Item 8: black 15 s, gray 15 s, looping.
assert.deepStrictEqual([0, 14.9, 15, 29.9, 30, 44.9, 45, 3600].map(B.blackGrayAt),
  ['rgb(0,0,0)', 'rgb(0,0,0)', 'rgb(128,128,128)', 'rgb(128,128,128)', 'rgb(0,0,0)', 'rgb(0,0,0)', 'rgb(128,128,128)', 'rgb(0,0,0)']);

// --- the two QR codes (§4.1, §4.3; ff-factory-qc docs/spec.md §4) ----------------
assert.strictEqual(B.idPayload('FF1-ABCDEFGH'), 'FFT1|id|FF1-ABCDEFGH');
assert.strictEqual(B.agingPayload('FF1-ABCDEFGH', 86400), 'FFT1|aging|FF1-ABCDEFGH|86400');
assert.strictEqual(B.agingPayload('FF1-ABCDEFGH', 12.9), 'FFT1|aging|FF1-ABCDEFGH|12', 'whole seconds');
assert.strictEqual(B.agingPayload('FF1-ABCDEFGH', -1), 'FFT1|aging|FF1-ABCDEFGH|0');
assert.strictEqual(String(B.DEVICE_ID_RE), '/^FF1-[0-9A-Z]{8}$/', 'the device ID form the phone app checks');
assert.ok(B.DEVICE_ID_RE.test('FF1-0Z9XK3QW') && !B.DEVICE_ID_RE.test('FF1') && !B.DEVICE_ID_RE.test('FF1-abcdefgh') && !B.DEVICE_ID_RE.test('FF1-ABCDEFGHI'));
// Both encode small enough to read from across a bench, and round-trip the bytes.
for (const text of [B.idPayload('FF1-WWWWWWWW'), B.agingPayload('FF1-WWWWWWWW', 99999999)]) {
  const qr = qrcode(0, 'M'); qr.addData(text, 'Byte'); qr.make();
  assert.ok(qr.getModuleCount() <= 33, `QR too dense: ${qr.getModuleCount()} modules`);
}
// What index.html shows: the payloads above, at the error level tested here,
// and on the hardware result the QR ff1-burnin.sh made (hardware.qr).
assert.ok(indexHtml.includes("qrcode(0, 'M')") && indexHtml.includes('qrSvg(B.idPayload(id))') && indexHtml.includes('qrSvg(B.agingPayload(boardId(), total))'));
assert.strictEqual((indexHtml.match(/qrSvg\(/g) || []).length, 5, 'four QR codes (id, aging, hardware, a thermal page) and the function');
assert.ok(indexHtml.includes("qrSvg(text, 'Alphanumeric')") && indexHtml.includes('B.thermalPage(boardId(), rec,'), 'the thermal page is drawn in alphanumeric mode');
// The page follows the sampler: it asks for a run and its end, judges no
// temperature, and a hold cuts the segment (a token), never only covers it.
assert.ok(/if \(thermal && thermal\.hold === 'chip'\) chipHeld = true;\s+return chipHeld \? 'chip' :/.test(indexHtml) && indexHtml.includes("const body = JSON.stringify({ screen: state.screen, run: wantRun, kind: wantKind });") && indexHtml.includes("reporting = reporting.then(() => fetch('/state'") && indexHtml.includes('wantRun = id; wantKind = kind; report();') && indexHtml.includes("wantRun = ''; wantKind = ''; });"));
// Item 9 is the plain loop; a measured item asks for a run of its kind, ends on its record, and counts a work's frames itself.
assert.ok(/n === B\.AGING_ITEM\) \{\s+aging\(t\);\s+\} else if \(B\.RUN_KINDS\[n\]\) \{\s+thermalRun\(t, B\.RUN_KINDS\[n\]\);/.test(indexHtml));
assert.ok(indexHtml.includes("dispatch({ type: 'run-over' });") && indexHtml.includes('if (B.ARTWORKS[run.phase])') && indexHtml.includes("body: JSON.stringify({ run, phase, frames, loops: 0, clip: 0, lost })"));
assert.ok(!indexHtml.includes('/thermal/start') && !indexHtml.includes('/thermal/stop'), 'the page states the run it wants; it sends no start or stop');
assert.ok(indexHtml.includes('every(c, 1, () => { if (holdNow()) c.cancel(); })') && indexHtml.includes('await runSegment(seg, c, segmentCount++)'));
assert.ok(indexHtml.includes("if (thermalDead()) stats = B.fail(stats, 'thermal sampler stopped')") && indexHtml.includes('B.verdict(status, stats, stale(), thermal)'));
assert.ok(!('qrText' in B), 'burnin.js builds no hardware QR text: ff1-burnin.sh makes it (hw_qr)');
// The page never reads a key itself: every key goes through B.step.
assert.strictEqual((indexHtml.match(/e\.key/g) || []).length, 1, 'keys are read in one place');
assert.ok(indexHtml.includes("const ev = { type: 'key', key: e.key, repeat: e.repeat };"));
// The warm-up is the session's time, not the time boot aging has played, and
// the skip word is on no screen.
assert.ok(indexHtml.includes('(warmupLeft() / FAST) * 1000') && indexHtml.includes('dispatch({ ...ev, left: warmupLeft(), pages: recordPages(shownKind()).length })'));
assert.ok(indexHtml.includes("dispatch({ type: 'skip' })") && (indexHtml.match(/skip/gi) || []).length === 3, 'the skip word is on no card: only the .SKIP result class and the one line that reads it');
NODE

echo "test-ff1-burnin: ok"
