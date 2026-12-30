# FFOS - Arch Linux ISO Build Repository

[![Code Coverage](https://img.shields.io/codecov/c/github/feral-file/ffos/develop?label=code%20coverage&logo=codecov)](https://codecov.io/gh/feral-file/ffos)

| Component              | Build Status                                                                                                                                                                                                                           | Lint Status                                                                                                                                                                                                                          | Code Coverage                                                                                                                                                                       |
| ---------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| **feral-controld**     | [![Build](https://img.shields.io/github/actions/workflow/status/feral-file/ffos/test-controld.yaml?branch=develop&label=build&logo=github)](https://github.com/feral-file/ffos/actions/workflows/test-controld.yaml)         | [![Lint](https://img.shields.io/github/actions/workflow/status/feral-file/ffos/lint-controld.yaml?branch=develop&label=lint&logo=github)](https://github.com/feral-file/ffos/actions/workflows/lint-controld.yaml)         | [![Coverage](https://img.shields.io/codecov/c/github/feral-file/ffos/develop?flag=feral-controld&label=coverage&logo=codecov)](https://codecov.io/gh/feral-file/ffos)     |
| **feral-sys-monitord** | [![Build](https://img.shields.io/github/actions/workflow/status/feral-file/ffos/test-sys-monitord.yaml?branch=develop&label=build&logo=github)](https://github.com/feral-file/ffos/actions/workflows/test-sys-monitord.yaml) | [![Lint](https://img.shields.io/github/actions/workflow/status/feral-file/ffos/lint-sys-monitord.yaml?branch=develop&label=lint&logo=github)](https://github.com/feral-file/ffos/actions/workflows/lint-sys-monitord.yaml) | [![Coverage](https://img.shields.io/codecov/c/github/feral-file/ffos/develop?flag=feral-sys-monitord&label=coverage&logo=codecov)](https://codecov.io/gh/feral-file/ffos) |
| **feral-watchdog**     | [![Build](https://img.shields.io/github/actions/workflow/status/feral-file/ffos/test-watchdog.yaml?branch=develop&label=build&logo=github)](https://github.com/feral-file/ffos/actions/workflows/test-watchdog.yaml)         | [![Lint](https://img.shields.io/github/actions/workflow/status/feral-file/ffos/lint-watchdog.yaml?branch=develop&label=lint&logo=github)](https://github.com/feral-file/ffos/actions/workflows/lint-watchdog.yaml)         | [![Coverage](https://img.shields.io/codecov/c/github/feral-file/ffos/develop?flag=feral-watchdog&label=coverage&logo=codecov)](https://codecov.io/gh/feral-file/ffos)     |

## Architecture Overview

This repository holds everything on an FF1 and the build that turns it into a signed image. One commit decides an image: the image workflow builds from its own checkout and records that commit in `ff1-config.json` (`.commit`).

```
components/        services: feral-controld, feral-sys-monitord, feral-watchdog, feral-display
users/feralfile/   systemd units, session scripts and configuration, copied into the image
packages/          package recipes
archiso-ff1/       archiso profile: boot flow, updater, package list
.github/workflows/ CI, the package build and the image build
scripts/           verification, the agent guards, build helpers
docs/              architecture, wire contracts, update and recovery flows
```

Optional owner access is documented in `docs/OWNER_TAILSCALE.md` (development-image pilot).

Boot-time display and console behaviour (no console on the panel, plymouth, developer tty2) is documented in `docs/BOOT_DISPLAY_AND_CONSOLE.md`.

## Image build

`build-image-to-cf.yml` is the only image workflow. It is `workflow_dispatch`-only and takes `version`, `environment` (Development/Staging/Production), `pacman_snapshot`, `dev_iso`, `update_min_version`, `update_required_version` and `update_recovery_version`.

1. **Packages.** It calls `build-packages.yaml` for the five packages an image installs next to the Arch ones: `feral-controld`, `feral-sys-monitord`, `feral-watchdog`, `feral-display` and `amdgpu-vcn-h264-cap`. Each is a GitHub artifact named `pkg-<name>-<input hash>`. The hash covers the package's sources, its recipe, the packaging workflow, the pacman snapshot and the build container (`scripts/package-set.py`). A Development run reuses an artifact of the same name made by a `push` or `workflow_dispatch` run of this repository, on any branch, and builds what is missing. A Staging run builds all five itself, and Production takes the set its Staging image used, so a released image depends on nothing built on another branch. A build on the `latest` snapshot is never reused. The package version is `0.<hash>`; `amdgpu-vcn-h264-cap` keeps the kernel version its PKGBUILD pins.
2. **Image.** The job copies `archiso-ff1/` and `users/feralfile/`, writes the configuration files from the environment's secrets, offers the five packages to `mkarchiso` through a local `file://` repository, and builds the ISO. `scripts/verify-native-iso.sh` checks that the ISO holds exactly the selected package versions.
3. **Publish.** The ISO is uploaded to R2 with its `.sha256`. An image built on `staging` or `release` is signed with AWS KMS and gets a `.sig`; any other image is unsigned, and only a device already running a development image can take it as an update (USB install works on any device). Then `scripts/publish-version-info.sh` updates the branch's `version-info.json`.

The packages are not signed and not uploaded to R2, and there is no package database: a package reaches a device only inside an image, and a staging or release image is signed as a whole. The image's `pacman.conf` lists the Arch repositories only.

The recipes live in `packages/`: `packages/go-service/build.sh` for the three Go services, `packages/feral-display/` and `packages/amdgpu-vcn-h264-cap/`. Keep build flags and PKGBUILD fields there, not in workflow YAML, so that they are hashed.

A previous version is recovered from its signed ISO in R2 with `feral-updater.sh --image <url>`, not by rebuilding it.

### Dispatch Policy (agents)
The image workflow publishes the ISO under the dispatch branch's R2 prefix, so a
dispatch on `release` (or with `environment=Production`) deploys straight to
fielded devices. Coding agents must never trigger that dispatch, and may
dispatch a `staging` build only after explicit user confirmation of the exact
parameters. `scripts/agent-iso-build-guard.sh` enforces this as a pre-shell hook
for Claude Code, Codex, Cursor, Gemini CLI, and OpenCode; the rule itself is in
`AGENTS.md`, "Release guardrail: ISO image builds".

### Secrets

- `CLOUDFLARE_ACCOUNT_ID`, `CLOUDFLARE_ACCESS_KEY_ID`, `CLOUDFLARE_SECRET_ACCESS_KEY`: R2 access.
- `AWS_KMS_FF1_RELEASE_SIGNER_ROLE_ARN`, `AWS_KMS_FF1_RELEASE_SIGNING_KEY_ID`: ISO signing, secrets of the `Staging` and `Production` environments only.
- `FERAL_CONTROLD_CONFIG_JSON`, `FERAL_FF1_CONFIG_JSON`, `FERAL_SYS_MONITORD_CONFIG_JSON`, `FERAL_WATCHDOG_CONFIG_JSON`: per-environment configuration written into the image.
- `ARCH_CACHE_TOKEN`: the private cache of pinned Arch snapshots.

### FF1 log-stream secret

Each `Development`, `Staging`, and `Production` GitHub environment supplies the
Cloudflare credential in `FERAL_CONTROLD_CONFIG_JSON` as
`logStreaming.apiKey`. The image workflow preserves that credential in
controld's mode-600 config and removes the obsolete controld Sentry and Raster
(`raster.apiKey`; Raster's read API needs no key) blocks. The
same environment-scoped JSON independently controls whole-session sampling with
`logStreaming.sampleRate` for `feral-controld` and
`logStreaming.playerSampleRate` for `player`; each defaults to `1` when absent.
The paired controld runtime fixes session boundaries at five seconds idle and
one minute maximum duration rather than accepting image-time overrides.

## R2 Storage Structure

```
{branch}/
├── FF1-{branch}-{version}.iso
├── FF1-{branch}-{version}.iso.sha256
├── FF1-{branch}-{version}.iso.sig   (staging and release only)
└── version-info.json
```

`{branch}/native/os/x86_64/` holds the package repository of earlier builds and is frozen: nothing writes to it. Images 3.2.0 through 3.2.5 carry the old package updater and still read it when their image is current.

## Local Verification

Run the same non-mutating repository verification path used by CI:

```sh
make verify
```

`make verify` calls `scripts/verify.sh`, which checks shell syntax, runs ShellCheck, validates GitHub workflow YAML shape, confirms the CI verification workflow calls the same script, and confirms this README lists every workflow file.

Required local tools:

- `bash`
- `ruby`
- `shellcheck`
- `make`

The verification path does not build packages, build an ISO, sign artifacts, upload to R2, or require repository secrets.

## GitHub Actions Verification

`.github/workflows/verify.yml` runs the same `scripts/verify.sh` path on pull requests, pushes to long-lived branches, and manual dispatch.

This workflow is intended for fast repository configuration validation. The image workflow remains manual because it requires privileged containers, repository secrets, Cloudflare R2 access, and AWS KMS signing.

## Workflow Inventory

### Validation

| Workflow | Trigger | Purpose |
| --- | --- | --- |
| `verify.yml` | `pull_request`, selected `push` branches, `workflow_dispatch` | Non-mutating repository verification shared with `make verify`. |

### Component checks

| Workflow | Trigger | Purpose |
| --- | --- | --- |
| `lint-controld.yaml`, `lint-sys-monitord.yaml`, `lint-watchdog.yaml` | `pull_request`, `push` on matching paths | `go vet`, `golangci-lint` on new code, `gofmt` for one Go service. |
| `test-controld.yaml`, `test-sys-monitord.yaml`, `test-watchdog.yaml` | `pull_request` on matching paths, `workflow_call` | `go test -race` for one Go service; uploads coverage when called by `testing.yaml`. |
| `testing.yaml` | `push` to `develop` | Runs the three test workflows and uploads coverage to Codecov. |
| `test-scripts.yaml` | `pull_request`, `push` on matching paths | `make verify-scripts`: the shell contracts for `users/**` and the agent guards. |
| `build-player.yaml` | `pull_request`, `push` on matching paths | Builds and tests the `feral-display` runtime and uploads it as an artifact. Not dispatchable: every dispatchable workflow here must be listed in the agent guard. |

### Image build

| Workflow | Trigger | Purpose |
| --- | --- | --- |
| `build-image-to-cf.yml` | `workflow_dispatch` | The image pipeline: get the five packages, build, verify, sign and upload the ISO, and update `version-info.json`. |
| `build-packages.yaml` | `workflow_call`, `push` to `develop` | Build the five packages or, for Development, reuse artifacts with the same input hash. The push run only prepares packages ahead of an image build. Not dispatchable on purpose: every dispatchable workflow here is treated as publishing by the agent guard. |

### Reusable workflows

| Workflow | Trigger | Purpose |
| --- | --- | --- |
| `permission-check.yaml` | `workflow_call` | Restrict privileged staging/release workflow runs to repository admins. |
| `resolve-container.yaml` | `workflow_call` | Resolve the Arch Linux container image for a requested pacman snapshot. |

## Components and user session

### Service components

#### 1. Connectivity, Command, and Setup Layer (`feral-controld`)

- **Purpose**: Manages device connectivity and command routing, and owns the full device-setup domain merged from the former `feral-setupd` (SoftAP provisioning, captive portal, OTA gate, on-screen setup narration, claiming, factory reset, log upload, LAN hub)
- **Language**: Go
- **Dependencies**: WebSocket, HTTP, the native player socket (`playerlink`), NetworkManager (`nmcli`)

#### 2. Monitoring Layer

- **feral-sys-monitord**: System resource monitoring
- **feral-watchdog**: System watchdog and recovery

#### 3. UI Layer

- **feral-display** renders artwork, title cards, and device UI.

`chromium-kiosk.service` starts `feral-display` under Cage through `users/feralfile/scripts/start-kiosk.sh`. CEF handles web artwork and libmpv handles standalone media. The player socket and persisted playback state keep their existing paths across upgrades.

### User session

#### feralfile User

```
users/feralfile/
├── scripts/                      # System scripts
│   ├── start-kiosk.sh           # Kiosk mode startup
│   ├── feral-updater.sh         # System update
│   ├── log-rotation.sh          # Log management
│   └── ...
├── .config/                      # Application configs
│   ├── systemd/user/             # Systemd services
│   │   ├── feral-sys-monitord.service
│   │   ├── feral-controld.service
│   │   ├── chromium-kiosk.service
│   │   └── ...
│   ├── controld.json            # Connection daemon config
│   └── watchdog.json            # Watchdog config
└── .bash_profile                # Shell environment
```

### Component verification

After an app or FFOS release, follow the [post-release device health check](docs/post-release-health-check.md) to record Daily, thumbnail, and cast results from two house FF1s and one partner FF1.

`make verify` also runs the component checks that CI calls:

- Go components: `go mod download`, `go vet ./...`, `golangci-lint run ./...`, `gofmt -s -l .`, and `go test -v` for `feral-controld`, `feral-sys-monitord`, and `feral-watchdog`.
- Startup contract smoke test: `scripts/test-headless-startup-contract.sh` checks the display session and daemon startup contracts.

Local prerequisites are Go 1.26.0 or compatible for `feral-controld`, Go 1.23.5 or compatible for the other Go components, and `golangci-lint` v2.13.2. Earlier linter releases cannot read Go 1.26 export data. `feral-controld` uses Go 1.26.0 because its mint-pairing handoff minter dependency declares Go 1.26.

After the recovery daemon is submitted at user-session startup, the
timeout-bounded `enable-wake-on-lan.service` persists magic-packet wake on
every NetworkManager Ethernet profile and arms supported wired interfaces with
`ethtool`. It runs asynchronously; unsupported, absent, or wedged adapters
cannot block the rest of FF OS startup.

Focused local targets are available when working on one component:

```bash
make verify-feral-controld
make verify-feral-sys-monitord
make verify-feral-watchdog
```

The startup contract checks the installed `feral-display` executable and its session script.

### Sync components to a device (dev)

Use the component sync helpers to push local changes to an FF1 over SSH (key-based).

```bash
# Default host + key
make -C components sync-feral-controld

# Override host or key
REMOTE_HOST=ff1-03vdu3x1.local REMOTE_KEY=~/.ssh/id_ed25519 make -C components sync-feral-controld
```

`sync-all` syncs the whole component source tree. Mint-pairing
handoff uses the native display socket. `feral-display` renders the device QR overlay.
