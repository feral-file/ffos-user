#!/usr/bin/env bash
# unit-checks.sh: three per-unit checks of the art panel around an FF1 board.
#
#   brightness  set the panel's brightness over the HDMI cable (DDC/CI), read it
#               back at two levels, and put it back where it was.
#   speakers    a low tone on the left speaker, then a high tone on the right.
#               Nothing listens: the result is PLAYED, and a person judges it.
#   bluetooth   a discovery on the Bluetooth adapter, which is fed by the Wi-Fi
#               card's second antenna lead: how many devices, and how strong.
#               Hearing nothing is a FAIL, a fault no level can tune. What is
#               heard is READ, not judged: the factory app judges the strongest
#               against the floor set in its admin page (docs/plans/
#               factory-hw-floors.md), so the operator's phone, Bluetooth on,
#               stays within 1 m of the unit.
#
#   unit-checks.sh brightness | speakers | bluetooth
#   unit-checks.sh record <label> [-o OUT_DIR] [-s SERIAL] [-x CHECK]...
#   unit-checks.sh aging-sound
#   unit-checks.sh ship
#
# aging-sound is not a check: it plays the speaker-test music on both
# speakers, over and over, until it is killed (ff1-burnin.sh, while a unit
# ages), then puts the volume back. ship is not a check either: it puts the
# panel at its shipping settings before anything is measured (ff1-burnin.sh,
# at the start of the session; see ship_settings).
#
# record runs all three (-x leaves one out), prints one "== " line per check and
# saves them as JSON. A check that cannot run says SKIP or FAIL and the next one
# still runs: a missing tool never ends the script. Needs only what every FF OS
# image ships: ddcutil, pactl/pacat, busctl, python3, gawk, jq. Runs as root
# (ff1-burnin.sh, the factory burn-in boot entry of an installed unit) or as
# feralfile over SSH on an installed unit. Batch-2 requirements items 10 and
# 11 and the second antenna lead are the reason this exists.
# jq programs handed to json() are single-quoted on purpose.
# shellcheck disable=SC2016
set -uo pipefail

TEST_VOLUME=63      # percent; the image's default volume (.start-services.sh)
# Long enough, and far enough apart, for a person at the panel to place each tone.
TONE_SECONDS=4
TONE_GAP=2          # seconds of silence between the left and the right tone
MUSIC_SECONDS=20    # the speaker-test music, after the two tones
# The music: burnin/speaker-test/electric-rock.ogg beside this folder on the
# image (CC0, see its README). A missing file leaves the check at its tones.
MUSIC_FILE="${FF_SPEAKER_MUSIC:-${BASH_SOURCE[0]%/*}/../burnin/speaker-test/electric-rock.ogg}"
# The same music loops through aging (owner, 2026-12-07: aging exercises the
# speakers too), quieter than the check: a line of units ages side by side
# for hours.
AGING_VOLUME=40     # percent
BT_WINDOW=12        # seconds; one BR/EDR inquiry is 10.24 s
AUDIO_USER="${FF_AUDIO_USER:-feralfile}" # owns the PulseAudio the player uses

STATUS="" DETAIL="" DATA=null
# The brightness every unit leaves the check at, as a percentage of the panel's
# range. Nothing else sets it before the owner moves the slider in the app
# (feral-controld only sets brightness on command), so without this a unit
# ships at whatever its driver board happened to hold: two batch 2 units on one
# line read 95 and 90.
SHIP_BRIGHTNESS=95
# The same holds for the board's contrast and for its own speaker volume and
# mute (separate from the unit's volume, which FF OS sets at every boot): a
# unit ships with what the board holds. These are what both batch 2 units read
# held, as percentages of the panel's range; mute 2 is "not muted" (MCCS).
SHIP_CONTRAST=50
SHIP_PANEL_VOLUME=100
SHIP_MUTE=2
BRIGHTNESS_RESTORE=""                         # the level the panel is owed: its shipping level
AUDIO_SINK="" AUDIO_VOLUMES="" AUDIO_MUTE=""  # the sink's state to put back
AUDIO_LEVEL=""                                # what audio_take played at
PLAYER_PID=""                                 # aging-sound's playback, killed on exit
AUDIO_UID=""

have() { command -v "$1" >/dev/null 2>&1; }
is_root() { [ "$(id -u)" -eq 0 ]; }

# run <seconds> <command...>: nothing here may hold its caller for good,
# so every outside command has a deadline, and a kill behind it.
run() { timeout -k 5 "$@"; }

# zh <text>: the same line again in Simplified Chinese, for the line's
# engineers. The Linux text console cannot draw Chinese (its fonts hold 512
# glyphs, so it would show boxes): there only the English shows. A terminal
# that can draw it (an SSH session) gets the Chinese line too.
# The English line always comes first and stays as it was, so whatever reads
# the output (ff1-burnin.sh, the tests) keeps reading English.
zh() { [ "${TERM:-}" = linux ] || printf '%s\n' "$*"; }

# result <name> <status> <detail> <detail in Chinese>: the line a person and
# ff1-burnin.sh read ("== ", English, also the JSON detail), then its Chinese
# line ("-- ").
result() {
  local name status
  STATUS=$2 DETAIL=$3
  printf '== %-10s %-6s %s\n' "$1" "$2" "$3"
  case "$1" in Brightness) name=亮度 ;; Speakers) name=扬声器 ;; Bluetooth) name=蓝牙 ;; *) name=$1 ;; esac
  case "$2" in PASS) status=通过 ;; FAIL) status=失败 ;; SKIP) status=跳过 ;; PLAYED) status=已播放 ;; READ) status=已读取 ;; NO-DDC) status=无DDC ;; *) status=$2 ;; esac
  zh "-- $name $status：$4"
}

# json <jq args...>: DATA for the JSON record; null when jq is missing.
json() { DATA=$(jq -n "$@" 2>/dev/null) || DATA=null; }

# --- brightness -------------------------------------------------------------

# ddc_get -> "<current> <max>" of VCP 10. A DDC/CI read fails now and then on a
# healthy panel (feral-controld retries too), so three tries.
ddc_get() {
  local i out
  for i in 1 2 3; do
    out=$(run 15 ddcutil getvcp 10 --brief 2>&1 | gawk '$1 == "VCP" && $2 == "10" && $3 == "C" && $4 ~ /^[0-9]+$/ && $5 ~ /^[0-9]+$/ { print $4, $5; exit }')
    if [ -n "$out" ]; then echo "$out"; return 0; fi
    [ "$i" -lt 3 ] && sleep 1
  done
  return 1
}

# The flags feral-controld sets brightness with; the read-back is done here.
ddc_set() { ddc_setvcp 10 "$1"; }
ddc_setvcp() { run 15 ddcutil --noverify setvcp --sleep-multiplier 1.5 "$1" "$2" >/dev/null 2>&1; }

# ddc_follow <value> -> the value the panel reports after being set to it.
ddc_follow() {
  local i got=""
  ddc_set "$1" || true
  for i in 1 2 3; do
    sleep 1
    got=$(ddc_get | cut -d' ' -f1) || got=""
    [ "$got" = "$1" ] && break
  done
  echo "${got:-none}"
}

# Put the panel at its shipping level. Stays armed until the panel reads that
# level, so the exit trap has one more go at a panel that did not take it.
brightness_restore() {
  local i back=""
  [ -n "$BRIGHTNESS_RESTORE" ] || return 0
  for i in 1 2 3; do
    back=$(ddc_follow "$BRIGHTNESS_RESTORE")
    if [ "$back" = "$BRIGHTNESS_RESTORE" ]; then
      BRIGHTNESS_RESTORE=""
      break
    fi
  done
  echo "$back"
}

# ddc_read <code> -> what the panel reports for one VCP code: "<current>/<max>"
# for a continuous setting, the raw value ("x05") for a table one, "?" when
# the panel does not answer for it. One try and one retry: these readings are
# for the record, and a panel that lacks a code must not hold the check up.
ddc_read() {
  local i out
  for i in 1 2; do
    out=$(run 15 ddcutil getvcp "$1" --brief 2>/dev/null | gawk -v c="$1" '
      $1 == "VCP" && toupper($2) == toupper(c) && $3 == "C" && $4 ~ /^[0-9]+$/ && $5 ~ /^[0-9]+$/ { print $4 "/" $5; exit }
      $1 == "VCP" && toupper($2) == toupper(c) && $3 == "SNC" && $4 ~ /^x[0-9A-Fa-f]+$/ { print $4; exit }')
    if [ -n "$out" ]; then echo "$out"; return 0; fi
  done
  echo "?"
}

# panel_defaults: put the contrast and the board's own speaker volume and mute
# at their shipping values. A code the panel does not answer for is left alone
# (a bench monitor); one it answers for and will not take is named in
# DEFAULTS_BAD_EN / DEFAULTS_BAD_ZH, and the check fails on it.
panel_defaults() {
  local code pct en zh r want
  DEFAULTS_BAD_EN="" DEFAULTS_BAD_ZH=""
  while read -r code pct en zh; do
    r=$(ddc_read "$code")
    [[ "$r" =~ ^([0-9]+)/([0-9]+)$ ]] || continue
    want=$((BASH_REMATCH[2] * pct / 100))
    [ "${BASH_REMATCH[1]}" = "$want" ] && continue
    ddc_setvcp "$code" "$want" || true
    r=$(ddc_read "$code")
    if [ "${r%%/*}" != "$want" ]; then
      DEFAULTS_BAD_EN+="${DEFAULTS_BAD_EN:+, }$en $want (reads $r)" DEFAULTS_BAD_ZH+="${DEFAULTS_BAD_ZH:+，}$zh $want（读到 $r）"
    fi
  done <<EOF
12 $SHIP_CONTRAST contrast 对比度
62 $SHIP_PANEL_VOLUME panel-volume 屏幕音量
EOF
  r=$(ddc_read 8D)
  if [[ "$r" =~ ^x[0-9A-Fa-f]+$ ]] && [ "$((16#${r#x}))" != "$SHIP_MUTE" ]; then
    ddc_setvcp 8D "$SHIP_MUTE" || true
    r=$(ddc_read 8D)
    if ! [[ "$r" =~ ^x[0-9A-Fa-f]+$ ]] || [ "$((16#${r#x}))" != "$SHIP_MUTE" ]; then
      DEFAULTS_BAD_EN+="${DEFAULTS_BAD_EN:+, }mute off (reads $r)" DEFAULTS_BAD_ZH+="${DEFAULTS_BAD_ZH:+，}取消静音（读到 $r）"
    fi
  fi
}

# panel_settings: the settings the panel holds besides brightness, as the unit
# leaves the check. The color preset and gains are read and never set. The reading says what state a unit was measured and shipped
# in; a unit whose white looks wrong is first compared with it.
# VCP 12 contrast, 14 color preset, 16/18/1A red/green/blue gain, 62 the
# board's speaker volume, 8D its mute (the board's command list, Canon
# raw/datasheets). Sets SETTINGS_EN, SETTINGS_ZH and
# SETTINGS_JSON.
panel_settings() {
  local contrast preset r g b volume mute
  contrast=$(ddc_read 12) preset=$(ddc_read 14) r=$(ddc_read 16) g=$(ddc_read 18) b=$(ddc_read 1A)
  volume=$(ddc_read 62) mute=$(ddc_read 8D)
  SETTINGS_EN="contrast $contrast, color preset $preset, gain R $r G $g B $b, panel volume $volume, mute $mute"
  SETTINGS_ZH="对比度 $contrast，色温预设 $preset，增益 红 $r 绿 $g 蓝 $b，屏幕音量 $volume，静音 $mute"
  SETTINGS_JSON=$(jq -n --arg contrast "$contrast" --arg preset "$preset" --arg r "$r" --arg g "$g" --arg b "$b" \
    --arg volume "$volume" --arg mute "$mute" '
    def level: if test("^[0-9]+/[0-9]+$") then (split("/") | {value: (.[0] | tonumber), max: (.[1] | tonumber)}) else null end;
    {contrast: ($contrast | level), color_preset: (if $preset == "?" then null else $preset end),
     gain: {red: ($r | level), green: ($g | level), blue: ($b | level)},
     panel_volume: ($volume | level), mute: (if $mute == "?" then null else $mute end)}' 2>/dev/null) || SETTINGS_JSON=null
}

# ship_settings: put the panel at the settings it ships with (brightness
# SHIP_BRIGHTNESS, then panel_defaults) and print one "ship:" line with what
# it was found at. ff1-burnin.sh runs it before the test page opens: items 1-6
# measure the white and black fields, item 7 comes after them in the menu,
# and the acceptance spec asks for readings at the settings the unit ships
# with (PR #565 review F2). Item 7 still sets and checks the same values and
# is the verdict; this one only reports. Returns 1 when the panel would not
# take a setting, 3 when there is no DDC/CI brightness to set (a bench
# monitor: it is then measured as it is).
ship_settings() {
  local reading cur max want back contrast
  local SETTINGS_EN="" SETTINGS_ZH="" SETTINGS_JSON=null DEFAULTS_BAD_EN="" DEFAULTS_BAD_ZH=""
  if ! have ddcutil; then echo "ship: ddcutil is not on this image; the panel is measured as it is"; return 3; fi
  if is_root && ! compgen -G '/dev/i2c-*' >/dev/null; then run 15 modprobe i2c-dev 2>/dev/null || true; fi
  if ! reading=$(ddc_get); then echo "ship: no DDC/CI brightness; the panel is measured as it is"; return 3; fi
  read -r cur max <<<"$reading"
  want=$((max * SHIP_BRIGHTNESS / 100)) back=$cur
  if [ "$cur" != "$want" ]; then
    BRIGHTNESS_RESTORE=$want
    back=$(brightness_restore)
    # $(...) ran that in a subshell: disarm here only when the panel took it.
    [ "$back" = "$want" ] && BRIGHTNESS_RESTORE=""
  fi
  # Read before panel_defaults moves it: the only record of where it was.
  contrast=$(ddc_read 12)
  panel_defaults
  panel_settings
  echo "ship: brightness $back of $want (max $max, found at $cur, contrast found at $contrast); $SETTINGS_EN${DEFAULTS_BAD_EN:+; not taken: $DEFAULTS_BAD_EN}"
  [ "$back" = "$want" ] && [ -z "$DEFAULTS_BAD_EN" ]
}

check_brightness() {
  local reading cur max found low high target steps="" ok=1 back
  local SETTINGS_EN="" SETTINGS_ZH="" SETTINGS_JSON=null DEFAULTS_BAD_EN="" DEFAULTS_BAD_ZH=""
  DATA=null
  if ! have ddcutil; then result Brightness SKIP "ddcutil is not on this image" "此镜像没有 ddcutil"; return; fi
  # ddcutil's package loads i2c-dev at boot; make sure before blaming the panel.
  if is_root && ! compgen -G '/dev/i2c-*' >/dev/null; then run 15 modprobe i2c-dev 2>/dev/null || true; fi

  if ! reading=$(ddc_get); then
    if run 60 ddcutil detect --brief 2>/dev/null | grep -q '^Display [0-9]'; then
      result Brightness FAIL "a DDC/CI display answers but its brightness (VCP 10) cannot be read" \
        "显示器有 DDC/CI 响应，但读不到亮度（VCP 10）"
    else
      result Brightness NO-DDC "no DDC/CI display found (a bench monitor without DDC/CI reads this way; on the art panel it is a failure)" \
        "找不到 DDC/CI 显示器（不支持 DDC/CI 的测试显示器会这样显示；在艺术屏上就是失败）"
    fi
    json --arg status "$STATUS" --arg detail "$DETAIL" '{status: $status, detail: $detail}'
    return
  fi
  read -r cur max <<<"$reading"
  if [ "$max" -lt 4 ]; then
    result Brightness FAIL "the panel reports a brightness range of 0-$max, too small to step through" \
      "屏幕报告的亮度范围是 0-$max，太小，无法测试"
    json --arg status "$STATUS" --arg detail "$DETAIL" '{status: $status, detail: $detail}'
    return
  fi
  low=$((max / 4)) high=$((max * 3 / 4))
  # From here on $cur is the level the unit ships at, not the one it was found at.
  found=$cur cur=$((max * SHIP_BRIGHTNESS / 100))

  echo "Brightness: the panel dims, brightens, and ends at $cur. Keep the power on until it has."
  zh "亮度：屏幕会先变暗、再变亮，最后设为 $cur。完成前请勿断电。"
  BRIGHTNESS_RESTORE=$cur
  for target in "$low" "$high"; do
    back=$(ddc_follow "$target")
    steps+="${steps:+ }$target:$back"
    [ "$back" = "$target" ] || ok=0
  done
  back=$(brightness_restore)
  # $(...) ran that in a subshell: disarm here only when the panel took it.
  [ "$back" = "$cur" ] && BRIGHTNESS_RESTORE=""

  panel_defaults
  panel_settings

  if [ "$back" != "$cur" ]; then
    result Brightness FAIL "the panel would not take its shipping level $cur: it now reads $back; set:read $steps (max $max, found at $found); $SETTINGS_EN" \
      "屏幕调不到出厂亮度 $cur：现在读到 $back；设置:读回 $steps（最大 $max，原为 $found）；$SETTINGS_ZH"
  elif [ -n "$DEFAULTS_BAD_EN" ]; then
    result Brightness FAIL "the panel would not take a shipping setting: $DEFAULTS_BAD_EN; brightness left at $cur (max $max, found at $found); $SETTINGS_EN" \
      "屏幕调不到出厂设置：$DEFAULTS_BAD_ZH；亮度已设为 $cur（最大 $max，原为 $found）；$SETTINGS_ZH"
  elif [ "$ok" -eq 1 ]; then
    result Brightness PASS "the panel follows the set value; set:read $steps, left at $cur (max $max, found at $found); $SETTINGS_EN" \
      "屏幕亮度跟随设置值；设置:读回 $steps，已设为 $cur（最大 $max，原为 $found）；$SETTINGS_ZH"
  else
    result Brightness FAIL "the panel does not follow the set value; set:read $steps, left at $cur (max $max, found at $found); $SETTINGS_EN" \
      "屏幕亮度不跟随设置值；设置:读回 $steps，已设为 $cur（最大 $max，原为 $found）；$SETTINGS_ZH"
  fi
  json --arg status "$STATUS" --arg detail "$DETAIL" --arg steps "$steps" \
    --argjson original "$found" --argjson shipping "$cur" --argjson max "$max" --arg restored "$back" --argjson settings "$SETTINGS_JSON" '
    {status: $status, detail: $detail, original: $original, shipping: $shipping, max: $max,
     steps: ($steps | split(" ") | map(split(":") | {set: (.[0] | tonumber), read: (.[1] | tonumber? // null)})),
     restored: ($restored | tonumber? // null), settings: $settings}'
}

# --- speakers ---------------------------------------------------------------

# pa <seconds> <command...>: run a PulseAudio client against the server the
# player uses. That server belongs to feralfile; root (the burn-in) has none
# of its own and libpulse does not start one for root.
pa() {
  local secs=$1; shift
  if is_root; then
    run "$secs" runuser -u "$AUDIO_USER" -- env LC_ALL=C XDG_RUNTIME_DIR="/run/user/$AUDIO_UID" "$@"
  else
    LC_ALL=C run "$secs" "$@"
  fi
}

# Put the sink's volume and mute back as they were found. Armed only once both
# were read, and before either is touched.
# Stays armed until both took, so the exit trap has one more go; returns 1 when
# they did not.
audio_restore() {
  local i ok
  [ -n "$AUDIO_SINK" ] || return 0
  for i in 1 2 3; do
    # Each one tried on its own: a volume that will not take does not keep the
    # mute from going back.
    ok=1
    # shellcheck disable=SC2086 # one volume per channel
    pa 10 pactl set-sink-volume "$AUDIO_SINK" $AUDIO_VOLUMES >/dev/null 2>&1 || ok=0
    pa 10 pactl set-sink-mute "$AUDIO_SINK" "$AUDIO_MUTE" >/dev/null 2>&1 || ok=0
    if [ "$ok" -eq 1 ]; then
      AUDIO_SINK=""
      return 0
    fi
    sleep 1
  done
  return 1
}

# tone <left|right> <hz> -> raw 48 kHz stereo s16le on stdout, one channel
# silent. Half a second of silence leads in: an HDMI sink that was idle drops
# the first moments while the panel locks on.
tone() {
  LC_ALL=C gawk -v side="$1" -v hz="$2" -v secs="$TONE_SECONDS" 'BEGIN {
    rate = 48000; lead = int(rate / 2); n = int(rate * secs); fade = int(rate / 50)
    for (i = 0; i < lead + n + lead; i++) {
      v = 0
      if (i >= lead && i < lead + n) {
        j = i - lead; g = 1
        if (j < fade) g = j / fade; else if (n - j < fade) g = (n - j) / fade
        v = int(12000 * g * sin(6.283185307179586 * hz * j / rate))
      }
      if (v < 0) v += 65536
      lo = v % 256; hi = int(v / 256)
      if (side == "left") printf "%c%c%c%c", lo, hi, 0, 0
      else printf "%c%c%c%c", 0, 0, lo, hi
    }
  }'
}

# music <sink>: MUSIC_FILE on both speakers, MUSIC_SECONDS at most. The tones
# tell left from right; music shakes the panel, so a buzz or a rattle shows.
# Cut off by timeout (124) or ended by itself: both played.
music() {
  local rc=0
  pa $((MUSIC_SECONDS + 10)) timeout $((MUSIC_SECONDS + 2)) pacat "--device=$1" --playback --file-format "$MUSIC_FILE" >/dev/null 2>&1 || rc=$?
  [ "$rc" -eq 0 ] || [ "$rc" -eq 124 ]
}

play() { tone "$1" "$2" | pa 20 pacat "--device=$3" --playback --raw --format=s16le --rate=48000 --channels=2 --channel-map=front-left,front-right 2>/dev/null; }

# audio_sink -> the default sink of the PulseAudio the player uses: nothing
# when no server answers, auto_null when it has no real output. As root it
# first starts feralfile's user manager, which owns that server.
audio_sink() {
  local i sink
  if is_root; then
    # Under the burn-in nothing has logged feralfile in; its user manager (and
    # the PulseAudio socket in it) may still need starting.
    if ! pa 10 pactl info >/dev/null 2>&1; then
      run 30 systemctl start "user@$AUDIO_UID.service" >/dev/null 2>&1 || true
    fi
  fi
  for i in 1 2 3 4 5 6 7 8 9 10; do
    sink=$(pa 10 pactl get-default-sink 2>/dev/null) && [ -n "$sink" ] && break
    sink=""
    sleep 1
  done
  echo "$sink"
}

# audio_take <sink> <percent>: the sink at the percent, unmuted, with its
# volume and mute armed for audio_restore first. A sink whose state cannot be
# read in full is played as it stands, since it could not be put back.
# AUDIO_LEVEL says which it was.
audio_take() {
  local volumes mute
  volumes=$(pa 10 pactl get-sink-volume "$1" 2>/dev/null |
    gawk '{ for (i = 1; i < NF; i++) if ($i ~ /^[0-9]+$/ && $(i + 1) == "/") printf "%s ", $i }') || volumes=""
  mute=$(pa 10 pactl get-sink-mute "$1" 2>/dev/null | gawk '{ print $2; exit }') || mute=""
  if [ -n "$volumes" ] && { [ "$mute" = yes ] || [ "$mute" = no ]; }; then
    AUDIO_VOLUMES=$volumes AUDIO_SINK=$1
    if [ "$mute" = yes ]; then AUDIO_MUTE=1; else AUDIO_MUTE=0; fi
    pa 10 pactl set-sink-mute "$1" 0 >/dev/null 2>&1 || true
    pa 10 pactl set-sink-volume "$1" "$2%" >/dev/null 2>&1 || true
    AUDIO_LEVEL="$2%"
  else
    AUDIO_LEVEL="as found"
  fi
}

# audio_user: fails when there is no feralfile to play as (root only; sets
# AUDIO_UID).
audio_user() {
  is_root || return 0
  have runuser && AUDIO_UID=$(id -u "$AUDIO_USER" 2>/dev/null)
}

check_speakers() {
  local i sink="" level played=1 with_music=0
  DATA=null
  for i in pactl pacat gawk; do
    if ! have "$i"; then result Speakers SKIP "$i is not on this image" "此镜像没有 $i"; return; fi
  done
  if ! audio_user; then
    result Speakers SKIP "no $AUDIO_USER user to play the tone as" "没有 $AUDIO_USER 用户可以播放测试音"
    return
  fi
  sink=$(audio_sink)
  if [ -z "$sink" ]; then
    result Speakers FAIL "no PulseAudio server answers for $AUDIO_USER, nothing was played" \
      "$AUDIO_USER 的 PulseAudio 没有响应，没有播放任何声音"
  elif [ "$sink" = auto_null ]; then
    result Speakers FAIL "PulseAudio has no sound output (only its dummy sink): is the HDMI cable carrying audio?" \
      "PulseAudio 没有声音输出（只有虚拟输出）：HDMI 线有没有传输音频？"
  fi
  if [ -z "$sink" ] || [ "$sink" = auto_null ]; then
    json --arg status "$STATUS" --arg detail "$DETAIL" '{status: $status, detail: $detail}'
    return
  fi

  # Play at the image's default volume, unmuted, then put both back: every
  # channel's own raw volume, and the mute.
  audio_take "$sink" "$TEST_VOLUME"
  level=$AUDIO_LEVEL
  echo "Speakers: >>> LEFT speaker, LOW tone, now"
  zh "扬声器：>>> 左扬声器，低音，正在播放"
  play left 440 "$sink" || played=0
  sleep "$TONE_GAP"
  echo "Speakers: >>> RIGHT speaker, HIGH tone, now"
  zh "扬声器：>>> 右扬声器，高音，正在播放"
  play right 880 "$sink" || played=0
  if [ "$played" -eq 1 ] && [ -r "$MUSIC_FILE" ]; then
    sleep "$TONE_GAP"
    echo "Speakers: >>> MUSIC, both speakers, $MUSIC_SECONDS s: listen for a buzz or a rattle"
    zh "扬声器：>>> 音乐，左右同时播放 $MUSIC_SECONDS 秒：请听有没有杂音或震动声"
    if music "$sink"; then with_music=1; else with_music=failed; fi
  fi
  if ! audio_restore; then
    result Speakers FAIL "the tones played, but the volume could not be put back on $sink (it is at $level, unmuted)" \
      "测试音已播放，但 $sink 的音量调不回去（现在是 $level，未静音）"
  elif [ "$with_music" = failed ]; then
    result Speakers FAIL "the tones played, but the music could not be played to $sink" \
      "测试音已播放，但无法向 $sink 播放音乐"
  elif [ "$with_music" = 1 ]; then
    result Speakers PLAYED "listen: low tone LEFT, then high tone RIGHT, each from its own side only; then music from both, with no buzz or rattle (output $sink, volume $level)" \
      "请听：先是左边低音，再是右边高音，每个音只能从它那一侧发出；然后左右同时播放音乐，不能有杂音或震动声（输出 $sink，音量 $level）"
  elif [ "$played" -eq 1 ]; then
    result Speakers PLAYED "listen: low tone LEFT, then high tone RIGHT, each from its own side only (output $sink, volume $level)" \
      "请听：先是左边低音，再是右边高音，每个音只能从它那一侧发出（输出 $sink，音量 $level）"
  else
    result Speakers FAIL "the tone could not be played to $sink" "无法向 $sink 播放测试音"
  fi
  json --arg status "$STATUS" --arg detail "$DETAIL" --arg sink "$sink" --arg volume "$level" \
    --argjson music "$([ "$with_music" = 1 ] && echo true || echo false)" \
    '{status: $status, detail: $detail, sink: $sink, volume: $volume, left_hz: 440, right_hz: 880, music: $music}'
}

# aging_sound: MUSIC_FILE on both speakers at AGING_VOLUME, over and over,
# until a signal ends it; the EXIT trap then stops the playback and puts the
# volume back. Nothing listens and nothing is judged: a person on the line
# hears a unit that plays no music, or one that buzzes. Every play is a new
# pacat, so a server that restarts is picked up again; a play that fails
# waits a moment before the next, so a dead server is not spun on.
aging_sound() {
  local i sink rc
  for i in pactl pacat gawk pkill; do
    have "$i" || { echo "aging-sound: $i is not on this image"; return 3; }
  done
  [ -r "$MUSIC_FILE" ] || { echo "aging-sound: no music at $MUSIC_FILE"; return 3; }
  audio_user || { echo "aging-sound: no $AUDIO_USER user to play as"; return 3; }
  sink=$(audio_sink)
  if [ -z "$sink" ] || [ "$sink" = auto_null ]; then
    echo "aging-sound: no sound output (${sink:-no PulseAudio server answers}), nothing plays"
    return 1
  fi
  audio_take "$sink" "$AGING_VOLUME"
  echo "aging-sound: $MUSIC_FILE on $sink at $AUDIO_LEVEL, until stopped"
  while true; do
    # In the background and waited on, so a TERM is taken at once rather
    # than when the clip ends (bash runs a trap only between commands).
    pa $((MUSIC_SECONDS + 10)) pacat "--device=$sink" --playback --file-format "$MUSIC_FILE" >/dev/null 2>&1 &
    PLAYER_PID=$!
    rc=0; wait "$PLAYER_PID" || rc=$?
    PLAYER_PID=""
    if [ "$rc" -ne 0 ]; then
      echo "aging-sound: a play ended with $rc"
      sleep 5
    fi
  done
}

# player_stop: the aging music stops before the volume goes back, or it would
# play on at the restored level. PLAYER_PID is the subshell that runs pa; the
# TERM goes to its child, timeout, which passes it on through runuser to
# pacat. Killing the subshell alone would leave the three playing.
player_stop() {
  [ -n "$PLAYER_PID" ] || return 0
  pkill -TERM -P "$PLAYER_PID" 2>/dev/null
  kill -TERM "$PLAYER_PID" 2>/dev/null
  wait "$PLAYER_PID" 2>/dev/null
  PLAYER_PID=""
}

# --- bluetooth --------------------------------------------------------------

bluez_objects() {
  run 15 busctl --system --json=short call org.bluez / org.freedesktop.DBus.ObjectManager GetManagedObjects 2>/dev/null
}

# bt_adapter -> TSV: object path, address, powered (true/false) of the first adapter.
bt_adapter() {
  bluez_objects | jq -r '
    [.data[0] | to_entries[] | select(.value["org.bluez.Adapter1"])] | sort_by(.key) | .[0] // empty |
    [.key, .value["org.bluez.Adapter1"].Address.data, (.value["org.bluez.Adapter1"].Powered.data | tostring)] | @tsv' 2>/dev/null
}

# bt_discover <adapter path> <seconds> -> the BlueZ object tree as JSON, taken
# at the end of a discovery of that length.
#
# BlueZ ends a discovery the moment the D-Bus client that asked for it goes
# away, and takes the RSSI off every device as it does. busctl disconnects as
# soon as its one call returns, so "busctl call ... StartDiscovery" discovers
# nothing. This holds one connection open through libsystemd for the whole
# window, reads the tree while the discovery is still running, then stops it.
bt_discover() {
  run $(($2 + 40)) python3 - "$1" "$2" <<'PY'
import ctypes, subprocess, sys, time

path, window = sys.argv[1].encode(), float(sys.argv[2])
sd = ctypes.CDLL("libsystemd.so.0")
sd.sd_bus_message_new_method_call.argtypes = [ctypes.c_void_p, ctypes.POINTER(ctypes.c_void_p)] + [ctypes.c_char_p] * 4
sd.sd_bus_call.argtypes = [ctypes.c_void_p, ctypes.c_void_p, ctypes.c_uint64, ctypes.c_void_p, ctypes.c_void_p]
sd.sd_bus_message_unref.argtypes = [ctypes.c_void_p]

bus = ctypes.c_void_p()
r = sd.sd_bus_open_system(ctypes.byref(bus))
if r < 0:
    sys.exit(f"system bus: errno {-r}")

def adapter(method):
    m = ctypes.c_void_p()
    r = sd.sd_bus_message_new_method_call(bus, ctypes.byref(m), b"org.bluez", path, b"org.bluez.Adapter1", method)
    if r >= 0:
        r = sd.sd_bus_call(bus, m, 20_000_000, None, None)
        sd.sd_bus_message_unref(m)
    return r

r = adapter(b"StartDiscovery")
if r < 0:
    sys.exit(f"StartDiscovery: errno {-r}")
try:
    time.sleep(window)
    tree = subprocess.run(
        ["busctl", "--system", "--json=short", "call", "org.bluez", "/",
         "org.freedesktop.DBus.ObjectManager", "GetManagedObjects"],
        capture_output=True, text=True, timeout=15).stdout
finally:
    adapter(b"StopDiscovery")
sys.stdout.write(tree)
PY
}

check_bluetooth() {
  local i adapter="" path address powered tree err why devices count strongest top powered_here=0
  DATA=null
  for i in busctl jq python3; do
    if ! have "$i"; then result Bluetooth SKIP "$i is not on this image" "此镜像没有 $i"; return; fi
  done
  adapter=$(bt_adapter)
  if [ -z "$adapter" ] && is_root; then
    # bluetooth.service is enabled on the image; on a live boot make sure.
    run 30 systemctl start bluetooth.service >/dev/null 2>&1 || true
  fi
  for i in 1 2 3 4 5 6 7 8 9 10; do
    [ -n "$adapter" ] && break
    sleep 1
    adapter=$(bt_adapter)
  done
  if [ -z "$adapter" ]; then
    if run 15 busctl --system status org.bluez >/dev/null 2>&1; then
      result Bluetooth FAIL "no Bluetooth adapter (bluetoothd runs but has none): check the M.2 card" \
        "没有蓝牙适配器（bluetoothd 在运行但没有适配器）：请检查 M.2 网卡"
    else
      result Bluetooth FAIL "no Bluetooth adapter (bluetoothd is not running)" "没有蓝牙适配器（bluetoothd 没有运行）"
    fi
    json --arg status "$STATUS" --arg detail "$DETAIL" '{status: $status, detail: $detail}'
    return
  fi
  IFS=$'\t' read -r path address powered <<<"$adapter"
  if [ "$powered" != true ]; then
    run 15 busctl --system set-property org.bluez "$path" org.bluez.Adapter1 Powered b true >/dev/null 2>&1 || true
    powered_here=1
    sleep 2
  fi

  echo "Bluetooth: listening for $BT_WINDOW s on $address"
  zh "蓝牙：在 $address 上搜索 $BT_WINDOW 秒"
  err=$(mktemp)
  tree=$(bt_discover "$path" "$BT_WINDOW" 2>"$err") || tree=""
  if [ "$powered_here" -eq 1 ]; then
    run 15 busctl --system set-property org.bluez "$path" org.bluez.Adapter1 Powered b false >/dev/null 2>&1 || true
  fi
  if [ -z "$tree" ]; then
    why=$(tail -n 1 "$err" | cut -c 1-80)
    result Bluetooth FAIL "the adapter $address would not run a discovery ($why)" "适配器 $address 无法搜索（$why）"
    rm -f "$err"
    json --arg status "$STATUS" --arg detail "$DETAIL" --arg address "$address" \
      '{status: $status, detail: $detail, adapter: $address}'
    return
  fi
  rm -f "$err"

  # The verdict is the radio, not the room: the adapter must report that it
  # is discovering while the window runs. A StartDiscovery that returned and
  # a controller that then did nothing would otherwise pass.
  if [ "$(jq -r --arg p "$path" '.data[0][$p]["org.bluez.Adapter1"].Discovering.data // false' <<<"$tree" 2>/dev/null)" != true ]; then
    result Bluetooth FAIL "the adapter $address took the discovery but was not discovering" "适配器 $address 接受了搜索但没有在搜索"
    json --arg status "$STATUS" --arg detail "$DETAIL" --arg address "$address" \
      '{status: $status, detail: $detail, adapter: $address}'
    return
  fi

  # Only what this discovery heard: BlueZ keeps an RSSI on a device only while
  # a discovery that saw it is running.
  devices=$(jq -c --arg p "$path/" '
    [.data[0] | to_entries[] | select(.key | startswith($p)) | .value["org.bluez.Device1"] |
      select(. != null and .RSSI != null) |
      {address: .Address.data, rssi_dbm: .RSSI.data, name: (.Name.data // null)}] | sort_by(-.rssi_dbm)' <<<"$tree" 2>/dev/null) || devices="[]"
  [ -n "$devices" ] || devices="[]"
  count=$(jq 'length' <<<"$devices")
  # Hearing a device is the only proof of the antenna lead, so nothing heard
  # fails. How strongly is a level, judged by the factory app against the
  # floor in its admin page (an antenna shut in metal still hears a device or
  # two, faintly: -78 to -82 dBm at Senda, where an FF1 heard -64): this line
  # only READs it. The station must keep a Bluetooth device in range; the
  # line says so, because an empty room and an unplugged lead read the same.
  if [ "$count" -eq 0 ]; then
    result Bluetooth FAIL "nothing heard in $BT_WINDOW s: station needs a Bluetooth device in range, else check the second antenna lead (adapter $address was discovering)" \
      "$BT_WINDOW 秒内在 $address 上没有搜到任何设备（适配器已在搜索）：测试工位必须有可被搜到的蓝牙设备；如已有，请检查第二根天线线"
  else
    strongest=$(jq '.[0].rssi_dbm' <<<"$devices")
    top=$(jq -r '.[:5] | map(.rssi_dbm | tostring) | join(" ")' <<<"$devices")
    result Bluetooth READ "strongest $strongest dBm, $count devices heard in $BT_WINDOW s (top: $top; adapter $address); the app judges it" \
      "最强 $strongest dBm，$BT_WINDOW 秒内搜到 $count 个设备（前五：$top；适配器 $address）；由 App 判定"
  fi
  json --arg status "$STATUS" --arg detail "$DETAIL" --arg address "$address" --argjson window "$BT_WINDOW" \
    --argjson devices "$devices" '
    {status: $status, detail: $detail, adapter: $address, window_seconds: $window,
     count: ($devices | length), strongest_dbm: ($devices[0].rssi_dbm // null), devices: $devices}'
}

# --- record -----------------------------------------------------------------

record() {
  local label=$1; shift
  local out_dir=. serial=null skip=" " host stamp path name failed=0
  local -A data=() status=()
  while [ $# -gt 0 ]; do
    case "$1" in
      -o) out_dir=${2:?-o needs a directory}; shift 2 ;;
      -s) serial=$(jq -n --arg s "${2:?-s needs a serial}" '$s' 2>/dev/null) || serial=null; shift 2 ;;
      -x) skip+="${2:?-x needs a check} "; shift 2 ;;
      *) echo "unit-checks: unknown option $1" >&2; return 2 ;;
    esac
  done
  host=$(cat /etc/hostname 2>/dev/null || hostname 2>/dev/null || echo unknown)
  echo "$host  label=$label  unit checks"
  zh "$host  标签=$label  单元检查"
  for name in brightness speakers bluetooth; do
    case "$skip" in *" $name "*) continue ;; esac
    "check_$name"
    data[$name]=$DATA status[$name]=$STATUS
    [ "$STATUS" = FAIL ] && failed=1
  done

  if have jq && mkdir -p "$out_dir" 2>/dev/null; then
    stamp=$(date +%Y%m%d-%H%M%S)
    path="$out_dir/checks-$host-$label-$stamp.json"
    if jq -n --arg label "$label" --argjson serial "$serial" --arg host "$host" \
      --argjson brightness "${data[brightness]:-null}" --arg brightness_status "${status[brightness]:-}" \
      --argjson speakers "${data[speakers]:-null}" --arg speakers_status "${status[speakers]:-}" \
      --argjson bluetooth "${data[bluetooth]:-null}" --arg bluetooth_status "${status[bluetooth]:-}" '
      def check(d; s): if d != null then d elif s != "" then {status: s} else null end;
      {label: $label, serial: $serial, recorded_at: (now | todate), hostname: $host,
       checks: ({brightness: check($brightness; $brightness_status), speakers: check($speakers; $speakers_status),
                 bluetooth: check($bluetooth; $bluetooth_status)} | with_entries(select(.value != null)))}' >"$path" 2>/dev/null; then
      echo "saved $path"
    else
      echo "unit-checks: could not write $path; the screen is the record"
      zh "unit-checks：无法写入 $path；以屏幕为准"
    fi
  else
    echo "unit-checks: results not saved (jq or $out_dir unavailable); the screen is the record"
    zh "unit-checks：结果没有保存（没有 jq 或 $out_dir 不可用）；以屏幕为准"
  fi
  return "$failed"
}

one() {
  "check_$1"
  case "$STATUS" in PASS | PLAYED | READ) return 0 ;; SKIP) return 3 ;; *) return 1 ;; esac
}

# Sourced (scripts/test-unit-checks.sh), only the functions load.
[ "${BASH_SOURCE[0]}" = "$0" ] || return 0

# A check cut short still puts the panel's brightness and the volume back.
trap 'player_stop; brightness_restore >/dev/null; audio_restore' EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

case "${1:-}" in
  brightness | speakers | bluetooth) one "$1" ;;
  aging-sound) aging_sound ;;
  ship) ship_settings ;;
  record)
    if [ $# -lt 2 ]; then echo "unit-checks: record needs a label" >&2; exit 2; fi
    shift; record "$@" ;;
  *) sed -n '2,31p' "$0" | sed 's/^# \{0,1\}//'; exit 2 ;;
esac
