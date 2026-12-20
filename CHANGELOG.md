# Changelog — fork divergence from upstream

Generated from the actual tree diff:

- **Base:** `origin/main` @ `5682e01` (YourDoritos/pVPN)
- **Head:** `profiles-ui` @ `8ffe340` (FrostCalibr/pVPN)
- **Diff:** 81 files changed, +10,451 / −949 (`git diff origin/main HEAD`)

Fork-only commits in the diff (9):

| Commit | Subject |
|---|---|
| `7dd2594` | security(session,killswitch): protect session key and make kill switch atomic |
| `121a486` | fix(ipc,daemon): bound IPC frames, isolate broadcast, serialize connect/disconnect |
| `fcb30e3` | fix(stealth,network): fix TLSBind races/transient latching and DNS fail-closed behavior |
| `130f837` | fix(vpn,tui,packaging): harden systemd/installer, cert lifecycle, v6 routes, and cleanup |
| `1d1f333` | feat(android,pvpnctl,daemon): add light Android client, scriptable pvpnctl JSON/profiles, and appversion floor bump |
| `20317be` | fix(android): single Go-runtime tunnel; live free-account connect verified |
| `09b638a` | feat(android): Proton-style UI revamp, friendly auth errors, profiles/settings/split-tunnel |
| `c82c260` | feat(daemon,vpn,pvpnctl): boot-race supervisor, emergency/doctor, fork packaging |
| `8ffe340` | chore: move Android client to sibling repo, finish profiles UI |

Note: the three Android commits' changes are **not** in this diff —
`8ffe340` moved `android/` out to the sibling `../pVPN-android`
repo, so the net tree diff vs upstream contains no `android/` files.

## Added

### Recovery / kill-switch safety
- `internal/daemon/supervisor_test.go`, supervisor in `daemon.go`:
  auto-connect retry supervisor (indefinite, 30s→5m backoff,
  `Retry-After` honored, default-route gate, permanent-failure stop).
- `cmd/pvpnctl/emergency.go` + `internal/vpn/emergency.go`:
  `pvpnctl emergency` full host-state teardown (daemon-independent).
- `cmd/pvpnctl/doctor.go` + `internal/vpn/doctor.go`:
  `pvpnctl doctor` read-only host-state inventory (`--fix` = emergency).
- `internal/network/cleanupall.go`: all-backend DNS revert
  (direct backup, NM conf.d snippet, resolved link).
- Persisted sysctl originals (`internal/vpn/sysctl.go` →
  `/var/lib/pvpn/sysctl-originals.json`) restorable after a crash.
- `internal/vpn/preboot.go`: `RestorePrebootKillSwitch()` for the reconciler.
- Daemon reconciler (in `daemon.go`): Timer-driven init retry +
  30s kill-switch drift repair.

### CLI / IPC surface
- `cmd/pvpnctl/output.go`, `cmd/pvpnctl/watch.go`,
  `cmd/pvpnctl/errors.go`: scriptable `pvpnctl` — versioned JSON
  envelope, exit codes, `watch` NDJSON, `--template`, waybar format.
- `cmd/pvpnctl/profiles.go`: `pvpnctl profiles` CRUD
  (add/remove/list/set-default/clear-default, `--json`).
- `internal/ipc/protocol.go`: `retry_pending`, `retry_in_sec`,
  `blocked_by_killswitch`, `profile` status fields; stable error
  codes (`Code*`); bounded IPC frames in `internal/ipc/client.go`.
- `internal/api/pinnedfallback_test.go` coverage + dialer fallback:
  dead pinned API IPs fall back to system DNS (`client.go`).

### Profiles
- `internal/config/profile.go`: named connection profiles
  (protocol/country/features/DNS/filters), `ApplyProfile`.
- TUI: Profile row + picker popup in Settings
  (`internal/tui/settings.go`, `profilepicker_test.go`);
  active profile shown in daemon status and TUI Status tab.

### Tests (new files in diff)
`cmd/pvpnctl/{cli,doctor,emergency,profiles}_test.go`,
`internal/api/{pinnedfallback,session}_test.go`,
`internal/daemon/{daemon_concurrency,disconnect_emergency,profile,status_json,supervisor}_test.go`,
`internal/ipc/client_test.go`, `internal/network/dns_test.go`,
`internal/stealth/tlsbind_test.go`,
`internal/tui/{autosave,profilepicker,settings}_test.go`,
`internal/vpn/{connection_callback,doctor_sysctl,emergency,killswitch_netns,localagent,routes_v6}_test.go`.

## Changed

- `internal/daemon/daemon.go`: connect/disconnect serialized
  (`connectMu`, generation + cancel); background connect acks;
  `Connecting`/`Error` status with `last_error`; settings reload
  on a private snapshot; orphan cleanup on disconnect/logout/
  stop/settings-off; login arms the supervisor.
- `internal/vpn/killswitch.go`: atomic replace in one
  `nft -f -` transaction (no fail-open window), preboot
  persistence with dir fsync, `VerifyKillSwitch` (output+forward
  drop chains), API-IP set refresh.
- `internal/vpn/connection.go`: kill switch installed before
  tunnel creation (Step 0), sysctl hardening lifecycle, cert
  reuse on reconnect, rate-limit-aware backoff with floor,
  `EnsureKillSwitch`, exported `HasDefaultRoute`; manual-connect
  90s route gate via upstream `WaitForDefaultRoute` (merged).
- `internal/vpn/routes.go`: fwmark policy routing at
  9999/10000 (TunnelVision mitigation), F-17 server throw route,
  IPv6 blackhole fail-closed, LAN snapshot/refresh.
- `internal/vpn/cleanup.go`: `ForceCleanup` preserves a flagged
  preboot table; `ReconcileKillSwitch` for config-disabled orphans.
- `internal/api/client.go`: rate-limit cooldown gate (no request
  sent while limited), single-flight token refresh, jittered
  backoff, pinned-host dialer; **merged upstream appversion
  self-heal** (`internal/api/appversion.go`: 5003 → discover →
  persist → retry once; `PVPN_APPVERSION` pins) replacing the
  fork's hard-coded version var. New `PinAppVersion` setter for
  embedders.
- `internal/api/session.go`: session store hardening (encrypted,
  machine-id key, root-only system paths).
- `internal/config/{config,paths}.go`: system paths
  (`/etc/pvpn`, `/var/lib/pvpn`), `UI.Language` (upstream i18n),
  profile fields; TUI settings auto-save on every change.
- `internal/network/{direct,nm,resolved,detect}.go`: DNS
  fail-closed — connect refuses unless DNS control is obtained;
  backend ownership guards.
- `internal/stealth/tlsbind.go`: TLSBind race/transient-latch fixes.
- `internal/tui/*`: i18n keys throughout (upstream locales,
  + fork `settings.help_autosave`, `settings.profile*`,
  `status.profile` in en/de/fr); settings auto-save semantics.
- `dist/pvpnd.service`: hardened sandbox
  (`ProtectSystem=full`, capability bounding set, address-family
  restrictions), `StateDirectoryMode=0750`, NM conf.d in
  `ReadWritePaths`, `HOME=/var/lib/pvpn`.
- `go.mod`: Go 1.26.12 (upstream); mobile-only deps removed after
  the Android move (root tidy in `8ffe340`).

## Fixed

- Boot lockout: preboot kill switch + one-shot auto-connect
  failure stranded the host (supervisor + route gate + orphan
  cleanup + reconciler).
- Logout/settings-off/stop with no live connection left the
  kill switch loaded (now reconciled/lifted).
- Session-init retry only fired on an empty server list and only
  on netlink events (now: failed-validation aware, timer-driven).
- Single 429 from server-list fetch becoming permanent
  (rate-limit pacing, stale-cache retention, client cooldown).
- Reconnect storms from netlink churn / IPv6 RA refreshes
  (dedup in `netmon.go`, attempt floor, cert reuse).
- `make uninstall` removed the unit before stopping the daemon
  and left preboot unit/drop-in behind; `install.sh` upgrade did
  not restart a running daemon.
- Stale `~/.config/pvpn` documentation paths (now `/etc/pvpn`,
  `/var/lib/pvpn`).

## Security

- Session key/header hardening, atomic kill-switch application,
  fail-open windows eliminated on replace/teardown paths
  (`killswitch.go`, `connection.go` teardown ordering,
  `cleanup.go`).
- Daemon sandboxing in `dist/pvpnd.service` (see Changed).
- IPC frame bounds and broadcast isolation
  (`internal/ipc/{client,protocol}.go`).

## Packaging / pointers (fork-specific — flip before upstream merge)

- `install.sh`: `REPO="${PVPN_REPO:-FrostCalibr/pVPN}"`, checksum
  verification mandatory (legacy opt-out only), nft presence
  warnings, restart-on-upgrade.
- `uninstall.sh`: lifts live kernel state in both modes;
  `--purge` completeness (config dir, NM snippet, sysctl restore
  ordering).
- `Makefile`: installs the full artifact set (binaries +
  preboot unit + time-wait-sync drop-in); uninstall stops first.
- `dist/PKGBUILD`: fork URL/source, `nftables` optdepend;
  `dist/pvpn-go.install`: wedged-host lift hint on removal.
- `.github/workflows/appversion-canary.yml`: guard repointed to
  `FrostCalibr/pVPN` (upstream gates to `YourDoritos/pVPN`).
- `README.md`: fork URLs, doctor/supervisor/status-field docs,
  Android section → sibling `../pVPN-android`.
