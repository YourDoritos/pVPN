package daemon

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/YourDoritos/pvpn/internal/api"
	"github.com/YourDoritos/pvpn/internal/config"
	"github.com/YourDoritos/pvpn/internal/ipc"
)

func newAuthedTestDaemon(t *testing.T) *Daemon {
	t.Helper()
	client := api.NewClient(&api.Session{UID: "u", AccessToken: "a", RefreshToken: "r"})
	d := New(config.DefaultConfig(), client, nil)
	t.Cleanup(d.cancel)
	return d
}

func decodeStatus(t *testing.T, resp *ipc.Response) ipc.StatusData {
	t.Helper()
	if !resp.OK {
		t.Fatalf("status failed: %s", resp.Error)
	}
	var data ipc.StatusData
	if err := json.Unmarshal(resp.Data, &data); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	return data
}

func TestCmdStatusCanonicalStates(t *testing.T) {
	d := newAuthedTestDaemon(t)

	// Idle after auth must be canonically "Disconnected", not the old
	// lowercase value.
	if got := decodeStatus(t, d.cmdStatus()).State; got != "Disconnected" {
		t.Fatalf("idle state = %q, want Disconnected", got)
	}

	// An accepted connect that has not finished must report Connecting
	// with the requested target so polling clients do not see
	// Disconnected mid-connect.
	d.mu.Lock()
	d.connectInFlight = true
	d.connectingServer = "DE#1"
	d.connectingCountry = "DE"
	d.connectingEntry = "CH"
	d.mu.Unlock()

	got := decodeStatus(t, d.cmdStatus())
	if got.State != "Connecting" || got.Server != "DE#1" || got.Country != "DE" || got.EntryCountry != "CH" {
		t.Fatalf("connecting status = %+v", got)
	}

	// A failed connect keeps the reason instead of collapsing to
	// Disconnected.
	d.mu.Lock()
	d.connectInFlight = false
	d.connectingServer = ""
	d.connectingCountry = ""
	d.connectingEntry = ""
	d.lastError = "certificate request failed"
	d.mu.Unlock()

	got = decodeStatus(t, d.cmdStatus())
	if got.State != "Error" || got.LastError != "certificate request failed" {
		t.Fatalf("error status = %+v", got)
	}

	// Disconnect clears the error.
	d.mu.Lock()
	d.lastError = ""
	d.mu.Unlock()
	if got := decodeStatus(t, d.cmdStatus()).State; got != "Disconnected" {
		t.Fatalf("cleared state = %q, want Disconnected", got)
	}
}

func TestCmdStatusUnauthenticated(t *testing.T) {
	d := New(config.DefaultConfig(), api.NewClient(nil), nil)
	t.Cleanup(d.cancel)

	got := decodeStatus(t, d.cmdStatus())
	if got.State != "not_authenticated" {
		t.Fatalf("state = %q, want not_authenticated", got.State)
	}
}

func TestCmdServersIncludesOffline(t *testing.T) {
	d := newAuthedTestDaemon(t)
	d.mu.Lock()
	d.serverList = []api.LogicalServer{
		{
			Name:        "DE#1",
			ExitCountry: "DE",
			City:        "Berlin",
			Load:        10,
			Status:      1,
			Features:    api.ServerFeatureP2P,
			Servers:     []api.PhysicalServer{{EntryIP: "198.51.100.1", Status: 1}},
		},
		{
			Name:        "FR#1",
			ExitCountry: "FR",
			City:        "Paris",
			Load:        90,
			Status:      0,
			Features:    api.ServerFeatureIPv6,
			Servers:     []api.PhysicalServer{{EntryIP: "198.51.100.2", Status: 0}},
		},
	}
	d.mu.Unlock()

	resp := d.cmdServers()
	if !resp.OK {
		t.Fatalf("servers failed: %s", resp.Error)
	}
	var data ipc.ServersData
	if err := json.Unmarshal(resp.Data, &data); err != nil {
		t.Fatalf("decode servers: %v", err)
	}
	if data.Authenticated == nil || !*data.Authenticated {
		t.Fatalf("authenticated = %v, want true", data.Authenticated)
	}
	if data.Total != 2 || len(data.Servers) != 2 {
		t.Fatalf("total=%d len=%d, want 2/2", data.Total, len(data.Servers))
	}

	byName := map[string]ipc.ServerEntry{}
	for _, s := range data.Servers {
		byName[s.Name] = s
	}
	if !byName["DE#1"].Online || byName["FR#1"].Online {
		t.Fatalf("online flags wrong: %+v", byName)
	}
	if byName["DE#1"].City != "Berlin" || byName["DE#1"].Features != api.ServerFeatureP2P {
		t.Fatalf("server payload lost fields: %+v", byName["DE#1"])
	}
}

func TestCmdDaemonInfo(t *testing.T) {
	d := newAuthedTestDaemon(t)
	d.SetVersion("v9.9.9")
	d.mu.Lock()
	d.socketPath = "/run/pvpn/test.sock"
	d.startedAt = time.Now().Add(-10 * time.Second)
	d.mu.Unlock()

	resp := d.cmdDaemonInfo()
	if !resp.OK {
		t.Fatalf("daemon-info failed: %s", resp.Error)
	}
	var info ipc.DaemonInfo
	if err := json.Unmarshal(resp.Data, &info); err != nil {
		t.Fatalf("decode daemon-info: %v", err)
	}
	if !info.Reachable || info.SocketPath != "/run/pvpn/test.sock" || info.Version != "v9.9.9" {
		t.Fatalf("unexpected info: %+v", info)
	}
	if !info.Authenticated {
		t.Fatal("expected authenticated")
	}
	if info.UptimeSec < 9 {
		t.Fatalf("uptime = %d, want >= 9", info.UptimeSec)
	}
}

func TestCmdConnectErrorCodes(t *testing.T) {
	params, _ := json.Marshal(ipc.ConnectParams{Server: "DE#1"})

	// Not authenticated.
	unauth := New(config.DefaultConfig(), api.NewClient(nil), nil)
	t.Cleanup(unauth.cancel)
	resp := unauth.cmdConnect(params)
	if resp.OK || resp.Code != ipc.CodeNotAuthenticated {
		t.Fatalf("unauthenticated connect = %+v", resp)
	}

	// Authenticated but no servers loaded.
	d := newAuthedTestDaemon(t)
	resp = d.cmdConnect(params)
	if resp.OK || resp.Code != ipc.CodeNoServers {
		t.Fatalf("no-servers connect = %+v", resp)
	}

	// Unknown server.
	d.mu.Lock()
	d.serverList = []api.LogicalServer{{
		Name: "DE#1", ExitCountry: "DE", Status: 1,
		Servers: []api.PhysicalServer{{EntryIP: "198.51.100.1", Status: 1}},
	}}
	d.mu.Unlock()
	missing, _ := json.Marshal(ipc.ConnectParams{Server: "NOPE"})
	resp = d.cmdConnect(missing)
	if resp.OK || resp.Code != ipc.CodeInvalidParams {
		t.Fatalf("unknown server connect = %+v", resp)
	}

	// Malformed params.
	resp = d.cmdConnect(json.RawMessage(`{"server":42}`))
	if resp.OK || resp.Code != ipc.CodeInvalidParams {
		t.Fatalf("bad params connect = %+v", resp)
	}
}
