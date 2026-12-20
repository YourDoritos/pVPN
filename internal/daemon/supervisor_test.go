package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/YourDoritos/pvpn/internal/api"
	"github.com/YourDoritos/pvpn/internal/config"
	"github.com/YourDoritos/pvpn/internal/ipc"
)

// newSupervisorDaemon builds a daemon wired to a fake Proton API whose
// certificate endpoint fails with HTTP 500, so doConnect fails before
// any Connection exists — the exact wedged-boot shape (kernel state
// untouched, cert request the failing step).
func newSupervisorDaemon(t *testing.T, certHits *int64) (*Daemon, func()) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		switch r.URL.Path {
		case "/vpn/v2":
			w.Write([]byte(`{"VPN":{"MaxTier":2,"PlanTitle":"Proton Unlimited"}}`))
		case "/vpn/v1/certificate":
			atomic.AddInt64(certHits, 1)
			w.WriteHeader(500)
			w.Write([]byte(`{"Code":5000,"Error":"boom"}`))
		default:
			w.WriteHeader(404)
		}
	}))
	client := api.NewClient(&api.Session{UID: "u", AccessToken: "a", RefreshToken: "r"})
	client.SetBaseURL(srv.URL)

	cfg := config.DefaultConfig()
	cfg.Connection.AutoConnect = true
	cfg.Connection.KillSwitch = true

	d := New(cfg, client, nil)
	d.emergencyCleanup = func() error { return nil }
	d.hasDefaultRouteFn = func() bool { return true }
	d.mu.Lock()
	d.serverList = []api.LogicalServer{{
		Name:        "DE#1",
		ExitCountry: "DE",
		Status:      1,
		Servers:     []api.PhysicalServer{{EntryIP: "198.51.100.1", Status: 1, X25519PublicKey: "k"}},
	}}
	d.mu.Unlock()
	d.signalSessionReady()
	return d, func() { d.cancel(); srv.Close() }
}

func waitForCond(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// The boot-race regression: a failed first auto-connect (e.g. cert
// verification while WiFi/clock weren't ready) must schedule a retry
// with backoff — not give up permanently with the preboot kill switch
// still loaded.
func TestSupervisor_RetriesFailedAutoConnectWithBackoff(t *testing.T) {
	var certHits int64
	d, cleanup := newSupervisorDaemon(t, &certHits)
	defer cleanup()

	d.activateAutoRetry()
	d.supervisorTick()

	waitForCond(t, "first cert attempt + reschedule", func() bool {
		d.mu.RLock()
		defer d.mu.RUnlock()
		return atomic.LoadInt64(&certHits) >= 1 && !d.autoRetryInFlight && d.autoRetryActive && !d.autoRetryNextAt.IsZero()
	})

	d.mu.RLock()
	wait := time.Until(d.autoRetryNextAt)
	backoff := d.autoBackoff
	d.mu.RUnlock()
	if wait < 20*time.Second || wait > 40*time.Second {
		t.Fatalf("first retry in %v, want ~30s", wait)
	}
	if backoff < autoRetryMin {
		t.Fatalf("backoff = %v, want >= %v", backoff, autoRetryMin)
	}

	// Status must surface the pending retry + kill-switch hold
	// instead of a bare Disconnected/Error.
	resp := d.cmdStatus()
	if !resp.OK {
		t.Fatalf("status not OK: %s", resp.Error)
	}
	var st ipc.StatusData
	if err := json.Unmarshal(resp.Data, &st); err != nil {
		t.Fatal(err)
	}
	if !st.RetryPending || !st.BlockedByKillSwitch {
		t.Fatalf("status = %+v, want retry_pending & blocked_by_killswitch", st)
	}
	if st.State != "Error" {
		t.Fatalf("state = %q, want Error (last attempt's failure)", st.State)
	}

	// Force the retry due: backoff must double, not retry at netlink speed.
	d.mu.Lock()
	d.autoRetryNextAt = time.Now().Add(-time.Second)
	d.mu.Unlock()
	d.supervisorTick()
	waitForCond(t, "second cert attempt", func() bool {
		return atomic.LoadInt64(&certHits) >= 2
	})
	waitForCond(t, "second reschedule", func() bool {
		d.mu.RLock()
		defer d.mu.RUnlock()
		return !d.autoRetryInFlight && d.autoRetryActive
	})
	d.mu.RLock()
	wait2 := time.Until(d.autoRetryNextAt)
	d.mu.RUnlock()
	if wait2 < 50*time.Second || wait2 > 70*time.Second {
		t.Fatalf("second retry in %v, want ~60s (doubled)", wait2)
	}
}

// The route gate: no default route yet -> no attempt is burned; the
// supervisor waits for reality instead of trusting systemd ordering.
// After autoRouteGateWait it attempts anyway (exotic setups).
func TestSupervisor_RouteGateDefersAttempt(t *testing.T) {
	var certHits int64
	d, cleanup := newSupervisorDaemon(t, &certHits)
	defer cleanup()
	d.hasDefaultRouteFn = func() bool { return false }

	d.activateAutoRetry()
	d.supervisorTick()
	time.Sleep(200 * time.Millisecond)
	if n := atomic.LoadInt64(&certHits); n != 0 {
		t.Fatalf("cert attempts with no default route = %d, want 0", n)
	}

	// Backdate the arm time past the gate window: attempt proceeds.
	d.mu.Lock()
	d.autoRetrySince = time.Now().Add(-autoRouteGateWait - time.Minute)
	d.mu.Unlock()
	d.supervisorTick()
	waitForCond(t, "attempt after gate window", func() bool {
		return atomic.LoadInt64(&certHits) >= 1
	})
}

// Explicit disconnect must stop the supervisor permanently (until a
// new connect/login): no further attempts even when forced due.
func TestSupervisor_DisconnectStopsRetries(t *testing.T) {
	var certHits int64
	d, cleanup := newSupervisorDaemon(t, &certHits)
	defer cleanup()

	d.activateAutoRetry()
	d.supervisorTick()
	waitForCond(t, "first attempt", func() bool { return atomic.LoadInt64(&certHits) >= 1 })

	resp := d.cmdDisconnect()
	if !resp.OK {
		t.Fatalf("disconnect failed: %s", resp.Error)
	}

	d.mu.Lock()
	d.autoRetryNextAt = time.Now().Add(-time.Second)
	d.mu.Unlock()
	d.supervisorTick()
	time.Sleep(200 * time.Millisecond)
	if n := atomic.LoadInt64(&certHits); n != 1 {
		t.Fatalf("cert attempts after disconnect = %d, want 1 (no retries)", n)
	}
	d.mu.RLock()
	stopped := d.userStopped && !d.autoRetryActive
	d.mu.RUnlock()
	if !stopped {
		t.Fatal("userStopped/autoRetryActive not set by disconnect")
	}
}

func TestSupervisor_PermanentClassification(t *testing.T) {
	wrapped := fmt.Errorf("request certificate: %w", &api.RequestError{HTTPStatus: 401, Code: 10013, Message: "refresh token invalid"})
	if !isPermanentConnectError(wrapped) {
		t.Error("wrapped 10013 should be permanent")
	}
	transient := fmt.Errorf("request certificate: %w", &api.RequestError{HTTPStatus: 500, Code: 5000})
	if isPermanentConnectError(transient) {
		t.Error("500 should be transient")
	}
	if isPermanentConnectError(errors.New("dial tcp: network is unreachable")) {
		t.Error("network unreachable should be transient")
	}
	if isPermanentConnectError(context.Canceled) {
		t.Error("context canceled must not classify permanent (stop comes from user intent)")
	}
	if !isPermanentConnectError(errNoSuitableServer) {
		t.Error("no suitable server should be permanent")
	}
}

// Reconciler: orphaned table with stop intent -> cleanup; missing
// table with desire -> preboot restore; present+desired -> untouched.
func TestReconciler_OrphanAndRestore(t *testing.T) {
	d := New(config.DefaultConfig(), api.NewClient(nil), nil)
	defer d.cancel()
	d.cfg.Connection.KillSwitch = true

	var cleanups, restores int64
	d.emergencyCleanup = func() error { atomic.AddInt64(&cleanups, 1); return nil }
	d.restorePrebootFn = func() (bool, error) { atomic.AddInt64(&restores, 1); return true, nil }

	// Desired (boot, no stop intent) + table present: leave it alone.
	d.killSwitchPresentFn = func() bool { return true }
	d.reconcileKillSwitchTick()
	if cleanups != 0 || restores != 0 {
		t.Fatalf("present+desired: cleanups=%d restores=%d, want 0/0", cleanups, restores)
	}

	// Desired + table missing (flushed): restore preboot policy.
	d.killSwitchPresentFn = func() bool { return false }
	d.reconcileKillSwitchTick()
	if restores != 1 || cleanups != 0 {
		t.Fatalf("missing+desired: restores=%d cleanups=%d, want 1/0", restores, cleanups)
	}

	// User stopped + table present: orphan cleanup.
	d.mu.Lock()
	d.userStopped = true
	d.mu.Unlock()
	d.killSwitchPresentFn = func() bool { return true }
	d.reconcileKillSwitchTick()
	if cleanups != 1 || restores != 1 {
		t.Fatalf("present+stopped: cleanups=%d restores=%d, want 1/1", cleanups, restores)
	}
}

// Logout with no live connection must lift orphaned kill switch
// state — previously it stranded the host (and the next boot).
func TestLogoutNoConnectionRunsOrphanCleanup(t *testing.T) {
	d := New(config.DefaultConfig(), api.NewClient(&api.Session{UID: "u", AccessToken: "a"}), nil)
	defer d.cancel()
	called := false
	d.emergencyCleanup = func() error { called = true; return nil }

	resp := d.cmdLogout()
	if !resp.OK {
		t.Fatalf("logout failed: %s", resp.Error)
	}
	if !called {
		t.Fatal("logout with no connection did not run orphan cleanup")
	}
}
