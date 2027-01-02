# ocserv-tuner

[中文](README.md) · [Latest Release](https://github.com/GentleKingson/ocserv-tuner/releases/latest) · [Tuning Guide](docs/tuning.md) · [Recovery](docs/recovery.md) · [Maintaining](MAINTAINING.md)

`ocserv-tuner` is a server-only CLI for inspecting OpenConnect (`ocserv`) hosts and tuning Linux networking. It needs no companion client and leaves installing or upgrading `ocserv` to your OS package manager. It reads live host and `ocserv` telemetry, calculates budget-safe parameter targets, and applies changes inside rollback-protected transactions.

## Why use it

Editing `/etc/ocserv/ocserv.conf` and `sysctl` by hand usually fails in two ways: oversized socket buffers can exhaust memory on small VPS hosts, and a bad config edit can lock you out of remote access.

`ocserv-tuner` estimates peak memory cost from available headroom and client count before writing anything, validates `ocserv.conf` with `ocserv --test-config`, and arms an independent systemd rollback timer on every live change. If you do not confirm within the window, the server reverts automatically.

## Quick Start

### 1. Install with one command

Run this on the Linux host running `ocserv` to install the latest stable release. The installer supports `amd64` and `arm64` and requires systemd, Bash, curl, system CA certificates and OpenSSL 3:

```sh
curl -fsSL https://raw.githubusercontent.com/GentleKingson/ocserv-tuner/main/install.sh | sudo bash
```

The [installer](install.sh) detects the architecture, verifies the Ed25519 signature, SHA-256 digest and version, then installs `/usr/local/sbin/ocserv-tuner`. It enables boot and queue recovery and adds a startup check to `ocserv.service` without editing `ocserv.conf` or restarting the VPN.

To pin a version, replace `sudo bash` with `sudo bash -s -- --version 0.2.1`. Rerun the same version to repair missing recovery files. To upgrade, use `sudo ocserv-tuner update --yes`.

If you prefer not to run a remote script from `main`, obtain the script and public key through an independent trusted channel and run `sudo bash install.sh v0.2.1 /path/to/trusted.pem` locally.

### 2. Inspect the host (read-only)

These commands never modify files or kernel state:

```sh
ocserv-tuner status
ocserv-tuner diagnose --quick
```

Drop `--quick` to run the default 20-second sampling window for CPU, TCP retransmission, and softnet drop deltas.

### 3. Preview a tuning plan

Pass your link bandwidth, typical RTT, and expected concurrent clients to see current values, recommended targets, and estimated memory cost:

```sh
ocserv-tuner plan --mode balanced --bandwidth 500Mbps --rtt 160ms --clients 20
```

By default, `plan` only lists recommendations and leaves `operations` empty. Add two flags when you want to preview the exact operations that will run:

- `--recommended`: promote budget-safe recommendations into executable operations.
- `--dedicated-host`: allow host-wide `sysctl` changes (omit this on shared hosts if you only want to tune `ocserv`).

```sh
ocserv-tuner plan --mode balanced --bandwidth 500Mbps --rtt 160ms --clients 20 --dedicated-host --recommended
```

### 4. Apply and confirm

> [!WARNING]
> Before running a live `apply`, keep an SSH or console path outside the VPN. For custom service names or multiple instances, follow [Recovery](docs/recovery.md#准备恢复保护) to add the startup check to each target instance.

```sh
sudo ocserv-tuner apply --mode balanced --bandwidth 500Mbps --rtt 160ms --clients 20 \
  --dedicated-host --recommended --alternate-access --yes
```

`apply` reloads `ocserv` without restarting active sessions and arms a 120-second rollback timer (exit code `16` means awaiting confirmation). Once you verify connectivity, confirm the transaction to persist `/etc/sysctl.d/90-ocserv-tuner.conf` and save the baseline snapshot:

```sh
sudo ocserv-tuner transaction status --json
sudo ocserv-tuner confirm <tx-id>
```

To undo at any time during the window, run `sudo ocserv-tuner rollback`. If your connection drops, the timer reverts automatically.

> [!TIP]
> Add `--temporary` to try changes without persisting them. Temporary trials cannot be confirmed and always revert on rollback or timer expiry.

## Command Reference

| Group | Commands | What they do |
| --- | --- | --- |
| Inspect | `status`, `diagnose` | Check host, interfaces, and `ocserv` state (`--quick`, `--watch`, `--module`, `--check dtls`, `--format`, `--redact`) |
| Plan & Apply | `plan`, `apply` | Compute or apply tuning (`--mode`, `--recommended`, `--dedicated-host`, `--set`, `--exclude`, `--policy`, `--dry-run`, `--temporary`) |
| Transactions | `confirm`, `rollback`, `restore`, `recover`, `transaction`, `snapshot`, `history`, `drift` | Confirm, extend, revert, restore baseline, inspect snapshots, and check drift (supports leading or trailing `--json`) |
| Maintenance | `version`, `update`, `uninstall` | Print version, verify and self-update, or uninstall the CLI (keeps `ocserv`, accounts, and confirmed tuning) |

## Further Reading

- [Tuning Guide](docs/tuning.md) (zh-CN): modes, managed parameters, memory budgets, per-user `no-udp` + BBR, and offline replay.
- [Recovery](docs/recovery.md) (zh-CN): systemd recovery units, transaction lifecycle, troubleshooting, and exit codes.
- [Managed transactions](docs/managed.md) (zh-CN): v0.3.0 candidate CLI for approval digests, request UUIDs, recovery and redacted receipts. Installation grants no remote write access.
- [Maintaining](MAINTAINING.md) (zh-CN): building from source, checks, packaging, and release steps.

## Build from Source

Install Make and the Go version specified in [go.mod](go.mod):

```sh
make check
make build
```

The binary is written to `build/ocserv-tuner`. Cross-compile for ARM64 with `make build GOARCH=arm64`. Licensed under [Apache-2.0](LICENSE).
