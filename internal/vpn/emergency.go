package vpn

import (
	"fmt"
	"log"
	"strings"

	"github.com/vishvananda/netlink"

	"github.com/YourDoritos/pvpn/internal/network"
)

// emergencyRunNFT is indirected for tests; production uses execNFT.
var emergencyRunNFT = execNFT

// KillSwitchPresent reports whether the runtime/preboot kill switch table
// (inet pvpn_killswitch) is loaded in the kernel right now.
func KillSwitchPresent() bool {
	_, err := emergencyRunNFT("", "list", "table", "inet", tableName)
	return err == nil
}

// EmergencyCleanup unconditionally tears down every piece of state pVPN can
// leave behind: DNS overrides under every backend, the pvpn0 interface, the
// fwmark policy rules and routes in table 51820, hardened sysctls (from
// the persisted originals), the inet pvpn_killswitch nftables table, and
// the persisted preboot state flag (so the next boot does not reinstate the
// kill switch).
//
// This is the escape hatch for the wedged-boot failure mode: the preboot
// oneshot loads a default-drop table before pvpnd starts, and if pvpnd then
// fails before a Connection object exists (e.g. certificate/TLS verification
// against the Proton API), there is no live connection whose teardown could
// remove that table. Every step is best-effort: a failure in one step is
// recorded and the remaining steps still run, so the host is left as close
// to plain internet access as possible. Unlike ForceCleanup, this never
// preserves the kill switch table.
func EmergencyCleanup() error {
	var firstErr error
	note := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
		if err != nil {
			log.Printf("emergency cleanup: %v", err)
		}
	}

	// Resolve the tunnel's ifindex first so DNS can be reverted against the
	// still-existing link (systemd-resolved cannot revert a deleted link).
	ifIndex := 0
	var link netlink.Link
	if l, err := netlink.LinkByName(InterfaceName); err == nil {
		link = l
		ifIndex = l.Attrs().Index
	}

	// Revert DNS under every backend, not just the detected one: a
	// previous session may have used a different backend (direct
	// resolv.conf, NM conf.d, resolved) than the one active now.
	note(network.CleanupAllDNS(ifIndex))

	if link != nil {
		note(netlink.LinkDel(link))
	}

	// Policy rules (9999/10000, fwmark/table 51820) and every route in the
	// VPN table. Without this, unmarked traffic keeps being steered into
	// table 51820 even after the nft table and interface are gone.
	cleanupRules()
	cleanupRoutes()

	note(deleteKillSwitchTable())

	// Restore sysctls hardened by a previous daemon (arp_ignore,
	// arp_announce, rp_filter) from the persisted originals. A crashed
	// daemon cannot Revert them itself; without this they stay
	// hardened until reboot.
	note(RestorePersistedSysctls())

	// Clear the preboot flag last in effect terms: even if the table delete
	// above failed, removing the flag at least stops the *next* boot from
	// reinstating it. Clearing is idempotent.
	note(ClearPrebootKillSwitch())

	return firstErr
}

// deleteKillSwitchTable removes inet pvpn_killswitch if present. An absent
// table is success; a table that survives the delete is an error.
func deleteKillSwitchTable() error {
	if output, err := emergencyRunNFT("", "delete", "table", "inet", tableName); err != nil {
		if _, listErr := emergencyRunNFT("", "list", "table", "inet", tableName); listErr == nil {
			return fmt.Errorf("nft delete table inet %s failed: %w: %s", tableName, err, strings.TrimSpace(string(output)))
		}
	}
	return nil
}

// DisableOrphanedKillSwitch removes a kill switch table that no live
// KillSwitch object owns (e.g. the preboot table after a failed connect)
// and clears the preboot state flag. Used by Connection.teardown on the
// full-teardown path when c.ks is nil.
func DisableOrphanedKillSwitch() error {
	if err := deleteKillSwitchTable(); err != nil {
		return err
	}
	return ClearPrebootKillSwitch()
}
