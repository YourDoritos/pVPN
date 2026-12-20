package network

import (
	"fmt"
	"log"
	"os"

	"github.com/godbus/dbus/v5"
)

func dbusSystemBus() (*dbus.Conn, error) {
	return dbus.SystemBus()
}

// CleanupAllDNS reverts DNS state under *every* backend, not just the
// one DetectBackend currently picks. A previous session may have run
// under a different backend than the one detected now (e.g. direct
// /etc/resolv.conf writes last boot, systemd-resolved this boot), and
// a single-backend revert leaves the other backend's leftovers — a
// stale resolv.conf backup, an NM conf.d snippet — in force.
//
// Each step is best-effort; the first error is returned after all steps
// have been attempted. Steps, in order:
//  1. Direct: restore /etc/resolv.conf from the pVPN backup, but only
//     when no other service currently owns resolv.conf (writing over
//     an NM/resolved-managed file — possibly a symlink to the
//     resolved stub — would corrupt the owner's config). A backup
//     found while another owner is active is stale: drop it without
//     touching resolv.conf.
//  2. NetworkManager conf.d snippet: remove pvpn-dns.conf if present
//     and ask NM to reload (no-op cleanly when NM is unreachable).
//  3. systemd-resolved: RevertLink(ifIndex) when a link index is known.
func CleanupAllDNS(ifIndex int) error {
	var firstErr error
	note := func(err error) {
		if err != nil {
			log.Printf("dns cleanup-all: %v", err)
			if firstErr == nil {
				firstErr = err
			}
		}
	}

	// 1. Direct backend backup.
	if _, err := os.Stat(resolvBackup); err == nil {
		if owner := resolvConfOwner(); owner == "" {
			note(NewDirectBackend().RevertDNS(0))
		} else {
			log.Printf("dns cleanup-all: dropping stale direct-DNS backup (resolv.conf now owned by %s)", owner)
			note(removeIfExists(resolvBackup))
		}
	}

	// 2. NM conf.d snippet (present regardless of which backend is
	// active now — NM may have gained/lost resolved since).
	note(RevertNMConfd())

	// 3. systemd-resolved link revert.
	if ifIndex > 0 {
		if conn, err := dbusSystemBus(); err == nil && isServiceActive(conn, "org.freedesktop.resolve1") {
			note((&ResolvedBackend{conn: conn}).RevertDNS(ifIndex))
		}
	}

	return firstErr
}

// DirectBackupPresent reports whether a direct-backend resolv.conf
// backup is waiting on disk (doctor reporting).
func DirectBackupPresent() bool {
	_, err := os.Stat(resolvBackup)
	return err == nil
}

// NMConfdPresent reports whether pVPN's NetworkManager DNS snippet
// exists on disk (doctor reporting).
func NMConfdPresent() bool {
	_, err := os.Stat(nmConfPath)
	return err == nil
}

// RevertNMConfd removes the NM conf.d snippet if present and reloads
// NetworkManager when reachable. Safe to call when NM is absent: the
// file removal is the durable part.
func RevertNMConfd() error {
	if err := removeIfExists(nmConfPath); err != nil {
		return fmt.Errorf("remove NM conf.d snippet: %w", err)
	}
	conn, err := dbusSystemBus()
	if err != nil {
		return nil // no D-Bus: file is gone; NM picks that up on next reload
	}
	if !isServiceActive(conn, "org.freedesktop.NetworkManager") {
		return nil
	}
	b := &NMBackend{conn: conn}
	return b.revertConfD()
}
