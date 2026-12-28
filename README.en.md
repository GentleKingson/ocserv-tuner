# ocserv-tuner

[中文](README.md) · [Download the latest release](https://github.com/GentleKingson/ocserv-tuner/releases/latest) · [VPN benchmarks](docs/benchmark.md) · [Recovery](docs/recovery.md) · [Apache-2.0](LICENSE)

ocserv-tuner is a command-line tool for OpenConnect VPN servers. Use it to install or upgrade ocserv, inspect Linux network settings, and compare throughput and latency with the companion benchmark client.

## Already running ocserv?

Run these commands on the server to check its configuration and preview suggested changes. Neither command modifies the system.

```sh
ocserv-tuner diagnose --quick
ocserv-tuner plan --mode balanced
```

See [tuning options](docs/tuning.md) for other modes. Before applying changes, configure the [recovery service](docs/recovery.md) and keep a console or SSH session that works without the VPN.

## Install the CLI

The server runs on Debian 12/13 and Ubuntu 22.04/24.04/26.04 (x64 and ARM64). The benchmark client runs on Linux and macOS (x64 and ARM64) and Windows x64.

Obtain the [installer](scripts/install.sh) and Ed25519 public key through an independent trusted channel. Replace `vX.Y.Z` with the release tag and supply the path to your public key:

```sh
sudo bash scripts/install.sh vX.Y.Z /path/to/trusted.pem
```

The script downloads and verifies the build for your architecture. It installs only `ocserv-tuner`. To update the CLI, run `sudo ocserv-tuner update --check`, then `sudo ocserv-tuner update --yes`.

## Install or upgrade ocserv

```sh
sudo ocserv-tuner install
```

The wizard uses [ocserv-pkg](https://github.com/GentleKingson/ocserv-pkg) by default. Add `--source apt` to use your distribution's repositories. If ocserv is already installed, the wizard only lists affected settings by default. You manage forwarding, NAT and firewall rules separately.

Use `upgrade` for ocserv and `update` for the CLI. Check for packages first. Run the second command only when you can restart the VPN:

```sh
sudo ocserv-tuner upgrade --check
sudo ocserv-tuner upgrade --allow-restart --yes
```

<details>
<summary>Offline installs, authentication and existing servers</summary>

- Install dependencies before going offline. Only use trusted packages: their maintainer scripts run as root.

  ```sh
  sudo ocserv-tuner install --file /srv/ocserv.deb --trust-local --offline --yes
  ```

- With the default `plain` authentication, `--account` sets the first username and `ocpasswd` prompts for the password. Existing account files are preserved.
- With certificate authentication, `--ca` sets the client CA. Server verification uses system roots unless you specify `--server-ca`. Other modes accept `--ca` for the server CA.
- Missing domain, certificate or DNS settings leave the installation in `CONFIG_PENDING`. Supply them with `install --resume`. Use `--start` to start the service and `--enable` to start it at boot. To retry activation, repeat the original flags with `--yes`.
- Save an existing configuration with `install --manage --service ocserv.service --yes`. Upgrades keep the current package source. Preview a switch with `migrate --to ocserv-pkg --dry-run`. For local packages, supply `--file` and `--trust-local` again.
- `uninstall --yes` keeps ocserv, accounts, configuration and confirmed tuning changes. Check for services that still need the CLI before removing it.

</details>

## Server-side autotuning (experimental)

Autotuning is off by default. The server uses live traffic to decide which tunnels to limit. It requires no speed tests, bandwidth settings or client changes. Preview decisions without changing queues:

```sh
sudo ocserv-tuner autotune observe --watch 8s
```

Try automatic limits only in an isolated environment. Starting [ocserv-tuner-autotune.service](packaging/systemd/ocserv-tuner-autotune.service) authorizes queue changes. Keep the access checks in your ocserv `connect-script`. Run `exec /usr/local/sbin/ocserv-tuner autotune connect` as the last step only after the script allows the connection. The service tries to install CAKE on new tunnels and only observes tunnels it hasn't prepared.

Run `sudo ocserv-tuner autotune status` to check the current settings. Stopping the service removes its limits and leaves the CAKE queues in place.

## Build from source

Install Make and the Go version specified in [go.mod](go.mod), then run:

```sh
make check
make build clients
```

Find the binaries in `build/`. Use `make build GOARCH=arm64` to cross-compile the Linux server for ARM64. See [Maintaining](MAINTAINING.md) for packaging and signing.
