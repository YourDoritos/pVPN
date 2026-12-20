# pVPN

A fast, lightweight **Proton VPN client for Linux** with a terminal UI. Written in Go.

Daemon-based architecture — the VPN stays connected when you close the TUI. Works with **NetworkManager**, **systemd-networkd + iwd**, or bare setups — auto-detects your network stack.

Unlike the official Proton VPN Linux app, pVPN:
- **Doesn't require NetworkManager** — works on any network setup
- **Supports Stealth protocol** (WireGuard-over-TLS) — bypasses DPI and firewalls
- **Runs as a lightweight daemon** — no Electron, no Python, just Go binaries

## Screenshots

<p align="center">
  <img src="assets/tui-grid.png" alt="pVPN TUI — Status, Servers, Settings, Login"/>
</p>

Everything the TUI does is also scriptable via `pvpnctl` — useful for
waybar, tmux status bars, cron jobs, or just CI smoke tests:

```console
$ pvpnctl status
Status:   Connected
Server:   DE#905
Country:  DE
IP:       194.126.177.218
Protocol: stealth
Duration: 1h 23m 4s
Upload:   128.4 MB
Download: 2.1 GB

$ pvpnctl servers DE | head -5
NAME           CC   LOAD  FEATURES
--------------------------------------------------
DE#1           DE     22%  P2P,Stream
DE#2           DE     31%  P2P
DE#905         DE     47%  P2P,Stream
```

## Features

- Daemon + client architecture (VPN persists when TUI closes)
- Stealth protocol (WireGuard-over-TLS, bypasses DPI/firewalls)
- Smart protocol selection (auto-detect best protocol/port)
- Secure Core multi-hop (route through CH/IS/SE before exit)
- Server filters (Tor, Streaming, P2P, Secure Core toggles)
- Port forwarding with automatic renewal (NAT-PMP)
- Custom DNS (override Proton DNS via config)
- SRP authentication with 2FA
- Session persists across restarts (no re-login)
- Kill switch (nftables)
- NetShield (ad/tracker/malware blocking)
- VPN Accelerator, Moderate NAT
- IPv6 leak prevention

## Requirements

**Required:**

- Linux kernel 5.6+ (WireGuard is built-in; older kernels need the
  `wireguard` module loaded — pVPN talks to it via netlink/`wgctrl`,
  no `wg-quick` binary needed)
- `systemd` (for the bundled daemon unit)
- `x86_64` or `aarch64` (prebuilt binaries; other architectures can
  [build from source](#build-from-source))
- A Proton VPN account (Plus or higher unlocks the full server list)

**Required only for specific features:**

- `nftables` (`nft` binary) — only if the kill switch is enabled
- A paid Proton plan with NAT-PMP — only for port forwarding

**DNS backend — any ONE of these is auto-detected at runtime:**

- NetworkManager (if running)
- `systemd-resolved` (if running)
- Direct `/etc/resolv.conf` management (fallback)

**NOT required** (unlike Proton's official Linux client):

- **NetworkManager** — pVPN works on NM-free setups: `systemd-networkd`,
  `netctl`, `dhcpcd`-only, `iwd`-only, bare-metal servers, LXC containers,
  etc. The official Proton app hard-requires NetworkManager; pVPN
  auto-detects whichever stack is present and picks the right backend.
- **Python, Electron, or any GUI stack** — pure Go binaries, ~15 MB total
- **`wg-quick` / `wireguard-tools` userspace** — the kernel interface
  is managed via netlink directly

The daemon runs as `root` with `CAP_NET_ADMIN` to create the WireGuard
interface, set routes, and manage nftables rules. The TUI and CLI run
as your user and talk to the daemon over a Unix socket guarded by the
`pvpn` group.

## Install

### One-liner (any Linux distro)

```bash
curl -fsSL https://raw.githubusercontent.com/FrostCalibr/pVPN/main/install.sh | sudo bash
```

This fetches the latest prebuilt binaries from the GitHub release, verifies
checksums, installs the systemd unit, and creates a `pvpn` group so you can
talk to the daemon without `sudo`. Your user is added to the group
automatically — open a new shell (or run `newgrp pvpn`) to pick it up.

Pin a specific version:

```bash
PVPN_VERSION=v0.2.0 curl -fsSL https://raw.githubusercontent.com/FrostCalibr/pVPN/main/install.sh | sudo -E bash
```

### AUR (Arch Linux)

```bash
yay -S pvpn-go
```

The daemon is enabled automatically and the `pvpn` group is created.

```bash
sudo usermod -aG pvpn $USER
# group changes do not apply to shells that are already open:
# open a new shell, or run: newgrp pvpn
pvpn
```

If `pvpn` exits with `permission denied` on `/etc/pvpn/config.toml`, the
group change has not taken effect in that shell yet.

> [!NOTE]
> The server list shows country flags as emoji. If they render as blank
> boxes, your terminal font has no flag coverage: install `noto-fonts-emoji`
> (or your distro's equivalent).

### NUR (Nix/NixOS)

First follow the setup instruction for the NUR [here](https://nur.nix-community.org/documentation/).

Then install using the NixOS module (recommended):
```nix
{
  imports = [
    inputs.nur.repos.claymorwan.nixosModules.pvpn
  ];

  programs.pvpn = {
    enable = true;
    # Add yourself to user in the pvpn group
    users = [
      "<username>"
    ];
  };
}
```

Alternatively, you can also add it to your package list (you will need to create and add yourself to the group manually):

```nix
{
  environment.systemPackages = with pkgs; [
    nur.repos.claymorwan.pvpn
  ];
}
```
> [!NOTE]
> Report Nix related issues [here](https://github.com/claymorwan/nurpkgs).

### Build from source

Requires Go 1.26+ (see `go.mod`).

`make install` installs the same file set as `install.sh` (all three
binaries plus `pvpnd.service`, `pvpn-preboot-killswitch.service`, and
the systemd-time-wait-sync drop-in) but deliberately does not enable
anything or create the group — those steps are yours:

```bash
git clone https://github.com/FrostCalibr/pVPN.git
cd pVPN
sudo make install
sudo groupadd -r pvpn   # unprivileged IPC access
sudo usermod -aG pvpn $USER
sudo systemctl daemon-reload
sudo systemctl enable pvpn-preboot-killswitch.service  # self-gates on killswitch.state
sudo systemctl enable --now pvpnd
# open a new shell (or: newgrp pvpn)
pvpn
```

### Uninstall

```bash
# One-liner (preserves /etc/pvpn and /var/lib/pvpn by default; add
# --purge to wipe on-disk state too). Both modes lift live kernel
# state — kill switch table, policy rules/routes, pvpn0, DNS
# overrides, hardened sysctls — so uninstalling never leaves the
# host blackholed, even if the daemon was wedged.
curl -fsSL https://raw.githubusercontent.com/FrostCalibr/pVPN/main/uninstall.sh | sudo bash

# AUR
sudo pacman -Rns pvpn-go

# From source (removes binaries and all three systemd artifacts;
# on-disk config/data in /etc/pvpn and /var/lib/pvpn is preserved)
sudo make uninstall
```

## Build

```bash
make build
```

Produces three binaries: `pvpnd` (daemon), `pvpn` (TUI), `pvpnctl` (CLI).

## Usage

```bash
# Start daemon (if not using systemd)
sudo pvpnd

# Open TUI (no sudo needed)
pvpn

# CLI usage
pvpnctl connect fastest
pvpnctl status
pvpnctl disconnect
```

### Scripting (JSON output)

`pvpnctl` is designed to be consumed by scripts and status bars. Add
`--json` (`-j`) globally or after the command — both forms are equivalent:

```console
$ pvpnctl --json status
$ pvpnctl servers --json --country DE --limit 5
$ pvpnctl status --json | jq -r '.data.state'
```

Under `--json`, **stdout contains exactly one JSON document** for one-shot
commands (except `watch`, which streams NDJSON). Human-readable progress and
diagnostics go to stderr, and no ANSI colour is emitted. `--no-color` is
accepted and implied.

Every document uses the same envelope:

```json
{
  "schema_version": 1,
  "ok": true,
  "data": { }
}
```

`ok` reports whether the command itself succeeded — it does **not** mean the
VPN is connected. A failed command instead carries:

```json
{
  "schema_version": 1,
  "ok": false,
  "error": { "code": "not_authenticated", "message": "not authenticated" }
}
```

Missing optional values are always emitted as `null` (never as an empty
string, and never by omitting the key). Counters such as `rx_bytes` default
to `0`. Arrays are always arrays, never `null`.

#### Exit codes

| Code | Meaning |
|------|---------|
| `0` | Command succeeded. `Disconnected`, `Connecting`, and `not_authenticated` are valid status *data*, not failures. |
| `1` | Runtime failure (`connect_failed`, `disconnect_failed`, `no_servers`, …) |
| `2` | Usage error (`invalid_params`, `unknown_command`, bad flags) |
| `3` | Daemon unreachable or the IPC connection was lost (`daemon_unavailable`) |
| `4` | Login required (`not_authenticated`, `login_required`, `two_fa_required`) |

Stable `error.code` values: `daemon_unavailable`, `not_authenticated`,
`login_required`, `two_fa_required`, `no_servers`, `connect_failed`,
`disconnect_failed`, `invalid_params`, `unknown_command`, `runtime_error`.
Branch on `code`, never on the human-readable `message`.

#### `status --json`

```json
{
  "schema_version": 1,
  "ok": true,
  "data": {
    "state": "Connected",
    "server": "DE#905",
    "server_ip": "194.126.177.218",
    "country": "DE",
    "entry_country": null,
    "city": "Frankfurt",
    "protocol": "wireguard",
    "duration_sec": 4984,
    "connected_at": "2026-01-02T03:04:05Z",
    "rx_bytes": 2252341248,
    "tx_bytes": 134637158,
    "handshake_epoch": 1767323045,
    "forwarded_port": null,
    "forwarded_proto": null,
    "plan_name": "Proton Unlimited",
    "username": "user@example.com",
    "last_error": null,
    "retry_pending": false,
    "retry_in_sec": 0,
    "blocked_by_killswitch": false
  }
}
```

`state` is one of `Connected`, `Connecting`, `Reconnecting`, `Disconnecting`,
`Disconnected`, `Error`, or `not_authenticated`. `duration_sec` is numeric,
traffic counters are integers, and `last_error` is set when `state` is
`Error` (including a failed background connect or disconnect). Older daemons
that do not send `connected_at` are handled by deriving an approximate value
from `duration_sec`.

Three additive fields expose the daemon's auto-connect supervisor and
kill-switch hold (older daemons report `false`/`0`):
`retry_pending` is true while a failed auto-connect is owed a retry
(`retry_in_sec` is the approximate wait), and `blocked_by_killswitch`
is true while the kill switch is engaged with no tunnel up — i.e.
plain traffic is being held until the tunnel connects. That is the
wedged-boot state (and is now also auto-repaired: see the supervisor
behavior under `emergency` below). A plain `disconnect` lifts it
immediately at any time.

#### `servers --json`

```console
$ pvpnctl servers --json --country DE --limit 2
```

```json
{
  "schema_version": 1,
  "ok": true,
  "data": {
    "servers": [
      {
        "name": "DE#1",
        "country": "DE",
        "city": "Berlin",
        "load": 22,
        "tier": 0,
        "features_mask": 12,
        "features": ["p2p", "streaming"],
        "online": true
      }
    ],
    "count": 1,
    "total": 1
  }
}
```

Filtering options: `--online-only` (default), `--all` (include offline),
`--country <CC>` (or a positional country), `--limit <N>`, and feature
filters `--p2p`, `--tor`, `--streaming`, `--secure-core`. With `--summary`,
the result groups servers by country:

```json
{
  "schema_version": 1,
  "ok": true,
  "data": {
    "countries": [
      { "code": "DE", "count": 12, "best_load": 22, "best_server": "DE#1", "cities": ["Berlin", "Frankfurt"] }
    ],
    "count": 1,
    "total_servers": 12
  }
}
```

`features_mask` is Proton's raw bitmask; `features` decodes it into stable
names (`secure_core`=1, `tor`=2, `p2p`=4, `streaming`=8, `ipv6`=16). Clients
should prefer `features` and may keep the mask for forward compatibility.

#### `connect` / `disconnect`

`connect` returns as soon as the daemon **accepts** the request; it does not
wait for the tunnel. The acknowledgement is:

```json
{
  "schema_version": 1,
  "ok": true,
  "data": {
    "action": "connect",
    "state": "Connecting",
    "server": "DE#1",
    "country": "DE",
    "entry_country": null,
    "protocol": "wireguard"
  }
}
```

Poll `status --json` (or run `watch --json`) until `state` becomes
`Connected` or `Error`. A failed background connect surfaces as state
`Error` with `last_error`; it is not reported by the original `connect` call.
`disconnect` processes the teardown before replying and returns
`{"action":"disconnect","state":"Disconnected"}`.

#### `watch --json`

Streams one JSON object per line (NDJSON), prefixed by a `type`:

```console
$ pvpnctl watch --json | jq -c 'select(.type == "status") | .data.state'
{"schema_version":1,"type":"status","data":{...}}
{"schema_version":1,"type":"stats","data":{"rx_bytes":123,"tx_bytes":456,"handshake_epoch":1767323045}}
```

The stream starts with the current status (and stats while connected). A lost
daemon connection exits `3`; `Ctrl+C` / `SIGTERM` exits `0`. Because the
stream is NDJSON, no one-shot error envelope is printed after it starts.

#### `version` and `daemon`

`version --json` works without a running daemon and reports `daemon_version`
as `null` and `daemon_reachable: false`. `daemon --json` is a reachability
probe: it exits `0` with `reachable: false` when the daemon is down, rather
than treating that as a command failure.

#### Emergency bypass: `emergency` and `doctor`

If the kill switch has blackholed the host — for example, the preboot kill
switch loaded at boot and then auto-connect kept failing (Wi-Fi not yet
associated, clock not yet synced, Proton's API addresses rotated), so no
tunnel ever came up — recover plain internet access with:

```console
$ sudo pvpnctl emergency
```

This removes the `pvpn0` interface, the fwmark policy routes/rules (routing
table `51820`, priorities 9999/10000), the `inet pvpn_killswitch` nftables
table, hardened sysctls (restored from the persisted originals in
`/var/lib/pvpn/sysctl-originals.json`), DNS overrides under **every**
backend, and the persisted preboot state (`/var/lib/pvpn/killswitch.state`), so
the next boot does not reinstate the kill switch either. It works even when
the daemon is unreachable; a best-effort daemon disconnect is attempted
first. Traffic is unrestricted afterwards until you reconnect.

Plain `disconnect` also lifts orphaned state now: when no tunnel is live
but a preboot/runtime kill switch table is loaded, disconnect (like
`logout`, and like stopping the service) removes it instead of reporting a
clean `Disconnected` while the host stays blackholed.

Before reaching for either, the auto-connect supervisor should already be
handling the boot race on its own: the first attempt waits until a default
route actually exists (not just until `network-online.target`), and a
failed attempt — session validation, certificate request, handshake — is
retried indefinitely with exponential backoff (30s doubling to 5m, honoring
Proton's `Retry-After`) until it succeeds, you disconnect/log out, or the
failure is permanent (dead session). `status --json` reports
`retry_pending`/`retry_in_sec`/`blocked_by_killswitch` while this is in
flight. A background reconciler additionally repairs drift between the
configured kill switch and the kernel every 30s (e.g. reinstalling the
table if a firewall reload flushed it under a live tunnel, or removing an
orphan with no tunnel and no pending connect).

To *see* everything pVPN is holding on the host, without changing
anything:

```console
$ pvpnctl doctor          # read-only inventory; works with the daemon down
$ sudo pvpnctl doctor --fix   # same inventory, then emergency cleanup
```

`doctor` reports the kill switch table, preboot flag/rules, `pvpn0`,
policy rules and VPN-table routes, DNS state under all backends
(direct backup, NetworkManager snippet), current hardened sysctls, and
the pinned API IPs on disk.

Manual equivalent (note the exact table name — it is `pvpn_killswitch`, not
`pvpn`):

```bash
sudo systemctl stop pvpnd   # first, or the daemon's monitor/reconnect recreates the rules
sudo nft delete table inet pvpn_killswitch
sudo rm -f /var/lib/pvpn/killswitch.state
sudo ip rule del priority 9999 2>/dev/null; sudo ip rule del priority 10000 2>/dev/null
sudo ip route flush table 51820 2>/dev/null
sudo ip link del pvpn0 2>/dev/null
sudo resolvectl revert pvpn0 2>/dev/null   # if systemd-resolved owns DNS
```

#### `profiles --json`

`profiles` reads and writes the local config, so it works without a running
daemon. `profiles list --json` returns the default name and every saved
profile:

```json
{
  "schema_version": 1,
  "ok": true,
  "data": {
    "default_profile": "work",
    "profiles": [
      {
        "name": "work",
        "default": true,
        "protocol": "stealth",
        "country": "NO",
        "countries": [],
        "preferred_countries": ["NO", "SE"],
        "killswitch": true,
        "reconnect": null,
        "netshield": 2,
        "vpn_accelerator": null,
        "moderate_nat": null,
        "port_forwarding": null,
        "custom_dns": [],
        "filters": {
          "country": null,
          "min_tier": 0,
          "max_tier": 0,
          "features": 0,
          "exclude_features": 0,
          "online_only": false,
          "free_only": false,
          "secure_core": false,
          "p2p": true,
          "tor": false,
          "streaming": false,
          "search_query": null,
          "exclude_name": null
        }
      }
    ],
    "count": 1
  }
}
```

`profiles add`, `profiles remove`, `profiles set-default`, and
`profiles clear-default` return
`{"action":"profiles_*","profile":...,"default_profile":...}`, with the same
explicit-`null` convention for absent values.

#### Custom templates

For output that matches an existing status bar or format exactly, use
`--template` (Go `text/template`). It receives `.SchemaVersion`, `.Command`,
`.Data`, and `.Now`, plus helpers `json`, `duration`, `bytes`, `join`,
`upper`, `lower`, `trim`, and `default`:

```console
$ pvpnctl status --template '{{.Data.State}} {{.Data.Server}} ↓{{bytes .Data.RxBytes}}'
Connected DE#905 ↓2.1 GB

$ pvpnctl servers --template '{{range .Data.Servers}}{{.Name}} {{.Load}}%
{{end}}' --limit 5
```

Templates are mutually exclusive with `--json`. With `watch`, `.Command` is
the event type (`status` or `stats`), so branch on it:

```console
$ pvpnctl watch --template '{{if eq .Command "status"}}status {{.Data.State}}{{else}}stats {{.Data.RxBytes}}{{end}}'
status Connected
stats 469717472
```

The legacy `--format waybar` remains available for waybar and is separate
from the versioned JSON contract.

On first launch the TUI shows a login screen. After login, your session is saved and you go straight to the server list.

### Keybindings

| Key | Action |
|-----|--------|
| `1` | Status tab |
| `2` | Servers tab |
| `3` | Settings tab |
| `Enter` | Select server / connect |
| `d` | Disconnect |
| `/` | Search servers |
| `t` | Toggle Tor filter |
| `s` | Toggle Streaming filter |
| `p` | Toggle P2P filter |
| `c` | Toggle Secure Core filter |
| `Esc` | Back |
| `Ctrl+C` | Quit |

### Settings

Toggle features from the settings tab -- changes apply on next connection:

- **Kill Switch** -- block all traffic if VPN drops
- **VPN Accelerator** -- split TCP for faster throughput
- **Moderate NAT** -- deterministic NAT (useful for gaming/P2P)
- **Port Forwarding** -- get an inbound port (displayed in status tab)
- **NetShield** -- block malware, ads, and trackers at DNS level
- **Language** -- English, German (Deutsch) or French (Français). By default the TUI follows your system locale (`LANG`, `LC_MESSAGES`, ...); pick a language here to override it. Want pVPN in your language? See [internal/i18n/locales](internal/i18n/locales/README.md): it's one file to translate.

Custom DNS can be set from the Settings tab in the TUI (select the **DNS** row, press Enter, type your servers), or edited directly in `/etc/pvpn/config.toml`:

```toml
[dns]
custom_dns = ["1.1.1.1", "8.8.8.8"]
```

Note: Custom DNS bypasses NetShield ad/tracker blocking.

## How it works

`pvpnd` runs as a systemd service and owns the VPN connection (WireGuard interface, routes, DNS, kill switch, certificate rotation, reconnection). `pvpn` (TUI) and `pvpnctl` (CLI) are unprivileged clients that communicate with the daemon via Unix socket IPC at `/run/pvpn/pvpn.sock`.

1. Authenticates via Proton's SRP protocol
2. Fetches server list and certificates
3. Creates a WireGuard interface (`pvpn0`) via netlink
4. Sets up fwmark-based policy routing (all traffic through tunnel)
5. Connects Local Agent via mTLS to negotiate features
6. Switches DNS to Proton's resolver (or custom DNS if configured)
7. On disconnect: tears everything down in reverse order

## Config

Stored in `~/.config/pvpn/config.toml` (respects `SUDO_USER` for the real home directory).
Session data in `~/.local/share/pvpn/session.enc` (encrypted with machine-id derived key).

## Android

A lightweight Android client lives in [`android/`](android/README.md): a
single-screen Kotlin/Compose app that reuses this repo's Go Proton API
core (`internal/api`) through a gomobile bridge
(`android/mobilebridge/`) and tunnels with a wireguard-go device
inside that same Go library (one Go runtime — see
`android/mobilebridge/tunnel.go`). It is built for **free accounts** (Tier-0
servers only, no paid certificate features). Plain WireGuard for now —
no Stealth or Local Agent yet. Build steps, architecture, and
verification status are in [`android/README.md`](android/README.md).

## Repository layout

| Path | What |
|---|---|
| `cmd/pvpnd`, `cmd/pvpn`, `cmd/pvpnctl` | Linux daemon, TUI, CLI (built by `make build`) |
| `internal/` | Shared Go core: Proton API, VPN, daemon, TUI, IPC, Stealth |
| `android/mobilebridge/` | gomobile facade over `internal/api` for Android |
| `android/app/` | Kotlin Android app (Gradle) |
| `dist/` | systemd units, PKGBUILD (referenced by Makefile/installers/CI) |
| `tools/screenshot/` | README screenshot generator (`make screenshots`) |
| `assets/`, `docs/` | README images, project spec |

## License

GPL-3.0 -- required by ProtonVPN/go-vpn-lib dependency.
