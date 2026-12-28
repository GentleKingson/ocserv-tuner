# ocserv-tuner

[中文](README.md) · [v0.1.2 release notes (Chinese)](docs/v0.1.2.md) · [v0.1.1 release notes (Chinese)](docs/v0.1.1.md) · [v0.1.0 release notes (Chinese)](docs/v0.1.0.md) · [Apache-2.0 license](LICENSE)

Inspect ocserv and Linux networking, preview tuning changes, and compare VPN measurements. The server targets Debian 12/13 and Ubuntu 22.04/24.04/26.04 on x64 and ARM64. Clients support Linux and macOS on x64 and ARM64, and Windows on x64.

## Quick start

Use the Go version in go.mod and Make. `make build` builds the Linux server for the host architecture by default. Use `make build GOARCH=arm64` to cross-compile for ARM64. Run the last two commands on Linux x64 or ARM64.

```sh
make check
make build clients
build/ocserv-tuner diagnose --quick
build/ocserv-tuner plan --mode balanced
```

For signed releases, obtain the installation script and Ed25519 public key through an independent trusted channel. Run `sudo bash scripts/install.sh vX.Y.Z /path/to/trusted.pem`. This installs the CLI only. Set up the [recovery units](docs/recovery.md) before making tuning changes. Keep a separate SSH session or console available.

## Server-side autotuning (experimental)

Autotuning is off by default. The server uses existing traffic to decide which tunnels to limit. It doesn't run speed tests or require a bandwidth setting. Preview decisions on the ocserv host without changing any queues:

```sh
sudo ocserv-tuner autotune observe --watch 8s
```

Try automatic rate limits only in an isolated environment. Starting [ocserv-tuner-autotune.service](packaging/systemd/ocserv-tuner-autotune.service) authorizes queue changes. Keep the access checks in your ocserv `connect-script`. Run `exec /usr/local/sbin/ocserv-tuner autotune connect` as the last step only after the script allows the connection. The service tries to install CAKE on each new tunnel and only observes tunnels it hasn't prepared.

Run `sudo ocserv-tuner autotune status` to check the current settings. Stopping the service removes its rate limits and leaves the CAKE queues in place.

## Install and maintain ocserv

Run `sudo ocserv-tuner install` for the quick wizard or add --advanced for port and IPv6 prompts. The default channel uses [ocserv-pkg](https://github.com/GentleKingson/ocserv-pkg) with checksums from the same tag. Use --source apt for the distribution candidate. The CLI uses existing repositories and indexes.

```sh
sudo ocserv-tuner install --version 1.6.1 --dry-run
sudo ocserv-tuner install --file /srv/ocserv.deb --trust-local --offline --yes
sudo ocserv-tuner install --resume --domain vpn.example.org --cert /etc/vpn/fullchain.pem --key /etc/vpn/key.pem --auth pam --dns 10.1.0.53 --routes 10.1.0.0/16 --start --yes
```

Choose the appropriate entry point. Offline installs require dependencies in advance. Trust local packages only after reviewing their origin and maintainer scripts. Missing inputs leave the service stopped. With plain authentication, --account supplies the first username and ocpasswd reads the password from the terminal. With certificate authentication, --ca sets the client CA. Server verification uses system roots unless --server-ca is supplied. Other modes accept --ca for the server. To resume interrupted activation, repeat --start or --enable with install --resume --yes. --enable authorizes autostart separately. Verify the intended network with a real VPN client before asserting --network-verified. Forwarding, firewall and NAT remain administrator responsibilities.

Existing installations default to observation. Use install --manage --service ocserv.service --yes to save a selected baseline. Use upgrade --check, upgrade --download-only or migrate --to ocserv-pkg --dry-run for review. Package changes require --yes and --allow-restart. Keep the existing channel unless explicitly migrating. Use update --check for signed CLI releases. Uninstall retains ocserv and its data. Review [maintenance](MAINTAINING.md), [recovery](docs/recovery.md), [tuning](docs/tuning.md) and [benchmarking](docs/benchmark.md) before operating a live host.
