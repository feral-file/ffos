# FFOS - Arch Linux ISO Build Repository

[![Code Coverage](https://img.shields.io/codecov/c/github/feral-file/ffos/develop?label=code%20coverage&logo=codecov)](https://codecov.io/gh/feral-file/ffos)

| Component              | Build Status                                                                                                                                                                                                                           | Lint Status                                                                                                                                                                                                                          | Code Coverage                                                                                                                                                                       |
| ---------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| **feral-controld**     | [![Build](https://img.shields.io/github/actions/workflow/status/feral-file/ffos/test-controld.yaml?branch=develop&label=build&logo=github)](https://github.com/feral-file/ffos/actions/workflows/test-controld.yaml)         | [![Lint](https://img.shields.io/github/actions/workflow/status/feral-file/ffos/lint-controld.yaml?branch=develop&label=lint&logo=github)](https://github.com/feral-file/ffos/actions/workflows/lint-controld.yaml)         | [![Coverage](https://img.shields.io/codecov/c/github/feral-file/ffos/develop?flag=feral-controld&label=coverage&logo=codecov)](https://codecov.io/gh/feral-file/ffos)     |
| **feral-sys-monitord** | [![Build](https://img.shields.io/github/actions/workflow/status/feral-file/ffos/test-sys-monitord.yaml?branch=develop&label=build&logo=github)](https://github.com/feral-file/ffos/actions/workflows/test-sys-monitord.yaml) | [![Lint](https://img.shields.io/github/actions/workflow/status/feral-file/ffos/lint-sys-monitord.yaml?branch=develop&label=lint&logo=github)](https://github.com/feral-file/ffos/actions/workflows/lint-sys-monitord.yaml) | [![Coverage](https://img.shields.io/codecov/c/github/feral-file/ffos/develop?flag=feral-sys-monitord&label=coverage&logo=codecov)](https://codecov.io/gh/feral-file/ffos) |
| **feral-watchdog**     | [![Build](https://img.shields.io/github/actions/workflow/status/feral-file/ffos/test-watchdog.yaml?branch=develop&label=build&logo=github)](https://github.com/feral-file/ffos/actions/workflows/test-watchdog.yaml)         | [![Lint](https://img.shields.io/github/actions/workflow/status/feral-file/ffos/lint-watchdog.yaml?branch=develop&label=lint&logo=github)](https://github.com/feral-file/ffos/actions/workflows/lint-watchdog.yaml)         | [![Coverage](https://img.shields.io/codecov/c/github/feral-file/ffos/develop?flag=feral-watchdog&label=coverage&logo=codecov)](https://codecov.io/gh/feral-file/ffos)     |

`components/` and `users/` were the `ffos-user` repository. They were imported here with their history (feral-file/feral-file#3652). Until the image workflows are switched to this checkout, an image build still checks out the `ffos-user` repository; the sections below that describe the two-repository build are true until then.

## Architecture Overview

FFOS is the centralized build repository responsible for creating FFOS images. It orchestrates the entire build process by coordinating with the ffos-user repository for components and user data.

```
┌─────────────────┐    ┌─────────────────┐    ┌─────────────────┐
│   ffos-user     │    │      ffos       │    │   R2 Storage    │
│   Repository    │    │   Repository    │    │                 │
│                 │    │                 │    │                 │
│ ┌─────────────┐ │    │ ┌─────────────┐ │    │ ┌─────────────┐ │
│ │ components/ │ │    │ │   GitHub    │ │    │ │ {branch}/   │ │
│ │ users/      │ │    │ │  Actions    │ │    │ │ native/os/x86_64/  │ │
│ └─────────────┘ │    │ └─────────────┘ │    │ │ *.iso       │ │
│                 │    │                 │    │ └─────────────┘ │
└─────────────────┘    └─────────────────┘    └─────────────────┘
         │                       │                       ▲
         │                       │                       │
         │                       │                       │
         ▼                       ▼                       │
   Component Code         Build Process           Upload Results
   User Data             ISO Generation
```

Optional owner access is documented in `docs/OWNER_TAILSCALE.md` (development-image pilot).

Boot-time display and console behaviour (no console on the panel, plymouth, developer tty2) is documented in `docs/BOOT_DISPLAY_AND_CONSOLE.md`.

## Repository Structure

```
ffos/
├── .github/workflows/           # GitHub Actions workflows
│   ├── build-components.yaml    # Individual component build
│   ├── build-pkgbuild.yaml     # Hand-written PKGBUILDs under packages/
│   ├── pacman-repo.yaml        # Pacman repository management
│   ├── build-image-to-cf.yml   # Complete build pipeline
│   └── pure-build-image-to-cf.yml # Pure ISO build
├── archiso-ff1/           # Archiso configuration
│   ├── airootfs/               # Root filesystem template
│   ├── efiboot/                # EFI boot configuration
│   ├── packages.x86_64         # Package list
│   └── profiledef.sh           # Profile definition
├── packages/                   # Hand-written PKGBUILDs built by build-pkgbuild.yaml
│   └── amdgpu-vcn-h264-cap/    # Rebuilt amdgpu.ko, VCN 3.1.1 H.264 cap (ffos-user#302)
└── README.md                   # This file
```

## Workflow Architecture

### 1. Component Build Layer (`build-components.yaml`)

**Purpose**: Build individual components from ffos-user repository

**Inputs**:
- `component`: Component name (feral-controld, feral-sys-monitord, etc.)
- `version`: Package version
- `ffos_user_ref`: ffos-user repository reference
- `environment`: Build environment and runtime configuration (Development/Staging/Production)

**Process**:
1. Checkout ffos-user repository using specified reference
2. Determine build type (Go/Rust) based on component
3. Create pacman package with PKGBUILD
4. Upload package to R2 storage

**Output**: Pacman package uploaded to `{branch}/native/os/x86_64/`

### 2. Repository Management Layer (`pacman-repo.yaml`)

**Purpose**: Manage pacman repository database

**Process**:
1. Download all packages from R2
2. Generate repository database
3. Clean old packages
4. Upload updated database

**Output**: Updated `feralfile.db.tar.gz` and `feralfile.files.tar.gz`

### 3. ISO Build Layer (`build-image-to-cf.yml`)

**Purpose**: Complete ISO build pipeline

**Workflow**:
```
┌─────────────────┐    ┌─────────────────┐    ┌─────────────────┐
│  Build All      │    │  Update Pacman  │    │  Build ISO      │
│  Components     │───▶│   Repository    │───▶│   Image         │
└─────────────────┘    └─────────────────┘    └─────────────────┘
         │                       │                       │
         ▼                       ▼                       ▼
   Upload Packages         Generate DB           Upload ISO
   to R2 Storage          Clean Old Pkgs        to R2 Storage
```

**Steps**:
1. **Component Build Phase**: Build all components in parallel
2. **Repository Update Phase**: Update pacman repository
3. **ISO Generation Phase**: 
   - Copy archiso profile
   - Merge user data from ffos-user
   - Configure pacman repositories
   - Build ISO image
   - Upload to R2

### 4. Pure Build Layer (`pure-build-image-to-cf.yml`)

**Purpose**: Fast ISO build without component building

**Use Case**: When components already exist in R2 storage

**Process**:
1. Skip component building
2. Directly build ISO with existing components
3. Upload ISO to R2

## Data Flow Architecture

### Component Data Flow
```
ffos-user/components/ → ffos build process → R2/{branch}/native/os/x86_64/
```

### User Data Flow
```
ffos-user/users/ → ISO airootfs/home/ → Final ISO
```

### Configuration Flow
```
ffos-user/users/feralfile/.config/ → ISO /home/feralfile/.config/
```

## Build Configuration

### Environment Variables
- `CLOUDFLARE_ACCOUNT_ID`: Cloudflare account identifier
- `CLOUDFLARE_ACCESS_KEY_ID`: R2 access key
- `CLOUDFLARE_SECRET_ACCESS_KEY`: R2 secret key

### Build Parameters
- `version`: ISO version number
- `ffos_user_ref`: ffos-user repository reference
- `environment`: Development/Staging/Production environment
- `is_development`: Include development tools
- `install_to_emmc`: Build installation image

### Dispatch Policy (agents)
Every `workflow_dispatch` workflow here except `verify.yml` publishes under the
dispatch branch's R2 prefix (the ISO and the package repo), so a
dispatch on `release` (or with `environment=Production`) deploys straight to
fielded devices. Coding agents must never trigger that dispatch, and may
dispatch a `staging` build only after explicit user confirmation of the exact
parameters. `scripts/agent-iso-build-guard.sh` enforces this as a pre-shell hook
for Claude Code, Codex, Cursor, Gemini CLI, and OpenCode; the rule itself is in
`AGENTS.md`, "Release guardrail: ISO image builds".

### FF1 log-stream secret

Each `Development`, `Staging`, and `Production` GitHub environment supplies the
Cloudflare credential in `FERAL_CONTROLD_CONFIG_JSON` as
`logStreaming.apiKey`. The three image workflows preserve that credential in
controld's mode-600 config and remove the obsolete controld Sentry and Raster
(`raster.apiKey`; Raster's read API needs no key) blocks. The
same environment-scoped JSON independently controls whole-session sampling with
`logStreaming.sampleRate` for `feral-controld` and
`logStreaming.playerSampleRate` for `player`; each defaults to `1` when absent.
The paired controld runtime fixes session boundaries at five seconds idle and
one minute maximum duration rather than accepting image-time overrides.

## R2 Storage Structure

Legacy images continue polling the original `{branch}/os/x86_64/` index.
The full-image update installs the native package repository configuration
together with the matching kiosk session. Build a full image once on a new
branch before using the pure-image workflow, which reuses its kernel module
and system-monitor packages.

```
{branch}/
├── native/os/x86_64/
│   ├── feral-controld-{version}-x86_64.pkg.tar.zst
│   ├── feral-sys-monitord-{version}-x86_64.pkg.tar.zst
│   ├── feral-watchdog-{version}-x86_64.pkg.tar.zst
│   ├── feralfile.db.tar.gz
│   └── feralfile.files.tar.gz
├── FF1-{develop|release|demo|other}-{version}.iso
└── release_notes_{version}.md
```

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

This workflow is intended for fast repository configuration validation. Release/package/image workflows remain manual or reusable because they require privileged containers, external repositories, repository secrets, Cloudflare R2 access, and AWS KMS signing.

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

### Full image builds

| Workflow | Trigger | Purpose |
| --- | --- | --- |
| `build-image-to-cf.yml` | `workflow_dispatch` | Full FFOS image pipeline: build component packages, update the pacman repo DB, build/sign/upload the ISO, and update version metadata. |
| `pure-build-image-to-cf.yml` | `workflow_dispatch` | Build the selected `feral-display` package and assemble the image with the existing daemon packages. |
| `build-image-from-tags.yml` | `workflow_dispatch` | Build an image from explicit `ffos` and `ffos-user` refs. Historical web-player profiles also accept an `ff-player` ref. Component/player packages are built locally for the image path instead of uploaded first. |

### Reusable workflows

| Workflow | Trigger | Purpose |
| --- | --- | --- |
| `build-components.yaml` | `workflow_call` | Package one `ffos-user` component and upload the package/signature to R2. |
| `build-pkgbuild.yaml` | `workflow_call` | Build one hand-written `packages/<name>/PKGBUILD` (today: `amdgpu-vcn-h264-cap`, the rebuilt amdgpu module for ffos-user#302), sign it, and upload the package/signature to R2. |
| `native-runtime.yaml` | `workflow_call` | Resolve the selected source revision, reuse its tested native artifact or build it from that revision. |
| `pacman-repo.yaml` | `workflow_call` | Download packages from R2, rebuild/sign the pacman DB, and upload the DB files. |
| `permission-check.yaml` | `workflow_call` | Restrict privileged staging/release workflow runs to repository admins. |
| `resolve-container.yaml` | `workflow_call` | Resolve the Arch Linux container image for a requested pacman snapshot. |

## Components and user session

### Service components

#### 1. Connectivity, Command, and Setup Layer (`feral-controld`)

- **Purpose**: Manages device connectivity and command routing, and owns the full device-setup domain merged from the former `feral-setupd` (SoftAP provisioning, captive portal, OTA gate, on-screen setup narration, claiming, factory reset, log upload, LAN hub)
- **Language**: Go
- **Dependencies**: WebSocket, HTTP, CDP, NetworkManager (`nmcli`)
- **Build Output**: `feral-controld-{version}-x86_64.pkg.tar.zst`

#### 2. Monitoring Layer

- **feral-sys-monitord**: System resource monitoring
- **feral-watchdog**: System watchdog and recovery

#### 3. UI Layer

- **feral-display** renders artwork, title cards, and device UI.
- **player-wrapper-ui** contains the legacy browser wrapper.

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
