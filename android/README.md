# pVPN for Android (light client)

A lightweight Android client for Proton VPN that reuses pVPN's proven Go
Proton-API core instead of reimplementing SRP authentication and
certificate handling. Built for **free accounts**: it only ever lists
and connects to Tier-0 (free) servers.

## Architecture

```
Kotlin UI (Compose, single screen)
  login ──► gomobile bridge (android/mobilebridge/, JSON in/out)
              └─► internal/api  (SRP auth + 2FA, /vpn/v2 account info,
                                 /vpn/v1/logicals, /vpn/v1/certificate)
  connect ─► WireGuard params from the bridge ─► PvService (VpnService)
                    establishes the TUN, passes its fd to Go
              └─► wireguard-go device INSIDE the same Go library
                    (android/mobilebridge/tunnel.go), UDP sockets
                    protect()ed by PvService via fds peeked from Go
```

The tunnel deliberately does **not** use `com.wireguard.android:tunnel`:
that library's `libwg-go.so` is a second Go runtime whose exported
cgo/runtime symbols (`crosscall2`, `x_cgo_*`, …) collide with
gomobile's `libgojni.so` in one process — verified on emulator:
`wgTurnOn` segfaults immediately after TUN establishment. Building
the device into the bridge library (one runtime — the same approach
Proton's own app takes) avoids the clash and keeps Stealth (custom
TLS bind) available in the same place later.

What is reused from the Linux client, unchanged:

- `internal/api` — SRP login/2FA (`auth.go`), token refresh with
  single-flight rotation (`client.go`), account tier (`types.go`),
  server filtering by tier (`servers.go`), certificate requests
  (`certificate.go`). This package already cross-compiles to
  `android/arm64` with no changes; the only Linux-flavoured file is
  `session.go`'s legacy `/etc/machine-id` migration path, which the
  bridge never calls.
- Free-tier rule: servers with `EffectiveTier() > MaxTier` are filtered
  out (`internal/api/servers.go`). A free account has `MaxTier == 0`, so
  only Tier-0 servers are visible. `ConnectConfig` re-checks this before
  handing out keys, and certificates request **no paid features**
  (NetShield 0, no VPN Accelerator/SplitTCP, no port forwarding).

What is replaced (the Linux mechanisms have no Android equivalent):

| Linux (`pvpnd`) | Android |
|---|---|
| Kernel WireGuard via netlink/`wgctrl` (root) | Userspace wireguard-go device in the Go bridge, fed by a `VpnService` fd (`PvService`) |
| systemd/NetworkManager DNS + routes | `VpnService.Builder` in `PvService` (address `10.2.0.2/32`, Proton DNS `10.2.0.1`, full-tunnel route, MTU 1420) |
| nftables kill switch | `Builder.setBlocking(true)` in `PvService` |
| Unix-socket daemon IPC | In-process gomobile calls; session persisted encrypted |

Session storage: the bridge returns the session JSON
(access/refresh tokens); the app stores it AES-256-GCM-encrypted with a
key in the Android Keystore (`SecureStore.kt`). `allowBackup="false"`
keeps it out of cloud backups.

## Build

Prerequisites: Go, Android SDK (platform 35 + NDK), JDK 17+.

```bash
# 1. Go core -> AAR (one-time gomobile setup, then per source change)
go install golang.org/x/mobile/cmd/gomobile@latest
go install golang.org/x/mobile/cmd/gobind@latest
gomobile init
./android/build-aar.sh            # writes android/app/libs/pvpncore.aar

# 2. APKs (one per ABI, no universal APK; measured: ~34 MB debug,
#    ~16 MB release-unsigned per ABI)
cd android
./gradlew :app:assembleDebug
#    app/build/outputs/apk/debug/app-arm64-v8a-debug.apk  (phones)
#    app/build/outputs/apk/debug/app-x86_64-debug.apk    (emulators)
adb install app/build/outputs/apk/debug/app-arm64-v8a-debug.apk
```

Rebuild the AAR whenever `internal/api` or `android/mobilebridge/` changes.
The `go.mod` carries a `gobind` tool directive (required by gomobile);
`go mod tidy` keeps it. The Linux binaries are unaffected — verify with
`go test ./...` in the repo root.

## MVP scope & limitations

Implemented:

- SRP login + optional TOTP 2FA, session persistence + auto-refresh
- Free-server list (Tier 0, online, best score first), server tap → connect
- Plain WireGuard/UDP (port 51820), Proton DNS, full tunnel, disconnect/logout
- Per-ABI APKs (no universal APK); arm64 release APK ≈ 16 MB

Not yet (deliberately deferred):

- **Stealth (WireGuard-over-TLS)** — the tunnel currently speaks
  plain WireGuard only (stdlib UDP bind in `tunnel.go`). Stealth needs
  a custom TLS bind — the Linux implementation in `internal/stealth/`
  is the reference, and the single-library tunnel makes it a drop-in
  bind swap when tackled.
- **Local Agent** (post-connect mTLS feature negotiation on
  `10.2.0.1:65432`) — features are requested at certificate time
  instead, all paid ones off. Fine for free; revisit if Proton jails
  connections that never negotiate.
- Port forwarding, NetShield, Secure Core, split tunnelling — paid
  features / out of scope for the free MVP.
- Certificate reuse across app restarts (a fresh cert is minted per
  process; reused within a process while valid).

## Verification status

- Go bridge: unit-tested (`android/mobilebridge/pvpnmobile_test.go`) —
  free account sees only Tier-0 servers, paid server connect is
  refused before any certificate request, cert features are all-off,
  cached cert is reused.
- AAR + APKs build; emulator launch verified (login screen renders,
  no crashes).
- Live API reached from the app: a fake login completes the SRP
  param/proof exchange and returns the server's semantic error
  (`2001 Invalid username`). This required bumping the shared
  `x-pm-appversion`/User-Agent pair to `linux-vpn@6.0.0` — the
  previously pinned `4.19.0` is below Proton's current floor
  (verified live 2026-12-10: `5.1.0` rejected, `5.2.0` accepted when
  both headers are bumped together). `android-vpn@*` auth/info
  attempts are answered `401` by the API, so the bridge deliberately
  uses the linux-vpn pair; see `android/mobilebridge/pvpnmobile.go`.
- **Live free account verified end-to-end on emulator (2026-12-10)**:
  real login (no 2FA on that account), Tier-0 list, certificate
  granted with all-features-off request, tunnel established to a
  CA-FREE server, and traffic confirmed exiting at that server's
  Proton Vancouver IP (ipify + geolocation: `PV-SL-HOSTED-Vancouver`),
  reverting to the host IP after disconnect. This test also caught
  and fixed two bugs: the two-Go-runtime crash above, and Disconnect
  not stopping the system-bound `VpnService` (now driven from inside
  the service via an ACTION_STOP intent). Remaining parity work:
  Stealth + Local Agent.

## License

GPL-3.0, same as the Linux client (the Go core pulls in
`ProtonVPN/go-vpn-lib`; `golang.zx2c4.com/wireguard` is MIT).
