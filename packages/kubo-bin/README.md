# kubo-bin

The upstream [Kubo](https://github.com/ipfs/kubo) release binary, installed at
`/usr/bin/ipfs`, so FF OS can read `ipfs://` works through a node on the device
(feral-file/feral-file#3661).

This package ships the binary and its license files only. The systemd unit, the
node's configuration and resource limits, and the code that calls it live in
`ffos-user`.

## Why a package of its own

Arch's `extra/kubo` follows the pinned pacman snapshot, so its version would
change whenever the snapshot does. This package pins one release by its
checksum, and `provides`/`conflicts` `kubo`.

## Bumping the version

1. Set `pkgver` to the release without the leading `v`; reset `pkgrel=1`.
2. Replace `sha512sums` with the value in
   `https://github.com/ipfs/kubo/releases/download/v<pkgver>/kubo_v<pkgver>_linux-amd64.tar.gz.sha512`.

A new version can raise the node's datastore format, and a node that has run on
a device keeps its repo across image updates: read the release notes for repo
migrations before bumping.
