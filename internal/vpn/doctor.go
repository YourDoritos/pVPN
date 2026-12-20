package vpn

import (
	"os"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"

	"github.com/YourDoritos/pvpn/internal/network"
)

// DoctorReport is a read-only inventory of every piece of host state
// pVPN can leave behind. It exists so a wedged host can be *diagnosed*
// ("what is pVPN still holding?") without guessing — the failure that
// prompted it was a boot-time lockout where the visible symptom was
// only "no internet" and every candidate cause had to be excluded by
// hand. `pvpnctl doctor` prints this; `doctor --fix` runs
// EmergencyCleanup, which targets exactly this inventory.
type DoctorReport struct {
	KillSwitchPresent      bool              `json:"killswitch_present"`
	PrebootFlagPresent     bool              `json:"preboot_flag_present"`
	PrebootRulesPresent    bool              `json:"preboot_rules_present"`
	TunnelInterfacePresent bool              `json:"tunnel_interface_present"`
	PolicyRuleCount        int               `json:"policy_rule_count"`
	VPNTableRouteCount     int               `json:"vpn_table_route_count"`
	DNSBackend             string            `json:"dns_backend"`
	DirectDNSBackupPresent bool              `json:"direct_dns_backup_present"`
	NMConfdPresent         bool              `json:"nm_confd_present"`
	Sysctls                map[string]string `json:"sysctls"`
	SysctlOriginalsPresent bool              `json:"sysctl_originals_present"`
	PinnedAPICount         int               `json:"pinned_api_ip_count"`
}

// GatherDoctorReport snapshots current host state. Every probe is
// best-effort: a failed probe reports "absent/0", never an error, so
// the report is always printable (including unprivileged, where some
// probes will simply under-report).
func GatherDoctorReport() DoctorReport {
	r := DoctorReport{
		KillSwitchPresent: KillSwitchPresent(),
		Sysctls:           map[string]string{},
	}

	if prebootStateExists() {
		r.PrebootFlagPresent = true
	}
	if _, err := os.Stat(prebootRulesPath); err == nil {
		r.PrebootRulesPresent = true
	}
	if _, err := netlink.LinkByName(InterfaceName); err == nil {
		r.TunnelInterfacePresent = true
	}
	r.PolicyRuleCount = countOurRules()
	r.VPNTableRouteCount = countVPNTableRoutes()

	if backend, err := network.DetectBackend(); err == nil {
		r.DNSBackend = backend.Name()
	}
	r.DirectDNSBackupPresent = network.DirectBackupPresent()
	r.NMConfdPresent = network.NMConfdPresent()

	for path := range hardeningSysctls {
		if v, err := readSysctl(path); err == nil {
			r.Sysctls[path] = v
		}
	}
	if _, err := os.Stat(sysctlOriginalsPath); err == nil {
		r.SysctlOriginalsPresent = true
	}

	r.PinnedAPICount = len(LoadPinnedAPIIPs())
	return r
}

func countOurRules() int {
	n := 0
	for _, family := range []int{unix.AF_INET, unix.AF_INET6} {
		rules, err := netlink.RuleList(family)
		if err != nil {
			continue
		}
		for i := range rules {
			if ruleIsOurs(&rules[i]) {
				n++
			}
		}
	}
	return n
}

func countVPNTableRoutes() int {
	n := 0
	for _, family := range []int{unix.AF_INET, unix.AF_INET6} {
		routes, err := netlink.RouteListFiltered(family, &netlink.Route{Table: RouteTable}, netlink.RT_FILTER_TABLE)
		if err != nil {
			continue
		}
		n += len(routes)
	}
	return n
}
