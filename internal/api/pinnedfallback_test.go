package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// When every pinned API IP is unreachable (stale pins after a Proton
// address rotation while offline), the dialer must fall back to
// system DNS rather than failing the request outright — otherwise
// stale pins + the kill switch allowlist (same stale IPs) deadlock
// the boot-time connect permanently.
func TestPinnedDialFallsBackToDNSWhenPinsUnreachable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"VPN":{"MaxTier":2,"PlanTitle":"Proton Unlimited"}}`))
	}))
	defer srv.Close()

	// Reach the server by the name "localhost" while the pinned IP
	// (::1 — the test server listens on IPv4 only) refuses instantly.
	base := strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)
	client := NewClient(&Session{UID: "u", AccessToken: "a", RefreshToken: "r"})
	client.SetBaseURL(base)
	client.SetPinnedAPIIPs([]string{"::1"})

	info, err := client.GetVPNInfo(t.Context())
	if err != nil {
		t.Fatalf("GetVPNInfo with dead pins: %v (want DNS fallback success)", err)
	}
	if info.VPN.MaxTier != 2 {
		t.Fatalf("MaxTier = %d, want 2", info.VPN.MaxTier)
	}
}
