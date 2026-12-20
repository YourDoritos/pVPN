package daemon

import (
	"errors"
	"testing"

	"github.com/YourDoritos/pvpn/internal/api"
	"github.com/YourDoritos/pvpn/internal/config"
)

// Regression test for the wedged-boot lockout: when auto-connect fails
// before a Connection exists (e.g. certificate verification), the preboot
// kill switch table is loaded but d.conn is nil. cmdDisconnect must still
// tear that orphaned state down instead of reporting a clean Disconnected.
func TestCmdDisconnectNoConnectionRunsEmergencyCleanup(t *testing.T) {
	d := New(config.DefaultConfig(), api.NewClient(nil), nil)
	defer d.cancel()

	called := false
	d.emergencyCleanup = func() error { called = true; return nil }

	resp := d.cmdDisconnect()
	if !resp.OK {
		t.Fatalf("cmdDisconnect failed: %s", resp.Error)
	}
	if !called {
		t.Fatal("emergency cleanup was not invoked for nil-connection disconnect")
	}
}

func TestCmdDisconnectNoConnectionEmergencyFailureSurfaces(t *testing.T) {
	d := New(config.DefaultConfig(), api.NewClient(nil), nil)
	defer d.cancel()

	d.emergencyCleanup = func() error { return errors.New("nft delete table failed") }

	resp := d.cmdDisconnect()
	if resp.OK {
		t.Fatal("cmdDisconnect reported OK despite failed emergency cleanup")
	}
}
