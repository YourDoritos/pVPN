package main

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/YourDoritos/pvpn/internal/ipc"
)

func TestParseArgs(t *testing.T) {
	tests := []struct {
		name       string
		argv       []string
		wantFormat string
		wantRest   []string
		wantErr    bool
	}{
		{
			name:       "json before command",
			argv:       []string{"--json", "status"},
			wantFormat: "json",
			wantRest:   []string{"status"},
		},
		{
			name:       "json after command",
			argv:       []string{"status", "--json"},
			wantFormat: "json",
			wantRest:   []string{"status"},
		},
		{
			name:       "format waybar with value",
			argv:       []string{"status", "--format", "waybar"},
			wantFormat: "waybar",
			wantRest:   []string{"status"},
		},
		{
			name:       "format equals and case normalization",
			argv:       []string{"--format=JSON", "status"},
			wantFormat: "json",
			wantRest:   []string{"status"},
		},
		{
			name:       "template implies template format",
			argv:       []string{"status", "--template", "{{.Data.State}}"},
			wantFormat: "template",
			wantRest:   []string{"status"},
		},
		{
			name:       "flags do not eat command flags",
			argv:       []string{"servers", "--country", "DE", "--json", "--limit", "3"},
			wantFormat: "json",
			wantRest:   []string{"servers", "--country", "DE", "--limit", "3"},
		},
		{
			name:       "json version",
			argv:       []string{"--json", "--version"},
			wantFormat: "json",
			wantRest:   []string{"version"},
		},
		{
			name:       "help overrides command",
			argv:       []string{"status", "--help"},
			wantFormat: "text",
			wantRest:   []string{"help"},
		},
		{
			name:    "format needs value",
			argv:    []string{"status", "--format"},
			wantErr: true,
		},
		{
			name:    "unknown format",
			argv:    []string{"status", "--format", "yaml"},
			wantErr: true,
		},
		{
			name:    "json and template conflict",
			argv:    []string{"--json", "--template", "x", "status"},
			wantErr: true,
		},
		{
			name:    "json and waybar conflict",
			argv:    []string{"--json", "--format", "waybar", "status"},
			wantErr: true,
		},
		{
			name:    "template format without template",
			argv:    []string{"status", "--format", "template"},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts, rest, err := parseArgs(tt.argv)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected error, got opts=%+v rest=%v", opts, rest)
				}
				if err.Exit != exitUsage {
					t.Fatalf("exit code = %d, want %d", err.Exit, exitUsage)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if opts.Format != tt.wantFormat {
				t.Fatalf("format = %q, want %q", opts.Format, tt.wantFormat)
			}
			if !reflect.DeepEqual(rest, tt.wantRest) {
				t.Fatalf("rest = %v, want %v", rest, tt.wantRest)
			}
		})
	}
}

func TestRunUsageErrorUnderJSON(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"--json", "--format", "bogus", "status"}, &stdout, &stderr)

	if code != exitUsage {
		t.Fatalf("exit = %d, want %d", code, exitUsage)
	}
	var env struct {
		SchemaVersion int  `json:"schema_version"`
		OK            bool `json:"ok"`
		Error         struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &env); err != nil {
		t.Fatalf("stdout is not a single JSON document: %v\n%s", err, stdout.String())
	}
	if env.SchemaVersion != schemaVersion || env.OK {
		t.Fatalf("unexpected envelope: %+v", env)
	}
	if env.Error.Code != ipc.CodeInvalidParams {
		t.Fatalf("code = %q, want %q", env.Error.Code, ipc.CodeInvalidParams)
	}
	if strings.TrimSpace(stderr.String()) != "" {
		t.Fatalf("stderr should be empty under --json, got %q", stderr.String())
	}
}

func TestRunUnknownCommandJSON(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"bogus", "--json"}, &stdout, &stderr)
	if code != exitUsage {
		t.Fatalf("exit = %d, want %d", code, exitUsage)
	}
	if !json.Valid(stdout.Bytes()) {
		t.Fatalf("stdout is not valid JSON: %q", stdout.String())
	}
	if !strings.Contains(stdout.String(), `"code":"invalid_params"`) {
		t.Fatalf("missing invalid_params: %s", stdout.String())
	}
}

func TestDecodeFeatures(t *testing.T) {
	tests := []struct {
		mask int
		want []string
	}{
		{0, []string{}},
		{1, []string{"secure_core"}},
		{2, []string{"tor"}},
		{4, []string{"p2p"}},
		{8, []string{"streaming"}},
		{16, []string{"ipv6"}},
		{4 | 8 | 16, []string{"p2p", "streaming", "ipv6"}},
		{1 | 2 | 4 | 8 | 16, []string{"secure_core", "tor", "p2p", "streaming", "ipv6"}},
	}
	for _, tt := range tests {
		got := decodeFeatures(tt.mask)
		if got == nil {
			t.Fatalf("mask %d: got nil, want empty non-nil slice", tt.mask)
		}
		if !reflect.DeepEqual(got, tt.want) {
			t.Fatalf("mask %d: got %v, want %v", tt.mask, got, tt.want)
		}
	}
}

func TestSummarizeServersDeterministicBest(t *testing.T) {
	servers := []ipc.ServerEntry{
		{Name: "DE#3", Country: "DE", City: "Berlin", Load: 50, Online: false},
		{Name: "DE#2", Country: "DE", City: "Frankfurt", Load: 40, Online: true},
		{Name: "DE#1", Country: "DE", City: "Berlin", Load: 40, Online: true},
		{Name: "FR#1", Country: "FR", City: "Paris", Load: 10, Online: false},
	}
	got := summarizeServers(servers)
	if len(got) != 2 {
		t.Fatalf("got %d countries, want 2: %+v", len(got), got)
	}
	if got[0].Code != "DE" || got[1].Code != "FR" {
		t.Fatalf("countries not sorted: %+v", got)
	}
	// Online beats offline, then lowest load, then lexicographic name.
	if got[0].BestServer != "DE#1" || got[0].BestLoad != 40 || got[0].Count != 3 {
		t.Fatalf("unexpected DE summary: %+v", got[0])
	}
	if !reflect.DeepEqual(got[0].Cities, []string{"Berlin", "Frankfurt"}) {
		t.Fatalf("cities not sorted: %v", got[0].Cities)
	}
	if got[1].BestServer != "FR#1" || got[1].BestLoad != 10 || got[1].Count != 1 {
		t.Fatalf("unexpected FR summary: %+v", got[1])
	}
}

func TestFilterServers(t *testing.T) {
	servers := []ipc.ServerEntry{
		{Name: "DE#1", Country: "DE", Online: true, Features: 4},
		{Name: "DE#2", Country: "DE", Online: false, Features: 4 | 8},
		{Name: "US#1", Country: "US", Online: true, Features: 16},
	}

	online := filterServers(servers, serverFilters{onlineOnly: true})
	if len(online) != 2 {
		t.Fatalf("online-only got %d, want 2", len(online))
	}

	all := filterServers(servers, serverFilters{})
	if len(all) != 3 {
		t.Fatalf("all got %d, want 3", len(all))
	}

	de := filterServers(servers, serverFilters{country: "de"})
	if len(de) != 2 || de[0].Country != "DE" || de[1].Country != "DE" {
		t.Fatalf("country filter got %+v", de)
	}

	p2p := filterServers(servers, serverFilters{p2p: true})
	if len(p2p) != 2 {
		t.Fatalf("p2p filter got %d, want 2", len(p2p))
	}

	streamingOnline := filterServers(servers, serverFilters{onlineOnly: true, streaming: true})
	if len(streamingOnline) != 0 {
		t.Fatalf("online+streaming got %+v, want none", streamingOnline)
	}
}

func TestBuildStatusOutputNullsAndStates(t *testing.T) {
	out := buildStatusOutput(&ipc.StatusData{State: "disconnected"})
	if out.State != "Disconnected" {
		t.Fatalf("state = %q", out.State)
	}
	if out.Server != nil || out.ServerIP != nil || out.Country != nil || out.LastError != nil || out.Profile != nil {
		t.Fatalf("optional fields should be nil: %+v", out)
	}
	if out.DurationSec != 0 || out.RxBytes != 0 || out.TxBytes != 0 {
		t.Fatalf("numeric counters should default to 0: %+v", out)
	}

	connected := buildStatusOutput(&ipc.StatusData{
		State:       "Connected",
		Server:      "DE#1",
		Duration:    90,
		ConnectedAt: "2026-01-02T03:04:05Z",
		Profile:     "work",
	})
	if connected.State != "Connected" {
		t.Fatalf("state = %q", connected.State)
	}
	if connected.Server == nil || *connected.Server != "DE#1" {
		t.Fatalf("server = %v", connected.Server)
	}
	if connected.ConnectedAt == nil || *connected.ConnectedAt != "2026-01-02T03:04:05Z" {
		t.Fatalf("connected_at = %v", connected.ConnectedAt)
	}
	if connected.Profile == nil || *connected.Profile != "work" {
		t.Fatalf("profile = %v, want work", connected.Profile)
	}
}

func TestBuildStatusOutputDerivesConnectedAt(t *testing.T) {
	out := buildStatusOutput(&ipc.StatusData{State: "Connected", Duration: 60})
	if out.ConnectedAt == nil || *out.ConnectedAt == "" {
		t.Fatalf("expected derived connected_at, got %v", out.ConnectedAt)
	}
}

func TestRenderTemplateHelpers(t *testing.T) {
	var buf bytes.Buffer
	err := renderTemplate(&buf, `{{.Data.State}}|{{duration .Data.DurationSec}}|{{bytes .Data.RxBytes}}|{{upper .Data.State}}`, "status", statusOutput{
		State:       "Connected",
		DurationSec: 3661,
		RxBytes:     1024,
	})
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	want := "Connected|1h 1m 1s|1.0 KB|CONNECTED\n"
	if buf.String() != want {
		t.Fatalf("got %q, want %q", buf.String(), want)
	}
}

func TestRenderTemplateAddsFinalNewline(t *testing.T) {
	var buf bytes.Buffer
	if err := renderTemplate(&buf, `{{.Data.State}}`, "status", statusOutput{State: "Disconnected"}); err != nil {
		t.Fatalf("render: %v", err)
	}
	if buf.String() != "Disconnected\n" {
		t.Fatalf("got %q", buf.String())
	}
}

func TestConnectOutputNulls(t *testing.T) {
	ack := buildConnectOutput(&ipc.ConnectAck{State: "Connecting"}, "fastest")
	ack.Action = "connect"

	b, err := json.Marshal(ack)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]interface{}
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"entry_country", "protocol", "country"} {
		v, ok := raw[key]
		if !ok {
			t.Fatalf("key %q missing; want explicit null: %s", key, b)
		}
		if v != nil {
			t.Fatalf("key %q = %v, want null", key, v)
		}
	}
	if raw["server"] != "fastest" || raw["state"] != "Connecting" {
		t.Fatalf("unexpected ack: %s", b)
	}
}

func TestFromIPCMapping(t *testing.T) {
	tests := []struct {
		err      error
		wantExit int
		wantCode string
	}{
		{&ipc.ProtocolError{Code: ipc.CodeNotAuthenticated, Message: "no"}, exitAuth, ipc.CodeNotAuthenticated},
		{&ipc.ProtocolError{Code: ipc.CodeTwoFARequired, Message: "2fa"}, exitAuth, ipc.CodeTwoFARequired},
		{&ipc.ProtocolError{Code: ipc.CodeInvalidParams, Message: "bad"}, exitUsage, ipc.CodeInvalidParams},
		{&ipc.ProtocolError{Code: ipc.CodeNoServers, Message: "none"}, exitRuntime, ipc.CodeNoServers},
		{&ipc.ProtocolError{Code: ipc.CodeDaemonUnavailable, Message: "down"}, exitDaemonUnavailable, ipc.CodeDaemonUnavailable},
		{&ipc.ProtocolError{Message: "legacy"}, exitRuntime, ipc.CodeRuntimeError},
		{ipc.ErrUnavailable, exitDaemonUnavailable, ipc.CodeDaemonUnavailable},
	}
	for _, tt := range tests {
		got := fromIPC(tt.err)
		if got.Exit != tt.wantExit || got.Code != tt.wantCode {
			t.Fatalf("%v: got exit=%d code=%q, want exit=%d code=%q", tt.err, got.Exit, got.Code, tt.wantExit, tt.wantCode)
		}
	}
}

func TestParseServerArgs(t *testing.T) {
	f, err := parseServerArgs(nil)
	if err != nil {
		t.Fatal(err)
	}
	if !f.onlineOnly || f.all {
		t.Fatalf("default should be online-only: %+v", f)
	}

	f, err = parseServerArgs([]string{"--all", "--country=de", "--limit", "5", "--p2p"})
	if err != nil {
		t.Fatal(err)
	}
	if f.onlineOnly || !f.all || f.country != "DE" || f.limit != 5 || !f.p2p {
		t.Fatalf("unexpected filters: %+v", f)
	}

	if _, err := parseServerArgs([]string{"--all", "--online-only"}); err == nil {
		t.Fatal("expected conflict error")
	}
	if _, err := parseServerArgs([]string{"--limit", "-1"}); err == nil {
		t.Fatal("expected negative limit error")
	}
	if _, err := parseServerArgs([]string{"--bogus"}); err == nil {
		t.Fatal("expected unknown flag error")
	}
}

func TestParseConnectArgs(t *testing.T) {
	opts, err := parseConnectArgs([]string{"DE#5", "--protocol", "stealth", "--profile=work"})
	if err != nil {
		t.Fatal(err)
	}
	if opts.server != "DE#5" || opts.protocol != "stealth" || opts.profile != "work" {
		t.Fatalf("unexpected opts: %+v", opts)
	}

	opts, err = parseConnectArgs(nil)
	if err != nil {
		t.Fatal(err)
	}
	if opts.server != "fastest" {
		t.Fatalf("default server = %q, want fastest", opts.server)
	}

	if _, err := parseConnectArgs([]string{"a", "b"}); err == nil {
		t.Fatal("expected too many positionals error")
	}
	if _, err := parseConnectArgs([]string{"--bogus"}); err == nil {
		t.Fatal("expected unknown flag error")
	}
	if _, err := parseConnectArgs([]string{"--protocol"}); err == nil {
		t.Fatal("expected missing value error")
	}
}

func TestVersionJSONWithoutDaemon(t *testing.T) {
	t.Setenv("PVPN_SOCKET", t.TempDir()+"/none.sock")

	var stdout, stderr bytes.Buffer
	code := run([]string{"version", "--json"}, &stdout, &stderr)
	if code != exitOK {
		t.Fatalf("exit = %d, stderr=%s", code, stderr.String())
	}

	var env struct {
		SchemaVersion int  `json:"schema_version"`
		OK            bool `json:"ok"`
		Data          struct {
			PvpnctlVersion  string  `json:"pvpnctl_version"`
			DaemonVersion   *string `json:"daemon_version"`
			DaemonReachable bool    `json:"daemon_reachable"`
		} `json:"data"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &env); err != nil {
		t.Fatalf("bad JSON: %v\n%s", err, stdout.String())
	}
	if env.SchemaVersion != schemaVersion || !env.OK {
		t.Fatalf("unexpected envelope: %+v", env)
	}
	if env.Data.PvpnctlVersion == "" {
		t.Fatal("pvpnctl_version missing")
	}
	if env.Data.DaemonVersion != nil || env.Data.DaemonReachable {
		t.Fatalf("expected unreachable daemon: %+v", env.Data)
	}
}

func TestVersionFlagHonorsJSON(t *testing.T) {
	t.Setenv("PVPN_SOCKET", t.TempDir()+"/none.sock")

	var stdout, stderr bytes.Buffer
	code := run([]string{"--json", "--version"}, &stdout, &stderr)
	if code != exitOK {
		t.Fatalf("exit = %d, stderr=%s", code, stderr.String())
	}
	if !json.Valid(stdout.Bytes()) {
		t.Fatalf("expected JSON output, got %q", stdout.String())
	}
}

func TestDaemonJSONWithoutDaemon(t *testing.T) {
	t.Setenv("PVPN_SOCKET", t.TempDir()+"/none.sock")

	var stdout, stderr bytes.Buffer
	code := run([]string{"daemon", "--json"}, &stdout, &stderr)
	if code != exitOK {
		t.Fatalf("exit = %d, stderr=%s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), `"reachable":false`) {
		t.Fatalf("expected reachable:false, got %s", stdout.String())
	}
}

func TestStatusJSONDaemonUnavailableExitCode(t *testing.T) {
	t.Setenv("PVPN_SOCKET", t.TempDir()+"/none.sock")

	var stdout, stderr bytes.Buffer
	code := run([]string{"status", "--json"}, &stdout, &stderr)
	if code != exitDaemonUnavailable {
		t.Fatalf("exit = %d, want %d", code, exitDaemonUnavailable)
	}
	if !strings.Contains(stdout.String(), `"code":"daemon_unavailable"`) {
		t.Fatalf("unexpected output: %s", stdout.String())
	}
}
