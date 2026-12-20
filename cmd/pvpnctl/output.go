package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"text/template"
	"time"

	"github.com/YourDoritos/pvpn/internal/api"
	"github.com/YourDoritos/pvpn/internal/ipc"
)

// schemaVersion is bumped whenever a breaking change is made to the JSON
// shapes emitted by pvpnctl. Additive fields do not require a bump.
const schemaVersion = 1

type envelope struct {
	SchemaVersion int         `json:"schema_version"`
	OK            bool        `json:"ok"`
	Data          interface{} `json:"data,omitempty"`
	Error         *errorBody  `json:"error,omitempty"`
}

type errorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func okEnvelope(data interface{}) envelope {
	return envelope{SchemaVersion: schemaVersion, OK: true, Data: data}
}

func errorEnvelope(code, message string) envelope {
	return envelope{
		SchemaVersion: schemaVersion,
		OK:            false,
		Error:         &errorBody{Code: code, Message: message},
	}
}

// emitJSON writes exactly one JSON document followed by a newline.
func emitJSON(w io.Writer, v interface{}) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}

// canonicalState normalizes daemon state strings to the fixed set used by
// the JSON contract. not_authenticated intentionally stays lowercase.
func canonicalState(s string) string {
	switch strings.ToLower(s) {
	case "connected":
		return "Connected"
	case "connecting":
		return "Connecting"
	case "reconnecting":
		return "Reconnecting"
	case "disconnecting":
		return "Disconnecting"
	case "disconnected", "":
		return "Disconnected"
	case "error":
		return "Error"
	case "not_authenticated":
		return "not_authenticated"
	default:
		return s
	}
}

func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func int64Ptr(v int64) *int64 {
	if v == 0 {
		return nil
	}
	return &v
}

// --- status ---

type statusOutput struct {
	State          string  `json:"state"`
	Server         *string `json:"server"`
	ServerIP       *string `json:"server_ip"`
	Country        *string `json:"country"`
	EntryCountry   *string `json:"entry_country"`
	City           *string `json:"city"`
	Protocol       *string `json:"protocol"`
	DurationSec    int64   `json:"duration_sec"`
	ConnectedAt    *string `json:"connected_at"`
	RxBytes        int64   `json:"rx_bytes"`
	TxBytes        int64   `json:"tx_bytes"`
	HandshakeEpoch *int64  `json:"handshake_epoch"`
	ForwardedPort  *int    `json:"forwarded_port"`
	ForwardedProto *string `json:"forwarded_proto"`
	PlanName       *string `json:"plan_name"`
	Username       *string `json:"username"`
	LastError      *string `json:"last_error"`
	// Supervisor visibility (additive; older daemons report false/0).
	RetryPending        bool    `json:"retry_pending"`
	RetryInSec          int64   `json:"retry_in_sec"`
	BlockedByKillSwitch bool    `json:"blocked_by_killswitch"`
	Profile             *string `json:"profile"`
}

func buildStatusOutput(st *ipc.StatusData) statusOutput {
	out := statusOutput{
		State:               canonicalState(st.State),
		Server:              strPtr(st.Server),
		ServerIP:            strPtr(st.ServerIP),
		Country:             strPtr(st.Country),
		EntryCountry:        strPtr(st.EntryCountry),
		City:                strPtr(st.City),
		Protocol:            strPtr(st.Protocol),
		DurationSec:         st.Duration,
		RxBytes:             st.RxBytes,
		TxBytes:             st.TxBytes,
		HandshakeEpoch:      int64Ptr(st.Handshake),
		ForwardedProto:      strPtr(st.ForwardedProto),
		PlanName:            strPtr(st.PlanName),
		Username:            strPtr(st.Username),
		LastError:           strPtr(st.LastError),
		RetryPending:        st.RetryPending,
		RetryInSec:          st.RetryInSec,
		BlockedByKillSwitch: st.BlockedByKillSwitch,
		Profile:             strPtr(st.Profile),
	}
	if st.ForwardedPort > 0 {
		p := int(st.ForwardedPort)
		out.ForwardedPort = &p
	}
	if st.ConnectedAt != "" {
		out.ConnectedAt = &st.ConnectedAt
	} else if out.State == "Connected" && st.Duration > 0 {
		// Older daemons do not send connected_at; derive a best-effort
		// timestamp from the reported duration so consumers still get
		// one. It may jitter by a second between polls.
		t := time.Now().Add(-time.Duration(st.Duration) * time.Second).UTC().Format(time.RFC3339)
		out.ConnectedAt = &t
	}
	return out
}

// connectOutput is the CLI-facing acknowledgement. Optional fields use
// pointers so the JSON always carries the key with null when absent.
type connectOutput struct {
	Action       string  `json:"action"`
	State        string  `json:"state"`
	Server       string  `json:"server"`
	Country      *string `json:"country"`
	EntryCountry *string `json:"entry_country"`
	Protocol     *string `json:"protocol"`
}

func buildConnectOutput(ack *ipc.ConnectAck, fallbackServer string) connectOutput {
	out := connectOutput{
		Action:       ack.Action,
		State:        ack.State,
		Server:       ack.Server,
		Country:      strPtr(ack.Country),
		EntryCountry: strPtr(ack.EntryCountry),
		Protocol:     strPtr(ack.Protocol),
	}
	if out.Action == "" {
		out.Action = "connect"
	}
	if out.State == "" {
		out.State = "Connecting"
	}
	if out.Server == "" {
		out.Server = fallbackServer
	}
	return out
}

// --- servers ---

type serverOutput struct {
	Name         string   `json:"name"`
	Country      string   `json:"country"`
	City         *string  `json:"city"`
	Load         int      `json:"load"`
	Tier         int      `json:"tier"`
	FeaturesMask int      `json:"features_mask"`
	Features     []string `json:"features"`
	Online       bool     `json:"online"`
}

type serversListOutput struct {
	Servers []serverOutput `json:"servers"`
	Count   int            `json:"count"`
	Total   int            `json:"total"`
}

type countrySummary struct {
	Code       string   `json:"code"`
	Count      int      `json:"count"`
	BestLoad   int      `json:"best_load"`
	BestServer string   `json:"best_server"`
	Cities     []string `json:"cities"`
}

type serversSummaryOutput struct {
	Countries    []countrySummary `json:"countries"`
	Count        int              `json:"count"`
	TotalServers int              `json:"total_servers"`
}

func buildServerOutput(s ipc.ServerEntry) serverOutput {
	return serverOutput{
		Name:         s.Name,
		Country:      s.Country,
		City:         strPtr(s.City),
		Load:         s.Load,
		Tier:         s.Tier,
		FeaturesMask: s.Features,
		Features:     decodeFeatures(s.Features),
		Online:       s.Online,
	}
}

// decodeFeatures expands the Proton feature bitmask into stable names.
// The raw mask is preserved alongside it so clients never need to
// reimplement the bit layout.
func decodeFeatures(mask int) []string {
	out := make([]string, 0, 5)
	if mask&api.ServerFeatureSecureCore != 0 {
		out = append(out, "secure_core")
	}
	if mask&api.ServerFeatureTor != 0 {
		out = append(out, "tor")
	}
	if mask&api.ServerFeatureP2P != 0 {
		out = append(out, "p2p")
	}
	if mask&api.ServerFeatureStreaming != 0 {
		out = append(out, "streaming")
	}
	if mask&api.ServerFeatureIPv6 != 0 {
		out = append(out, "ipv6")
	}
	return out
}

// summarizeServers groups filtered servers by exit country. "Best" prefers
// an online server, then the lowest load, then the lexicographically first
// name, so the result is deterministic.
func summarizeServers(servers []ipc.ServerEntry) []countrySummary {
	type agg struct {
		count      int
		bestLoad   int
		bestServer string
		bestOnline bool
		haveBest   bool
		cities     map[string]struct{}
	}
	groups := make(map[string]*agg)
	order := make([]string, 0)

	for _, s := range servers {
		g, ok := groups[s.Country]
		if !ok {
			g = &agg{cities: make(map[string]struct{})}
			groups[s.Country] = g
			order = append(order, s.Country)
		}
		g.count++
		if s.City != "" {
			g.cities[s.City] = struct{}{}
		}

		better := false
		if !g.haveBest {
			better = true
		} else if s.Online && !g.bestOnline {
			better = true
		} else if s.Online == g.bestOnline {
			if s.Load < g.bestLoad {
				better = true
			} else if s.Load == g.bestLoad && s.Name < g.bestServer {
				better = true
			}
		}
		if better {
			g.haveBest = true
			g.bestLoad = s.Load
			g.bestServer = s.Name
			g.bestOnline = s.Online
		}
	}

	sort.Strings(order)
	out := make([]countrySummary, 0, len(order))
	for _, code := range order {
		g := groups[code]
		cities := make([]string, 0, len(g.cities))
		for c := range g.cities {
			cities = append(cities, c)
		}
		sort.Strings(cities)
		out = append(out, countrySummary{
			Code:       code,
			Count:      g.count,
			BestLoad:   g.bestLoad,
			BestServer: g.bestServer,
			Cities:     cities,
		})
	}
	return out
}

func filterServers(servers []ipc.ServerEntry, f serverFilters) []ipc.ServerEntry {
	out := make([]ipc.ServerEntry, 0, len(servers))
	for _, s := range servers {
		if f.onlineOnly && !s.Online {
			continue
		}
		if f.country != "" && !strings.EqualFold(s.Country, f.country) {
			continue
		}
		if f.p2p && s.Features&api.ServerFeatureP2P == 0 {
			continue
		}
		if f.tor && s.Features&api.ServerFeatureTor == 0 {
			continue
		}
		if f.streaming && s.Features&api.ServerFeatureStreaming == 0 {
			continue
		}
		if f.secureCore && s.Features&api.ServerFeatureSecureCore == 0 {
			continue
		}
		out = append(out, s)
	}
	return out
}

// --- templates ---

type templateContext struct {
	SchemaVersion int
	Command       string
	Data          interface{}
	Now           time.Time
}

var templateFuncs = template.FuncMap{
	"json": func(v interface{}) (string, error) {
		b, err := json.Marshal(v)
		return string(b), err
	},
	"duration": humanDuration,
	"bytes":    humanBytes,
	"join":     strings.Join,
	"upper":    strings.ToUpper,
	"lower":    strings.ToLower,
	"trim":     strings.TrimSpace,
	"default": func(def, val interface{}) interface{} {
		if val == nil {
			return def
		}
		if s, ok := val.(string); ok && s == "" {
			return def
		}
		return val
	},
}

func renderTemplate(w io.Writer, text, command string, data interface{}) error {
	tmpl, err := template.New("pvpnctl").Funcs(templateFuncs).Parse(text)
	if err != nil {
		return fmt.Errorf("parse template: %w", err)
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, templateContext{
		SchemaVersion: schemaVersion,
		Command:       command,
		Data:          data,
		Now:           time.Now(),
	}); err != nil {
		return err
	}
	// Templates control the body, but every CLI line should end cleanly in
	// a terminal. A missing final newline is almost always a mistake.
	if buf.Len() == 0 || buf.Bytes()[buf.Len()-1] != '\n' {
		buf.WriteByte('\n')
	}
	_, err = w.Write(buf.Bytes())
	return err
}

// --- human formatting ---

func humanDuration(sec int64) string {
	d := time.Duration(sec) * time.Second
	h := int(d.Hours())
	m := int(d.Minutes()) % 60
	s := int(d.Seconds()) % 60
	if h > 0 {
		return fmt.Sprintf("%dh %dm %ds", h, m, s)
	}
	if m > 0 {
		return fmt.Sprintf("%dm %ds", m, s)
	}
	return fmt.Sprintf("%ds", s)
}

func humanBytes(b int64) string {
	switch {
	case b >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(b)/float64(1<<30))
	case b >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(b)/float64(1<<20))
	case b >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(b)/float64(1<<10))
	default:
		return fmt.Sprintf("%d B", b)
	}
}

func printStatusText(w io.Writer, st *ipc.StatusData) {
	state := canonicalState(st.State)
	switch state {
	case "Connected":
		fmt.Fprintf(w, "Status:   Connected\n")
		fmt.Fprintf(w, "Server:   %s\n", st.Server)
		fmt.Fprintf(w, "Country:  %s\n", st.Country)
		if st.City != "" {
			fmt.Fprintf(w, "City:     %s\n", st.City)
		}
		fmt.Fprintf(w, "IP:       %s\n", st.ServerIP)
		fmt.Fprintf(w, "Protocol: %s\n", st.Protocol)
		if st.Profile != "" {
			fmt.Fprintf(w, "Profile:  %s\n", st.Profile)
		}
		fmt.Fprintf(w, "Duration: %s\n", humanDuration(st.Duration))
		fmt.Fprintf(w, "Upload:   %s\n", humanBytes(st.TxBytes))
		fmt.Fprintf(w, "Download: %s\n", humanBytes(st.RxBytes))
	case "Connecting", "Reconnecting":
		fmt.Fprintf(w, "Status: %s...\n", state)
		if st.Server != "" {
			fmt.Fprintf(w, "Server: %s\n", st.Server)
		}
	case "Error":
		fmt.Fprintf(w, "Status: Error\n")
		if st.LastError != "" {
			fmt.Fprintf(w, "Error:  %s\n", st.LastError)
		}
		if st.RetryPending {
			fmt.Fprintf(w, "Retrying: in %ds (auto-connect supervisor)\n", st.RetryInSec)
		}
		if st.BlockedByKillSwitch {
			fmt.Fprintln(w, "Note:   kill switch is holding non-VPN traffic until the tunnel is up (use 'disconnect' or 'emergency' to lift it)")
		}
	case "not_authenticated":
		fmt.Fprintln(w, "Status: Not logged in")
		fmt.Fprintln(w, "Run: pvpnctl login <username> <password>")
	default:
		fmt.Fprintf(w, "Status: %s\n", state)
		if st.RetryPending {
			fmt.Fprintf(w, "Retrying: in %ds (auto-connect supervisor)\n", st.RetryInSec)
		}
		if st.BlockedByKillSwitch {
			fmt.Fprintln(w, "Note:   kill switch is holding non-VPN traffic until the tunnel is up (use 'disconnect' or 'emergency' to lift it)")
		}
	}
}

func printServersText(w io.Writer, servers []ipc.ServerEntry) {
	fmt.Fprintf(w, "%-14s %-4s %5s  %s\n", "NAME", "CC", "LOAD", "FEATURES")
	fmt.Fprintln(w, strings.Repeat("-", 50))
	for _, s := range servers {
		features := featureStr(s.Features)
		marker := ""
		if !s.Online {
			marker = " (offline)"
		}
		fmt.Fprintf(w, "%-14s %-4s %4d%%  %s%s\n", s.Name, s.Country, s.Load, features, marker)
	}
}

func printSummaryText(w io.Writer, countries []countrySummary) {
	fmt.Fprintf(w, "%-4s %7s %9s  %-14s %s\n", "CODE", "SERVERS", "BEST_LOAD", "BEST_SERVER", "CITIES")
	fmt.Fprintln(w, strings.Repeat("-", 64))
	for _, c := range countries {
		fmt.Fprintf(w, "%-4s %7d %8d%%  %-14s %s\n",
			c.Code, c.Count, c.BestLoad, c.BestServer, strings.Join(c.Cities, ","))
	}
}

func featureStr(features int) string {
	names := decodeFeatures(features)
	if len(names) == 0 {
		return ""
	}
	pretty := make([]string, 0, len(names))
	for _, n := range names {
		switch n {
		case "secure_core":
			pretty = append(pretty, "SC")
		case "streaming":
			pretty = append(pretty, "Stream")
		case "tor":
			pretty = append(pretty, "Tor")
		case "p2p":
			pretty = append(pretty, "P2P")
		case "ipv6":
			pretty = append(pretty, "IPv6")
		}
	}
	return strings.Join(pretty, ",")
}

// waybarFor preserves the legacy `--format waybar` shape. It is deliberately
// separate from --json: waybar wants a single object with text/tooltip/class,
// not the versioned envelope.
func waybarFor(st *ipc.StatusData) map[string]interface{} {
	wb := map[string]interface{}{
		"text":    "",
		"tooltip": "pVPN: Disconnected",
		"class":   "disconnected",
	}

	switch canonicalState(st.State) {
	case "Connected":
		wb["text"] = fmt.Sprintf("󰌾 %s", st.Country)
		wb["tooltip"] = fmt.Sprintf("pVPN: %s (%s)\n%s | ↑%s ↓%s",
			st.Server, st.Protocol,
			humanDuration(st.Duration),
			humanBytes(st.TxBytes), humanBytes(st.RxBytes))
		wb["class"] = "connected"
	case "Connecting", "Reconnecting":
		wb["text"] = "󰌾 ..."
		wb["tooltip"] = fmt.Sprintf("pVPN: %s", canonicalState(st.State))
		wb["class"] = "connecting"
	case "Error":
		wb["text"] = "󰌾 !"
		wb["tooltip"] = fmt.Sprintf("pVPN: Error\n%s", st.LastError)
		wb["class"] = "error"
	case "Disconnected":
		wb["text"] = "󰦞"
		wb["tooltip"] = "pVPN: Disconnected"
		wb["class"] = "disconnected"
	}
	return wb
}
