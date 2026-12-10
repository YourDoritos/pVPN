package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/YourDoritos/pvpn/internal/config"
)

func setupProfileTestDirs(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	cfgDir := filepath.Join(dir, "cfg")
	dataDir := filepath.Join(dir, "data")
	if err := os.MkdirAll(cfgDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(config.SetDirsForTest(cfgDir, dataDir))
	return cfgDir
}

func runProfilesForTest(t *testing.T, args ...string) {
	t.Helper()
	a := &app{out: io.Discard, err: io.Discard, opts: globalOptions{Format: "text"}}
	if e := a.runProfiles(args); e != nil {
		t.Fatalf("profiles %v: %s (exit %d)", args, e.Message, e.Exit)
	}
}

func TestCmdProfiles_AddRemoveSetDefault(t *testing.T) {
	setupProfileTestDirs(t)

	// add a profile
	runProfilesForTest(t, "add", "work",
		"--protocol", "stealth", "--country", "NO",
		"--preferred-countries", "NO,SE", "--killswitch",
		"--netshield", "2", "--p2p")

	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	p, ok := cfg.Profiles["work"]
	if !ok {
		t.Fatalf("profile not saved: %+v", cfg.Profiles)
	}
	if p.Protocol != "stealth" || p.Country != "NO" {
		t.Fatalf("fields not saved: %+v", p)
	}
	if len(p.PreferredCountries) != 2 || p.PreferredCountries[0] != "NO" {
		t.Fatalf("preferred countries not saved: %+v", p.PreferredCountries)
	}
	if p.KillSwitch == nil || !*p.KillSwitch {
		t.Fatalf("killswitch not saved: %+v", p.KillSwitch)
	}
	if p.NetShield == nil || *p.NetShield != 2 {
		t.Fatalf("netshield not saved: %+v", p.NetShield)
	}
	if !p.Filters.P2P {
		t.Fatal("p2p filter not saved")
	}

	// non-destructive update: add a flag, keep others
	runProfilesForTest(t, "add", "work", "--moderate-nat")
	cfg, _ = config.Load()
	p = cfg.Profiles["work"]
	if p.Protocol != "stealth" || p.Country != "NO" || !p.Filters.P2P {
		t.Fatalf("update clobbered existing fields: %+v", p)
	}
	if p.ModerateNAT == nil || !*p.ModerateNAT {
		t.Fatalf("new flag not applied: %+v", p.ModerateNAT)
	}

	// set-default
	runProfilesForTest(t, "set-default", "work")
	cfg, _ = config.Load()
	if cfg.DefaultProfile != "work" {
		t.Fatalf("default profile not set: %q", cfg.DefaultProfile)
	}

	// remove clears matching default
	runProfilesForTest(t, "remove", "work")
	cfg, _ = config.Load()
	if _, ok := cfg.Profiles["work"]; ok {
		t.Fatal("profile not removed")
	}
	if cfg.DefaultProfile != "" {
		t.Fatalf("default not cleared on removal: %q", cfg.DefaultProfile)
	}
}

func TestCmdProfiles_ClearDefault(t *testing.T) {
	setupProfileTestDirs(t)
	runProfilesForTest(t, "add", "p", "--protocol", "wireguard")
	runProfilesForTest(t, "set-default", "p")
	runProfilesForTest(t, "clear-default")
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DefaultProfile != "" {
		t.Fatalf("default not cleared: %q", cfg.DefaultProfile)
	}
	if _, ok := cfg.Profiles["p"]; !ok {
		t.Fatal("profile removed by clear-default")
	}
}

func TestCmdProfiles_MissingValueRejected(t *testing.T) {
	setupProfileTestDirs(t)
	a := &app{out: io.Discard, err: io.Discard, opts: globalOptions{Format: "text"}}
	e := a.runProfiles([]string{"add", "p", "--protocol"})
	if e == nil {
		t.Fatal("expected missing value error")
	}
	if e.Exit != exitUsage {
		t.Fatalf("exit = %d, want %d", e.Exit, exitUsage)
	}
}

func TestProfilesJSONOutput(t *testing.T) {
	setupProfileTestDirs(t)
	runProfilesForTest(t, "add", "work",
		"--protocol", "stealth", "--country", "NO",
		"--preferred-countries", "NO,SE", "--killswitch",
		"--netshield", "2", "--p2p")
	runProfilesForTest(t, "set-default", "work")

	var stdout, stderr bytes.Buffer
	if code := run([]string{"profiles", "list", "--json"}, &stdout, &stderr); code != exitOK {
		t.Fatalf("exit = %d, stderr=%s", code, stderr.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr should be empty under --json, got %q", stderr.String())
	}
	if !json.Valid(stdout.Bytes()) {
		t.Fatalf("stdout is not a single JSON document: %q", stdout.String())
	}

	var env struct {
		SchemaVersion int  `json:"schema_version"`
		OK            bool `json:"ok"`
		Data          struct {
			DefaultProfile *string `json:"default_profile"`
			Count          int     `json:"count"`
			Profiles       []struct {
				Name               string   `json:"name"`
				Default            bool     `json:"default"`
				Protocol           *string  `json:"protocol"`
				Country            *string  `json:"country"`
				Countries          []string `json:"countries"`
				PreferredCountries []string `json:"preferred_countries"`
				KillSwitch         *bool    `json:"killswitch"`
				NetShield          *int     `json:"netshield"`
				CustomDNS          []string `json:"custom_dns"`
				Filters            struct {
					Country *string `json:"country"`
					P2P     bool    `json:"p2p"`
				} `json:"filters"`
			} `json:"profiles"`
		} `json:"data"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &env); err != nil {
		t.Fatalf("decode: %v\n%s", err, stdout.String())
	}
	if env.SchemaVersion != schemaVersion || !env.OK {
		t.Fatalf("unexpected envelope: %+v", env)
	}
	if env.Data.DefaultProfile == nil || *env.Data.DefaultProfile != "work" || env.Data.Count != 1 {
		t.Fatalf("unexpected data header: %+v", env.Data)
	}
	if len(env.Data.Profiles) != 1 {
		t.Fatalf("profiles = %d, want 1", len(env.Data.Profiles))
	}
	p := env.Data.Profiles[0]
	if p.Name != "work" || !p.Default {
		t.Fatalf("unexpected profile identity: %+v", p)
	}
	if p.Protocol == nil || *p.Protocol != "stealth" || p.Country == nil || *p.Country != "NO" {
		t.Fatalf("unexpected profile fields: %+v", p)
	}
	if p.KillSwitch == nil || !*p.KillSwitch || p.NetShield == nil || *p.NetShield != 2 {
		t.Fatalf("optional bool/int fields lost: %+v", p)
	}
	if len(p.PreferredCountries) != 2 || p.PreferredCountries[0] != "NO" {
		t.Fatalf("preferred countries = %v", p.PreferredCountries)
	}
	if !p.Filters.P2P {
		t.Fatalf("filters not serialized: %+v", p.Filters)
	}

	// Present-but-absent optionals must be explicit null, and arrays must
	// always be arrays, not null or omitted.
	var raw struct {
		Data struct {
			Profiles []map[string]interface{} `json:"profiles"`
		} `json:"data"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	pm := raw.Data.Profiles[0]
	for _, key := range []string{"reconnect", "vpn_accelerator", "moderate_nat", "port_forwarding"} {
		if v, ok := pm[key]; !ok || v != nil {
			t.Fatalf("%s = %v (present=%v), want explicit null", key, v, ok)
		}
	}
	for _, key := range []string{"countries", "custom_dns"} {
		v, ok := pm[key]
		if !ok {
			t.Fatalf("%s key missing", key)
		}
		if _, ok := v.([]interface{}); !ok {
			t.Fatalf("%s = %v, want array", key, v)
		}
	}
	filters, ok := pm["filters"].(map[string]interface{})
	if !ok {
		t.Fatalf("filters = %v, want object", pm["filters"])
	}
	if v, ok := filters["country"]; !ok || v != nil {
		t.Fatalf("filters.country = %v (present=%v), want explicit null", v, ok)
	}
}
