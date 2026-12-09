#!/usr/bin/env bash
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
unit_checks="$repo_root/users/feralfile/scripts/unit-checks.sh"
file_permissions="$repo_root/users/feralfile/.file_permissions.sh"
tmp_dir="$(mktemp -d)"
trap 'rm -rf "$tmp_dir"' EXIT

fail() {
  echo "test-unit-checks: $*" >&2
  exit 1
}

# expect <what> <pattern> <text>
expect() {
  grep -Eq -- "$2" <<<"$3" || fail "$1: expected /$2/ in:
$3"
}

grep -Fq "chmod +x /home/feralfile/scripts/unit-checks.sh" "$file_permissions" || \
  fail "device install does not make unit-checks.sh executable"

# The base tools the checks lean on, and nothing else: a check's own tool is on
# PATH only when a test puts its stand-in there, so "not on this image" is a
# path every test can take.
base_bin="$tmp_dir/base"
fake_bin="$tmp_dir/bin"
mkdir -p "$base_bin" "$fake_bin"
for tool in bash env cat cut date gawk grep head jq mkdir mktemp od pkill rm sed tail tee timeout touch tr; do
  path=$(command -v "$tool") || fail "the test needs $tool"
  ln -s "$path" "$base_bin/$tool"
done
# No check may wait on the clock here.
printf '#!/bin/sh\nexit 0\n' > "$base_bin/sleep"
# FF_TEST_UID=0 is the burn-in: root, with a feralfile user to play sound as.
cat > "$base_bin/id" <<'EOF'
#!/bin/sh
case "$*" in
  -u) echo "${FF_TEST_UID:-1000}" ;;
  "-u feralfile") echo 1000 ;;
  *) exit 1 ;;
esac
EOF
chmod +x "$base_bin/sleep" "$base_bin/id"

stub() { cat > "$fake_bin/$1"; chmod +x "$fake_bin/$1"; }
unstub() { rm -f "$fake_bin/$1"; }

run() { FF_STATE_DIR="$tmp_dir" XDG_RUNTIME_DIR=/run/user/test PATH="$fake_bin:$base_bin" FF_TEST_DIR="$tmp_dir" "$base_bin/bash" "$@"; }
check() { run "$unit_checks" "$@" 2>&1; }

# --- brightness: the panel follows, does not follow, is not there.

ddcutil_stub() {
  stub ddcutil <<'EOF'
#!/usr/bin/env bash
# FF_TEST_DDC: follow | stuck | no-return | no-display | no-read
state="$FF_TEST_DIR/brightness"
echo "$*" >> "$FF_TEST_DIR/ddcutil.log"
case "$*" in
  "getvcp 10 --brief")
    case "$FF_TEST_DDC" in
      no-display | no-read) echo "Display not found"; exit 1 ;;
    esac
    echo "VCP 10 C $(cat "$state") 100" ;;
  # The other picture settings: a batch 2 board answers for all five; a panel
  # that lacks one says so and exits 1.
  "getvcp 12 --brief") echo "VCP 12 C $(cat "$FF_TEST_DIR/contrast" 2>/dev/null || echo 50) 100" ;;
  "getvcp 62 --brief") echo "VCP 62 C $(cat "$FF_TEST_DIR/panel-volume" 2>/dev/null || echo 100) 100" ;;
  "getvcp 8D --brief") echo "VCP 8D SNC x0$(cat "$FF_TEST_DIR/mute" 2>/dev/null || echo 2)" ;;
  "getvcp 14 --brief") echo "VCP 14 SNC x05" ;;
  "getvcp 16 --brief") echo "VCP 16 C 48 100" ;;
  "getvcp 18 --brief") echo "VCP 18 C 50 100" ;;
  "getvcp 1A --brief")
    if [ "$FF_TEST_DDC_GAINS" = partial ]; then echo "VCP 1A ERR"; exit 1; fi
    echo "VCP 1A C 44 100" ;;
  "--noverify setvcp --sleep-multiplier 1.5 10 "*)
    case "$FF_TEST_DDC" in
      stuck) ;;
      no-return) [ "${!#}" = 95 ] || echo "${!#}" > "$state" ;; # takes a test level, not the shipping one
      *) echo "${!#}" > "$state" ;;
    esac ;;
  # FF_TEST_DDC_DEFAULTS=stuck: the board answers for these and does not take them.
  "--noverify setvcp --sleep-multiplier 1.5 12 "*) [ "$FF_TEST_DDC_DEFAULTS" = stuck ] || echo "${!#}" > "$FF_TEST_DIR/contrast" ;;
  "--noverify setvcp --sleep-multiplier 1.5 62 "*) [ "$FF_TEST_DDC_DEFAULTS" = stuck ] || echo "${!#}" > "$FF_TEST_DIR/panel-volume" ;;
  "--noverify setvcp --sleep-multiplier 1.5 8D "*) [ "$FF_TEST_DDC_DEFAULTS" = stuck ] || echo "${!#}" > "$FF_TEST_DIR/mute" ;;
  "detect --brief")
    if [ "$FF_TEST_DDC" = no-display ]; then
      printf 'Invalid display\n   I2C bus:  /dev/i2c-3\n'
    else
      printf 'Display 1\n   I2C bus:  /dev/i2c-15\n'
    fi ;;
  *) echo "unexpected ddcutil $*" >&2; exit 1 ;;
esac
EOF
}

unstub ddcutil
out=$(check brightness) && fail "brightness without ddcutil did not report a skip"
expect "brightness without ddcutil" '^== Brightness +SKIP +ddcutil is not on this image' "$out"

ddcutil_stub
echo 40 > "$tmp_dir/brightness"
out=$(FF_TEST_DDC=follow check brightness) || fail "a panel that follows did not pass:
$out"
expect "brightness pass" '^== Brightness +PASS .*set:read 25:25 75:75, left at 95 \(max 100, found at 40\)' "$out"
[ "$(cat "$tmp_dir/brightness")" = 95 ] || fail "the panel was not left at its shipping level"
# The panel's other picture settings are read for the record and never set.
expect "panel settings on the brightness line" 'left at 95 \(max 100, found at 40\); contrast 50/100, color preset x05, gain R 48/100 G 50/100 B 44/100, panel volume 100/100, mute x02$' "$out"
grep -Eq 'setvcp .* (12|62|8D) ' "$tmp_dir/ddcutil.log" && fail "a setting already at its shipping value was set again"
grep -Eq 'setvcp .* (14|16|18|1A) ' "$tmp_dir/ddcutil.log" && fail "the color preset or a gain was set"
# A board that holds other values is put at the shipping ones.
echo 40 > "$tmp_dir/contrast"; echo 30 > "$tmp_dir/panel-volume"; echo 1 > "$tmp_dir/mute"
out=$(FF_TEST_DDC=follow check brightness) || fail "a panel that takes its shipping settings did not pass:
$out"
expect "shipping settings on the line" 'contrast 50/100, .*panel volume 100/100, mute x02$' "$out"
[ "$(cat "$tmp_dir/contrast") $(cat "$tmp_dir/panel-volume") $(cat "$tmp_dir/mute")" = "50 100 2" ] || fail "the shipping settings were not set"
echo 40 > "$tmp_dir/contrast"; echo 1 > "$tmp_dir/mute"
out=$(FF_TEST_DDC=follow FF_TEST_DDC_DEFAULTS=stuck check brightness) && fail "a panel that would not take a shipping setting passed"
expect "a shipping setting not taken" '^== Brightness +FAIL +the panel would not take a shipping setting: contrast 50 \(reads 40/100\), mute off \(reads x01\); brightness left at 95' "$out"
rm -f "$tmp_dir/contrast" "$tmp_dir/panel-volume" "$tmp_dir/mute"
out=$(FF_TEST_DDC=follow FF_TEST_DDC_GAINS=partial check brightness) || fail "a panel that lacks a gain code did not pass:
$out"
expect "a setting the panel does not answer for" 'gain R 48/100 G 50/100 B \?, panel volume 100/100, mute x02$' "$out"

echo 95 > "$tmp_dir/brightness"
out=$(FF_TEST_DDC=stuck check brightness) && fail "a panel that does not follow passed"
expect "brightness fail" '^== Brightness +FAIL .*does not follow.*set:read 25:95 75:95, left at 95' "$out"

# A panel that will not take its shipping level is asked again, and once more
# on the way out.
echo 40 > "$tmp_dir/brightness"; : > "$tmp_dir/ddcutil.log"
out=$(FF_TEST_DDC=no-return check brightness) && fail "a panel left at a test level passed"
expect "brightness not at the shipping level" '^== Brightness +FAIL +the panel would not take its shipping level 95: it now reads 75' "$out"
[ "$(grep -c 'setvcp .* 95$' "$tmp_dir/ddcutil.log")" = 6 ] || \
  fail "a panel that did not take its shipping level was not asked again: $(grep -c 'setvcp .* 95$' "$tmp_dir/ddcutil.log") tries"
# The next run needs no memory of that one: it ends at the same level.
out=$(FF_TEST_DDC=follow check brightness) || fail "a panel that recovered did not pass:
$out"
expect "brightness after a run that failed" '^== Brightness +PASS .*left at 95 \(max 100, found at 75\)' "$out"
[ "$(cat "$tmp_dir/brightness")" = 95 ] || fail "the panel was not left at its shipping level after a failed run"

out=$(FF_TEST_DDC=no-display check brightness) && fail "no DDC/CI display passed"
expect "no DDC/CI display" '^== Brightness +NO-DDC +no DDC/CI display found' "$out"

out=$(FF_TEST_DDC=no-read check brightness) && fail "an unreadable VCP 10 passed"
expect "unreadable brightness" '^== Brightness +FAIL +a DDC/CI display answers but' "$out"

# --- ship: the shipping settings before anything is measured (ff1-burnin.sh
# runs it before the page opens; item 7 above stays the verdict).
echo 40 > "$tmp_dir/brightness"; echo 40 > "$tmp_dir/contrast"; echo 30 > "$tmp_dir/panel-volume"; echo 1 > "$tmp_dir/mute"
: > "$tmp_dir/ddcutil.log"
out=$(FF_TEST_DDC=follow check ship) || fail "a panel that takes its shipping settings did not ship:
$out"
expect "ship line" '^ship: brightness 95 of 95 \(max 100, found at 40, contrast found at 40/100\); contrast 50/100, color preset x05, gain R 48/100 G 50/100 B 44/100, panel volume 100/100, mute x02$' "$out"
[ "$(cat "$tmp_dir/brightness") $(cat "$tmp_dir/contrast") $(cat "$tmp_dir/panel-volume") $(cat "$tmp_dir/mute")" = "95 50 100 2" ] || \
  fail "ship did not leave the panel at its shipping settings"
grep -Eq 'setvcp .* (14|16|18|1A) ' "$tmp_dir/ddcutil.log" && fail "ship set the color preset or a gain"
# Already there: nothing is written.
: > "$tmp_dir/ddcutil.log"
out=$(FF_TEST_DDC=follow check ship) || fail "a panel already at its shipping settings did not ship:
$out"
grep -q setvcp "$tmp_dir/ddcutil.log" && fail "ship wrote to a panel already at its shipping settings"
# A setting the board will not take, or a brightness it will not take: 1.
echo 40 > "$tmp_dir/contrast"
out=$(FF_TEST_DDC=follow FF_TEST_DDC_DEFAULTS=stuck check ship) && fail "ship passed a contrast the board did not take"
expect "ship, a setting not taken" '; not taken: contrast 50 \(reads 40/100\)$' "$out"
echo 40 > "$tmp_dir/brightness"
out=$(FF_TEST_DDC=no-return check ship) && fail "ship passed a brightness the panel did not take"
expect "ship, brightness not taken" '^ship: brightness 40 of 95 \(max 100, found at 40, contrast found at ' "$out"
# No DDC/CI: 3, and the panel is measured as it is.
rc=0; out=$(FF_TEST_DDC=no-display check ship) || rc=$?
[ "$rc" = 3 ] || fail "ship without DDC/CI returned $rc, not 3"
expect "ship without DDC/CI" '^ship: no DDC/CI brightness' "$out"
rm -f "$tmp_dir/contrast" "$tmp_dir/panel-volume" "$tmp_dir/mute"
echo 95 > "$tmp_dir/brightness" # where item 7 left it, for the record case below

# The speaker cases below are the tones alone; the music cases name a clip.
export FF_SPEAKER_MUSIC="$tmp_dir/no-music.ogg"

# --- speakers: left then right through PulseAudio, volume put back.

pulse_stubs() {
  stub pactl <<'EOF'
#!/usr/bin/env bash
# FF_TEST_PULSE=needs-start: no server until systemctl has started the user manager.
echo "$* [${XDG_RUNTIME_DIR:-}]" >> "$FF_TEST_DIR/pactl.log"
if [ "${FF_TEST_PULSE:-up}" = needs-start ] && [ ! -e "$FF_TEST_DIR/user-manager" ]; then exit 1; fi
case "$1" in
  info) [ -n "$FF_TEST_SINK" ] ;;
  get-default-sink) [ -n "$FF_TEST_SINK" ] && echo "$FF_TEST_SINK" ;;
  get-sink-volume) printf 'Volume: front-left: 26241 /  40%% / -23.85 dB,   front-right: 13107 /  20%% / -41.94 dB\n        balance -0.50\n' ;;
  get-sink-mute) [ "${FF_TEST_MUTE:-yes}" != unreadable ] && echo "Mute: ${FF_TEST_MUTE:-yes}" ;;
  set-sink-volume) [ "${FF_TEST_RESTORE:-ok}" = ok ] || [ "$3" = "63%" ] ;;
  set-sink-mute) ;;
  *) echo "unexpected pactl $*" >&2; exit 1 ;;
esac
EOF
  # Which channel carried sound, from the raw stereo s16le frames.
  stub pacat <<'EOF'
#!/usr/bin/env bash
[ "${FF_TEST_PACAT:-ok}" = ok ] || exit 1
case " $* " in *" --file-format "*)
  [ "${FF_TEST_MUSIC:-ok}" = ok ] || exit 1
  echo "music ${*: -1}" >> "$FF_TEST_DIR/pacat.log"
  # A play takes FF_TEST_MUSIC_SECONDS; the name lets the test find one left running.
  [ -z "${FF_TEST_MUSIC_SECONDS:-}" ] || exec -a fake-pacat-playing /bin/sleep "$FF_TEST_MUSIC_SECONDS"
  exit 0 ;;
esac
od -An -v -tu1 -w4 | gawk '
  $1 + $2 > 0 { l = 1 } $3 + $4 > 0 { r = 1 }
  END { print NR, (l ? "left" : "") (r ? "right" : "") }' >> "$FF_TEST_DIR/pacat.log"
EOF
}

# The burn-in's side of it: runuser hands the command to feralfile, systemctl
# starts what is asked (FF_TEST_SYSTEMCTL=fails: it does not).
root_stubs() {
  stub runuser <<'EOF'
#!/usr/bin/env bash
[ "$1 $2 $3" = "-u feralfile --" ] || { echo "unexpected runuser $*" >&2; exit 1; }
shift 3
exec "$@"
EOF
  stub systemctl <<'EOF'
#!/usr/bin/env bash
echo "$*" >> "$FF_TEST_DIR/systemctl.log"
[ "${FF_TEST_SYSTEMCTL:-ok}" = ok ] || exit 1
case "$*" in
  "start user@1000.service") touch "$FF_TEST_DIR/user-manager" ;;
  "start bluetooth.service") touch "$FF_TEST_DIR/bluetoothd" ;;
esac
EOF
}

unstub pactl; unstub pacat
out=$(check speakers) && fail "speakers without pactl did not report a skip"
expect "speakers without pactl" '^== Speakers +SKIP +pactl is not on this image' "$out"

pulse_stubs
: > "$tmp_dir/pactl.log"; : > "$tmp_dir/pacat.log"
out=$(FF_TEST_SINK=alsa_output.hdmi-stereo check speakers) || fail "speakers did not play:
$out"
expect "speakers played" '^== Speakers +PLAYED .*low tone LEFT, then high tone RIGHT.*alsa_output.hdmi-stereo' "$out"
expect "left is announced first" '^Speakers: >>> LEFT' "$(sed -n 1p <<<"$out")"
[ "$(cat "$tmp_dir/pacat.log")" = $'240000 left\n240000 right' ] || \
  fail "the tones were not one channel each, left then right: $(cat "$tmp_dir/pacat.log")"
expect "volume set for the tone" '^set-sink-volume alsa_output.hdmi-stereo 63% ' "$(cat "$tmp_dir/pactl.log")"
[ "$(tail -n 2 "$tmp_dir/pactl.log")" = $'set-sink-volume alsa_output.hdmi-stereo 26241 13107 [/run/user/test]\nset-sink-mute alsa_output.hdmi-stereo 1 [/run/user/test]' ] || \
  fail "each channel's volume and the mute were not put back: $(cat "$tmp_dir/pactl.log")"

# A sink whose state cannot be read in full is played as it stands.
: > "$tmp_dir/pactl.log"
out=$(FF_TEST_SINK=alsa_output.hdmi-stereo FF_TEST_MUTE=unreadable check speakers) || fail "speakers did not play as found:
$out"
expect "played as found" '^== Speakers +PLAYED .*volume as found' "$out"
grep -q '^set-sink' "$tmp_dir/pactl.log" && fail "volume or mute was changed without a way back"

# A volume that will not go back is asked again, and the line says so.
: > "$tmp_dir/pactl.log"
out=$(FF_TEST_SINK=alsa_output.hdmi-stereo FF_TEST_RESTORE=refused check speakers) && fail "a volume left at the test level counted as played"
expect "volume not restored" '^== Speakers +FAIL +the tones played, but the volume could not be put back' "$out"
[ "$(grep -c '^set-sink-volume alsa_output.hdmi-stereo 26241 13107 ' "$tmp_dir/pactl.log")" = 6 ] || \
  fail "a volume that did not go back was not asked again: $(cat "$tmp_dir/pactl.log")"

# As root under the burn-in: feralfile's PulseAudio, started when it is not up.
root_stubs
: > "$tmp_dir/pactl.log"; : > "$tmp_dir/systemctl.log"; rm -f "$tmp_dir/user-manager"
out=$(FF_TEST_UID=0 FF_TEST_PULSE=needs-start FF_TEST_SINK=alsa_output.hdmi-stereo check speakers) || \
  fail "speakers did not play as root:
$out"
expect "speakers played as root" '^== Speakers +PLAYED ' "$out"
[ "$(cat "$tmp_dir/systemctl.log")" = "start user@1000.service" ] || fail "feralfile's user manager was not started"
grep -v ' \[/run/user/1000\]$' "$tmp_dir/pactl.log" && fail "a PulseAudio call as root did not go to feralfile's server"
rm -f "$tmp_dir/user-manager"
out=$(FF_TEST_UID=0 FF_TEST_PULSE=needs-start FF_TEST_SYSTEMCTL=fails FF_TEST_SINK=alsa_output.hdmi-stereo check speakers) && \
  fail "a PulseAudio that never came up counted as played"
expect "no PulseAudio as root" '^== Speakers +FAIL +no PulseAudio server answers' "$out"
unstub runuser
out=$(FF_TEST_UID=0 FF_TEST_SINK=alsa_output.hdmi-stereo check speakers) && fail "speakers without runuser did not report a skip"
expect "no runuser" '^== Speakers +SKIP +no feralfile user to play the tone as' "$out"
unstub systemctl

out=$(FF_TEST_SINK=auto_null check speakers) && fail "the dummy sink counted as played"
expect "dummy sink" '^== Speakers +FAIL .*no sound output' "$out"
out=$(FF_TEST_SINK="" check speakers) && fail "no PulseAudio counted as played"
expect "no PulseAudio" '^== Speakers +FAIL +no PulseAudio server answers' "$out"
out=$(FF_TEST_SINK=alsa_output.hdmi-stereo FF_TEST_PACAT=broken check speakers) && fail "a failed playback counted as played"
expect "failed playback" '^== Speakers +FAIL +the tone could not be played' "$out"

# The music: the image's clip plays after the tones, on both speakers, and the
# line asks for the second listen. With no clip the check is its tones only.
: > "$tmp_dir/pacat.log"; echo OggS > "$tmp_dir/music.ogg"
out=$(FF_SPEAKER_MUSIC="$tmp_dir/music.ogg" FF_TEST_SINK=alsa_output.hdmi-stereo check speakers) || fail "speakers with music did not play:
$out"
expect "music announced" '^Speakers: >>> MUSIC, both speakers, 20 s' "$out"
expect "music in the result" '^== Speakers +PLAYED .*each from its own side only; then music from both, with no buzz or rattle' "$out"
[ "$(cat "$tmp_dir/pacat.log")" = "240000 left
240000 right
music $tmp_dir/music.ogg" ] || fail "the music did not follow the two tones: $(cat "$tmp_dir/pacat.log")"
out=$(FF_SPEAKER_MUSIC="$tmp_dir/music.ogg" FF_TEST_MUSIC=broken FF_TEST_SINK=alsa_output.hdmi-stereo check speakers) && fail "music that would not play counted as played"
expect "music failed" '^== Speakers +FAIL +the tones played, but the music could not be played' "$out"
: > "$tmp_dir/pacat.log"
out=$(FF_SPEAKER_MUSIC="$tmp_dir/absent.ogg" FF_TEST_SINK=alsa_output.hdmi-stereo check speakers) || fail "a missing music file failed the speakers"
grep -q music "$tmp_dir/pacat.log" && fail "music played without a file"
# The clip the image ships: there, an Ogg file, and found from the script's own folder.
clip="$repo_root/users/feralfile/burnin/speaker-test/electric-rock.ogg"
[ "$(head -c 4 "$clip")" = OggS ] || fail "the speaker-test clip is missing or not Ogg"
: > "$tmp_dir/pacat.log"
out=$(unset FF_SPEAKER_MUSIC; FF_TEST_SINK=alsa_output.hdmi-stereo check speakers) || fail "speakers with the image's clip did not play:
$out"
grep -q "^music .*/burnin/speaker-test/electric-rock.ogg$" "$tmp_dir/pacat.log" || fail "the image's clip was not played by default: $(cat "$tmp_dir/pacat.log")"
grep -Eq '^MUSIC_SECONDS=20 ' "$unit_checks" || fail "the music must play 20 s"

# aging-sound: the clip over and over at AGING_VOLUME until a TERM, then the
# playback stopped and the volume and mute put back.
# run_bg <VAR=value>...: aging-sound in the background, as itself, so that
# aging_pid is the script the TERM is meant for (run is a function: its $!
# would be a subshell).
run_bg() {
  env FF_STATE_DIR="$tmp_dir" XDG_RUNTIME_DIR=/run/user/test PATH="$fake_bin:$base_bin" FF_TEST_DIR="$tmp_dir" "$@" \
    "$base_bin/bash" "$unit_checks" aging-sound > "$tmp_dir/aging.out" 2>&1 &
  aging_pid=$!
}
grep -Eq '^AGING_VOLUME=40 ' "$unit_checks" || fail "the aging music must play at 40 %"
: > "$tmp_dir/pactl.log"; : > "$tmp_dir/pacat.log"
run_bg FF_SPEAKER_MUSIC="$tmp_dir/music.ogg" FF_TEST_SINK=alsa_output.hdmi-stereo FF_TEST_MUSIC_SECONDS=0.2
for _ in $(seq 50); do [ "$(grep -c '^music ' "$tmp_dir/pacat.log")" -ge 3 ] && break; sleep 0.1; done
[ "$(grep -c '^music ' "$tmp_dir/pacat.log")" -ge 3 ] || fail "aging-sound did not play the clip over and over: $(cat "$tmp_dir/pacat.log" "$tmp_dir/aging.out")"
kill -TERM "$aging_pid"; rc=0; wait "$aging_pid" || rc=$?
[ "$rc" = 143 ] || fail "aging-sound must end on TERM: $rc"
expect "aging volume" '^set-sink-volume alsa_output.hdmi-stereo 40% ' "$(cat "$tmp_dir/pactl.log")"
[ "$(tail -n 2 "$tmp_dir/pactl.log")" = $'set-sink-volume alsa_output.hdmi-stereo 26241 13107 [/run/user/test]\nset-sink-mute alsa_output.hdmi-stereo 1 [/run/user/test]' ] || \
  fail "aging-sound did not put the volume and mute back: $(cat "$tmp_dir/pactl.log")"
expect "aging-sound says what it plays" '^aging-sound: .*/music.ogg on alsa_output.hdmi-stereo at 40%, until stopped' "$(cat "$tmp_dir/aging.out")"
# A TERM in the middle of a play stops that play too, before the volume goes back.
: > "$tmp_dir/pactl.log"; : > "$tmp_dir/pacat.log"
run_bg FF_SPEAKER_MUSIC="$tmp_dir/music.ogg" FF_TEST_SINK=alsa_output.hdmi-stereo FF_TEST_MUSIC_SECONDS=30
for _ in $(seq 50); do [ -s "$tmp_dir/pacat.log" ] && break; sleep 0.1; done
kill -TERM "$aging_pid"; t0=$SECONDS; wait "$aging_pid" || true
[ $((SECONDS - t0)) -lt 5 ] || fail "aging-sound waited for the clip to end before stopping"
pgrep -f 'fake-pacat-playing' >/dev/null && fail "aging-sound left its playback running"
[ "$(tail -n 1 "$tmp_dir/pactl.log")" = 'set-sink-mute alsa_output.hdmi-stereo 1 [/run/user/test]' ] || \
  fail "aging-sound cut mid-play did not put the mute back: $(cat "$tmp_dir/pactl.log")"
# Nothing to play: it says so and ends, and touches no volume.
: > "$tmp_dir/pactl.log"
out=$(FF_SPEAKER_MUSIC="$tmp_dir/absent.ogg" FF_TEST_SINK=alsa_output.hdmi-stereo run "$unit_checks" aging-sound 2>&1) && rc=0 || rc=$?
[ "$rc" = 3 ] || fail "aging-sound without a clip must end with 3: $rc"
expect "no clip" '^aging-sound: no music at ' "$out"
out=$(FF_SPEAKER_MUSIC="$tmp_dir/music.ogg" FF_TEST_SINK=auto_null run "$unit_checks" aging-sound 2>&1) && fail "aging-sound on the dummy sink must fail"
expect "dummy sink" '^aging-sound: no sound output \(auto_null\)' "$out"
grep -q '^set-sink' "$tmp_dir/pactl.log" && fail "aging-sound changed a volume with nothing to play"

# --- bluetooth: what a discovery heard, strongest first. Nothing heard fails:
# hearing a device is the proof of the antenna lead.

adapter='"/org/bluez/hci0":{"org.bluez.Adapter1":{"Address":{"type":"s","data":"3C:3B:AD:00:00:01"},"Powered":{"type":"b","data":true}}}'
printf '{"type":"a{oa{sa{sv}}}","data":[{"/org/bluez":{"org.bluez.AgentManager1":{}},%s}]}\n' "$adapter" > "$tmp_dir/bluez.adapter"
printf '{"type":"a{oa{sa{sv}}}","data":[{"/org/bluez":{"org.bluez.AgentManager1":{}}}]}\n' > "$tmp_dir/bluez.none"
dev() { # dev <path> <address> <props>
  printf '"%s":{"org.bluez.Device1":{"Address":{"type":"s","data":"%s"}%s}}' "$1" "$2" "$3"
}
# The adapter as a running discovery shows it.
scanning=${adapter/'"Powered"'/'"Discovering":{"type":"b","data":true},"Powered"'}
printf '{"type":"a{oa{sa{sv}}}","data":[{%s}]}\n' "$scanning" > "$tmp_dir/bluez.quiet"
# Two heard now, one remembered from before (no RSSI), one on another adapter.
printf '{"type":"a{oa{sa{sv}}}","data":[{%s,%s,%s,%s,%s}]}\n' "$scanning" \
  "$(dev /org/bluez/hci0/dev_A AA:00:00:00:00:01 ',"RSSI":{"type":"n","data":-71}')" \
  "$(dev /org/bluez/hci0/dev_B AA:00:00:00:00:02 ',"RSSI":{"type":"n","data":-48},"Name":{"type":"s","data":"phone"}')" \
  "$(dev /org/bluez/hci0/dev_C AA:00:00:00:00:03 '')" \
  "$(dev /org/bluez/hci1/dev_D AA:00:00:00:00:04 ',"RSSI":{"type":"n","data":-30}')" > "$tmp_dir/bluez.heard"

bluez_stubs() {
  stub busctl <<'EOF'
#!/usr/bin/env bash
case "$*" in
  *GetManagedObjects)
    # needs-start: bluetoothd is down until systemctl has started it.
    if [ "$FF_TEST_BLUEZ" = needs-start ]; then
      [ -e "$FF_TEST_DIR/bluetoothd" ] && cat "$FF_TEST_DIR/bluez.adapter"
    else
      cat "$FF_TEST_DIR/bluez.$FF_TEST_BLUEZ"
    fi ;;
  "--system status org.bluez") [ "$FF_TEST_BLUEZ" != down ] ;;
  *) echo "unexpected busctl $*" >&2; exit 1 ;;
esac
EOF
  # Stands in for the discovery: the adapter path and window it was given,
  # then the tree it would have read.
  stub python3 <<'EOF'
#!/usr/bin/env bash
cat > /dev/null
echo "$2 $3" > "$FF_TEST_DIR/discovery.log"
[ "$FF_TEST_DISCOVERY" != refused ] || { echo "StartDiscovery: errno 113" >&2; exit 1; }
cat "$FF_TEST_DIR/bluez.$FF_TEST_DISCOVERY"
EOF
}

unstub busctl; unstub python3
out=$(check bluetooth) && fail "bluetooth without busctl did not report a skip"
expect "bluetooth without busctl" '^== Bluetooth +SKIP +busctl is not on this image' "$out"

bluez_stubs
out=$(FF_TEST_BLUEZ=adapter FF_TEST_DISCOVERY=heard check bluetooth) || fail "a discovery that heard devices did not read:
$out"
expect "bluetooth read" '^== Bluetooth +READ +strongest -48 dBm, 2 devices heard in 12 s \(top: -48 -71; adapter 3C:3B:AD:00:00:01\); the app judges it' "$out"
[ "$(cat "$tmp_dir/discovery.log")" = "/org/bluez/hci0 12" ] || fail "the discovery ran on the wrong adapter or window"

# Heard, but faintly: still READ. The level is the app's to judge against the
# floor in its admin page (docs/plans/factory-hw-floors.md); no floor is in
# the image.
grep -q 'BT_FLOOR' "$unit_checks" && fail "a Bluetooth floor is back in the image"
sed 's/"data":-48/"data":-78/; s/"data":-71/"data":-82/' "$tmp_dir/bluez.heard" > "$tmp_dir/bluez.faint"
out=$(FF_TEST_BLUEZ=adapter FF_TEST_DISCOVERY=faint check bluetooth) || fail "a faint discovery did not read:
$out"
expect "faint" '^== Bluetooth +READ +strongest -78 dBm, 2 devices heard' "$out"

# Nothing heard fails, and the line names the station's requirement first.
out=$(FF_TEST_BLUEZ=adapter FF_TEST_DISCOVERY=quiet check bluetooth) && fail "a discovery that heard nothing passed"
expect "nothing heard" '^== Bluetooth +FAIL +nothing heard in 12 s: station needs a Bluetooth device in range, else check the second antenna lead \(adapter 3C:3B:AD:00:00:01 was discovering\)' "$out"
# The call returned but the adapter never discovered: the radio is the fault.
out=$(FF_TEST_BLUEZ=adapter FF_TEST_DISCOVERY=adapter check bluetooth) && fail "an adapter that was not discovering passed"
expect "not discovering" '^== Bluetooth +FAIL +the adapter 3C:3B:AD:00:00:01 took the discovery but was not discovering' "$out"
out=$(FF_TEST_BLUEZ=adapter FF_TEST_DISCOVERY=refused check bluetooth) && fail "a refused discovery passed"
expect "refused discovery" '^== Bluetooth +FAIL .*would not run a discovery \(StartDiscovery: errno 113\)' "$out"
out=$(FF_TEST_BLUEZ=none FF_TEST_DISCOVERY=heard check bluetooth) && fail "a missing adapter passed"
expect "no adapter" '^== Bluetooth +FAIL +no Bluetooth adapter \(bluetoothd runs but has none\)' "$out"
out=$(FF_TEST_BLUEZ=down FF_TEST_DISCOVERY=heard check bluetooth 2>&1) && fail "no bluetoothd passed"
expect "no bluetoothd" '^== Bluetooth +FAIL +no Bluetooth adapter \(bluetoothd is not running\)' "$out"

# As root under the burn-in, bluetoothd is started when it is not up.
root_stubs
: > "$tmp_dir/systemctl.log"; rm -f "$tmp_dir/bluetoothd"
out=$(FF_TEST_UID=0 FF_TEST_BLUEZ=needs-start FF_TEST_DISCOVERY=heard check bluetooth) || fail "bluetooth did not pass as root:
$out"
[ "$(cat "$tmp_dir/systemctl.log")" = "start bluetooth.service" ] || fail "bluetoothd was not started"
rm -f "$tmp_dir/bluetoothd"; : > "$tmp_dir/systemctl.log"
out=$(FF_TEST_BLUEZ=needs-start FF_TEST_DISCOVERY=heard check bluetooth) && fail "bluetooth passed with bluetoothd down"
[ -s "$tmp_dir/systemctl.log" ] && fail "a run that is not root tried to start bluetoothd"
unstub runuser; unstub systemctl

# --- record: every check runs whatever the one before it did; JSON carries
# hostname and label as the Wi-Fi reading does.

record() {
  FF_TEST_DDC="$1" FF_TEST_SINK=alsa_output.hdmi-stereo FF_TEST_BLUEZ=adapter FF_TEST_DISCOVERY=heard \
    run "$unit_checks" record "${@:2}" 2>&1
}

out=$(record follow r1 -o "$tmp_dir/out" -s B2-0007) || fail "a record with nothing failing did not exit 0:
$out"
saved=$(sed -n 's/^saved //p' <<<"$out")
[ -f "$saved" ] || fail "record saved nothing:
$out"
jq -e '.label == "r1" and .serial == "B2-0007" and (.hostname | length > 0) and (.recorded_at | length > 0)
  and .checks.brightness.status == "PASS" and .checks.brightness.original == 95 and .checks.brightness.shipping == 95
  and .checks.brightness.steps == [{set: 25, read: 25}, {set: 75, read: 75}] and .checks.brightness.restored == 95
  and .checks.brightness.settings == {contrast: {value: 50, max: 100}, color_preset: "x05",
      gain: {red: {value: 48, max: 100}, green: {value: 50, max: 100}, blue: {value: 44, max: 100}},
      panel_volume: {value: 100, max: 100}, mute: "x02"}
  and .checks.speakers.status == "PLAYED" and .checks.speakers.sink == "alsa_output.hdmi-stereo"
  and .checks.bluetooth.status == "READ" and .checks.bluetooth.count == 2 and .checks.bluetooth.strongest_dbm == -48
  and .checks.bluetooth.devices[0] == {address: "AA:00:00:00:00:02", rssi_dbm: -48, name: "phone"}' "$saved" >/dev/null || \
  fail "the saved record is wrong: $(cat "$saved")"
case "$(basename "$saved")" in
  "checks-$(jq -r .hostname "$saved")-r1-"*.json) ;;
  *) fail "the record's name does not carry hostname and label: $saved" ;;
esac

out=$(record stuck r2 -o "$tmp_dir/out") && fail "a record with a failing check exited 0"
[ "$(grep -c '^== ' <<<"$out")" = 3 ] || fail "a failing check stopped the ones after it:
$out"

out=$(record follow r3 -o "$tmp_dir/out" -x brightness) || fail "a record without brightness failed"
saved=$(sed -n 's/^saved //p' <<<"$out")
jq -e '.checks | has("brightness") | not' "$saved" >/dev/null || fail "-x brightness still ran brightness"

# Nothing a check needs is on the image: three skips, a record, no abort.
unstub ddcutil; unstub pactl; unstub pacat; unstub busctl; unstub python3
out=$(record follow r4 -o "$tmp_dir/out") || fail "skips alone made the record fail"
[ "$(grep -c '^== [A-Za-z]* *SKIP' <<<"$out")" = 3 ] || fail "missing tools did not read as three skips:
$out"
saved=$(sed -n 's/^saved //p' <<<"$out")
jq -e '[.checks[].status] == ["SKIP", "SKIP", "SKIP"]' "$saved" >/dev/null || fail "skips were not recorded: $(cat "$saved")"

# The Linux text console cannot draw Chinese: there the lines are English only.
ddcutil_stub; pulse_stubs; bluez_stubs
out=$(TERM=linux FF_TEST_DDC=follow FF_TEST_SINK=alsa_output.hdmi-stereo FF_TEST_BLUEZ=adapter FF_TEST_DISCOVERY=heard \
  check record r1 -o "$tmp_dir/out") || fail "record failed on the Linux text console"
grep -q '^-- ' <<<"$out" && fail "Chinese lines were printed on the Linux text console:
$out"
out=$(TERM=xterm-256color FF_TEST_DDC=follow check brightness)
expect "Chinese brightness line" '^-- 亮度 通过：屏幕亮度跟随设置值' "$out"

echo "test-unit-checks: OK"
