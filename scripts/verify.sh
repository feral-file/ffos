#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"

log() {
  printf '==> %s\n' "$1"
}

require_tool() {
  if ! command -v "$1" >/dev/null 2>&1; then
    printf 'Missing required tool: %s\n' "$1" >&2
    exit 127
  fi
}

require_tool bash
require_tool ruby
require_tool shellcheck

# Shell files under packages/ (PKGBUILD helpers) join the gate by discovery so
# a new package cannot land an unchecked script.
mapfile -t package_shell_files < <(find packages -type f -name '*.sh' | sort)

log "Checking shell syntax"
# One file per invocation: `bash -n a b` parses only a and treats b as a
# positional parameter, so a multi-file call silently checks the first file.
for f in scripts/verify.sh scripts/install-build-packages.sh scripts/agent-iso-build-guard.sh scripts/test-agent-iso-build-guard.sh scripts/verify-agent-hooks-e2e.sh scripts/codex-hook-trust.sh scripts/agent-branch-flow-guard.sh scripts/test-agent-branch-flow-guard.sh scripts/test-ota-download.sh scripts/test-internet-check.sh scripts/test-ota-control-state.sh archiso-ff1/profiledef.sh "${package_shell_files[@]}"; do
  bash -n "$f"
done

log "Running shellcheck"
shellcheck scripts/verify.sh scripts/install-build-packages.sh scripts/agent-iso-build-guard.sh scripts/test-agent-iso-build-guard.sh scripts/verify-agent-hooks-e2e.sh scripts/codex-hook-trust.sh scripts/agent-branch-flow-guard.sh scripts/test-agent-branch-flow-guard.sh scripts/test-ota-download.sh scripts/test-internet-check.sh scripts/test-ota-control-state.sh archiso-ff1/airootfs/root/scripts/ota-download.sh archiso-ff1/airootfs/root/scripts/internet-check.sh archiso-ff1/airootfs/root/scripts/ota-control-state.sh archiso-ff1/profiledef.sh "${package_shell_files[@]}"

log "Checking OTA feed eligibility"
bash scripts/test-version-info.sh

log "Checking what dies first when memory runs out"
bash scripts/test-memory-pressure.sh

log "Checking owner Tailscale integration"
bash -n archiso-ff1/airootfs/usr/local/bin/feral-tailscale
bash -n scripts/test-owner-firewall.sh
shellcheck -x archiso-ff1/airootfs/usr/local/bin/feral-tailscale scripts/test-owner-firewall.sh
python3 scripts/test-owner-tailscale.py

log "Validating GitHub workflow YAML"
ruby <<'RUBY'
require "yaml"

paths = Dir[".github/workflows/*.{yml,yaml}"].sort
abort "No GitHub workflows found" if paths.empty?

paths.each do |path|
  data = YAML.load(File.read(path))
  unless data.is_a?(Hash)
    abort "#{path}: expected top-level YAML mapping"
  end

  missing = []
  missing << "name" unless data.key?("name")
  missing << "on" unless data.key?("on") || data.key?(true)
  missing << "jobs" unless data.key?("jobs")
  abort "#{path}: missing #{missing.join(", ")}" unless missing.empty?
end

puts "Validated #{paths.length} workflow files."
RUBY

log "Checking every pacman snapshot has a pinned container"
# resolve-container.yaml fails a dated snapshot it has no pin for (an unpinned
# one rode the rolling archlinux:latest until OpenSSL 4 broke it); catch the
# missing pin here, in the PR that adds the snapshot, not at dispatch.
ruby <<'RUBY'
require "yaml"

resolver = File.read(".github/workflows/resolve-container.yaml")
Dir[".github/workflows/*.{yml,yaml}"].sort.each do |path|
  data = YAML.load(File.read(path))
  on = data["on"] || data[true]
  next unless on.is_a?(Hash)
  input = on.dig("workflow_dispatch", "inputs", "pacman_snapshot")
  next unless input.is_a?(Hash)
  (Array(input["options"]) + [input["default"]]).compact.uniq.each do |snapshot|
    next if snapshot == "latest"
    unless resolver.include?(%Q{"#{snapshot}")})
      abort "#{path}: pacman_snapshot #{snapshot} has no pinned image in resolve-container.yaml"
    end
  end
end
RUBY

log "Checking verification workflow contract"
grep -q "scripts/verify.sh" .github/workflows/verify.yml
grep -q "^verify:" Makefile
grep -q "make verify" README.md

log "Checking offline-cache OTA persistence contract"
# Two halves of one invariant, both checkable in this repo. Unpinned, a drift
# would silently destroy the offline artwork blob store on every full-image OTA
# — no error and no failing build, just up to 80 GB of re-downloads and headless
# re-captures for the device owner. That silence is why this is pinned here.
# See docs/SNAPSHOT_SYSTEM_V2_FLOW.md, "What survives an OTA".
OTA_UPDATE_SCRIPT="archiso-ff1/airootfs/root/scripts/feral-system-update.sh"
# Anchored to the --exclude= line, not the whole file: the surrounding comment
# block quotes this path several times, so an unanchored grep could be satisfied
# by prose after the entry itself was dropped from the list.
grep -q -- '--exclude=.*"/home/feralfile/\.cache"' "$OTA_UPDATE_SCRIPT" || {
  printf '%s: rsync --exclude list must contain "/home/feralfile/.cache"\n' \
    "$OTA_UPDATE_SCRIPT" >&2
  exit 1
}
log "Checking OTA download helper"
# ffos#141: both updaters download through the shared ota-download.sh, which
# restarts from zero when the server refuses a resume. A script that grows its
# own copy again would silently lose that fallback, and the test below only
# exercises the shared helper.
for updater in "$OTA_UPDATE_SCRIPT" archiso-ff1/airootfs/root/scripts/feral-recovery-update.sh; do
  grep -q '^source /root/scripts/ota-download.sh$' "$updater" || {
    printf '%s must source /root/scripts/ota-download.sh\n' "$updater" >&2
    exit 1
  }
  if grep -q '^download_file_with_slow_retry()' "$updater"; then
    printf '%s must not define its own download_file_with_slow_retry\n' "$updater" >&2
    exit 1
  fi
done
grep -q '"/root/scripts/ota-download.sh"' archiso-ff1/profiledef.sh || {
  printf 'archiso-ff1/profiledef.sh must list /root/scripts/ota-download.sh in file_permissions\n' >&2
  exit 1
}
./scripts/test-ota-download.sh

log "Checking the internet check"
# Both updaters decide "online" through the shared internet-check.sh (TCP 443
# to Google, then to mainland-China resolvers), never a ping of 8.8.8.8 alone,
# which skipped every update on mainland networks (feral-file#3539).
for updater in archiso-ff1/airootfs/root/scripts/feral-updater.sh archiso-ff1/airootfs/root/scripts/feral-recovery-update.sh; do
  grep -q '^source /root/scripts/internet-check.sh$' "$updater" || {
    printf '%s must source /root/scripts/internet-check.sh\n' "$updater" >&2
    exit 1
  }
  if grep -q 'ping .*8\.8\.8\.8' "$updater"; then
    printf '%s must not decide online by its own ping of 8.8.8.8\n' "$updater" >&2
    exit 1
  fi
done
grep -q '"/root/scripts/internet-check.sh"' archiso-ff1/profiledef.sh || {
  printf 'archiso-ff1/profiledef.sh must list /root/scripts/internet-check.sh in file_permissions\n' >&2
  exit 1
}
./scripts/test-internet-check.sh

log "Checking OTA control-state carry"
# feral-file#3551 (F9): the candidate's .state is the snapshot from the start
# of the OTA, so feral-controld's grants and replay counters must be copied in
# live, with controld stopped, right before the candidate is armed. A dropped
# call or a reordering would silently resurrect revoked controllers after an
# update. The test pins the helper and that wiring.
./scripts/test-ota-control-state.sh

log "Checking OTA free-space precheck contract"
# Free-space precheck (ffos#124): components/feral-controld/otagate/
# classify.go matches this message prefix to classify the failure as
# permanent. A reworded message would still fail the update, but under
# whatever the classifier's default happens to be, silently.
grep -q 'log_error "Not enough free disk space for the update' "$OTA_UPDATE_SCRIPT" || {
  printf '%s: free-space precheck message must keep the prefix classify.go matches\n' \
    "$OTA_UPDATE_SCRIPT" >&2
  exit 1
}
# Discovered rather than hardcoded so a new build workflow is covered
# automatically. The emptiness guard is load-bearing: process substitution
# discards grep's exit status, so without it a renamed config key would leave
# the loop with nothing to iterate and this check would pass silently — the
# exact failure mode it exists to catch.
# The `|| true` is required, not defensive: grep exits 1 on zero matches, and
# under `set -euo pipefail` that aborts the script at this assignment — failing
# closed, but with no diagnostic. Swallowing it here lets the explicit check
# below report WHY the build failed.
offline_cache_workflows="$(grep -rl "offlineCache" .github/workflows | sort || true)"
if [[ -z "$offline_cache_workflows" ]]; then
  printf 'no .github/workflows file mentions offlineCache, so the rootDir check cannot run; if the config key was renamed, update this check too\n' >&2
  exit 1
fi
while IFS= read -r workflow; do
  grep -q 'rootDir: "/home/feralfile/\.cache/' "$workflow" || {
    printf '%s: offlineCache.rootDir must live under /home/feralfile/.cache/\n' \
      "$workflow" >&2
    exit 1
  }
done <<< "$offline_cache_workflows"

IMAGE_WORKFLOW=.github/workflows/build-image-to-cf.yml

log "Checking one revision decides an image"
# feral-file/feral-file#3652: an image is built from this checkout and nothing
# else. A second checkout of one of our repositories, or an input that names a
# ref, would bring back the pair of revisions that could disagree.
if grep -nE 'repository:[[:space:]]*feral-file/' .github/workflows/*.yml .github/workflows/*.yaml; then
  printf 'the lines above check out another repository; an image is built from one revision\n' >&2
  exit 1
fi
if grep -nE 'ffos_user_ref|ffos_ref|ff_player_ref' .github/workflows/*.yml .github/workflows/*.yaml; then
  printf 'the lines above take a second source revision; an image is built from one revision\n' >&2
  exit 1
fi
# shellcheck disable=SC2016
grep -Fq '.commit = $commit' "$IMAGE_WORKFLOW" || {
  printf '%s: ff1-config.json must record the commit the image was built from\n' "$IMAGE_WORKFLOW" >&2
  exit 1
}

log "Checking the package set"
# scripts/package-set.py names each package by a hash of its inputs and
# reuses a build with the same name. Its tests pin the hash and the reuse
# rule; the checks below pin what the tests cannot see from inside the script.
python3 scripts/test-package-set.py
# Packages reach mkarchiso through a local repository only: nothing uploads
# them where a device could install one outside an image.
if grep -nE 'native/os|pkg\.tar\.zst\.sig|kmspgp' .github/workflows/*.yml .github/workflows/*.yaml; then
  printf 'the lines above publish or sign packages; packages ship only inside an image\n' >&2
  exit 1
fi
# The relaxed signature level is for the build's own file:// repository. In
# the profile it would turn off signature checks for the Arch packages too.
if grep -nE '^[[:space:]]*[A-Za-z]*SigLevel.*TrustAll' archiso-ff1/pacman.conf; then
  printf 'archiso-ff1/pacman.conf must not relax signature checking\n' >&2
  exit 1
fi
conf_line="$(grep -n 'cp /build/archiso-ff1/pacman.conf /build/archiso-ff1/airootfs/etc/pacman.conf' "$IMAGE_WORKFLOW" | head -n1 | cut -d: -f1)"
repo_line="$(grep -n 'Server = file:///build/native-repo' "$IMAGE_WORKFLOW" | head -n1 | cut -d: -f1)"
if [[ -z "$conf_line" || -z "$repo_line" ]] || (( repo_line < conf_line )); then
  printf '%s: the image must get its pacman.conf before the build repository is added to the profile\n' "$IMAGE_WORKFLOW" >&2
  exit 1
fi
# The push run on develop builds for the snapshot an image build asks for by
# default; if the two drift, that run prepares packages nobody uses.
image_default="$(ruby -ryaml -e 'd = YAML.load(File.read(ARGV[0])); puts (d["on"] || d[true]).dig("workflow_dispatch", "inputs", "pacman_snapshot", "default")' "$IMAGE_WORKFLOW")"
[[ -n "$image_default" ]] || { printf '%s: no default pacman_snapshot\n' "$IMAGE_WORKFLOW" >&2; exit 1; }
if grep -o "inputs.pacman_snapshot || '[^']*'" .github/workflows/build-packages.yaml | grep -Fv "'$image_default'"; then
  printf 'build-packages.yaml: the push-run snapshot must equal the image default %s\n' "$image_default" >&2
  exit 1
fi
grep -Fq "inputs.pacman_snapshot || '$image_default'" .github/workflows/build-packages.yaml || {
  printf 'build-packages.yaml: no push-run snapshot default found\n' >&2
  exit 1
}
# feral-display's package name hashes components/feral-controld/contentpath
# because its egress module imports that package. Another import from
# feral-controld would be an input the hash does not cover.
if grep -rhoE '"github.com/feral-file/ffos-user/components/feral-controld/[^"]+"' components/feral-display --include='*.go' \
    | sort -u | grep -Fv '"github.com/feral-file/ffos-user/components/feral-controld/contentpath"'; then
  printf 'feral-display imports the feral-controld packages above; add them to INPUTS in scripts/package-set.py\n' >&2
  exit 1
fi

log "Checking image package prefetch"
# ffos#163: the image workflow downloads its package set with a bounded retry
# before mkarchiso. Without the step, one stalled download kills the build
# after every package has been made.
prefetch_line="$(grep -n 'name: Prefetch image packages' "$IMAGE_WORKFLOW" | head -n1 | cut -d: -f1)"
mkarchiso_line="$(grep -n 'mkarchiso -v' "$IMAGE_WORKFLOW" | head -n1 | cut -d: -f1)"
if [[ -z "$prefetch_line" || -z "$mkarchiso_line" ]] || (( prefetch_line > mkarchiso_line )); then
  printf '%s: "Prefetch image packages" must run before mkarchiso (ffos#163)\n' "$IMAGE_WORKFLOW" >&2
  exit 1
fi

log "Checking images ship the token-free mirrorlist"
# The build container's /etc/pacman.d/mirrorlist carries the ff-arch-cache
# access token (.github/actions/setup-pacman). An image must ship
# mirrorlist.device, and the image workflow checks the root mkarchiso built
# before it signs or uploads anything. Unpinned, a workflow edit could publish
# the token in every ISO with no failing build, so pin all three parts: nothing
# copies the build mirrorlist, the image workflow copies the device one, and
# the check sits directly after mkarchiso.
if grep -nE 'cp /etc/pacman\.d/mirrorlist[[:space:]]' .github/workflows/*.yml .github/workflows/*.yaml; then
  printf 'the lines above copy the build mirrorlist, which carries the arch-cache token; copy /etc/pacman.d/mirrorlist.device\n' >&2
  exit 1
fi
grep -qF 'cp /etc/pacman.d/mirrorlist.device /build/archiso-ff1/airootfs/etc/pacman.d/mirrorlist' "$IMAGE_WORKFLOW" || {
  printf '%s: the image must be given /etc/pacman.d/mirrorlist.device\n' "$IMAGE_WORKFLOW" >&2
  exit 1
}
token_check="$(awk '/^          # The build container.s mirrorlist carries the ff-arch-cache token$/{on=1} on{print} on&&/would ship the ff-arch-cache mirror/{getline; print; getline; print; exit}' "$IMAGE_WORKFLOW")"
# The status test is part of the contract: `if grep ...; then fail` would
# read a grep error (status 2) as a clean image.
if ! grep -qF "grep -rIlF 'arch-cache.feralfile.io' \"\$image_etc\" || found=\$?" <<< "$token_check" ||
   ! grep -qF "if [ \"\$found\" -ne 1 ]; then" <<< "$token_check" ||
   [[ "$(grep -c 'exit 1' <<< "$token_check")" -ne 2 ]]; then
  printf '%s: missing the arch-cache token check on the built image\n' "$IMAGE_WORKFLOW" >&2
  exit 1
fi
mkarchiso_line="$(grep -n 'mkarchiso -v' "$IMAGE_WORKFLOW" | head -n1 | cut -d: -f1)"
check_line="$(grep -n 'mirrorlist carries the ff-arch-cache token$' "$IMAGE_WORKFLOW" | head -n1 | cut -d: -f1)"
if [[ -z "$mkarchiso_line" ]] || (( check_line != mkarchiso_line + 1 )); then
  printf '%s: the arch-cache token check must directly follow mkarchiso, before the ISO is signed or uploaded\n' "$IMAGE_WORKFLOW" >&2
  exit 1
fi

log "Checking FF1 log-stream image configuration"
log_stream_workflows="$(grep -rl 'write_json .*controld\.json' .github/workflows | sort || true)"
if [[ "$log_stream_workflows" != "$IMAGE_WORKFLOW" ]]; then
  printf 'expected exactly the image workflow to generate controld.json with log streaming\n' >&2
  exit 1
fi
while IFS= read -r workflow; do
  for required in \
    'del(.sentry)' \
    '| del(.raster)' \
    '.logStreaming = ((.logStreaming // {}) + {' \
    "environment: (\$log_stream_environment | ascii_downcase)" \
    '.logStreaming.sampleRate //= 1' \
    '.logStreaming.playerSampleRate //= 1' \
    "}' 600"; do
    grep -Fq "$required" "$workflow" || {
      printf '%s: missing required FF1 log-stream contract: %s\n' "$workflow" "$required" >&2
      exit 1
    }
  done
  if grep -Fq 'CLOUDFLARE_LOG_STREAM_API_KEY' "$workflow"; then
    printf '%s: log-stream API key must come from FERAL_CONTROLD_CONFIG_JSON\n' \
      "$workflow" >&2
    exit 1
  fi
done <<< "$log_stream_workflows"

log "Checking controld.json relay endpoint gate"
# feral-file#3551: this image's feral-controld carries the v2 relay client,
# and v2 eligibility follows control state on disk. An image whose
# controld.json has no v2 endpoint leaves its devices with no route. The
# endpoint comes from an environment secret, so the build is the only place
# that can check it; pin that it does, after the overlay that writes the file.
overlay_line="$(grep -n 'write_json "/build/archiso-ff1/airootfs/home/feralfile/.config/controld.json"' "$IMAGE_WORKFLOW" | head -n1 | cut -d: -f1)"
gate_line="$(grep -n "jq -r '.relayV2.endpoint // \"\"'" "$IMAGE_WORKFLOW" | head -n1 | cut -d: -f1)"
if [[ -z "$overlay_line" || -z "$gate_line" ]] || (( gate_line < overlay_line )); then
  printf '%s: the build must fail on an empty .relayV2.endpoint, after the controld.json overlay (feral-file#3551)\n' "$IMAGE_WORKFLOW" >&2
  exit 1
fi
control_gate_line="$(grep -nF ".control.enabled == true and (has(\"relayer\") | not)" "$IMAGE_WORKFLOW" | head -n1 | cut -d: -f1)"
if [[ -z "$control_gate_line" ]] || (( control_gate_line < overlay_line )); then
  printf '%s: the build must fail unless .control.enabled is true and .relayer is absent, after the controld.json overlay (feral-file#3551)\n' "$IMAGE_WORKFLOW" >&2
  exit 1
fi
[[ -d components/feral-controld/relaywire && -d components/feral-controld/control ]] || {
  printf 'components/feral-controld lost relaywire/ or control/: the relay endpoint gate and the control marker assume both\n' >&2
  exit 1
}
[[ -f archiso-ff1/airootfs/root/scripts/ota-control-state.sh ]] || {
  printf 'archiso-ff1/airootfs/root/scripts/ota-control-state.sh missing: controller state would not survive an OTA\n' >&2
  exit 1
}

log "Checking feral-controld protocol capability marker"
# feral-file#3551: a device that holds controller state installs an image
# only when the image's feral-controld provides feral-controld-control-v1
# (ota-control-state.sh reads the candidate's pacman database). The recipe
# must add that marker exactly when the source carries the protocol
# (components/feral-controld/control/), or no device with an owner could
# take the image.
GO_RECIPE=packages/go-service/build.sh
# The $COMP/$SRC below are recipe text matched literally.
# shellcheck disable=SC2016
if ! grep -Fq "CONTROL_PROVIDES=\"provides=('feral-controld-control-v1')\"" "$GO_RECIPE" \
  || ! grep -Eq '^if \[ "\$COMP" = "feral-controld" \] && \[ -d "\$SRC/control" \]; then$' "$GO_RECIPE" \
  || ! grep -Eq '^\$\{CONTROL_PROVIDES\}$' "$GO_RECIPE"; then
  printf '%s: the PKGBUILD must add the feral-controld-control-v1 marker for a protocol checkout (feral-file#3551)\n' "$GO_RECIPE" >&2
  exit 1
fi
# A controld with the device-ID relay client (relaywire/) but no control
# authority would take plaintext commands from anyone who knows the device ID.
# shellcheck disable=SC2016
if ! grep -Eq '^if \[ "\$COMP" = "feral-controld" \] && \[ -d "\$SRC/relaywire" \] && \[ ! -d "\$SRC/control" \]; then$' "$GO_RECIPE"; then
  printf '%s: the recipe must refuse a feral-controld with relaywire/ but no control/ (feral-file#3551)\n' "$GO_RECIPE" >&2
  exit 1
fi
grep -Fq 'FF1_CONTROLD_MARKER="feral-controld-control-v1"' archiso-ff1/airootfs/root/scripts/ota-control-state.sh || {
  printf 'ota-control-state.sh: FF1_CONTROLD_MARKER must match the marker the component builds emit\n' >&2
  exit 1
}

log "Checking agent ISO build guard"
# AGENTS.md "Release guardrail: ISO image builds": the pre-shell hook that
# blocks release/Production ISO dispatches and escalates staging, wired for
# Claude Code, Codex, Cursor, Gemini CLI, and OpenCode. The test pins its
# decisions and that every tool's config still points at it, since a dropped
# hook entry would fail open with no error anywhere. The doc check pins that
# the rule the hooks enforce is still stated where agents read it.
./scripts/test-agent-iso-build-guard.sh
for cfg in .claude/settings.json .codex/hooks.json .cursor/hooks.json .gemini/settings.json; do
  ruby -rjson -e 'JSON.parse(File.read(ARGV[0]))' "$cfg" || {
    printf '%s is not valid JSON\n' "$cfg" >&2
    exit 1
  }
done
# Every workflow_dispatch workflow in this repo publishes to R2 under the
# dispatch branch's prefix, so every one of them must be named in the guard's
# workflow regex. Discovered, not hardcoded, so a new dispatchable workflow
# cannot land unguarded: adding one means adding it to the guard and its tests
# in the same change. verify.yml is the one dispatchable
# workflow that publishes nothing.
guard_regex_line="$(grep -E "^guarded_workflow_re=" scripts/agent-iso-build-guard.sh)"
[[ -n "$guard_regex_line" ]] || {
  printf 'scripts/agent-iso-build-guard.sh no longer defines guarded_workflow_re\n' >&2
  exit 1
}
while IFS= read -r workflow; do
  stem="$(basename "$workflow")"
  stem="${stem%.yml}"; stem="${stem%.yaml}"
  [[ "$stem" == "verify" ]] && continue
  printf '%s' "$guard_regex_line" | grep -Fq "$stem" || {
    printf '%s is workflow_dispatch-triggered but not listed in guarded_workflow_re in scripts/agent-iso-build-guard.sh\n' "$workflow" >&2
    exit 1
  }
done < <(grep -lE '^[[:space:]]+workflow_dispatch:' .github/workflows/*.yml .github/workflows/*.yaml | sort)
# The Codex trust helper must keep deriving its identity from the committed
# hook entry: a drift here would print a hash Codex rejects, and Codex would
# then skip the guard silently.
./scripts/codex-hook-trust.sh | grep -q 'trusted_hash = "sha256:[0-9a-f]\{64\}"' || {
  printf 'scripts/codex-hook-trust.sh no longer prints a trust entry for .codex/hooks.json\n' >&2
  exit 1
}
for doc in AGENTS.md CLAUDE.md GEMINI.md; do
  grep -q 'Release guardrail: ISO image builds' "$doc" || {
    printf '%s lost the "Release guardrail: ISO image builds" section\n' "$doc" >&2
    exit 1
  }
done

log "Checking agent branch flow guard"
# AGENTS.md "Branch flow guardrail": agents target develop only. The test
# pins the decisions and that the ISO guard still chains into this guard,
# which is its only wiring.
./scripts/test-agent-branch-flow-guard.sh

log "Checking kiosk console policy"
# docs/BOOT_DISPLAY_AND_CONSOLE.md (ffos#126): no login shell on tty1, every
# boot entry shares one kernel command line, plymouth covers the non-kiosk
# moments. Each line below pins a piece that would fail silently on a device
# (a sudo shell on a customer's TV, or console text leaking back onto the
# panel) rather than in a build.
AIROOTFS="archiso-ff1/airootfs"
BOOT_OPTS="$AIROOTFS/root/scripts/ff1-boot-options.sh"
mapfile -t root_scripts < <(find "$AIROOTFS/root/scripts" -type f -name '*.sh' | sort)
for f in "${root_scripts[@]}"; do
  bash -n "$f"
done
grep -q '^FF1_KERNEL_OPTS="' "$BOOT_OPTS" || {
  printf '%s must define FF1_KERNEL_OPTS\n' "$BOOT_OPTS" >&2
  exit 1
}
for word in console=tty3 systemd.show_status=false rd.systemd.show_status=false splash plymouth.ignore-serial-consoles vt.global_cursor_default=0; do
  grep -q "^FF1_KERNEL_OPTS=.* ${word}[ \"]" "$BOOT_OPTS" || {
    printf '%s: FF1_KERNEL_OPTS lost %s\n' "$BOOT_OPTS" "$word" >&2
    exit 1
  }
done
# Every loader entry heredoc must take its options from the shared file: a
# literal loglevel=/show_status= anywhere else is a second copy drifting.
for script in "${root_scripts[@]}"; do
  [[ "$script" == "$BOOT_OPTS" ]] && continue
  if grep -vE '^[[:space:]]*#' "$script" | grep -qE '(^|[[:space:]])(loglevel=[0-9]|rd\.systemd\.show_status=|systemd\.show_status=|console=tty[0-9])'; then
    printf '%s: kernel options must come from ff1-boot-options.sh (FF1_KERNEL_OPTS), not a literal\n' "$script" >&2
    exit 1
  fi
  if grep -q '^options ' "$script"; then
    if ! grep -q 'source /root/scripts/ff1-boot-options.sh' "$script" || ! grep -qF 'FF1_KERNEL_OPTS' "$script"; then
      printf '%s writes a loader entry but does not source ff1-boot-options.sh and use FF1_KERNEL_OPTS\n' "$script" >&2
      exit 1
    fi
  fi
done
# The only autologin left is the live-ISO getty drop-in, and it must stay
# gated on the ISO cmdline so an installed device never runs it.
if grep -rn -- '--autologin' "$AIROOTFS" | grep -v 'etc/systemd/system/getty@tty1.service.d/autologin.conf'; then
  printf 'an autologin getty outside the live-ISO drop-in was added; see docs/BOOT_DISPLAY_AND_CONSOLE.md\n' >&2
  exit 1
fi
grep -q '^ConditionKernelCommandLine=archisobasedir$' "$AIROOTFS/etc/systemd/system/getty@tty1.service.d/autologin.conf" || {
  printf 'getty@tty1 drop-in lost its live-ISO-only condition\n' >&2
  exit 1
}
grep -q '^ConditionKernelCommandLine=!archisobasedir$' "$AIROOTFS/etc/systemd/system/feral-kiosk-startup.service" || {
  printf 'feral-kiosk-startup.service lost its installed-system-only condition\n' >&2
  exit 1
}
# Conflicts= is resolved in the boot transaction before conditions run: with
# Conflicts=getty@tty1.service the live ISO dropped the installer getty's
# start job even though this unit was condition-skipped (observed on a built
# ISO). The getty drop-in's condition is the only tty1 mechanism.
if grep -q '^Conflicts=' "$AIROOTFS/etc/systemd/system/feral-kiosk-startup.service"; then
  printf 'feral-kiosk-startup.service must not declare Conflicts= (it would drop the live-ISO installer getty job)\n' >&2
  exit 1
fi
# The installed boot set has one writer, ff1_write_boot_set in
# ff1-boot-options.sh: both installers and post-extraction.sh (every OTA) call
# it, and none writes loader.conf or an entry of its own, so an entry added
# there reaches every install and every update.
log "Checking the installed boot set and the factory burn-in boot"
for script in install-to-disk.sh auto-install.sh post-extraction.sh; do
  f="$AIROOTFS/root/scripts/$script"
  # shellcheck disable=SC2016 # a literal $PARTUUID in the script
  grep -qE '^ff1_write_boot_set (/mnt/boot|/boot) "\$PARTUUID"' "$f" || {
    printf '%s must write the boot set with ff1_write_boot_set\n' "$f" >&2
    exit 1
  }
  if grep -qE 'loader/entries/(arch|factory_reset|ff1_burnin|ff1_factory[a-z_]*)\.conf|loader/loader\.conf <<' "$f"; then
    printf '%s writes loader.conf or an installed entry itself; ff1_write_boot_set is the only writer\n' "$f" >&2
    exit 1
  fi
done
boot_tmp=$(mktemp -d)
# shellcheck source=/dev/null
(source "$BOOT_OPTS" && ff1_write_boot_set "$boot_tmp" PUUID) || {
  printf 'ff1_write_boot_set failed\n' >&2
  exit 1
}
# shellcheck source=/dev/null
kernel_opts=$(source "$BOOT_OPTS" && printf '%s' "$FF1_KERNEL_OPTS")
boot_set="arch.conf factory_reset.conf ff1_factory.conf "
[ "$(find "$boot_tmp/loader/entries" -type f -printf '%f\n' | sort | tr '\n' ' ')" = "$boot_set" ] || {
  printf 'the installed boot set must be exactly %s\n' "$boot_set" >&2
  exit 1
}
[ "$(cat "$boot_tmp/loader/loader.conf")" = $'default arch.conf\ntimeout 0\neditor no\nrandom-seed-mode off' ] || {
  printf 'loader.conf must stay: default arch.conf, timeout 0, editor no, random-seed-mode off\n' >&2
  exit 1
}
root_words="root=PARTUUID=PUUID root_partuuid=PUUID"
for want in "arch.conf:$root_words $kernel_opts" \
            "factory_reset.conf:rollback=factory $root_words $kernel_opts" \
            "ff1_factory.conf:systemd.unit=ff1-burnin.target ff1.burnin $root_words $kernel_opts"; do
  grep -qxF "options ${want#*:}" "$boot_tmp/loader/entries/${want%%:*}" || {
    printf '%s: wrong options line\n' "${want%%:*}" >&2
    exit 1
  }
done
rm -rf "$boot_tmp"
# The burn-in boot starts only ff1-burnin.target's list. timers.target still
# comes in through basic.target, so every update path is condition-gated off.
for unit in feral-updater@.service feral-updater-run@.service feral-recovery-update.service; do
  grep -qx 'ConditionKernelCommandLine=!ff1.burnin' "$AIROOTFS/etc/systemd/system/$unit.d/10-not-in-burnin.conf" 2>/dev/null || {
    printf '%s must not run on the burn-in boot (10-not-in-burnin.conf)\n' "$unit" >&2
    exit 1
  }
done
burnin_target="$AIROOTFS/etc/systemd/system/ff1-burnin.target"
burnin_service="$AIROOTFS/etc/systemd/system/ff1-burnin.service"
for want in systemd-user-sessions.service ff1-burnin.service NetworkManager.service bluetooth.service seatd.service nftables.service; do
  grep -q "^Wants=.*\b$want\b" "$burnin_target" || {
    printf 'ff1-burnin.target must want %s\n' "$want" >&2
    exit 1
  }
done
if grep -qE '^(Wants|Requires)=.*(multi-user|graphical)\.target|feral-kiosk-startup' "$burnin_target"; then
  printf 'ff1-burnin.target must not pull multi-user/graphical or the kiosk\n' >&2
  exit 1
fi
# Nothing else pulls plymouth-quit on this boot: Wants= as well as After=, or
# plymouth keeps the display. user@1000 cannot start before
# systemd-user-sessions removes /run/nologin.
for key in Wants After; do
  for unit in plymouth-quit.service plymouth-quit-wait.service user@1000.service systemd-user-sessions.service; do
    grep -q "^$key=.*\b$unit\b" "$burnin_service" || {
      printf 'ff1-burnin.service needs %s=%s\n' "$key" "$unit" >&2
      exit 1
    }
  done
done
grep -qx 'ConditionKernelCommandLine=ff1.burnin' "$burnin_service" || {
  printf 'ff1-burnin.service must run only on the burn-in boot\n' >&2
  exit 1
}
# getty@.service must list tty1 as well: this file sorts before systemd's own
# 90-systemd.preset and the first matching rule wins, so omitting tty1 would
# leave the live ISO without its installer getty.
for unit in "seatd.service" "feral-kiosk-startup.service" "getty@.service tty1 tty2"; do
  grep -q "^enable $unit$" "$AIROOTFS/etc/systemd/system-preset/90-default.preset" || {
    printf '90-default.preset must contain "enable %s" (template instances use the two-token form, see the timer comment there)\n' "$unit" >&2
    exit 1
  }
done
for pkg in seatd plymouth; do
  grep -q "^$pkg$" archiso-ff1/packages.x86_64 || {
    printf 'packages.x86_64 must list %s\n' "$pkg" >&2
    exit 1
  }
done
grep -q '^DefaultEnvironment=LIBSEAT_BACKEND=seatd$' "$AIROOTFS/etc/systemd/user.conf.d/10-ff1-seatd.conf" || {
  printf 'user.conf.d/10-ff1-seatd.conf must pin LIBSEAT_BACKEND=seatd\n' >&2
  exit 1
}
grep -q '^seat:x:[0-9]*:.*feralfile' "$AIROOTFS/etc/group" || {
  printf '/etc/group must put feralfile in the seat group\n' >&2
  exit 1
}
# No logind session means no uaccess ACLs (docs rule 6): ddcutil's package
# rule alone no longer reaches feralfile, and only membership in group i2c
# (created by i2c-tools' sysusers entry, which also owns the udev rule that
# makes /dev/i2c-* root:i2c 0660) keeps DDC/CI panel control alive. The
# membership must exist in the image AND be re-applied by every script that
# adds feralfile to seat, or an OTA'd root with an older group file loses it.
grep -q '^i2c:x:[0-9]*:.*feralfile' "$AIROOTFS/etc/group" || {
  printf '/etc/group must put feralfile in the i2c group (DDC/CI via ddcutil, docs rule 6)\n' >&2
  exit 1
}
grep -q '^i2c:::.*feralfile' "$AIROOTFS/etc/gshadow" || {
  printf '/etc/gshadow must mirror the i2c group membership\n' >&2
  exit 1
}
# Artworks see /dev/input when the owner grants gamepads (feral-file/ffos#303);
# only these permissions keep keyboards out of them. feralfile must therefore
# stay out of group input (cage gets its devices from seatd).
if ! grep -q '^input:x:97:$' "$AIROOTFS/etc/group" || ! grep -q '^input:::$' "$AIROOTFS/etc/gshadow"; then
  printf 'group input must have no members: artworks could read the keyboard\n' >&2
  exit 1
fi
if ! grep -q '^gamepad:x:[0-9]*:feralfile$' "$AIROOTFS/etc/group" || ! grep -q '^gamepad:::feralfile$' "$AIROOTFS/etc/gshadow"; then
  printf '/etc/group and /etc/gshadow must put feralfile in the gamepad group\n' >&2
  exit 1
fi
grep -q 'PROGRAM=="/usr/local/bin/ff1-is-gamepad %S%p", GROUP="gamepad"$' "$AIROOTFS/etc/udev/rules.d/71-ff1-gamepad.rules" || {
  printf '71-ff1-gamepad.rules must check a node with ff1-is-gamepad before granting it\n' >&2
  exit 1
}
grep -qx 'SUBSYSTEM=="input", KERNEL=="js\*", MODE="0660"' "$AIROOTFS/etc/udev/rules.d/71-ff1-gamepad.rules" || {
  printf '71-ff1-gamepad.rules must close js nodes, which udev lets everyone read\n' >&2
  exit 1
}
grep -qx 'SUBSYSTEM=="input", TAG-="uaccess"' "$AIROOTFS/etc/udev/rules.d/71-ff1-gamepad.rules" || {
  printf '71-ff1-gamepad.rules must keep logind from opening input nodes to a tty2 login\n' >&2
  exit 1
}
for pkg in ddcutil i2c-tools; do
  grep -q "^$pkg$" archiso-ff1/packages.x86_64 || {
    printf 'packages.x86_64 must list %s (group i2c and the /dev/i2c-* udev rule come from i2c-tools)\n' "$pkg" >&2
    exit 1
  }
done
for script in "${root_scripts[@]}"; do
  grep -q '^usermod -aG seat feralfile$' "$script" || continue
  grep -q '^usermod -aG i2c feralfile$' "$script" || {
    printf '%s adds feralfile to seat but not to i2c; keep the two grants together (docs rule 6)\n' "$script" >&2
    exit 1
  }
done
[[ -f "$AIROOTFS/var/lib/systemd/linger/feralfile" ]] || {
  printf 'missing linger file for feralfile (user manager must start without a login)\n' >&2
  exit 1
}
[[ -f "$AIROOTFS/usr/share/plymouth/themes/ff1/ff1.plymouth" ]] || {
  printf 'missing plymouth theme ff1\n' >&2
  exit 1
}
# The two-step plugin hard-fails (and plymouth degrades to text on the panel)
# without the dialog assets, even though no dialog is ever shown.
for asset in lock.png entry.png bullet.png throbber-0001.png; do
  [[ -f "$AIROOTFS/usr/share/plymouth/themes/ff1/$asset" ]] || {
    printf 'themes/ff1/%s missing: the two-step plugin refuses to load without it\n' "$asset" >&2
    exit 1
  }
done
[[ ! -e "$AIROOTFS/usr/share/plymouth/themes/ff1/watermark.png" ]] || {
  printf 'themes/ff1/watermark.png would put a logo under the spinner; the theme is deliberately unbranded\n' >&2
  exit 1
}
grep -q '^Theme=ff1$' "$AIROOTFS/etc/plymouth/plymouthd.conf" || {
  printf 'plymouthd.conf must select Theme=ff1\n' >&2
  exit 1
}
# Live ISO boots (the installer) must not run plymouth at all: every
# plymouth unit carries ConditionKernelCommandLine=!plymouth.enable=0, and
# the installer getty is ordered after plymouth-quit-wait, so a splash daemon
# that never quits (observed on a live ISO build) would block the install.
for entry in archiso-ff1/efiboot/loader/entries/*.conf; do
  grep -qE '^options .*\bplymouth\.enable=0\b' "$entry" || {
    printf '%s: live ISO entries must carry plymouth.enable=0\n' "$entry" >&2
    exit 1
  }
done
for unit in plymouth-quit-wait plymouth-quit; do
  grep -q '^TimeoutStartSec=' "$AIROOTFS/etc/systemd/system/$unit.service.d/10-ff1-timeout.conf" || {
    printf '%s must keep its start timeout drop-in (boot must never hang on plymouth)\n' "$unit" >&2
    exit 1
  }
done

log "Checking the factory ISO and the soak test stay deleted"
# The factory test entry (ff1_factory.conf on the installed unit) replaced the
# factory ISO, its Factory/Display check entries and the 24H soak test. A
# returning live-ISO test entry would boot a bare unit into a path nothing
# maintains, so none of their pieces may come back.
[ ! -e factory-iso ] || {
  printf 'factory-iso/ is deleted (the factory burn-in replaced it)\n' >&2
  exit 1
}
# scripts/test-display-check.sh tests the display check that runs on an
# installed device (users/feralfile/scripts); its name in test-scripts.yaml's
# path filter is not the factory ISO coming back.
if grep -rHE 'soaktest|soak-test|websocat|factory_check|factory-check\.sh|display-check\.sh|kmscon' archiso-ff1 .github/workflows | grep -Fv -- "- 'scripts/test-display-check.sh'"; then
  printf 'the factory ISO / soak test are deleted; the lines above bring a piece back\n' >&2
  exit 1
fi

log "Checking README workflow inventory"
while IFS= read -r workflow; do
  grep -q "$(basename "$workflow")" README.md || {
    printf 'README.md does not mention %s\n' "$workflow" >&2
    exit 1
  }
done < <(find .github/workflows -maxdepth 1 -type f | sort)

log "Verification complete"
