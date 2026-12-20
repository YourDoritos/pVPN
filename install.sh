#!/usr/bin/env bash
#
# pVPN installer — fetches prebuilt binaries from a GitHub release
# and sets up the systemd service and pvpn group.
#
# This fork (FrostCalibr/pVPN) is the default download source: it
# carries diverged features (emergency/doctor commands, the
# auto-connect supervisor, kill-switch reconciliation) that upstream
# releases do not have. Override with PVPN_REPO=YourDoritos/pVPN to
# install upstream instead. NOTE: the default repo must have a
# published release (with SHA256SUMS) for this script to succeed —
# tag a release on the fork first.
#
# Usage:
#   curl -fsSL https://raw.githubusercontent.com/FrostCalibr/pVPN/main/install.sh | sudo bash
#
# Pin a specific version:
#   PVPN_VERSION=v0.2.0 curl ... | sudo bash
#
# To build from source instead, see README ("Build from source").

set -euo pipefail

REPO="${PVPN_REPO:-FrostCalibr/pVPN}"
BINDIR="/usr/local/bin"
SERVICE_DIR="/etc/systemd/system"
GROUP="pvpn"

log()  { printf '\033[1;34m::\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33m!!\033[0m %s\n' "$*" >&2; }
die()  { printf '\033[1;31m!!\033[0m %s\n' "$*" >&2; exit 1; }

# --- preflight ---------------------------------------------------------------

if [ "$(uname -s)" != "Linux" ]; then
    die "pVPN only supports Linux (detected: $(uname -s))."
fi

# Map host arch to the Go/release naming used in asset filenames
# (pvpn-linux-amd64, pvpn-linux-arm64).
HOST_ARCH=$(uname -m)
case "$HOST_ARCH" in
    x86_64|amd64)  GOARCH="amd64" ;;
    aarch64|arm64) GOARCH="arm64" ;;
    *)             die "Unsupported architecture '$HOST_ARCH'. Published binaries: amd64, arm64. Build from source: https://github.com/${REPO}" ;;
esac

if ! command -v systemctl >/dev/null 2>&1; then
    die "systemd (systemctl) not found. pVPN requires systemd."
fi

if ! command -v curl >/dev/null 2>&1; then
    die "curl is required but not installed."
fi

if ! command -v sha256sum >/dev/null 2>&1; then
    die "sha256sum is required but not installed (coreutils)."
fi

# Re-exec under sudo if not root
if [ "${EUID:-$(id -u)}" -ne 0 ]; then
    log "Re-running under sudo..."
    exec sudo -E bash "$0" "$@"
fi

# --- resolve version ---------------------------------------------------------

VERSION="${PVPN_VERSION:-}"
if [ -z "$VERSION" ]; then
    log "Looking up latest release..."
    VERSION=$(curl -fsSL "https://api.github.com/repos/${REPO}/releases/latest" \
        | grep -oE '"tag_name":\s*"[^"]+"' \
        | sed -E 's/.*"tag_name":\s*"([^"]+)"/\1/' \
        | head -n1)
    if [ -z "$VERSION" ]; then
        die "Could not determine latest release of ${REPO}. Does it have a published release yet? Set PVPN_VERSION explicitly, or PVPN_REPO=YourDoritos/pVPN for upstream."
    fi
fi

log "Installing pVPN ${VERSION} for linux/${GOARCH}"

BASE_URL="https://github.com/${REPO}/releases/download/${VERSION}"
RAW_URL="https://raw.githubusercontent.com/${REPO}/${VERSION}"

# --- download & verify -------------------------------------------------------

TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT

cd "$TMP"

log "Downloading binaries..."
for bin in pvpn pvpnd pvpnctl; do
    asset="${bin}-linux-${GOARCH}"
    if curl -fsSL -o "$bin" "${BASE_URL}/${asset}"; then
        continue
    fi
    # Fall back to legacy unsuffixed names (releases before v0.2.0 only
    # shipped amd64 with no arch suffix).
    if [ "$GOARCH" = "amd64" ] && curl -fsSL -o "$bin" "${BASE_URL}/${bin}"; then
        warn "Using legacy un-suffixed asset '${bin}' (pre-v0.2.0 release)"
        continue
    fi
    die "Failed to fetch ${asset} from ${BASE_URL}"
done

log "Downloading checksums..."
if ! curl -fsSL -o SHA256SUMS "${BASE_URL}/SHA256SUMS"; then
    if [ "${PVPN_ALLOW_UNVERIFIED_LEGACY:-0}" = "1" ]; then
        warn "SHA256SUMS not published for ${VERSION} — PVPN_ALLOW_UNVERIFIED_LEGACY=1 set, skipping checksum verification."
    else
        die "SHA256SUMS not available for ${VERSION}. Refusing unverified root install (set PVPN_ALLOW_UNVERIFIED_LEGACY=1 only for legacy pre-v0.2.0 releases)."
    fi
else
    log "Verifying checksums..."
    # Rewrite asset names to local filenames so sha256sum -c verifies every
    # binary without relying on --ignore-missing.
    sed -i "s| pvpn-linux-${GOARCH}\$| pvpn|; \
            s| pvpnd-linux-${GOARCH}\$| pvpnd|; \
            s| pvpnctl-linux-${GOARCH}\$| pvpnctl|" SHA256SUMS

    for bin in pvpn pvpnd pvpnctl; do
        if ! grep -qE "^[0-9a-fA-F]{64}[[:space:]]+${bin}\$" SHA256SUMS; then
            die "SHA256SUMS missing entry for ${bin}; aborting install."
        fi
        grep -E "^[0-9a-fA-F]{64}[[:space:]]+${bin}\$" SHA256SUMS | sha256sum -c - \
            || die "Checksum verification failed for ${bin}."
    done
fi

log "Downloading systemd unit..."
curl -fsSL -o pvpnd.service "${RAW_URL}/dist/pvpnd.service" || die "Failed to fetch pvpnd.service"
curl -fsSL -o pvpn-preboot-killswitch.service "${RAW_URL}/dist/pvpn-preboot-killswitch.service" \
    || die "Failed to fetch pvpn-preboot-killswitch.service"
curl -fsSL -o systemd-time-wait-sync-pvpn-override.conf "${RAW_URL}/dist/systemd-time-wait-sync-pvpn-override.conf" \
    || die "Failed to fetch systemd-time-wait-sync drop-in"

if [ -f SHA256SUMS ]; then
    for unit in pvpnd.service pvpn-preboot-killswitch.service systemd-time-wait-sync-pvpn-override.conf; do
        if grep -qE "^[0-9a-fA-F]{64}[[:space:]]+${unit}\$" SHA256SUMS; then
            grep -E "^[0-9a-fA-F]{64}[[:space:]]+${unit}\$" SHA256SUMS | sha256sum -c - \
                || die "Checksum verification failed for ${unit}."
        fi
    done
fi

# --- install -----------------------------------------------------------------

log "Creating pvpn group (if missing)..."
if ! getent group "$GROUP" >/dev/null; then
    groupadd -r "$GROUP"
fi

# Add the invoking user (if invoked via sudo) to the pvpn group so they
# can talk to the daemon and access config/data files.
INVOKING_USER="${SUDO_USER:-}"
if [ -n "$INVOKING_USER" ] && [ "$INVOKING_USER" != "root" ]; then
    if ! id -nG "$INVOKING_USER" | tr ' ' '\n' | grep -qx "$GROUP"; then
        log "Adding $INVOKING_USER to $GROUP group..."
        usermod -aG "$GROUP" "$INVOKING_USER"
    fi
fi

log "Installing binaries to ${BINDIR}..."
install -Dm755 pvpn    "${BINDIR}/pvpn"
install -Dm755 pvpnd   "${BINDIR}/pvpnd"
install -Dm755 pvpnctl "${BINDIR}/pvpnctl"

log "Creating system directories..."
install -dm750 -o root -g "$GROUP" /etc/pvpn
install -dm750 -o root -g "$GROUP" /var/lib/pvpn

log "Installing systemd unit..."
sed -e "s|^ExecStart=.*|ExecStart=${BINDIR}/pvpnd|" \
    pvpnd.service > "${SERVICE_DIR}/pvpnd.service"
chmod 644 "${SERVICE_DIR}/pvpnd.service"

# Clean up old SUDO_USER drop-in from pre-v0.3.0 installs
if [ -f "${SERVICE_DIR}/pvpnd.service.d/user.conf" ]; then
    log "Removing obsolete SUDO_USER drop-in..."
    rm -f "${SERVICE_DIR}/pvpnd.service.d/user.conf"
    rmdir "${SERVICE_DIR}/pvpnd.service.d" 2>/dev/null || true
fi

# Migrate config and session from old user-home paths
if [ -n "$INVOKING_USER" ] && [ "$INVOKING_USER" != "root" ]; then
    USER_HOME=$(getent passwd "$INVOKING_USER" | cut -d: -f6 || true)
    if [ -n "$USER_HOME" ]; then
    OLD_CONFIG="${USER_HOME}/.config/pvpn/config.toml"
    OLD_SESSION="${USER_HOME}/.local/share/pvpn/session.enc"

    if [ ! -f /etc/pvpn/config.toml ] && [ -f "$OLD_CONFIG" ]; then
        log "Migrating config from ${OLD_CONFIG}..."
        cp "$OLD_CONFIG" /etc/pvpn/config.toml
        chown root:"$GROUP" /etc/pvpn/config.toml
        chmod 0660 /etc/pvpn/config.toml
    fi
    if [ ! -f /var/lib/pvpn/session.enc ] && [ -f "$OLD_SESSION" ]; then
        log "Migrating session from ${OLD_SESSION}..."
        install -m 0600 -o root -g root "$OLD_SESSION" /var/lib/pvpn/session.enc
    fi
    fi
fi
if [ -f /var/lib/pvpn/session.enc ]; then
    chown root:root /var/lib/pvpn/session.enc
    chmod 0600 /var/lib/pvpn/session.enc
fi
if [ -f /var/lib/pvpn/session.key ]; then
    chown root:root /var/lib/pvpn/session.key
    chmod 0600 /var/lib/pvpn/session.key
fi

log "Installing pvpn-preboot-killswitch.service..."
install -Dm644 pvpn-preboot-killswitch.service "${SERVICE_DIR}/pvpn-preboot-killswitch.service"

log "Installing systemd-time-wait-sync drop-in (F-5 workaround)..."
# The drop-in caps systemd-time-wait-sync's TimeoutStartSec so the
# preboot kill switch (which blocks NTP by design) doesn't hang the
# boot for the service's default 2-minute wait. Only installed, never
# enabled — it's a .d drop-in that only takes effect if the base unit
# is enabled by the distro.
install -Dm644 systemd-time-wait-sync-pvpn-override.conf \
    "${SERVICE_DIR}/systemd-time-wait-sync.service.d/pvpn-override.conf"

log "Enabling and starting pvpnd..."
systemctl daemon-reload
# The preboot unit is enabled unconditionally — it self-gates at boot on
# ConditionPathExists=/var/lib/pvpn/killswitch.state, so enabling it is
# a no-op until the user actually turns the kill switch on via the TUI.
systemctl enable pvpn-preboot-killswitch.service 2>/dev/null || true
# Upgrade path: `enable --now` is a no-op on an already-running service,
# which would leave the *old* daemon binary running after an install
# over a live system. Restart explicitly when pvpnd is active.
if systemctl is-active --quiet pvpnd; then
    log "pvpnd is running — restarting to load the new binary..."
    systemctl restart pvpnd
else
    systemctl enable --now pvpnd
fi

# The kill switch is the one feature with a hard external dependency:
# warn (don't fail) when nft is unavailable so the install still yields
# a working VPN without it. The preboot unit hardcodes /usr/sbin/nft.
if ! command -v nft >/dev/null 2>&1; then
    warn "nft (nftables) not found — install it (package: nftables) to use the kill switch."
elif [ ! -x /usr/sbin/nft ]; then
    warn "nft is at $(command -v nft) but pvpn-preboot-killswitch.service expects /usr/sbin/nft — fix its ExecStart if the preboot kill switch matters to you."
fi

# --- post-install hints ------------------------------------------------------

cat <<EOF

\033[1;32m✓\033[0m pVPN ${VERSION} installed.

Next steps:
  • Open a new shell (or run: newgrp ${GROUP}) to pick up your new group membership.
  • Run: pvpn
    — or —
    pvpnctl status
  • If anything looks wedged: pvpnctl doctor   (sudo pvpnctl emergency to reset)

Binaries: ${BINDIR}/{pvpn,pvpnd,pvpnctl}
Config:   /etc/pvpn/config.toml
Data:     /var/lib/pvpn/  (session, server cache, preboot kill-switch state, pinned IPs)
Service:  ${SERVICE_DIR}/pvpnd.service (+ pvpn-preboot-killswitch.service)
Uninstall:
  curl -fsSL https://raw.githubusercontent.com/${REPO}/main/uninstall.sh | sudo bash
EOF
