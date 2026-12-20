package main

import (
	"fmt"
	"os"
	"sort"

	"github.com/YourDoritos/pvpn/internal/vpn"
)

// doctorGatherFn / doctorGeteuid are indirected for tests.
var (
	doctorGatherFn = vpn.GatherDoctorReport
	doctorGeteuid  = os.Geteuid
)

// cmdDoctor prints a read-only inventory of every piece of host state
// pVPN can leave behind (kill switch table, preboot flag, tunnel
// interface, policy rules/routes, DNS state under every backend,
// hardened sysctls, pinned API IPs). It works without a reachable
// daemon and without root (some probes under-report unprivileged;
// a warning says so). `doctor --fix` runs the full emergency cleanup
// targeting exactly this inventory.
func (a *app) cmdDoctor(args []string) *cliError {
	fix := false
	for _, arg := range args {
		switch arg {
		case "--fix":
			fix = true
		default:
			return usageError("doctor takes no arguments except --fix")
		}
	}

	if fix {
		return a.cmdEmergency(nil)
	}

	if doctorGeteuid() != 0 {
		fmt.Fprintln(a.err, "warning: not running as root — some probes (nft/netlink) may under-report; run with sudo for a complete picture")
	}

	report := doctorGatherFn()

	switch a.opts.Format {
	case "json":
		if err := emitJSON(a.out, okEnvelope(report)); err != nil {
			return runtimeError("write output: %v", err)
		}
	case "template":
		if err := renderTemplate(a.out, a.opts.Template, "doctor", report); err != nil {
			return runtimeError("%v", err)
		}
	default:
		printDoctorText(a.out, report)
	}
	return nil
}

func printDoctorText(w interface{ Write([]byte) (int, error) }, r vpn.DoctorReport) {
	yn := func(b bool) string {
		if b {
			return "yes"
		}
		return "no"
	}
	fmt.Fprintln(w, "pVPN host-state inventory (read-only):")
	fmt.Fprintf(w, "  Kill switch table (inet pvpn_killswitch): %s\n", yn(r.KillSwitchPresent))
	fmt.Fprintf(w, "  Preboot flag present:                     %s\n", yn(r.PrebootFlagPresent))
	fmt.Fprintf(w, "  Preboot rules file present:               %s\n", yn(r.PrebootRulesPresent))
	fmt.Fprintf(w, "  Tunnel interface (pvpn0) present:         %s\n", yn(r.TunnelInterfacePresent))
	fmt.Fprintf(w, "  Policy rules (table 51820/fwmark):        %d\n", r.PolicyRuleCount)
	fmt.Fprintf(w, "  Routes in VPN table:                      %d\n", r.VPNTableRouteCount)
	if r.DNSBackend != "" {
		fmt.Fprintf(w, "  DNS backend detected:                     %s\n", r.DNSBackend)
	}
	fmt.Fprintf(w, "  Direct DNS backup (/etc/resolv.conf):     %s\n", yn(r.DirectDNSBackupPresent))
	fmt.Fprintf(w, "  NetworkManager DNS snippet present:       %s\n", yn(r.NMConfdPresent))
	if len(r.Sysctls) > 0 {
		paths := make([]string, 0, len(r.Sysctls))
		for p := range r.Sysctls {
			paths = append(paths, p)
		}
		sort.Strings(paths)
		fmt.Fprintln(w, "  Sysctls:")
		for _, p := range paths {
			fmt.Fprintf(w, "    %s = %s\n", p, r.Sysctls[p])
		}
	}
	fmt.Fprintf(w, "  Persisted sysctl originals present:       %s\n", yn(r.SysctlOriginalsPresent))
	fmt.Fprintf(w, "  Pinned Proton API IPs on disk:            %d\n", r.PinnedAPICount)
	fmt.Fprintln(w, "Run 'sudo pvpnctl doctor --fix' (or 'sudo pvpnctl emergency') to remove all of the above.")
}
