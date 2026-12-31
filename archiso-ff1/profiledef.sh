#!/usr/bin/env bash
# shellcheck disable=SC2034

iso_name="FF1"
iso_label="ARCH_FFOS"
iso_publisher="Feral File <https://feralfile.com>"
iso_application="Feral File Launcher"
iso_version="$(date +%Y.%m.%d)"
install_dir="arch"
buildmodes=('iso')
bootmodes=('uefi.systemd-boot')
arch="x86_64"
pacman_conf="pacman.conf"
airootfs_image_type="squashfs"
# xz without the x86 BCJ filter. With the filter mksquashfs compresses every
# block twice and keeps the smaller result, which doubled the compression
# time (446 s of an 11 minute job) for 0.9 % of size. Still xz, not zstd: a
# device mounts a new image with its old kernel, and zstd costs 12 % more
# download on every update (feral-file/feral-file#3652).
airootfs_image_tool_options=('-comp' 'xz' '-b' '1M' '-Xdict-size' '1M')
file_permissions=(
  ["/usr/local/bin/feral-tailscale"]="0:0:755"
  ["/usr/local/bin/ff1-is-gamepad"]="0:0:755"
  ["/etc/shadow"]="0:0:400"
  ["/etc/gshadow"]="0:0:400"
  ["/etc/initcpio/hooks/btrfs-rollback"]="0:0:750"
  ["/etc/initcpio/install/btrfs-rollback"]="0:0:750"
  ["/etc/NetworkManager/dispatcher.d/08-artwork"]="0:0:755"
  ["/etc/NetworkManager/dispatcher.d/09-timezone"]="0:0:755"
  ["/root"]="0:0:750"
  ["/root/.automated_script.sh"]="0:0:755"
  ["/root/scripts/install-to-disk.sh"]="0:0:755"
  ["/root/scripts/auto-install.sh"]="0:0:755"
  ["/root/scripts/feral-updater.sh"]="0:0:755"
  ["/root/scripts/feral-system-update.sh"]="0:0:755"
  ["/root/scripts/feral-recovery-update.sh"]="0:0:755"
  ["/root/scripts/ota-download.sh"]="0:0:755"
  ["/root/scripts/internet-check.sh"]="0:0:755"
  ["/root/scripts/ota-control-state.sh"]="0:0:755"
  ["/root/scripts/post-extraction.sh"]="0:0:755"
  ["/root/scripts/feral-update.sh"]="0:0:755"
  ["/root/scripts/ff1-boot-options.sh"]="0:0:755"
  ["/root/scripts/factory_reset.sh"]="0:0:755"
  ["/root/scripts/btrfs-subvolume-manager.sh"]="0:0:755"
  ["/root/scripts/dev-ssh.sh"]="0:0:700"
)