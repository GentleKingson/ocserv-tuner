# ocserv-tuner

[中文](README.md) · [Download the latest release](https://github.com/GentleKingson/ocserv-tuner/releases/latest) · [Tuning options](docs/tuning.md) · [Recovery](docs/recovery.md) · [Apache-2.0](LICENSE)

ocserv-tuner is a server-only CLI for auditing OpenConnect (`ocserv`) configurations and tuning Linux networking. It requires no companion client and leaves installing or upgrading `ocserv` to your package manager, focusing on server diagnostics, safe planning, atomic transactions, and automatic rollback protection.

## Quick start

Run these read-only commands on a Linux server already running `ocserv` to inspect the host and preview recommended changes:

```sh
ocserv-tuner diagnose --quick
ocserv-tuner plan --mode balanced
```

Provide bandwidth, RTT, and client-count budgets to calculate TCP/UDP buffer and `ocserv` targets. Add `--recommended` to preview or apply budget-safe server recommendations, and add `--dedicated-host` on dedicated hosts to allow host-wide `sysctl` changes (omit it when tuning `ocserv` only). Before applying live changes, set up the [recovery service](docs/recovery.md) and keep an independent SSH or console path outside the VPN.

```sh
ocserv-tuner plan --mode balanced --bandwidth 500Mbps --rtt 160ms --clients 20 --dedicated-host --recommended
sudo ocserv-tuner apply --mode balanced --bandwidth 500Mbps --rtt 160ms --clients 20 --dedicated-host --recommended --alternate-access --yes
```

See [tuning options](docs/tuning.md) for modes, parameters, and resource limits.

## Install, update, and uninstall the CLI

The server binary targets Linux x64 and ARM64 with systemd. Obtain the [install script](scripts/install.sh) and Ed25519 public key through an independent trusted channel, then run:

```sh
sudo bash scripts/install.sh vX.Y.Z /path/to/trusted.pem
```

The script verifies the manifest signature and installs `/usr/local/sbin/ocserv-tuner`. CLI maintenance commands:

- Check for updates: `sudo ocserv-tuner update --check`
- Apply an update: `sudo ocserv-tuner update --yes`
- Uninstall the CLI: `sudo ocserv-tuner uninstall --yes` (keeps `ocserv`, accounts, configuration, and confirmed tuning; checks whether systemd recovery units still reference the binary)

## Commands

- **Inspect**: `status`, `diagnose` (`--quick`, `--watch`, `--module ocserv|host|transport|queue`, `--replay`, `--json`, `--redact`)
- **Plan and apply**: `plan`, `apply` (`--mode auto|balanced|throughput|latency|stability`, `--recommended`, `--dedicated-host`, `--set key=value`, `--exclude`, `--policy`, `--dry-run`, `--temporary`)
- **Transactions and recovery**: `confirm`, `transaction status|extend`, `rollback`, `restore`, `recover`, `snapshot list|create|show|diff`, `history`, `drift`
- **Maintenance**: `version`, `update`, `uninstall`

## Build from source

Install Make and the Go version in [go.mod](go.mod), then run:

```sh
make check
make build
```

Find the binary at `build/ocserv-tuner`. Use `make build GOARCH=arm64` to cross-compile for ARM64. See [Maintaining](MAINTAINING.md) for packaging and signing.
