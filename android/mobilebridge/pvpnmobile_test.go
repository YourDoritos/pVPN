package pvpnmobile

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/YourDoritos/pvpn/internal/api"
)

type recordedCert struct {
	body api.CertificateRequest
	hits int
}

// freeAccountServer mimics the three endpoints the bridge uses, for a
// free account (MaxTier 0) with one free and one paid server.
func freeAccountServer(t *testing.T, cert *recordedCert) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/vpn/v2", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"Code":1000,"VPN":{"PlanTitle":"Proton Free","MaxTier":0,"MaxConnect":1}}`))
	})
	mux.HandleFunc("/vpn/v1/logicals", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"Code":1000,"LogicalServers":[
			{"Name":"NL-FREE#1","ExitCountry":"NL","EntryCountry":"NL","City":"Amsterdam","Tier":0,"Features":0,"Score":1,"Load":10,"Status":1,
			 "Servers":[{"EntryIP":"198.51.100.10","Status":1,"X25519PublicKey":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="}]},
			{"Name":"NL#1","ExitCountry":"NL","EntryCountry":"NL","City":"Amsterdam","Tier":2,"Features":4,"Score":1,"Load":5,"Status":1,
			 "Servers":[{"EntryIP":"198.51.100.20","Status":1,"X25519PublicKey":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="}]}
		]}`))
	})
	mux.HandleFunc("/vpn/v1/location", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"Code":1000,"IP":"203.0.113.7","Country":"CA","ISP":"Datacamp"}`))
	})
	mux.HandleFunc("/vpn/v1/certificate", func(w http.ResponseWriter, r *http.Request) {
		cert.hits++
		if err := json.NewDecoder(r.Body).Decode(&cert.body); err != nil {
			t.Errorf("decode cert request: %v", err)
		}
		exp := time.Now().Add(7 * 24 * time.Hour).Unix()
		ref := time.Now().Add(6 * 24 * time.Hour).Unix()
		json.NewEncoder(w).Encode(map[string]interface{}{
			"Code": 1000, "Certificate": "unused", "Mode": "persistent",
			"ExpirationTime": exp, "RefreshTime": ref,
		})
	})
	return httptest.NewServer(mux)
}

func newTestClient(t *testing.T, ts *httptest.Server) *Client {
	t.Helper()
	c, err := NewClient(`{"uid":"u1","access_token":"a","refresh_token":"r","login_email":"free@example.com"}`)
	if err != nil {
		t.Fatal(err)
	}
	c.client.SetBaseURL(ts.URL)
	return c
}

func decode(t *testing.T, s string) map[string]interface{} {
	t.Helper()
	var m map[string]interface{}
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatalf("bridge returned non-JSON %q: %v", s, err)
	}
	return m
}

func TestFreeAccountSeesOnlyTierZero(t *testing.T) {
	rec := &recordedCert{}
	ts := freeAccountServer(t, rec)
	defer ts.Close()
	c := newTestClient(t, ts)

	got := decode(t, c.Servers())
	if got["ok"] != true {
		t.Fatalf("Servers failed: %v", got)
	}
	servers := got["servers"].([]interface{})
	if len(servers) != 1 {
		t.Fatalf("free account must see exactly the Tier-0 server, got %v", servers)
	}
}

func TestLocation(t *testing.T) {
	rec := &recordedCert{}
	ts := freeAccountServer(t, rec)
	defer ts.Close()
	c := newTestClient(t, ts)

	got := decode(t, c.Location())
	if got["ok"] != true || got["ip"] != "203.0.113.7" || got["country"] != "CA" {
		t.Fatalf("unexpected location: %v", got)
	}
}

func TestFreeAccountCannotConnectToPaidServer(t *testing.T) {
	rec := &recordedCert{}
	ts := freeAccountServer(t, rec)
	defer ts.Close()
	c := newTestClient(t, ts)

	got := decode(t, c.ConnectConfig("NL#1"))
	if got["ok"] != false {
		t.Fatalf("paid server must be refused for a free account, got %v", got)
	}
	if rec.hits != 0 {
		t.Fatalf("certificate must not be requested for a refused server, hits=%d", rec.hits)
	}
}

func TestFreeConnectConfigAndCertFeatures(t *testing.T) {
	rec := &recordedCert{}
	ts := freeAccountServer(t, rec)
	defer ts.Close()
	c := newTestClient(t, ts)

	got := decode(t, c.ConnectConfig("NL-FREE#1"))
	if got["ok"] != true {
		t.Fatalf("ConnectConfig failed: %v", got)
	}
	cfg := got["config"].(string)
	for _, want := range []string{
		"[Interface]", "PrivateKey = ", "Address = 10.2.0.2/32", "DNS = 10.2.0.1",
		"Endpoint = 198.51.100.10:51820", "198.51.100.10",
	} {
		if !strings.Contains(cfg, want) {
			t.Errorf("config missing %q:\n%s", want, cfg)
		}
	}
	// Endpoint IP must be an IP literal: the WireGuard Android tunnel
	// library pre-resolves hostnames with retries and fails on error.
	if strings.Contains(cfg, "198.51.100.10:51820") == false {
		t.Errorf("expected literal endpoint in config:\n%s", cfg)
	}

	if rec.hits != 1 {
		t.Fatalf("expected one certificate request, got %d", rec.hits)
	}
	f := rec.body.Features
	if f.NetShieldLevel != 0 || f.SplitTCP || f.PortForwarding || !f.RandomNAT {
		t.Errorf("free cert features must be all-off (RandomNAT on), got %+v", f)
	}
	if rec.body.DeviceName != "pvpn-android" || rec.body.Mode != "persistent" {
		t.Errorf("unexpected cert request identity: %+v", rec.body)
	}

	// Second connect reuses the cached certificate (rate-limit hygiene).
	got2 := decode(t, c.ConnectConfig("NL-FREE#1"))
	if got2["ok"] != true {
		t.Fatalf("second ConnectConfig failed: %v", got2)
	}
	if rec.hits != 1 {
		t.Fatalf("cached certificate must be reused, hits=%d", rec.hits)
	}
}
