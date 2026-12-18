# feral-display package

`feral-display` hosts CEF and libmpv. The kiosk starts `/usr/lib/feral-display/feral-display`. The previous native package (`ff-player-native`) and the production web package (`feral-player`) move to this layout with a full-image update. Existing native installations keep their playback state and skip the Chromium import. `build-packages.yaml` builds and tests the runtime archive and packages it. An image takes it with the controld, watchdog and user session of the same commit.

The factory test, offline artwork capture, nightly media-health render probe, and legacy playback import use this package's CEF worker.

```sh
python3 packages/feral-display/prepare.py \
  --artifact feral-display-linux.tar.gz --sha256 "$tested_sha256" \
  --version "$pkgver" --epoch "$commit_epoch" --output /tmp/ff1-cef-package
```

Run `makepkg` in that directory. Installed by hand over a legacy player package, pacman offers to remove that package, because they conflict. The image supplies the matching Cage session and service configuration.
