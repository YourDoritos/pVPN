#!/usr/bin/env bash
#
# pVPN uninstaller — removes binaries, systemd unit, and pvpn group.
# Handles both installs done via install.sh and via `make install`
# (both land in /usr/local/bin and /etc/systemd/system).
#
# Usage:
#   curl -fsSL https://raw.githubusercontent.com/FrostCalibr/pVPN/main/uninstall.sh | sudo bash
#
# Purge user config and session data as well:
#   curl -fsSL https://raw.githubusercontent.com/FrostCalibr/pVPN/main/uninstall.sh | sudo bash -s -- --purge
#
# Both modes lift *live* kernel state (kill switch table, policy
# rules/routes, pvpn0, DNS overrides, hardened sysctls) so an
# uninstall can never leave the host blackholed — including when the
# daemon was wedged or crashed and could not clean up itself.
# --purge additionally deletes on-disk state: /etc/pvpn, /var/lib/pvpn
# (session, server cache, preboot flag/rules, pinned IPs, sysctl
# originals — restored first), and legacy home dirs.
#
# The script is idempotent: running it twice, or on a system where pVPN
# was never installed, exits 0 with a "nothing to remove" summary.

set -euo pipefail

BINDIR="/usr/local/bin"
SERVICE_DIR="/etc/systemd/system"
GROUP="pvpn"

PURGE=0
for arg in "${@:-}"; do
    case "$arg" in
        --purge) PURGE=1 ;;
        "") : ;;
        *) printf 'unknown flag: %s\n' "$arg" >&2; exit 2 ;;
    esac
done

log()  { printf '\033[1;34m::\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33m!!\033[0m %s\n' "$*" >&2; }
die()  { printf '\033[1;31m!!\033[0m %s\n' "$*" >&2; exit 1; }

# Refuse if pVPN was installed via AUR — let pacman handle removal.
if command -v pacman >/dev/null 2>&1 && pacman -Qi pvpn-go >/dev/null 2>&1; then
    die "pVPN was installed via the AUR (pvpn-go). Uninstall with: sudo pacman -Rns pvpn-go"
fi

# Re-exec under sudo if not root
if [ "${EUID:-$(id -u)}" -ne 0 ]; then
    log "Re-running under sudo..."
    if [ $PURGE -eq 1 ]; then
        exec sudo -E bash "$0" --purge
    else
        exec sudo -E bash "$0"
    fi
fi

removed_anything=0

# --- stop & disable service --------------------------------------------------

if command -v systemctl >/dev/null 2>&1; then
    if systemctl list-unit-files pvpnd.service >/dev/null 2>&1 \
       && systemctl list-unit-files pvpnd.service | grep -q '^pvpnd.service'; then
        log "Stopping and disabling pvpnd..."
        systemctl disable --now pvpnd 2>/dev/null || true
        removed_anything=1
    fi
    if systemctl list-unit-files pvpn-preboot-killswitch.service 2>/dev/null \
       | grep -q '^pvpn-preboot-killswitch.service'; then
        log "Disabling pvpn-preboot-killswitch..."
        systemctl disable pvpn-preboot-killswitch 2>/dev/null || true
        removed_anything=1
    fi
fi

# --- lift live kernel state ----------------------------------------------------
# Shell equivalent of `pvpnctl emergency`'s kernel half, for the case
# where the daemon is dead/wedged and cannot tear down itself. Runs in
# both modes: a regular uninstall keeps on-disk state for a later
# reinstall, but must never leave live blocking state behind.
lift_live_state() {
    log "Lifting any live pVPN kernel/network state..."

    # DNS first, while pvpn0 still exists (resolved cannot revert a
    # deleted link).
    if command -v resolvectl >/dev/null 2>&1; then
        resolvectl revert pvpn0 2>/dev/null || true
    fi
    if [ -e /etc/NetworkManager/conf.d/pvpn-dns.conf ]; then
        rm -f /etc/NetworkManager/conf.d/pvpn-dns.conf
        systemctl reload NetworkManager 2>/dev/null || true
        removed_anything=1
    fi
    if [ -e /etc/resolv.conf.pvpn.bak ]; then
        # Restore the direct-backend backup — unless resolv.conf is a
        # symlink into systemd-resolved's stub, in which case writing
        # through it would corrupt the stub; then the backup is stale
        # and is simply dropped.
        if [ -L /etc/resolv.conf ] && readlink /etc/resolv.conf 2>/dev/null | grep -q 'systemd'; then
            rm -f /etc/resolv.conf.pvpn.bak
        else
            cat /etc/resolv.conf.pvpn.bak > /etc/resolv.conf 2>/dev/null || true
            rm -f /etc/resolv.conf.pvpn.bak
        fi
        removed_anything=1
    fi

    # Restore sysctls hardened by a previous daemon from the persisted
    # originals (compact JSON: {"path":"value",...}). Must happen
    # before --purge deletes /var/lib/pvpn.
    if [ -f /var/lib/pvpn/sysctl-originals.json ]; then
        grep -oE '"[^"]+":"[^"]*"' /var/lib/pvpn/sysctl-originals.json 2>/dev/null | while IFS= read -r pair; do
            p=$(printf '%s' "$pair" | sed -E 's/^"([^"]+)":.*/\1/')
            v=$(printf '%s' "$pair" | sed -E 's/^"[^"]+":"([^"]*)"$/\1/')
            if [ -n "$p" ] && [ -w "$p" ]; then
                printf '%s\n' "$v" > "$p" 2>/dev/null || true
            fi
        done || true
        rm -f /var/lib/pvpn/sysctl-originals.json
        removed_anything=1
    fi

    if command -v nft >/dev/null 2>&1; then
        nft delete table inet pvpn_killswitch 2>/dev/null || true
    fi
    if command -v ip >/dev/null 2>&1; then
        for prio in 9999 10000; do
            n=0
            while [ "$n" -lt 10 ] && ip rule del priority "$prio" 2>/dev/null; do
                n=$((n + 1))
            done
        done
        ip route flush table 51820 2>/dev/null || true
        ip -6 route flush table 51820 2>/dev/null || true
        ip link del pvpn0 2>/dev/null || true
    fi
    rm -rf /run/pvpn 2>/dev/null || true
}

lift_live_state

# --- remove files ------------------------------------------------------------

for bin in pvpn pvpnd pvpnctl; do
    if [ -e "${BINDIR}/${bin}" ]; then
        log "Removing ${BINDIR}/${bin}"
        rm -f "${BINDIR}/${bin}"
        removed_anything=1
    fi
done

if [ -e "${SERVICE_DIR}/pvpnd.service" ]; then
    log "Removing ${SERVICE_DIR}/pvpnd.service"
    rm -f "${SERVICE_DIR}/pvpnd.service"
    removed_anything=1
fi

if [ -e "${SERVICE_DIR}/pvpn-preboot-killswitch.service" ]; then
    log "Removing ${SERVICE_DIR}/pvpn-preboot-killswitch.service"
    rm -f "${SERVICE_DIR}/pvpn-preboot-killswitch.service"
    removed_anything=1
fi

if [ -d "${SERVICE_DIR}/pvpnd.service.d" ]; then
    log "Removing ${SERVICE_DIR}/pvpnd.service.d"
    rm -rf "${SERVICE_DIR}/pvpnd.service.d"
    removed_anything=1
fi

if [ -d "${SERVICE_DIR}/systemd-time-wait-sync.service.d" ]; then
    # Only remove OUR drop-in, not the whole directory, in case some other
    # package or the admin has their own overrides there.
    if [ -e "${SERVICE_DIR}/systemd-time-wait-sync.service.d/pvpn-override.conf" ]; then
        log "Removing systemd-time-wait-sync pvpn-override drop-in"
        rm -f "${SERVICE_DIR}/systemd-time-wait-sync.service.d/pvpn-override.conf"
        rmdir --ignore-fail-on-non-empty "${SERVICE_DIR}/systemd-time-wait-sync.service.d" 2>/dev/null || true
        removed_anything=1
    fi
fi

if command -v systemctl >/dev/null 2>&1; then
    systemctl daemon-reload || true
fi

# --- remove group (if empty) -------------------------------------------------

if getent group "$GROUP" >/dev/null; then
    # Check if group has any members
    members=$(getent group "$GROUP" | awk -F: '{print $4}')
    if [ -z "$members" ]; then
        log "Removing empty '${GROUP}' group..."
        groupdel "$GROUP" 2>/dev/null || warn "Could not remove ${GROUP} group"
    else
        warn "Group '${GROUP}' still has members (${members}) — leaving intact."
        warn "Remove manually with: sudo groupdel ${GROUP}"
    fi
fi

# --- purge user data ---------------------------------------------------------

purge_home() {
    local home="$1"
    if [ -d "$home/.config/pvpn" ]; then
        log "Removing $home/.config/pvpn"
        rm -rf "$home/.config/pvpn"
    fi
    if [ -d "$home/.local/share/pvpn" ]; then
        log "Removing $home/.local/share/pvpn"
        rm -rf "$home/.local/share/pvpn"
    fi
}

if [ "$PURGE" -eq 1 ]; then
    log "Purging user config and session data..."
    if [ -n "${SUDO_USER:-}" ] && [ "$SUDO_USER" != "root" ]; then
        sudo_home=$(getent passwd "$SUDO_USER" | cut -d: -f6)
        [ -n "$sudo_home" ] && purge_home "$sudo_home"
    fi
    # Also scan /home for any other users that may have pVPN state.
    if [ -d /home ]; then
        for h in /home/*; do
            [ -d "$h" ] && purge_home "$h"
        done
    fi
    # Remove the daemon state directory, which holds the preboot kill
    # switch ruleset, pinned API IPs, and kill-switch state flag. Only
    # purged on --purge so a regular uninstall can keep the state for a
    # reinstall-later workflow. (Live kernel state was already lifted
    # above, including restoring sysctls from the originals record
    # that lived in this directory.)
    if [ -d /var/lib/pvpn ]; then
        log "Removing /var/lib/pvpn"
        rm -rf /var/lib/pvpn
        removed_anything=1
    fi
    if [ -d /etc/pvpn ]; then
        log "Removing /etc/pvpn"
        rm -rf /etc/pvpn
        removed_anything=1
    fi
fi

# --- summary -----------------------------------------------------------------

echo ""
if [ $removed_anything -eq 0 ] && [ $PURGE -eq 0 ]; then
    log "Nothing to remove — pVPN does not appear to be installed."
    exit 0
fi

printf '\033[1;32m✓\033[0m pVPN uninstalled.\n\n'
if [ $PURGE -eq 0 ]; then
    cat <<EOF
Config (/etc/pvpn) and daemon data (/var/lib/pvpn: session, server
cache, preboot kill-switch state, pinned API IPs) were preserved, as
were legacy ~/.config/pvpn and ~/.local/share/pvpn dirs. Live kernel
state (kill switch, routes, pvpn0, DNS overrides, sysctls) was lifted
either way. To wipe the preserved files too, re-run with --purge:

  curl -fsSL https://raw.githubusercontent.com/FrostCalibr/pVPN/main/uninstall.sh \\
    | sudo bash -s -- --purge
EOF
fi
