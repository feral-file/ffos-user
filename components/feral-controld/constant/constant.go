package constant

const (
	// WEBAPP_URL is the bundled local player served by feral-player.service.
	WEBAPP_URL = "http://127.0.0.1:8080/"

	FF1_CONFIG_FILE = "/home/feralfile/ff1-config.json"
	HOSTNAME_FILE   = "/etc/hostname"

	SCREEN_ORIENTATION_FILE  = "/home/feralfile/.state/screen-orientation"
	STATE_FILE               = "/home/feralfile/.state/controld.state"
	SLEEP_SCHEDULE_FILE      = "/home/feralfile/.state/sleep-schedule.json"
	DISPLAY_AT_PLAYLIST_FILE = "/home/feralfile/.state/display-at-playlist.json"
	CONTENT_POLICY_FILE      = "/home/feralfile/.state/content-policy.json"
	SERIES_PLAYBACK_FILE     = "/home/feralfile/.state/series-playback.json"
	// AUTO_UPDATE_FILE stores the owner's automatic-updates preference
	// ("true\n" or "false\n"; absent means true) read by ffos's
	// feral-updater.sh --auto and feral-recovery-update.sh (feral-file#3657).
	AUTO_UPDATE_FILE = "/home/feralfile/.state/auto-update"
	// MEDIA_HEALTH_STORE_FILE is the per-device media observation store
	// (feral-file/ffos-user#392): permanent, cleared only by factory reset,
	// and carried across full-image OTAs once the ffos updater includes its
	// directory in the carry step. Its parent directory is the unit the
	// carry and the reset operate on.
	MEDIA_HEALTH_STORE_FILE = "/home/feralfile/.state/media-health/store.db"
	// DEVICE_NAME_FILE holds the owner's name for this unit. Deliberately not
	// the hostname: the hostname is the serial, which is the device's identity
	// on the network and the key the registry, telemetry, and the owner-contact
	// record all share. A label the owner can change must not be able to move it.
	DEVICE_NAME_FILE = "/home/feralfile/.state/device-name.json"
	CONFIG_FILE      = "/home/feralfile/.config/controld.json"

	// RESET_TARGET_VERSION_FILE is written by ffos feral-recovery-update.sh:
	// the version a factory reset would boot (the recovery candidate if
	// present, else @factory_reset). Read-only here; feeds the
	// reset_target_version_info gauge (docs/api-design.md, /metrics).
	RESET_TARGET_VERSION_FILE = "/home/feralfile/.state/reset_target_version"

	SSH_AUTHORIZED_KEYS_FILE = "/home/feralfile/.ssh/authorized_keys"
	SSH_DISABLE_UNIT         = "ff1-ssh-disable"
)

var (
	CHROMIUM_OOM_KILL_COUNT_FILE         = "/var/lib/oom_state/chromium-oom-kill-count"
	CHROMIUM_OOM_KILL_HANDLED_COUNT_FILE = "/var/lib/oom_state/chromium-oom-kill-handled-count"
)
