package daemon

import (
	"testing"

	"github.com/YourDoritos/pvpn/internal/api"
	"github.com/YourDoritos/pvpn/internal/config"
)

func boolp(v bool) *bool { return &v }
func intp(v int) *int    { return &v }

func TestApplyProfile_AppliesConditionsAndDoesNotWeakenKillSwitch(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Profiles["secure-work"] = config.Profile{
		Protocol:           "stealth",
		KillSwitch:         boolp(true),
		Reconnect:          boolp(true),
		NetShield:          intp(2),
		VPNAccelerator:     boolp(false),
		ModerateNAT:        boolp(true),
		PortForwarding:     boolp(false),
		CustomDNS:          []string{"10.2.0.1"},
		PreferredCountries: []string{"NO", "SE"},
		Filters:            config.ServerFilter{P2P: true, Streaming: true, FreeOnly: true},
	}

	applyProfile(cfg, "secure-work")

	if cfg.Connection.Protocol != "stealth" || !cfg.Connection.KillSwitch || !cfg.Connection.Reconnect {
		t.Fatalf("connection profile not applied: %+v", cfg.Connection)
	}
	if cfg.Features.NetShield != 2 || cfg.Features.VPNAccelerator || !cfg.Features.ModerateNAT || cfg.Features.PortForwarding {
		t.Fatalf("feature profile not applied: %+v", cfg.Features)
	}
	if len(cfg.Server.PreferredCountries) != 2 || cfg.Server.PreferredCountries[0] != "NO" {
		t.Fatalf("preferred countries not applied: %+v", cfg.Server.PreferredCountries)
	}
}

func TestProfileFilter_MergesServerConditions(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Profiles["p2p-free"] = config.Profile{
		Filters: config.ServerFilter{FreeOnly: true, P2P: true, OnlineOnly: true},
	}

	f := profileFilter(cfg, "p2p-free", api.ServerFilter{})
	if !f.FreeOnly || !f.P2P || !f.OnlineOnly {
		t.Fatalf("profile filter not merged: %+v", f)
	}
}

func TestFindServerWithPreferences_OrderedCountryFallback(t *testing.T) {
	servers := []api.LogicalServer{
		{Name: "DE#1", ExitCountry: "DE", Status: 1, Tier: api.ServerTierFree, Score: 1, Load: 1},
		{Name: "NO#1", ExitCountry: "NO", Status: 1, Tier: api.ServerTierFree, Score: 50, Load: 50},
		{Name: "SE#1", ExitCountry: "SE", Status: 1, Tier: api.ServerTierFree, Score: 2, Load: 2},
	}

	got := findServerWithPreferences(servers, api.ServerFilter{OnlineOnly: true}, 0, []string{"NO", "SE"})
	if got == nil || got.Name != "NO#1" {
		t.Fatalf("preferred country order not honored: %+v", got)
	}
}

func TestApplyProfile_PreferredCountriesTakesPrecedenceOverCountries(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Profiles["p"] = config.Profile{
		Countries:          []string{"DE", "FR"},
		PreferredCountries: []string{"NO"},
	}
	applyProfile(cfg, "p")
	if len(cfg.Server.PreferredCountries) != 1 || cfg.Server.PreferredCountries[0] != "NO" {
		t.Fatalf("preferred_countries should win over countries: %+v", cfg.Server.PreferredCountries)
	}

	cfg2 := config.DefaultConfig()
	cfg2.Profiles["p"] = config.Profile{Countries: []string{"DE", "FR"}}
	applyProfile(cfg2, "p")
	if len(cfg2.Server.PreferredCountries) != 2 || cfg2.Server.PreferredCountries[0] != "DE" {
		t.Fatalf("countries should seed preferred list when preferred_countries unset: %+v", cfg2.Server.PreferredCountries)
	}
}

func TestApplyProfile_ProtocolIsApplied(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Connection.Protocol = "smart"
	cfg.Profiles["s"] = config.Profile{Protocol: "stealth"}
	applyProfile(cfg, "s")
	if cfg.Connection.Protocol != "stealth" {
		t.Fatalf("profile protocol not applied: %q", cfg.Connection.Protocol)
	}
	// Unknown profile leaves config untouched.
	applyProfile(cfg, "does-not-exist")
	if cfg.Connection.Protocol != "stealth" {
		t.Fatalf("unknown profile mutated config: %q", cfg.Connection.Protocol)
	}
}
