package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/YourDoritos/pvpn/internal/vpn"
)

func stubDoctor(t *testing.T, euid int) {
	t.Helper()
	origGather, origEuid := doctorGatherFn, doctorGeteuid
	t.Cleanup(func() { doctorGatherFn, doctorGeteuid = origGather, origEuid })
	doctorGeteuid = func() int { return euid }
	doctorGatherFn = func() vpn.DoctorReport {
		return vpn.DoctorReport{
			KillSwitchPresent:      true,
			PrebootFlagPresent:     true,
			TunnelInterfacePresent: true,
			PolicyRuleCount:        3,
			VPNTableRouteCount:     2,
			DNSBackend:             "systemd-resolved",
			NMConfdPresent:         true,
			Sysctls:                map[string]string{"/proc/sys/net/ipv4/conf/all/rp_filter": "1"},
			PinnedAPICount:         4,
		}
	}
}

func TestDoctorTextReportWithoutDaemon(t *testing.T) {
	stubDoctor(t, 0)
	var stdout, stderr bytes.Buffer
	code := run([]string{"doctor"}, &stdout, &stderr)
	if code != exitOK {
		t.Fatalf("exit = %d, want %d (stderr=%q)", code, exitOK, stderr.String())
	}
	out := stdout.String()
	for _, want := range []string{
		"Kill switch table (inet pvpn_killswitch): yes",
		"NetworkManager DNS snippet present:       yes",
		"rp_filter = 1",
		"Pinned Proton API IPs on disk:            4",
		"doctor --fix",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("stdout missing %q:\n%s", want, out)
		}
	}
}

func TestDoctorJSONReport(t *testing.T) {
	stubDoctor(t, 1000)
	var stdout, stderr bytes.Buffer
	code := run([]string{"--json", "doctor"}, &stdout, &stderr)
	if code != exitOK {
		t.Fatalf("exit = %d, want %d (stderr=%q)", code, exitOK, stderr.String())
	}
	if !strings.Contains(stdout.String(), `"killswitch_present":true`) ||
		!strings.Contains(stdout.String(), `"nm_confd_present":true`) ||
		!strings.Contains(stdout.String(), `"pinned_api_ip_count":4`) {
		t.Fatalf("json = %q, want doctor fields", stdout.String())
	}
	if !strings.Contains(stderr.String(), "not running as root") {
		t.Fatalf("stderr = %q, want unprivileged warning", stderr.String())
	}
}

func TestDoctorFixDelegatesToEmergency(t *testing.T) {
	stubDoctor(t, 0)
	stubEmergencyHooks(t, 0, nil, false, nil)
	var stdout, stderr bytes.Buffer
	code := run([]string{"doctor", "--fix"}, &stdout, &stderr)
	if code != exitOK {
		t.Fatalf("exit = %d, want %d (stderr=%q)", code, exitOK, stderr.String())
	}
	if !strings.Contains(stdout.String(), "Emergency cleanup complete") {
		t.Fatalf("stdout = %q, want emergency completion", stdout.String())
	}
}

func TestDoctorRejectsUnknownArgs(t *testing.T) {
	stubDoctor(t, 0)
	var stdout, stderr bytes.Buffer
	code := run([]string{"doctor", "--nuke"}, &stdout, &stderr)
	if code != exitUsage {
		t.Fatalf("exit = %d, want %d", code, exitUsage)
	}
}
