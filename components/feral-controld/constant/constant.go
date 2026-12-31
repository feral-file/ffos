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
	// DEFAULT_PLAYLIST_FILE records the default playlist URL this FF1 is on
	// (default_follower.go).
	DEFAULT_PLAYLIST_FILE = "/home/feralfile/.state/default-playlist"
	SERIES_PLAYBACK_FILE  = "/home/feralfile/.state/series-playback.json"
	// SIGNATURE_BASELINE_FILE records what the player held when signature
	// verification was first enforced (commandrouter.SignatureBaseline).
	SIGNATURE_BASELINE_FILE = "/home/feralfile/.state/signature-baseline.json"
	// AUTO_UPDATE_FILE stores the owner's automatic-updates preference
	// ("true\n" or "false\n"; absent means true) read by ffos's
	// feral-updater.sh --auto and feral-recovery-update.sh (feral-file#3657).
	AUTO_UPDATE_FILE = "/home/feralfile/.state/auto-update"
	// MEDIA_HEALTH_STORE_FILE is the per-device media observation store
	// (feral-file/ffos-user#392): permanent, cleared only by factory reset,
	// and carried across full-image OTAs, best effort, by the updater
	// (ota-control-state.sh). Its parent directory is the unit the carry and
	// the reset operate on.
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
	// SSH_OPENERS_FILE lists, one ctl per line, the owners that opened SSH
	// since remote access was last closed for everyone. Absent means not
	// known (firmware before it, or an update that did not carry it).
	SSH_OPENERS_FILE = "/home/feralfile/.state/ssh-openers"
	// SSH_EXPIRES_FILE holds when SSH closes, Unix seconds, while it is
	// open: a restart opens it again until then.
	SSH_EXPIRES_FILE = "/home/feralfile/.state/ssh-expires"

	// WORK_FILES_DIR holds per-work folders of files saved by web artworks
	// (feral-file#3671), written by feral-display under its --state-dir and
	// served read-only on the LAN hub behind a QR-carried capability token.
	WORK_FILES_DIR = "/home/feralfile/.state/player/work-files"
)
