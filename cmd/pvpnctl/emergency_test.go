package main

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

// stubEmergencyHooks replaces the emergency hooks for one test and restores
// the production values afterwards.
func stubEmergencyHooks(t *testing.T, euid int, cleanupErr error, present bool, daemonErr error) {
	t.Helper()
	origEuid, origCleanup, origPresent, origDaemon := emergencyGeteuid, emergencyCleanupFn, emergencyKillSwitchPresent, emergencyDaemonDisconnect
	t.Cleanup(func() {
		emergencyGeteuid, emergencyCleanupFn, emergencyKillSwitchPresent, emergencyDaemonDisconnect = origEuid, origCleanup, origPresent, origDaemon
	})
	emergencyGeteuid = func() int { return euid }
	emergencyCleanupFn = func() error { return cleanupErr }
	emergencyKillSwitchPresent = func() bool { return present }
	emergencyDaemonDisconnect = func() error { return daemonErr }
}

func TestEmergencyRequiresRoot(t *testing.T) {
	stubEmergencyHooks(t, 1000, nil, false, nil)
	var stdout, stderr bytes.Buffer
	code := run([]string{"emergency"}, &stdout, &stderr)
	if code != exitRuntime {
		t.Fatalf("exit = %d, want %d (stderr=%q)", code, exitRuntime, stderr.String())
	}
	if !strings.Contains(stderr.String(), "sudo pvpnctl emergency") {
		t.Fatalf("stderr = %q, want sudo hint", stderr.String())
	}
}

func TestEmergencySucceedsWithoutDaemon(t *testing.T) {
	// Daemon unreachable must not abort the rescue.
	stubEmergencyHooks(t, 0, nil, false, errors.New("dial unix /run/pvpn/pvpn.sock: no such file"))
	var stdout, stderr bytes.Buffer
	code := run([]string{"emergency"}, &stdout, &stderr)
	if code != exitOK {
		t.Fatalf("exit = %d, want %d (stderr=%q)", code, exitOK, stderr.String())
	}
	if !strings.Contains(stdout.String(), "Emergency cleanup complete") {
		t.Fatalf("stdout = %q, want completion message", stdout.String())
	}
}

func TestEmergencyJSON(t *testing.T) {
	stubEmergencyHooks(t, 0, nil, false, nil)
	var stdout, stderr bytes.Buffer
	code := run([]string{"--json", "emergency"}, &stdout, &stderr)
	if code != exitOK {
		t.Fatalf("exit = %d, want %d (stderr=%q)", code, exitOK, stderr.String())
	}
	if !strings.Contains(stdout.String(), `"killswitch_present":false`) || !strings.Contains(stdout.String(), `"daemon_disconnect":"ok"`) {
		t.Fatalf("json = %q, want killswitch_present:false and daemon_disconnect:ok", stdout.String())
	}
}

func TestEmergencyFailsWhenTableStillPresent(t *testing.T) {
	stubEmergencyHooks(t, 0, nil, true, nil)
	var stdout, stderr bytes.Buffer
	code := run([]string{"emergency"}, &stdout, &stderr)
	if code != exitRuntime {
		t.Fatalf("exit = %d, want %d (stderr=%q)", code, exitRuntime, stderr.String())
	}
}

func TestEmergencyRejectsArgs(t *testing.T) {
	stubEmergencyHooks(t, 0, nil, false, nil)
	var stdout, stderr bytes.Buffer
	code := run([]string{"emergency", "now"}, &stdout, &stderr)
	if code != exitUsage {
		t.Fatalf("exit = %d, want %d (stderr=%q)", code, exitUsage, stderr.String())
	}
}
