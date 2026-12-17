# FFOS-USER - Component and User Data Repository

> **This repository is merged into [feral-file/ffos](https://github.com/feral-file/ffos).**
> `components/` and `users/` live there with their full history since 2026-12-17 (feral-file/ffos#210).
> Open changes and issues in `ffos`. Images built from `ffos` `develop` no longer read this repository.
> Until `ffos` `staging` and `release` are promoted, their image workflow still checks it out
> (`ffos_user_ref`, default `develop`), so do not merge here.

## Overall State

[![Code Coverage](https://img.shields.io/codecov/c/github/feral-file/ffos-user/develop?label=code%20coverage&logo=codecov)](https://codecov.io/gh/feral-file/ffos-user)

| Component              | Build Status                                                                                                                                                                                                                           | Lint Status                                                                                                                                                                                                                          | Code Coverage                                                                                                                                                                       |
| ---------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| **feral-controld**     | [![Build](https://img.shields.io/github/actions/workflow/status/feral-file/ffos-user/test-controld.yaml?branch=develop&label=build&logo=github)](https://github.com/feral-file/ffos-user/actions/workflows/test-controld.yaml)         | [![Lint](https://img.shields.io/github/actions/workflow/status/feral-file/ffos-user/lint-controld.yaml?branch=develop&label=lint&logo=github)](https://github.com/feral-file/ffos-user/actions/workflows/lint-controld.yaml)         | [![Coverage](https://img.shields.io/codecov/c/github/feral-file/ffos-user/develop?flag=feral-controld&label=coverage&logo=codecov)](https://codecov.io/gh/feral-file/ffos-user)     |
| **feral-sys-monitord** | [![Build](https://img.shields.io/github/actions/workflow/status/feral-file/ffos-user/test-sys-monitord.yaml?branch=develop&label=build&logo=github)](https://github.com/feral-file/ffos-user/actions/workflows/test-sys-monitord.yaml) | [![Lint](https://img.shields.io/github/actions/workflow/status/feral-file/ffos-user/lint-sys-monitord.yaml?branch=develop&label=lint&logo=github)](https://github.com/feral-file/ffos-user/actions/workflows/lint-sys-monitord.yaml) | [![Coverage](https://img.shields.io/codecov/c/github/feral-file/ffos-user/develop?flag=feral-sys-monitord&label=coverage&logo=codecov)](https://codecov.io/gh/feral-file/ffos-user) |
| **feral-watchdog**     | [![Build](https://img.shields.io/github/actions/workflow/status/feral-file/ffos-user/test-watchdog.yaml?branch=develop&label=build&logo=github)](https://github.com/feral-file/ffos-user/actions/workflows/test-watchdog.yaml)         | [![Lint](https://img.shields.io/github/actions/workflow/status/feral-file/ffos-user/lint-watchdog.yaml?branch=develop&label=lint&logo=github)](https://github.com/feral-file/ffos-user/actions/workflows/lint-watchdog.yaml)         | [![Coverage](https://img.shields.io/codecov/c/github/feral-file/ffos-user/develop?flag=feral-watchdog&label=coverage&logo=codecov)](https://codecov.io/gh/feral-file/ffos-user)     |

---

## Architecture Overview

FFOS-USER provides components and user data to the FFOS build system. Build orchestration lives in the FFOS repo, while this repo focuses on component source and user data. CI builds and tests the [feral-display runtime](components/feral-display/README.md) and verifies the Go daemons.

```
┌───────────────────────────────────────────────────────────┐
│                    ffos-user Repository                   │
│                                                           │
│  ┌──────────────────┐    ┌─────────────────┐              │
│  │   components/    │    │     users/      │              │
│  │                  │    │                 │              │
│  │ ┌──────────────┐ │    │ ┌─────────────┐ │              │
│  │ │feral-controld│ │    │ │  feralfile  │ │              │
│  │ │feral-sys-    │ │    │ │             │ │              │
│  │ │  monitord    │ │    │ │             │ │              │
│  │ │feral-watchdog│ │    │ │ Configs     │ │              │
│  │ │player-wrapper│ │    │ │ Scripts     │ │              │
│  │ │     -ui      │ │    │ │ Data        │ │              │
│  │ └──────────────┘ │    │ └─────────────┘ │              │
│  └──────────────────┘    └─────────────────┘              │
└───────────────────────────────────────────────────────────┘
                              │
                              ▼
                    ┌─────────────────┐
                    │   ffos Build    │
                    │   Repository    │
                    └─────────────────┘
```

## Repository Structure

```
ffos-user/
├── components/                    # Service components
│   ├── feral-controld/           # Connectivity, command routing, and device setup
│   │   ├── main.go
│   │   ├── go.mod
│   │   └── ...
│   ├── feral-sys-monitord/       # System monitoring
│   ├── feral-display/           # Native FF1 display component (CEF and libmpv)
│   ├── feral-watchdog/           # System watchdog
│   └── player-wrapper-ui/        # Player wrapper UI
└── users/                        # User data and configurations
    └── feralfile/                # feralfile user data
        ├── scripts/              # User scripts
        │   ├── start-kiosk.sh
        │   ├── feral-updater.sh
        │   └── ...
        ├── .config/              # User configurations
        │   │   ├── systemd/user/
        │   │   │   ├── feral-sys-monitord.service
        │   │   │   ├── feral-controld.service
        │   │   │   ├── chromium-kiosk.service
        │   │   │   └── ...
        │   ├── controld.json
        │   └── watchdog.json
        ├── .bash_profile         # Shell configuration
        └── ...
```

## Component Architecture

### Service Components Layer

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

### User Data Layer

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

## Data Flow Architecture

### Component Development Flow

```
Developer → ffos-user/components/ → ffos build process → R2 Storage
```

### User Data Integration Flow

```
ffos-user/users/feralfile/ → ISO /home/feralfile/
```

### Configuration Propagation

```
ffos-user/users/feralfile/.config/ → ISO /home/feralfile/.config/
ffos-user/users/feralfile/scripts/ → ISO /home/feralfile/scripts/
```

## Integration with FFOS

### Version Control

- FFOS references specific ffos-user commits/tags
- Enables reproducible builds
- Supports multiple component versions

### Build Integration

- FFOS checkout ffos-user at specified reference
- Builds components from source
- Merges user data into ISO

### Data Synchronization

```
ffos-user/main → ffos build → R2/{main}/
ffos-user/develop → ffos build → R2/{develop}/
```

## Repository Management

### Commit Guidelines

- Use conventional commit format
- Prefix with component name for clarity
- Example: `feral-controld: add heartbeat functionality`

## Verification

This repository has active GitHub Actions for component lint and test coverage. Build orchestration for full FFOS images still lives in the FFOS repository, but component source and user-data contracts are verified here.

After an app or FFOS release, follow the [post-release device health check](docs/post-release-health-check.md) to record Daily, thumbnail, and cast results from two house FF1s and one partner FF1.

Run the repo-wide local verification path from the repository root:

```bash
make verify
```

`make verify` is non-mutating for repository files and runs the same component checks that CI calls:

- Go components: `go mod download`, `go vet ./...`, `golangci-lint run ./...`, `gofmt -s -l .`, and `go test -v` for `feral-controld`, `feral-sys-monitord`, and `feral-watchdog`.
- Startup contract smoke test: `scripts/test-headless-startup-contract.sh` checks the display session and daemon startup contracts.

Local prerequisites are Go 1.26.0 or compatible for `feral-controld`, Go 1.23.5 or compatible for the other Go components, and `golangci-lint` v2.13.2. Earlier linter releases cannot read Go 1.26 export data. `feral-controld` uses Go 1.26.0 because its mint-pairing handoff minter dependency declares Go 1.26.

After the recovery daemon is submitted at user-session startup, the
timeout-bounded `enable-wake-on-lan.service` persists magic-packet wake on
every NetworkManager Ethernet profile and arms supported wired interfaces with
`ethtool`. It runs asynchronously; unsupported, absent, or wedged adapters
cannot block the rest of FF OS startup.

GitHub Actions are split by component and purpose:

- `lint-controld.yaml`, `lint-sys-monitord.yaml`, and `lint-watchdog.yaml` run the matching Go lint targets.
- `test-controld.yaml`, `test-sys-monitord.yaml`, and `test-watchdog.yaml` run the matching test targets.
- `testing.yaml` reuses the component test workflows on pushes to `main` and `develop` and enables Codecov upload.

CI intentionally has one parity exception: push coverage jobs generate coverage artifacts for Codecov after the shared `make verify-*` test target passes. That coverage step is CI-only and is not part of the non-mutating local verification path.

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
