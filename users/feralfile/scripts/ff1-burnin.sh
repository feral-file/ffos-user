#!/usr/bin/env bash
# ff1-burnin.sh: the factory test of an installed FF1 (docs/plans/
# factory-test-menu.md; the boot isolation is docs/plans/factory-burnin.md).
# An engineer holds a key at power-on and picks the factory entry in the boot
# menu. ffos boots it into ff1-burnin.target, where ff1-burnin.service runs
# this as root on tty1. The kiosk, controld, the watchdog and the updaters
# never start.
#
# One flow, shown by the page (burnin/index.html): the device QR, ten minutes
# of aging, then a menu of nine tests. An older saved boot set (restored by a
# factory reset) still has three entries with an ff1.factory= word; nothing
# here reads the word, so all three open the same menu.
#
# Processes, all ended by pulling the power:
#   - the loopback HTTP server (ff1-burnin-server.py, 127.0.0.1:BURNIN_PORT)
#     for the test page (/home/feralfile/burnin), the display-check page and
#     /status.json. It is HTTP, not file://, because Chromium's fetch() and
#     the WebGL works' shader loading refuse file:// URLs. The page tells it
#     which screen it shows (RUN_DIR/screen) and asks for the unit checks
#     (RUN_DIR/hardware.request);
#   - the screen: the page in Cage, restarted whenever the browser exits (each
#     restart is counted, and turns the verdict red);
#   - the sampler. Every SAMPLE_SECONDS it writes status.json from the
#     checks' results and the system sample (temperatures, kernel errors
#     since the session started, adapters present, Chromium restarts), and
#     adds the time since its last sample to the aging total while the page
#     reports an aging screen; every minute it copies status.json to the
#     session folder as last.json;
#   - the thermal sampler (ff1-thermal.py). Menu items 10 (stress test) and
#     11 (artwork load) are measured runs; this process runs them, records them once a second
#     (thermal.csv, thermal-<run>.json in the session folder), makes its QR
#     text, and holds the protective stops on every aging screen. It writes
#     WWW/thermal.json every second. The unit judges no temperature: the
#     record is what a standard will later be set from, on the records server;
#   - this shell: waits for hardware.request and runs the unit checks
#     (unit-checks.sh: brightness over DDC/CI, a tone on each speaker, a
#     Bluetooth discovery; then wifi-reading.sh), once per request.
#
# Results go to /var/log/ff1-burnin/<session>/ (the @log subvolume, outside
# the root rollback), and the aging total to /var/log/ff1-burnin/aging_seconds.
# Each run of the unit checks then copies the session folder to a FAT/exFAT
# USB stick when one is plugged in and unmounts it, so pulling the power later
# never cuts a mounted stick. Nothing here writes the owner state,
# NetworkManager's connections, or anything a normal boot reads. The next boot
# is a normal one, because the entry is reached only through the menu.
set -uo pipefail

SCRIPTS="${FF_SCRIPTS:-/home/feralfile/scripts}"
HOME_DIR="${FF_HOME:-/home/feralfile}"
LOG_ROOT="${FF_BURNIN_LOG:-/var/log/ff1-burnin}"
RUN_DIR="${XDG_RUNTIME_DIR:-/run/ff1-burnin}"
HWMON="${FF_HWMON:-/sys/class/hwmon}"
NET="${FF_NET:-/sys/class/net}"
BLUETOOTH="${FF_BLUETOOTH:-/sys/class/bluetooth}"
UPTIME="${FF_UPTIME:-/proc/uptime}"
MOUNT=/mnt/ff1-burnin
BURNIN_PORT=8180     # loopback only; nothing else listens on this boot
SCANS=3              # Wi-Fi scans in the reading: enough for a median, and 10 took over a minute
# The Wi-Fi reading is of the test station's own access point, on each band.
# The station keeps one dual-band access point named WIFI_STATION_SSID on the
# ceiling above the assembly line, and a unit is tested where it sits on the
# line: 14 dB or more is lost by the far end, so the floors are set from a
# good unit's reading there. The unit only reads the level: the factory app
# judges it against the floors set in its admin page
# (docs/plans/factory-hw-floors.md), so the line can move them without an
# image. At Senda on 2026-12-04 a panel with its antenna shut in the aluminum
# rear box read -72 dBm on both bands, 24 dB under the FF1 beside it; under
# the access point an FF1 read -26 dBm on both (2026-12-07).
WIFI_STATION_SSID="FF-QC"
SAMPLE_SECONDS=5
KEEP_SESSIONS=20     # older session folders in LOG_ROOT are removed
# The screens whose time counts as aging: boot aging, menu item 9 and the
# two measured items (10 and 11), which load the unit as aging does. The
# page keeps the same list (burnin.js AGING_SCREENS); the test compares them.
AGING_SCREENS="boot-aging item-9 item-10 item-11"
# A screen report older than this proves nothing: the page may have died. The
# page reports every 5 s. Also the most one sample may add to the aging total,
# for the same reason: a sampler held up for a minute cannot know the page
# aged all of it.
REPORT_FRESH=15
AGING_SAVE_SECONDS=30 # the aging total goes to disk this often: a power pull loses at most this

# Kernel lines that mean a hardware or driver fault: an amdgpu ring timeout
# or GPU reset, an amdgpu VM page fault, an NVMe timeout or reset, a machine
# check, an oops or a hung task (case-insensitive). Counted from the session
# start only, so boot noise does not count. Keep it narrow: one match turns the
# screen red.
KERNEL_ERROR_RE='ring [a-z0-9_.]+ timeout|GPU reset|amdgpu.*page fault|VM_L2_PROTECTION_FAULT|nvme[0-9]+: .*(timeout|I/O error|resetting controller)|I/O error, dev nvme|Machine check events logged|\[Hardware Error\]|BUG: |Oops: |blocked for more than'

wait_for_wifi() {
  local i iface
  for ((i = 0; i < 60; i++)); do
    for iface in "$NET"/wl*; do
      [ -e "$iface" ] || continue
      iface=$(basename "$iface")
      if wpa_cli -i "$iface" status >/dev/null 2>&1; then echo "$iface"; return 0; fi
    done
    sleep 1
  done
  return 1
}

# A removable, unmounted FAT/exFAT partition: the results stick. Never one on
# a disk that also carries an iso9660 partition: that is an installer stick
# left plugged in, and its FAT partition is the ISO's ESP, which the line
# reuses for installs.
results_stick() {
  local name type rm parent fstype mnt isos
  isos=$(lsblk -rno NAME,TYPE,RM,PKNAME,FSTYPE,MOUNTPOINT | gawk '$5 == "iso9660" { print ($4 == "" ? $1 : $4) }')
  while read -r name type rm parent fstype mnt; do
    [ "$type" = part ] && [ "$rm" = 1 ] && [ -z "$mnt" ] || continue
    grep -qxF -- "$parent" <<<"$isos" && continue
    case "$fstype" in vfat|exfat) echo "/dev/$name"; return 0 ;; esac
  done < <(lsblk -rno NAME,TYPE,RM,PKNAME,FSTYPE,MOUNTPOINT)
  return 1
}

# copy_to_stick <session_dir>: the session folder onto the results stick, then
# unmount it. Prints where it went, or nothing. A stick that will not mount or
# take the files (write-protected, full) changes nothing: the folder in
# LOG_ROOT is the record either way.
copy_to_stick() {
  local dir=$1 stick
  stick=$(results_stick) || return 0
  mkdir -p "$MOUNT"
  mount "$stick" "$MOUNT" 2>/dev/null || return 0
  if mkdir -p "$MOUNT/ff1-burnin" && cp -r "$dir" "$MOUNT/ff1-burnin/" && sync; then
    echo "USB stick $stick, folder ff1-burnin/$(basename "$dir")"
  fi
  umount "$MOUNT" 2>/dev/null || true
}

# prune_sessions <dir> <keep>: drop all but the newest <keep> session folders.
prune_sessions() {
  local dir=$1 keep=$2
  [ -d "$dir" ] || return 0
  find "$dir" -mindepth 1 -maxdepth 1 -type d -printf '%f\n' | sort -r | tail -n +"$((keep + 1))" |
    while read -r old; do rm -rf "${dir:?}/$old"; done
}

# result_lines <text>: the "== " English result lines of the checks.
result_lines() { grep -E '^== ' <<<"$1" || echo "== Checks     FAIL   did not run"; }

# checks_json <lines>: result lines as [{name, status, detail}]. unit-checks.sh
# prints "== %-10s %-6s %s".
checks_json() {
  gawk '/^== / { name = $2; st = $3; $1 = $2 = $3 = ""; sub(/^ +/, ""); printf "%s\t%s\t%s\n", name, st, $0 }' <<<"$1" |
    jq -R -s 'split("\n") | map(select(length > 0) | split("\t") | {name: .[0], status: .[1], detail: (.[2] // "")})'
}

# WIFI_BANDS: the bands read, in the order of the hardware QR.
WIFI_BANDS='["2.4GHz", "5GHz"]'

# wifi_dbm <reading.json> -> "<2.4GHz> <5GHz>": the station's access point on
# each band as whole dBm, "-" where it was not heard. Whole dBm is the
# median's floor, never its rounding: for a whole-number floor F the app's
# floor(x) >= F holds exactly when x >= F, so -36.5 stays under -36. Kept in
# -127..0, which is what the app accepts.
wifi_dbm() {
  jq -r --arg ssid "$WIFI_STATION_SSID" --argjson bands "$WIFI_BANDS" '
    . as $r | $bands | map(. as $b
      | ([$r.summary[]? | select(.band == $b and .ssid == $ssid) | .median_dbm] | max)
      | if . == null then "-" else (floor | if . < -127 then -127 elif . > 0 then 0 else . end | tostring) end)
    | join(" ")' "$1" 2>/dev/null || echo "- -"
}

# wifi_line <reading.json>: one result line from a wifi-reading.sh record:
# READ, the station's access point on each band, then the room (per band the
# access points seen and the strongest, by name). The level is the app's to
# judge. What no floor can tune fails here: a card that took no scans, and a
# room with nothing in it (no access point at all: the antenna leads, or the
# station's access point is off).
wifi_line() {
  jq -r --arg ssid "$WIFI_STATION_SSID" --argjson bands "$WIFI_BANDS" '
    . as $r
    | ($r.summary | group_by(.band) | map((max_by(.median_dbm)) as $top | "\(.[0].band): \(length) APs, best \($top.median_dbm | floor) dBm \(($top.ssid // "") | if . == "" then "(hidden)" else . end)") | join("; ")) as $room
    | ($bands | map(. as $b
        | ([$r.summary[] | select(.band == $b and .ssid == $ssid) | .median_dbm] | max) as $m
        | if $m == null then "\($b) not heard" else "\($b) \($m | floor) dBm" end) | join(", ")) as $read
    | if ($r.summary | length) == 0 and ($r.scans_taken // 0) == 0 then "== Wi-Fi      FAIL   the Wi-Fi card took none of \($r.scans) scans"
      elif ($r.summary | length) == 0 then "== Wi-Fi      FAIL   no access point seen in \($r.scans) scans: station needs its access point \($ssid) on, else check the antenna leads"
      else "== Wi-Fi      READ   \($ssid) \($read); the app judges it. Room: \($room)" end' "$1" 2>/dev/null || echo "== Wi-Fi      FAIL   the reading could not be read"
}

# hw_qr <checks.json> <reading.json> -> the hardware QR the phone scans,
# FFT1|hw|<deviceID>|<brightness>|<wifi 2.4GHz>|<wifi 5GHz>|<bluetooth>
# (docs/plans/factory-hw-floors.md; the factory app parses it strictly, so
# change both together). Made here from the records, never parsed from the
# "== " lines, which are for people. Either file may be missing or empty: what
# it would have said is "-", which the app judges not OK.
#   brightness  the unit's own verdict: ok | fail | noddc | skip | -
#   readings    whole dBm in -127..0, or - (not heard, not measured)
hw_qr() {
  local b bt w
  b=$(jq -r '.checks.brightness.status // empty' "$1" 2>/dev/null)
  case "$b" in PASS) b=ok ;; FAIL) b=fail ;; NO-DDC) b=noddc ;; SKIP) b=skip ;; *) b=- ;; esac
  bt=$(jq -r '.checks.bluetooth.strongest_dbm // empty | floor | if . < -127 then -127 elif . > 0 then 0 else . end' "$1" 2>/dev/null)
  [[ "$bt" =~ ^-?[0-9]+$ ]] || bt=-
  if [ -s "$2" ]; then w=$(wifi_dbm "$2"); else w="- -"; fi
  printf 'FFT1|hw|%s|%s|%s|%s\n' "$BOARD" "$b" "${w// /|}" "$bt"
}

# temps -> "cpu gpu nvme" in whole °C, "null" for a sensor that is not there.
# k10temp temp1 is Tctl, amdgpu temp1 the edge, nvme temp1 the composite.
temps() {
  local cpu=null gpu=null nvme=null d v
  for d in "$HWMON"/hwmon*; do
    [ -r "$d/name" ] && [ -r "$d/temp1_input" ] || continue
    v=$(($(cat "$d/temp1_input") / 1000))
    case "$(cat "$d/name")" in
      k10temp) cpu=$v ;;
      amdgpu) gpu=$v ;;
      nvme) nvme=$v ;;
    esac
  done
  echo "$cpu $gpu $nvme"
}

# count_kernel_errors -> "<count>\t<last matching line>" over the kernel lines
# on stdin.
count_kernel_errors() {
  # The pattern through ENVIRON, not -v: -v would eat its backslashes.
  RE="$KERNEL_ERROR_RE" gawk 'BEGIN { IGNORECASE = 1 } $0 ~ ENVIRON["RE"] { n++; last = $0 } END { printf "%d\t%s\n", n, substr(last, 1, 120) }'
}

# kernel_errors <cursor>: count_kernel_errors over the kernel log after the
# journal cursor taken at the session start. A cursor, not a time: a clock
# stepped back after the start would hide lines from --since.
kernel_errors() {
  if [ -n "$1" ]; then
    journalctl -k -q --no-pager -o cat --after-cursor "$1" 2>/dev/null | count_kernel_errors
  else
    journalctl -k -q --no-pager -o cat -b 2>/dev/null | count_kernel_errors
  fi
}

# kernel_cursor -> the journal cursor of the newest kernel line now.
kernel_cursor() { journalctl -k -q -n 0 --show-cursor 2>/dev/null | sed -n 's/^-- cursor: //p'; }

# max <a> <b>: the larger, where "null" means no reading.
max() {
  if [ "$1" = null ]; then echo "$2"
  elif [ "$2" = null ] || [ "$1" -ge "$2" ]; then echo "$1"
  else echo "$2"; fi
}

# read_count <file> -> the whole number in it, 0 when it is missing or is
# anything else (a file cut by a full disk must not stop the test).
read_count() {
  local v
  v=$(cat "$1" 2>/dev/null)
  case "$v" in '' | *[!0-9]*) echo 0 ;; *) echo "$((10#$v))" ;; esac
}

# write_whole <file> <text>: written next to it, then renamed, so no reader
# and no power pull ever sees half of it; then synced, because the test ends
# with a power pull and btrfs would otherwise hold the rename up to 30 s.
write_whole() {
  printf '%s\n' "$2" >"$1.tmp" && mv -f "$1.tmp" "$1" || return 1
  sync -f "$1" 2>/dev/null || true
}

uptime_now() { cut -d. -f1 "$UPTIME" 2>/dev/null || echo 0; }

# screen_now <uptime> -> the screen the page reported (ff1-burnin-server.py
# writes "<screen> <uptime at the report>"), or nothing when there is no
# report or it is REPORT_FRESH old. Both uptimes come from the same file, so
# a stepped wall clock changes nothing.
screen_now() {
  local screen at
  [ -r "$RUN_DIR/screen" ] || return 0
  read -r screen at <"$RUN_DIR/screen" || return 0
  case "$at" in '' | *[!0-9]*) return 0 ;; esac
  [ "$(($1 - at))" -lt "$REPORT_FRESH" ] && [ "$(($1 - at))" -ge 0 ] && echo "$screen"
  return 0
}

# aging_step <screen> <seconds since the last sample> -> the seconds this
# sample adds to the aging total: the time since the last sample while the
# page shows an aging screen, at most REPORT_FRESH; nothing otherwise.
aging_step() {
  case " $AGING_SCREENS " in *" $1 "*) ;; *) echo 0; return ;; esac
  if [ "$2" -le 0 ]; then echo 0
  elif [ "$2" -gt "$REPORT_FRESH" ]; then echo "$REPORT_FRESH"
  else echo "$2"; fi
}

# hardware_json <id> <state> <run> <result lines>: the unit checks' run as the
# page reads it, in one file so the id and the results always match.
# [qr]: the hardware QR, once the run is done; the page only draws it.
hardware_json() {
  checks_json "$4" | jq --arg id "$1" --arg state "$2" --argjson run "$3" --arg qr "${5:-}" \
    '{id: $id, state: $state, run: $run, qr: (if $qr == "" then null else $qr end), checks: .}' >"$RUN_DIR/hardware.json.tmp" &&
    mv -f "$RUN_DIR/hardware.json.tmp" "$RUN_DIR/hardware.json"
}

# status_json <cpu> <gpu> <nvme> <cpu_max> <gpu_max> <nvme_max> <kernel "n\tlast">
# <wifi> <bt> (adapter_state) <screen>: one status.json. The rest comes from
# the globals (AGING_TOTAL and AGING_SESSION are the sampler's) and from the
# files in RUN_DIR: hardware.json, where, restarts, boot_aging_done. uptime is
# seconds since boot (monotonic): the page times the session with it, never
# with the wall clock, which timesyncd may step.
status_json() {
  jq -n \
    --arg board "$BOARD" --arg version "$VERSION" --argjson started "$STARTED_AT" \
    --argjson hardware "$(cat "$RUN_DIR/hardware.json" 2>/dev/null || echo null)" \
    --argjson started_up "${STARTED_UPTIME:-null}" \
    --arg where "$(cat "$RUN_DIR/where" 2>/dev/null)" \
    --argjson cpu "$1" --argjson gpu "$2" --argjson nvme "$3" \
    --argjson cpu_max "$4" --argjson gpu_max "$5" --argjson nvme_max "$6" \
    --argjson kerr "${7%%$'\t'*}" --arg klast "${7#*$'\t'}" \
    --arg wifi "$8" --arg bt "$9" --arg screen "${10:-}" \
    --argjson aging_total "${AGING_TOTAL:-0}" --argjson aging_session "${AGING_SESSION:-0}" \
    --argjson aged "$([ -e "$RUN_DIR/boot_aging_done" ] && echo true || echo false)" \
    --argjson restarts "$(cat "$RUN_DIR/restarts" 2>/dev/null || echo 0)" \
    --argjson uptime "$(cut -d. -f1 "$UPTIME" 2>/dev/null || echo null)" '
    {board: $board, version: $version, started_at: $started, updated_at: (now | floor),
     started_uptime: $started_up,
     screen: (if $screen == "" then null else $screen end),
     aging_total: $aging_total, aging_session: $aging_session, boot_aging_done: $aged,
     hardware: (if $hardware == null then {id: null, state: "idle", run: 0} else ($hardware | del(.checks)) end),
     checks: ($hardware.checks? // []), where: $where,
     sys: {cpu: $cpu, gpu: $gpu, nvme: $nvme, cpu_max: $cpu_max, gpu_max: $gpu_max, nvme_max: $nvme_max,
           kernel_errors: $kerr, last_error: (if $klast == "" then null else $klast end),
           wifi: $wifi, bt: $bt, restarts: $restarts, uptime: $uptime}}'
}

# adapter_state <state> <glob> -> the next state of one adapter: unseen until
# it first appears (the Wi-Fi interface can take up to a minute at boot),
# then present, then lost for good once it has gone. A card that drops off
# the bus and comes back between two samples still counts.
adapter_state() {
  if compgen -G "$2" >/dev/null; then
    case "$1" in lost) echo lost ;; *) echo present ;; esac
  else
    case "$1" in unseen) echo unseen ;; *) echo lost ;; esac
  fi
}

# aging_sound_on / aging_sound_off: the speaker-test music loops while the
# page shows an aging screen (owner, 2026-12-07: aging exercises the
# speakers), played by `unit-checks.sh aging-sound`, which puts the volume
# back when it is stopped. The sampler turns it on and off as the screen
# changes; run_hardware turns it off too, because the page can reach item 7
# before the sampler's next look and the speaker check must play alone. Its
# pid is in RUN_DIR because those two run in different shells.
#
# Started once per stretch of aging: one that ended by itself (no sound
# output, no clip; its log says which) is not started again until aging stops
# and starts, or it would be restarted every sample for hours.
#
# Never during a hardware run. The sampler decides on a screen it read
# earlier, and can stall in between (write_whole's sync): the page can be in
# item 7 by the time it acts, and its music would play over the speaker
# check, the two also setting and putting back the same sink's volume.
# run_hardware puts hardware.busy down under aging-sound.lock before it stops
# the music, and takes it away when the run is done; a start checks it under
# the same lock, so a start that comes late sees it, and one that came first
# has its pid down for aging_sound_off to find. The player gets no fd 9, or it
# would hold the lock for as long as it plays.
aging_sound_on() {
  {
    flock 9
    [ -e "$RUN_DIR/hardware.busy" ] || [ -e "$RUN_DIR/aging-sound.pid" ] || {
      bash "$SCRIPTS/unit-checks.sh" aging-sound >>"$RESULTS/aging-sound.log" 2>&1 9>&- &
      echo $! >"$RUN_DIR/aging-sound.pid"
    }
  } 9>"$RUN_DIR/aging-sound.lock"
}

# Waits, up to 20 s, until the music has stopped and the volume is back. A
# power pull mid-aging leaves the sink at AGING_VOLUME; that is harmless,
# because a normal boot sets the volume from the user's saved level
# (.start-services.sh).
aging_sound_off() {
  local pid
  read -r pid 2>/dev/null <"$RUN_DIR/aging-sound.pid" || return 0
  rm -f "$RUN_DIR/aging-sound.pid"
  kill -TERM "$pid" 2>/dev/null || return 0
  timeout 20 tail --pid="$pid" -f /dev/null 2>/dev/null || true
}

# sample_loop: status.json every SAMPLE_SECONDS (written whole, then renamed,
# so the page never reads half a file), last.json every minute, and the aging
# accounting. The aging total is the seconds the load loop has been on screen
# across all boots of this unit: read once here, grown by aging_step, and
# saved every AGING_SAVE_SECONDS. This loop is its only writer.
sample_loop() {
  local tick=0 cpu gpu nvme cpu_max=null gpu_max=null nvme_max=null ke=$'0\t' wifi=unseen bt=unseen
  local up last_up screen add saved
  AGING_TOTAL=$(read_count "$AGING_FILE") AGING_SESSION=0
  saved=$AGING_TOTAL last_up=$(uptime_now)
  while true; do
    up=$(uptime_now); screen=$(screen_now "$up")
    add=$(aging_step "$screen" "$((up - last_up))"); last_up=$up
    AGING_TOTAL=$((AGING_TOTAL + add)) AGING_SESSION=$((AGING_SESSION + add))
    # Saved on the interval, and at once when aging has just stopped: the
    # total on the summary screen is then already on disk.
    if { ((tick % (AGING_SAVE_SECONDS / SAMPLE_SECONDS) == 0)) || [ "$add" = 0 ]; } && [ "$AGING_TOTAL" != "$saved" ]; then
      write_whole "$AGING_FILE" "$AGING_TOTAL" 2>/dev/null && saved=$AGING_TOTAL
    fi
    # Past boot aging once the page shows anything after it. Kept in RUN_DIR
    # (RAM): a Chromium restart resumes at the menu, and every boot ages again.
    case "$screen" in '' | qr | boot-aging) ;; *) : >"$RUN_DIR/boot_aging_done" ;; esac
    if [ "$(aging_step "$screen" 1)" = 1 ]; then aging_sound_on; else aging_sound_off; fi
    read -r cpu gpu nvme < <(temps)
    cpu_max=$(max "$cpu" "$cpu_max"); gpu_max=$(max "$gpu" "$gpu_max"); nvme_max=$(max "$nvme" "$nvme_max")
    ((tick % 6 == 0)) && ke=$(kernel_errors "$KERNEL_CURSOR")
    wifi=$(adapter_state "$wifi" "$NET/wl*"); bt=$(adapter_state "$bt" "$BLUETOOTH/hci*")
    status_json "$cpu" "$gpu" "$nvme" "$cpu_max" "$gpu_max" "$nvme_max" "$ke" "$wifi" "$bt" "$screen" >"$WWW/status.json.tmp" &&
      mv -f "$WWW/status.json.tmp" "$WWW/status.json"
    # Copied and renamed, as status.json is: cp -f would truncate last.json in
    # place, and a power pull or a full disk could leave it empty.
    ((tick % (60 / SAMPLE_SECONDS) == 0)) && cp -f "$WWW/status.json" "$RESULTS/last.json.tmp" 2>/dev/null &&
      mv -f "$RESULTS/last.json.tmp" "$RESULTS/last.json"
    tick=$((tick + 1))
    sleep "$SAMPLE_SECONDS"
  done
}

# take_request -> the id of a pending hardware.request, which it removes;
# fails when there is none. The id is the page's (ff1-burnin-server.py lets
# only a-z0-9 through); it is cut to that again here because it goes into JSON
# and a file name.
take_request() {
  local id
  [ -f "$RUN_DIR/hardware.request" ] || return 1
  id=$(tr -cd 'a-z0-9' <"$RUN_DIR/hardware.request" | head -c 32)
  rm -f "$RUN_DIR/hardware.request"
  echo "${id:-run}"
}

# run_hardware <id>: one run of the unit checks (menu item 7), as the page
# asked. Each result line reaches the page as it is printed, not at the end;
# state "done" under the page's id is what lets a key leave the result. The
# page ignores keys until then, so a run is never cut mid-way: the brightness
# check must put the panel back to its level.
run_hardware() {
  local id=$1 n line progress="" lines out saved="" wifi iface copied checks
  n=$(($(read_count "$RUN_DIR/hardware.runs") + 1)); echo "$n" >"$RUN_DIR/hardware.runs"
  hardware_json "$id" running "$n" ""
  { flock 9; : >"$RUN_DIR/hardware.busy"; } 9>"$RUN_DIR/aging-sound.lock"
  aging_sound_off
  bash "$SCRIPTS/unit-checks.sh" record "r$n" -o "$RESULTS" 2>&1 | tee "$RESULTS/unit-checks.r$n.log" |
    while IFS= read -r line; do
      case "$line" in "== "*) progress+="$line"$'\n'; hardware_json "$id" running "$n" "$progress" ;; esac
    done
  lines=$(result_lines "$(cat "$RESULTS/unit-checks.r$n.log" 2>/dev/null)")
  hardware_json "$id" running "$n" "$lines"
  if iface=$(wait_for_wifi); then
    out=$(bash "$SCRIPTS/wifi-reading.sh" record "r$n" -n "$SCANS" -o "$RESULTS" 2>&1) || true
    printf '%s\n' "$out" >"$RESULTS/wifi-reading.r$n.log"
    saved=$(sed -n 's/^saved //p' <<<"$out")
    if [ -n "$saved" ]; then wifi=$(wifi_line "$saved"); else wifi="== Wi-Fi      FAIL   the reading on $iface did not finish"; fi
  else
    wifi="== Wi-Fi      FAIL   no Wi-Fi interface came up in 60 s (M.2 card, antenna leads)"
  fi
  sync
  copied=$(copy_to_stick "$RESULTS")
  if [ -n "$copied" ]; then echo "$RESULTS and $copied" >"$RUN_DIR/where"; else echo "$RESULTS" >"$RUN_DIR/where"; fi
  checks=$(sed -n 's/^saved //p' "$RESULTS/unit-checks.r$n.log" 2>/dev/null | tail -n 1)
  hardware_json "$id" "done" "$n" "$lines"$'\n'"$wifi" "$(hw_qr "$checks" "$saved")"
  rm -f "$RUN_DIR/hardware.busy"
}

# le32 <n>... -> printf escapes of each n as 4 bytes, little-endian.
le32() {
  local v
  for v in "$@"; do printf '\\x%02x\\x%02x\\x%02x\\x%02x' $((v & 255)) $((v >> 8 & 255)) $((v >> 16 & 255)) $((v >> 24 & 255)); done
}

# blank_cursors <dir>: an Xcursor theme whose every pointer is one clear
# pixel, for cage (wlroots looks the theme up in XCURSOR_PATH). The pointer
# stays hidden through a test whether a mouse is plugged in or not (owner,
# 2026-12-07): the page hides it over itself (burnin/index.html, #shield),
# and this covers what the page cannot, cage's own pointer before Chromium
# has a page up. The file is the Xcursor format: a 16-byte header, one table
# entry, one 1x1 image chunk with a transparent ARGB pixel; little-endian.
blank_cursors() {
  local dir="$1/default/cursors" name
  mkdir -p "$dir" || return 1
  # header: "Xcur", 16, version 1.0, 1 entry; entry: image type, size 24, at 28;
  # image: 36, image type, size 24, version 1, 1x1, hotspot 0,0, delay 0, pixel 0.
  # shellcheck disable=SC2059 # the format is built from escapes on purpose
  printf "Xcur$(le32 16 65536 1 4294770690 24 28 36 4294770690 24 1 1 1 0 0 0 0)" >"$dir/default" || return 1
  for name in left_ptr text xterm pointer hand2 watch wait progress crosshair; do
    ln -sfn default "$dir/$name"
  done
}

# Use the image's CEF Views worker to render the loopback factory page.
# Keep the previous browser log (.1) in RAM to diagnose a restart.
FEATURES="UseOzonePlatform,VaapiVideoDecoder,VaapiIgnoreDriverChecks,Vulkan,DefaultANGLEVulkan,VulkanFromANGLE"
screen_once() {
  rm -rf "$RUN_DIR/browser"
  [ -f "$RUN_DIR/browser.log" ] && mv -f "$RUN_DIR/browser.log" "$RUN_DIR/browser.log.1"
  # Use the same AMD compression setting as the production display workers.
  XCURSOR_PATH="$RUN_DIR/cursors" XCURSOR_THEME=default XCURSOR_SIZE=24 \
    AMD_DEBUG=nodcc \
    cage -s -- /usr/bin/feral-display --cef \
    "--ffos-start-url=http://127.0.0.1:$BURNIN_PORT/burnin/index.html" \
    --no-sandbox \
    --autoplay-policy=no-user-gesture-required \
    --ozone-platform=wayland \
    --enable-features="$FEATURES" \
    --user-data-dir="$RUN_DIR/browser" >"$RUN_DIR/browser.log" 2>&1
}

screen_loop() {
  local restarts=0
  echo 0 >"$RUN_DIR/restarts"
  while true; do
    screen_once
    restarts=$((restarts + 1))
    echo "$restarts" >"$RUN_DIR/restarts"
    sleep 3
  done
}

wait_for_port() {
  local i
  for ((i = 0; i < 50; i++)); do
    (exec 3<>"/dev/tcp/127.0.0.1/$1") 2>/dev/null && return 0
    sleep 0.2
  done
  return 1
}

# Sourced (scripts/test-ff1-burnin.sh), only the functions load.
[ "${BASH_SOURCE[0]}" = "$0" ] || return 0

STARTED_AT=$(date +%s)
STARTED_UPTIME=$(cut -d. -f1 "$UPTIME" 2>/dev/null)
KERNEL_CURSOR=$(kernel_cursor)
BOARD=$(cat /etc/hostname 2>/dev/null || echo FF1)
VERSION=$(jq -r '.version // empty' "$HOME_DIR/ff1-config.json" 2>/dev/null)
SESSION=$(date -d "@$STARTED_AT" '+%Y%m%d-%H%M%S')
WWW="$RUN_DIR/www"
RESULTS="$LOG_ROOT/$SESSION"
AGING_FILE="$LOG_ROOT/aging_seconds"

if [ ! -r "$HOME_DIR/burnin/index.html" ]; then
  clear
  printf '\nFF1 factory test: %s is not on this image.\n' "$HOME_DIR/burnin/index.html"
  exec sleep infinity
fi

mkdir -p "$RUN_DIR" "$WWW"
# Nothing of a run before this one (the service restarted): the page's report
# and a request are only good for the script that was there to take them.
rm -f "$RUN_DIR/hardware.json" "$RUN_DIR/hardware.request" "$RUN_DIR/hardware.runs" "$RUN_DIR/screen" "$RUN_DIR/aging-sound.pid" "$RUN_DIR/hardware.busy" \
  "$RUN_DIR/thermal.want" "$RUN_DIR/thermal.report" "$RUN_DIR/copy.request" "$WWW/thermal.json"
ln -sfn "$HOME_DIR/burnin" "$WWW/burnin"
ln -sfn "$HOME_DIR/display-check" "$WWW/display-check"
blank_cursors "$RUN_DIR/cursors" || echo "ff1-burnin: no blank cursor theme; cage may show its pointer" >&2
export XDG_RUNTIME_DIR="$RUN_DIR" LIBSEAT_BACKEND="${LIBSEAT_BACKEND:-seatd}"

prune_sessions "$LOG_ROOT" "$((KEEP_SESSIONS - 1))"
mkdir -p "$RESULTS"
echo "$RESULTS" >"$RUN_DIR/where"
python3 "$SCRIPTS/ff1-burnin-server.py" --port "$BURNIN_PORT" --www "$WWW" --run-dir "$RUN_DIR" --uptime "$UPTIME" >/dev/null 2>&1 &
sample_loop &
wait_for_port "$BURNIN_PORT"
# The panel goes to its shipping settings before the page can open a
# measured field: items 1-6 come before the hardware test (item 7) in the
# menu, and the spec asks for readings at the settings the unit ships with.
# Before the screen starts, so no key can reach a field first. Its line,
# with the level the board was found at, is in the session folder; item 7
# sets and checks the same values again and gives the verdict. About 15 s on
# a panel that answers; capped, because the screen waits on it and a wedged
# DDC/CI bus could hold each of its reads to the full retry budget.
echo "FF1 factory test: setting the panel to its shipping settings"
timeout -k 10 90 bash "$SCRIPTS/unit-checks.sh" ship >"$RESULTS/ship-settings.log" 2>&1 || true
# The thermal sampler (ff1-thermal.py): the measured runs of menu items 10
# and 11, their records, and the protective stops on every aging screen.
# Started after the panel is at its shipping level, which goes into each
# record, and before the screen, so the page finds thermal.json.
# LOAD_VERSIONS is the page's: one place says which load a record was made
# under, and so which kind of run it is.
LOAD_VERSIONS=$(sed -n 's/^const LOAD_VERSIONS = { stress: \([0-9][0-9]*\), artwork: \([0-9][0-9]*\) };.*/stress=\1,artwork=\2/p' "$HOME_DIR/burnin/burnin.js" | head -n 1)
python3 "$SCRIPTS/ff1-thermal.py" --run-dir "$RUN_DIR" --www "$WWW" --results "$RESULTS" --log-root "$LOG_ROOT" \
  --version "$VERSION" --load-versions "${LOAD_VERSIONS:-stress=0,artwork=0}" --uptime "$UPTIME" 2>>"$RESULTS/thermal.log" &
screen_loop &

# The server, the screen and the samplers run until the power is pulled; this
# shell runs the unit checks whenever the page asks (menu item 7) and copies
# a finished thermal record to the stick.
while true; do
  if id=$(take_request); then run_hardware "$id"; fi
  # A thermal run ended: the session folder goes to the results stick now,
  # so the stick holds the record without the unit checks being run again.
  # Here and not in the sampler: one mount point, used by one thing at a time.
  if [ -f "$RUN_DIR/copy.request" ]; then
    rm -f "$RUN_DIR/copy.request"
    sync
    copied=$(copy_to_stick "$RESULTS")
    if [ -n "$copied" ]; then echo "$RESULTS and $copied" >"$RUN_DIR/where"; fi
  fi
  sleep 1
done
