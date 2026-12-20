package main

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/YourDoritos/pvpn/internal/ipc"
)

// version is injected at build time via -ldflags "-X main.version=...".
// Defaults to "dev" for local builds without the flag.
var version = "dev"

const usageText = `Usage: pvpnctl <command> [args]

Commands:
  status                  Show VPN connection status
  connect [server]        Connect to a server (name, country, or 'fastest')
  disconnect              Disconnect from VPN
  emergency               Remove tunnel, routes, kill switch and preboot state (root; see below)
  doctor [--fix]          Show pVPN's host-state inventory; --fix runs emergency cleanup
  servers                 List available servers
  login <user> <pass>     Login to Proton account
  profiles [list]         List saved connection profiles
  profiles add <name> [flags]   Create/update a profile
  profiles remove <name>        Delete a profile
  profiles set-default <name>   Use a profile by default
  profiles clear-default        Stop using a default profile
  version                 Print pvpnctl and daemon versions
  daemon                  Show daemon socket/uptime/killswitch info
  watch                   Stream status/stats events as NDJSON
  help                    Show this help message

Emergency (run as root: sudo pvpnctl emergency):
  Tears down the pvpn0 interface, the fwmark policy routes/rules (table
  51820), the inet pvpn_killswitch nftables table, and the persisted
  preboot kill-switch state, without requiring a reachable daemon. Use it
  when the kill switch has blackholed the host (e.g. auto-connect failed
  certificate verification at boot) and plain disconnect cannot recover.
  Afterwards traffic is unrestricted until the next connect.

Output options (accepted globally or after the command):
  --json, -j              Emit exactly one versioned JSON document
  --format <fmt>          text (default), json, waybar, template
  --template <tmpl>       Render with a Go text/template (implies template)
  --no-color              Accepted; JSON output is always colour-free
  -v, --version           Print version and exit
  -h, --help              Show this help message

Servers options:
  --online-only           Only online servers (default)
  --all                   Include offline servers
  --country <CC>          Filter by two-letter country code
  --limit <N>             Limit results (0 = no limit)
  --summary               Group by country
  --p2p --tor --streaming --secure-core
                          Require a feature

Exit codes:
  0 success
  1 runtime error
  2 usage error
  3 daemon unavailable
  4 not authenticated / login required

JSON contract:
  stdout contains exactly one JSON document for one-shot commands.
  Diagnostics go to stderr. Missing optional values are emitted as null.
  The error envelope is {"schema_version":1,"ok":false,"error":{...}}.
  watch emits one JSON object per line (NDJSON), not a single document.
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

type globalOptions struct {
	Format   string
	Template string
	NoColor  bool
}

type app struct {
	out  io.Writer
	err  io.Writer
	opts globalOptions
}

func run(argv []string, stdout, stderr io.Writer) int {
	opts, rest, perr := parseArgs(argv)
	a := &app{out: stdout, err: stderr, opts: opts}
	if perr != nil {
		// --json was requested even if another flag was invalid; keep the
		// "stdout is exactly one JSON document" promise for the error.
		if hasJSONFlag(argv) {
			a.opts.Format = "json"
		}
		return a.report(perr)
	}
	if e := a.dispatch(rest); e != nil {
		return a.report(e)
	}
	return exitOK
}

func hasJSONFlag(argv []string) bool {
	for _, arg := range argv {
		if arg == "--json" || arg == "-j" {
			return true
		}
	}
	return false
}

func (a *app) report(e *cliError) int {
	if a.opts.Format == "json" && !e.Silent {
		_ = emitJSON(a.out, errorEnvelope(e.Code, e.Message))
	} else {
		fmt.Fprintf(a.err, "Error: %s\n", e.Message)
	}
	return e.Exit
}

// parseArgs strips output-related flags from anywhere on the command line so
// both `pvpnctl --json status` and `pvpnctl status --json` work.
func parseArgs(argv []string) (globalOptions, []string, *cliError) {
	opts := globalOptions{Format: "text"}
	jsonFlag := false
	formatSet := false
	wantHelp := false
	wantVersion := false
	var rest []string

	for i := 0; i < len(argv); i++ {
		arg := argv[i]
		switch {
		case arg == "--json" || arg == "-j":
			jsonFlag = true
		case arg == "--no-color":
			opts.NoColor = true
		case arg == "--format":
			if i+1 >= len(argv) {
				return opts, nil, usageError("--format requires a value")
			}
			i++
			opts.Format = strings.ToLower(argv[i])
			formatSet = true
		case strings.HasPrefix(arg, "--format="):
			opts.Format = strings.ToLower(strings.TrimPrefix(arg, "--format="))
			formatSet = true
		case arg == "--template":
			if i+1 >= len(argv) {
				return opts, nil, usageError("--template requires a value")
			}
			i++
			opts.Template = argv[i]
		case strings.HasPrefix(arg, "--template="):
			opts.Template = strings.TrimPrefix(arg, "--template=")
		case arg == "-h" || arg == "--help":
			wantHelp = true
		case arg == "-v" || arg == "--version":
			wantVersion = true
		default:
			rest = append(rest, arg)
		}
	}

	switch opts.Format {
	case "text", "json", "waybar", "template":
	default:
		return opts, nil, usageError("unknown output format %q (want text, json, waybar, or template)", opts.Format)
	}

	if opts.Template != "" {
		if jsonFlag && opts.Format != "template" {
			return opts, nil, usageError("--json and --template are mutually exclusive")
		}
		if formatSet && opts.Format != "template" {
			return opts, nil, usageError("--format %s and --template are mutually exclusive", opts.Format)
		}
		opts.Format = "template"
	} else {
		if jsonFlag {
			if formatSet && opts.Format != "json" {
				return opts, nil, usageError("--json and --format %s are mutually exclusive", opts.Format)
			}
			opts.Format = "json"
		}
		if opts.Format == "template" {
			return opts, nil, usageError("--format template requires --template")
		}
	}

	// Help/version win over other commands but still honor --json, so
	// `pvpnctl --json --version` emits a JSON document.
	switch {
	case wantHelp:
		rest = []string{"help"}
	case wantVersion:
		rest = []string{"version"}
	}

	return opts, rest, nil
}

func (a *app) dispatch(rest []string) *cliError {
	if len(rest) == 0 {
		return usageError("%s", usageText)
	}

	command := rest[0]
	args := rest[1:]

	if a.opts.Format == "waybar" && command != "status" {
		return usageError("--format waybar is only supported by status")
	}

	switch command {
	case "emergency":
		// Deliberately outside the daemon-dial group below: emergency must
		// work when pvpnd is down or wedged.
		return a.cmdEmergency(args)
	case "doctor":
		// Likewise daemon-independent: doctor exists to diagnose a
		// daemon that may be down or wedged.
		return a.cmdDoctor(args)
	case "help":
		return a.cmdHelp()
	case "version":
		return a.cmdVersion()
	case "profiles":
		return a.runProfiles(args)
	case "daemon":
		return a.cmdDaemon()
	case "status", "connect", "disconnect", "servers", "login", "watch":
		client, err := ipc.Dial()
		if err != nil {
			return daemonError(err)
		}
		defer client.Close()

		switch command {
		case "status":
			return a.cmdStatus(client)
		case "connect":
			return a.cmdConnect(client, args)
		case "disconnect":
			return a.cmdDisconnect(client, args)
		case "servers":
			return a.cmdServers(client, args)
		case "login":
			return a.cmdLogin(client, args)
		case "watch":
			return a.cmdWatch(client, args)
		}
	default:
		return usageError("unknown command: %s", command)
	}
	return nil
}

func (a *app) cmdHelp() *cliError {
	data := map[string]string{"usage": usageText}
	switch a.opts.Format {
	case "json":
		if err := emitJSON(a.out, okEnvelope(data)); err != nil {
			return runtimeError("write output: %v", err)
		}
	case "template":
		if err := renderTemplate(a.out, a.opts.Template, "help", data); err != nil {
			return runtimeError("%v", err)
		}
	default:
		fmt.Fprint(a.out, usageText)
	}
	return nil
}

func (a *app) cmdStatus(client *ipc.Client) *cliError {
	st, err := client.Status()
	if err != nil {
		return fromIPC(err)
	}

	out := buildStatusOutput(st)
	switch a.opts.Format {
	case "json":
		if err := emitJSON(a.out, okEnvelope(out)); err != nil {
			return runtimeError("write output: %v", err)
		}
	case "waybar":
		if err := emitJSON(a.out, waybarFor(st)); err != nil {
			return runtimeError("write output: %v", err)
		}
	case "template":
		if err := renderTemplate(a.out, a.opts.Template, "status", out); err != nil {
			return runtimeError("%v", err)
		}
	default:
		printStatusText(a.out, st)
	}
	return nil
}

type connectOptions struct {
	server   string
	protocol string
	profile  string
}

func parseConnectArgs(args []string) (connectOptions, *cliError) {
	opts := connectOptions{server: "fastest"}
	positionals := 0

	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--protocol" || arg == "--profile":
			if i+1 >= len(args) {
				return opts, usageError("%s requires a value", arg)
			}
			i++
			if arg == "--protocol" {
				opts.protocol = args[i]
			} else {
				opts.profile = args[i]
			}
		case strings.HasPrefix(arg, "--protocol="):
			opts.protocol = strings.TrimPrefix(arg, "--protocol=")
		case strings.HasPrefix(arg, "--profile="):
			opts.profile = strings.TrimPrefix(arg, "--profile=")
		case strings.HasPrefix(arg, "-"):
			return opts, usageError("unknown connect flag: %s", arg)
		default:
			positionals++
			if positionals > 1 {
				return opts, usageError("connect accepts at most one server argument")
			}
			opts.server = arg
		}
	}
	return opts, nil
}

func (a *app) cmdConnect(client *ipc.Client, args []string) *cliError {
	opts, perr := parseConnectArgs(args)
	if perr != nil {
		return perr
	}

	ack, err := client.ConnectWithProfileAck(opts.server, opts.protocol, opts.profile)
	if err != nil {
		return fromIPC(err)
	}
	out := buildConnectOutput(ack, opts.server)

	switch a.opts.Format {
	case "json":
		if err := emitJSON(a.out, okEnvelope(out)); err != nil {
			return runtimeError("write output: %v", err)
		}
	case "template":
		if err := renderTemplate(a.out, a.opts.Template, "connect", out); err != nil {
			return runtimeError("%v", err)
		}
	default:
		fmt.Fprintf(a.out, "Connecting to %s...\n", out.Server)
		fmt.Fprintln(a.out, "Connection initiated. Use 'pvpnctl status' to check.")
	}
	return nil
}

func (a *app) cmdDisconnect(client *ipc.Client, args []string) *cliError {
	if len(args) > 0 {
		return usageError("disconnect takes no arguments")
	}
	ack, err := client.DisconnectAck()
	if err != nil {
		return fromIPC(err)
	}
	if ack.Action == "" {
		ack.Action = "disconnect"
	}
	if ack.State == "" {
		ack.State = "Disconnected"
	}

	switch a.opts.Format {
	case "json":
		if err := emitJSON(a.out, okEnvelope(ack)); err != nil {
			return runtimeError("write output: %v", err)
		}
	case "template":
		if err := renderTemplate(a.out, a.opts.Template, "disconnect", ack); err != nil {
			return runtimeError("%v", err)
		}
	default:
		fmt.Fprintln(a.out, "Disconnected.")
	}
	return nil
}

type serverFilters struct {
	country    string
	onlineOnly bool
	all        bool
	limit      int
	summary    bool
	p2p        bool
	tor        bool
	streaming  bool
	secureCore bool
}

func parseServerArgs(args []string) (serverFilters, *cliError) {
	f := serverFilters{onlineOnly: true}
	explicitOnline := false
	positionalCountry := ""

	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--online-only":
			explicitOnline = true
			f.onlineOnly = true
		case arg == "--all":
			f.all = true
		case arg == "--summary":
			f.summary = true
		case arg == "--p2p":
			f.p2p = true
		case arg == "--tor":
			f.tor = true
		case arg == "--streaming":
			f.streaming = true
		case arg == "--secure-core":
			f.secureCore = true
		case arg == "--country":
			if i+1 >= len(args) {
				return f, usageError("--country requires a value")
			}
			i++
			f.country = strings.ToUpper(args[i])
		case strings.HasPrefix(arg, "--country="):
			f.country = strings.ToUpper(strings.TrimPrefix(arg, "--country="))
		case arg == "--limit":
			if i+1 >= len(args) {
				return f, usageError("--limit requires a value")
			}
			i++
			n, err := strconv.Atoi(args[i])
			if err != nil || n < 0 {
				return f, usageError("invalid --limit %q: must be a non-negative integer", args[i])
			}
			f.limit = n
		case strings.HasPrefix(arg, "--limit="):
			raw := strings.TrimPrefix(arg, "--limit=")
			n, err := strconv.Atoi(raw)
			if err != nil || n < 0 {
				return f, usageError("invalid --limit %q: must be a non-negative integer", raw)
			}
			f.limit = n
		case strings.HasPrefix(arg, "-"):
			return f, usageError("unknown servers flag: %s", arg)
		default:
			if positionalCountry != "" {
				return f, usageError("servers accepts at most one country argument")
			}
			positionalCountry = strings.ToUpper(arg)
		}
	}

	if f.all {
		if explicitOnline {
			return f, usageError("--all and --online-only are mutually exclusive")
		}
		f.onlineOnly = false
	}
	if positionalCountry != "" {
		if f.country != "" && f.country != positionalCountry {
			return f, usageError("conflicting country filters %q and %q", f.country, positionalCountry)
		}
		f.country = positionalCountry
	}
	return f, nil
}

func limitSlice[T any](items []T, limit int) []T {
	if limit > 0 && len(items) > limit {
		return items[:limit]
	}
	return items
}

func (a *app) cmdServers(client *ipc.Client, args []string) *cliError {
	filters, perr := parseServerArgs(args)
	if perr != nil {
		return perr
	}

	data, err := client.Servers()
	if err != nil {
		return fromIPC(err)
	}

	// New daemons send authenticated explicitly. Older daemons omit it;
	// in that case only an empty list needs a status probe to distinguish
	// "not logged in" from "no servers available".
	if data.Authenticated != nil {
		if !*data.Authenticated {
			return notAuthenticatedError()
		}
	} else if len(data.Servers) == 0 {
		if st, serr := client.Status(); serr == nil && canonicalState(st.State) == "not_authenticated" {
			return notAuthenticatedError()
		}
	}

	filtered := filterServers(data.Servers, filters)
	total := len(filtered)

	if filters.summary {
		countries := limitSlice(summarizeServers(filtered), filters.limit)
		out := serversSummaryOutput{
			Countries:    countries,
			Count:        len(countries),
			TotalServers: total,
		}
		switch a.opts.Format {
		case "json":
			if err := emitJSON(a.out, okEnvelope(out)); err != nil {
				return runtimeError("write output: %v", err)
			}
		case "template":
			if err := renderTemplate(a.out, a.opts.Template, "servers", out); err != nil {
				return runtimeError("%v", err)
			}
		default:
			printSummaryText(a.out, countries)
		}
		return nil
	}

	filtered = limitSlice(filtered, filters.limit)
	servers := make([]serverOutput, 0, len(filtered))
	for _, s := range filtered {
		servers = append(servers, buildServerOutput(s))
	}
	out := serversListOutput{Servers: servers, Count: len(servers), Total: total}

	switch a.opts.Format {
	case "json":
		if err := emitJSON(a.out, okEnvelope(out)); err != nil {
			return runtimeError("write output: %v", err)
		}
	case "template":
		if err := renderTemplate(a.out, a.opts.Template, "servers", out); err != nil {
			return runtimeError("%v", err)
		}
	default:
		printServersText(a.out, filtered)
	}
	return nil
}

func (a *app) cmdLogin(client *ipc.Client, args []string) *cliError {
	if len(args) < 2 {
		return usageError("usage: pvpnctl login <username> <password> [2fa-code]")
	}
	username := args[0]
	password := args[1]
	twoFA := ""
	if len(args) > 2 {
		twoFA = args[2]
	}
	if len(args) > 3 {
		return usageError("usage: pvpnctl login <username> <password> [2fa-code]")
	}

	if err := client.Login(username, password, twoFA); err != nil {
		e := fromIPC(err)
		if e.Code == ipc.CodeTwoFARequired {
			e.Message = "2FA required. Run: pvpnctl login <user> <pass> <2fa-code>"
		}
		return e
	}

	data := map[string]string{"action": "login", "state": "authenticated"}
	switch a.opts.Format {
	case "json":
		if err := emitJSON(a.out, okEnvelope(data)); err != nil {
			return runtimeError("write output: %v", err)
		}
	case "template":
		if err := renderTemplate(a.out, a.opts.Template, "login", data); err != nil {
			return runtimeError("%v", err)
		}
	default:
		fmt.Fprintln(a.out, "Logged in successfully.")
	}
	return nil
}

type versionOutput struct {
	PvpnctlVersion  string  `json:"pvpnctl_version"`
	DaemonVersion   *string `json:"daemon_version"`
	DaemonReachable bool    `json:"daemon_reachable"`
}

func (a *app) cmdVersion() *cliError {
	out := versionOutput{PvpnctlVersion: version}

	client, err := ipc.Dial()
	if err == nil {
		defer client.Close()
		out.DaemonReachable = true
		if info, ierr := client.DaemonInfo(); ierr == nil {
			out.DaemonVersion = strPtr(info.Version)
		}
	}

	switch a.opts.Format {
	case "json":
		if err := emitJSON(a.out, okEnvelope(out)); err != nil {
			return runtimeError("write output: %v", err)
		}
	case "template":
		if err := renderTemplate(a.out, a.opts.Template, "version", out); err != nil {
			return runtimeError("%v", err)
		}
	default:
		fmt.Fprintf(a.out, "pvpnctl %s\n", out.PvpnctlVersion)
		if out.DaemonVersion != nil {
			fmt.Fprintf(a.out, "pvpnd   %s\n", *out.DaemonVersion)
		} else if out.DaemonReachable {
			fmt.Fprintln(a.out, "pvpnd   (version unavailable)")
		}
	}
	return nil
}

type daemonOutput struct {
	SocketPath    string  `json:"socket_path"`
	Reachable     bool    `json:"reachable"`
	Authenticated bool    `json:"authenticated"`
	KillSwitch    bool    `json:"killswitch"`
	UptimeSec     int64   `json:"uptime_sec"`
	Version       *string `json:"version"`
}

func (a *app) cmdDaemon() *cliError {
	out := daemonOutput{SocketPath: ipc.DefaultSocketPath()}

	client, err := ipc.Dial()
	if err == nil {
		defer client.Close()
		out.Reachable = true
		if info, ierr := client.DaemonInfo(); ierr == nil {
			out.SocketPath = info.SocketPath
			out.Authenticated = info.Authenticated
			out.KillSwitch = info.KillSwitch
			out.UptimeSec = info.UptimeSec
			out.Version = strPtr(info.Version)
		}
	}

	switch a.opts.Format {
	case "json":
		// A reachability probe is a valid result, not a command failure:
		// callers get reachable:false and exit 0, mirroring status and
		// not_authenticated.
		if err := emitJSON(a.out, okEnvelope(out)); err != nil {
			return runtimeError("write output: %v", err)
		}
	case "template":
		if err := renderTemplate(a.out, a.opts.Template, "daemon", out); err != nil {
			return runtimeError("%v", err)
		}
	default:
		if !out.Reachable {
			fmt.Fprintf(a.out, "Daemon:  not running (%s)\n", out.SocketPath)
			return nil
		}
		fmt.Fprintf(a.out, "Daemon:  reachable (%s)\n", out.SocketPath)
		fmt.Fprintf(a.out, "Auth:    %v\n", out.Authenticated)
		fmt.Fprintf(a.out, "Killswitch: %v\n", out.KillSwitch)
		fmt.Fprintf(a.out, "Uptime:  %s\n", humanDuration(out.UptimeSec))
		if out.Version != nil {
			fmt.Fprintf(a.out, "Version: %s\n", *out.Version)
		}
	}
	return nil
}
