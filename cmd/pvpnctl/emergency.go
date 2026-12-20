package main

import (
	"fmt"
	"os"
	"time"

	"github.com/YourDoritos/pvpn/internal/ipc"
	"github.com/YourDoritos/pvpn/internal/vpn"
)

// Emergency bypass for the wedged-boot failure mode: the preboot kill
// switch (table inet pvpn_killswitch, loaded before pvpnd starts) drops all
// egress, and if pvpnd then fails before a connection object exists, plain
// `pvpnctl disconnect` had nothing to tear down. `sudo pvpnctl emergency`
// removes the interface, the policy routes/rules, the nft table, and the
// persisted preboot flag directly — without depending on the daemon being
// reachable or responsive.
//
// The hooks below are indirected for tests.
var (
	emergencyGeteuid           = os.Geteuid
	emergencyCleanupFn         = vpn.EmergencyCleanup
	emergencyKillSwitchPresent = vpn.KillSwitchPresent
	emergencyDaemonDisconnect  = defaultDaemonDisconnect
)

// emergencyDaemonTimeout bounds the best-effort daemon disconnect. The IPC
// client's Do has no deadline of its own, and a wedged daemon (e.g. stuck
// in a connect attempt holding connectMu) must not wedge the rescue too.
const emergencyDaemonTimeout = 15 * time.Second

func defaultDaemonDisconnect() error {
	client, err := ipc.Dial()
	if err != nil {
		return err
	}
	defer client.Close()
	return client.Disconnect()
}

type emergencyOutput struct {
	Action            string `json:"action"`
	DaemonDisconnect  string `json:"daemon_disconnect"` // ok | failed | timeout
	KillSwitchPresent bool   `json:"killswitch_present"`
}

func (a *app) cmdEmergency(args []string) *cliError {
	if len(args) > 0 {
		return usageError("emergency takes no arguments")
	}
	if emergencyGeteuid() != 0 {
		return runtimeError("emergency cleanup requires root; run: sudo pvpnctl emergency")
	}

	// Best-effort: ask a live daemon to tear down normally first (it owns
	// DNS/sysctl bookkeeping a second process cannot fully replicate).
	// Failure or timeout here must not abort the local cleanup — rescuing
	// a host whose daemon is wedged is the entire point.
	daemonStatus := "ok"
	done := make(chan error, 1)
	go func() { done <- emergencyDaemonDisconnect() }()
	select {
	case err := <-done:
		if err != nil {
			daemonStatus = "failed"
			fmt.Fprintf(a.err, "warning: daemon disconnect failed (%v); continuing with local cleanup\n", err)
		}
	case <-time.After(emergencyDaemonTimeout):
		daemonStatus = "timeout"
		fmt.Fprintf(a.err, "warning: daemon disconnect timed out after %s; continuing with local cleanup\n", emergencyDaemonTimeout)
	}

	cleanupErr := emergencyCleanupFn()
	present := emergencyKillSwitchPresent()

	out := emergencyOutput{
		Action:            "emergency",
		DaemonDisconnect:  daemonStatus,
		KillSwitchPresent: present,
	}

	if cleanupErr != nil {
		return runtimeError("emergency cleanup incomplete: %v (killswitch table still present: %v); if pvpnd keeps recreating state, run: sudo systemctl stop pvpnd, then retry", cleanupErr, present)
	}
	if present {
		return runtimeError("emergency cleanup ran but kill switch table inet pvpn_killswitch is still loaded; if pvpnd keeps recreating it, run: sudo systemctl stop pvpnd, then retry")
	}

	switch a.opts.Format {
	case "json":
		if err := emitJSON(a.out, okEnvelope(out)); err != nil {
			return runtimeError("write output: %v", err)
		}
	case "template":
		if err := renderTemplate(a.out, a.opts.Template, "emergency", out); err != nil {
			return runtimeError("%v", err)
		}
	default:
		fmt.Fprintln(a.out, "Emergency cleanup complete: tunnel interface, policy routes, kill switch table, and preboot state removed.")
		fmt.Fprintln(a.out, "Traffic is no longer restricted; reconnect with 'pvpnctl connect' when ready.")
	}
	return nil
}
