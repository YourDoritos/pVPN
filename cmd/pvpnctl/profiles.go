package main

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/YourDoritos/pvpn/internal/config"
)

type profileFiltersView struct {
	Country         *string `json:"country"`
	MinTier         int     `json:"min_tier"`
	MaxTier         int     `json:"max_tier"`
	Features        int     `json:"features"`
	ExcludeFeatures int     `json:"exclude_features"`
	OnlineOnly      bool    `json:"online_only"`
	FreeOnly        bool    `json:"free_only"`
	SecureCore      bool    `json:"secure_core"`
	P2P             bool    `json:"p2p"`
	Tor             bool    `json:"tor"`
	Streaming       bool    `json:"streaming"`
	SearchQuery     *string `json:"search_query"`
	ExcludeName     *string `json:"exclude_name"`
}

type profileView struct {
	Name               string             `json:"name"`
	Default            bool               `json:"default"`
	Protocol           *string            `json:"protocol"`
	Country            *string            `json:"country"`
	Countries          []string           `json:"countries"`
	PreferredCountries []string           `json:"preferred_countries"`
	KillSwitch         *bool              `json:"killswitch"`
	Reconnect          *bool              `json:"reconnect"`
	NetShield          *int               `json:"netshield"`
	VPNAccelerator     *bool              `json:"vpn_accelerator"`
	ModerateNAT        *bool              `json:"moderate_nat"`
	PortForwarding     *bool              `json:"port_forwarding"`
	CustomDNS          []string           `json:"custom_dns"`
	Filters            profileFiltersView `json:"filters"`
}

type profilesOutput struct {
	DefaultProfile *string       `json:"default_profile"`
	Profiles       []profileView `json:"profiles"`
	Count          int           `json:"count"`
}

type profileAck struct {
	Action         string  `json:"action"`
	Profile        *string `json:"profile"`
	DefaultProfile *string `json:"default_profile"`
}

func nonNilStrings(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}

func buildProfilesOutput(cfg *config.Config) profilesOutput {
	out := profilesOutput{Profiles: make([]profileView, 0, len(cfg.Profiles))}
	if cfg.DefaultProfile != "" {
		out.DefaultProfile = strPtr(cfg.DefaultProfile)
	}

	names := make([]string, 0, len(cfg.Profiles))
	for name := range cfg.Profiles {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		p := cfg.Profiles[name]
		out.Profiles = append(out.Profiles, profileView{
			Name:               name,
			Default:            name == cfg.DefaultProfile,
			Protocol:           strPtr(p.Protocol),
			Country:            strPtr(p.Country),
			Countries:          nonNilStrings(p.Countries),
			PreferredCountries: nonNilStrings(p.PreferredCountries),
			KillSwitch:         p.KillSwitch,
			Reconnect:          p.Reconnect,
			NetShield:          p.NetShield,
			VPNAccelerator:     p.VPNAccelerator,
			ModerateNAT:        p.ModerateNAT,
			PortForwarding:     p.PortForwarding,
			CustomDNS:          nonNilStrings(p.CustomDNS),
			Filters: profileFiltersView{
				Country:         strPtr(p.Filters.Country),
				MinTier:         p.Filters.MinTier,
				MaxTier:         p.Filters.MaxTier,
				Features:        p.Filters.Features,
				ExcludeFeatures: p.Filters.ExcludeFeatures,
				OnlineOnly:      p.Filters.OnlineOnly,
				FreeOnly:        p.Filters.FreeOnly,
				SecureCore:      p.Filters.SecureCore,
				P2P:             p.Filters.P2P,
				Tor:             p.Filters.Tor,
				Streaming:       p.Filters.Streaming,
				SearchQuery:     strPtr(p.Filters.SearchQuery),
				ExcludeName:     strPtr(p.Filters.ExcludeName),
			},
		})
	}
	out.Count = len(out.Profiles)
	return out
}

func (a *app) runProfiles(args []string) *cliError {
	sub := "list"
	if len(args) > 0 {
		sub = args[0]
		args = args[1:]
	}

	cfg, err := config.Load()
	if err != nil {
		return runtimeError("%v", err)
	}

	switch sub {
	case "list", "":
		return a.listProfiles(cfg)
	case "add", "set":
		return a.profilesAdd(cfg, args)
	case "remove", "rm", "delete":
		return a.profilesRemove(cfg, args)
	case "set-default", "default":
		return a.profilesSetDefault(cfg, args)
	case "clear-default":
		cfg.DefaultProfile = ""
		if e := saveConfig(cfg); e != nil {
			return e
		}
		if a.opts.Format == "text" {
			fmt.Fprintln(a.out, "Cleared default profile.")
		}
		return a.emitProfileAck("profiles_clear_default", nil)
	default:
		return usageError("unknown profiles subcommand: %s (want list, add, remove, set-default, or clear-default)", sub)
	}
}

func (a *app) emitProfileAck(action string, profile *string) *cliError {
	ack := profileAck{Action: action, Profile: profile}
	switch a.opts.Format {
	case "json":
		if err := emitJSON(a.out, okEnvelope(ack)); err != nil {
			return runtimeError("write output: %v", err)
		}
	case "template":
		if err := renderTemplate(a.out, a.opts.Template, "profiles", ack); err != nil {
			return runtimeError("%v", err)
		}
	}
	return nil
}

func (a *app) listProfiles(cfg *config.Config) *cliError {
	out := buildProfilesOutput(cfg)

	switch a.opts.Format {
	case "json":
		if err := emitJSON(a.out, okEnvelope(out)); err != nil {
			return runtimeError("write output: %v", err)
		}
	case "template":
		if err := renderTemplate(a.out, a.opts.Template, "profiles", out); err != nil {
			return runtimeError("%v", err)
		}
	default:
		a.printProfilesText(cfg)
	}
	return nil
}

func (a *app) printProfilesText(cfg *config.Config) {
	def := cfg.DefaultProfile
	if len(cfg.Profiles) == 0 {
		fmt.Fprintln(a.out, "No profiles.")
		if def != "" {
			fmt.Fprintf(a.out, "default=%s\n", def)
		}
		return
	}
	names := make([]string, 0, len(cfg.Profiles))
	for name := range cfg.Profiles {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		p := cfg.Profiles[name]
		marker := ""
		if name == def {
			marker = " (default)"
		}
		fmt.Fprintf(a.out, "%s%s protocol=%s countries=%v preferred=%v killswitch=%v netshield=%v p2p=%v streaming=%v secure_core=%v tor=%v\n",
			name, marker, p.Protocol, p.Countries, p.PreferredCountries, boolPtr(p.KillSwitch), intPtr(p.NetShield), p.Filters.P2P, p.Filters.Streaming, p.Filters.SecureCore, p.Filters.Tor)
	}
}

func (a *app) profilesAdd(cfg *config.Config, args []string) *cliError {
	if len(args) < 1 {
		return usageError("usage: pvpnctl profiles add <name> [flags]")
	}
	name := args[0]
	if cfg.Profiles == nil {
		cfg.Profiles = map[string]config.Profile{}
	}
	// Non-destructive: start from any existing profile and only change
	// the fields whose flags are passed.
	p := cfg.Profiles[name]

	for i := 1; i < len(args); i++ {
		raw := args[i]
		key, val, hasVal := splitFlag(raw)
		// Value-taking flags accept both --name=value and --name value.
		if !hasVal && takesValue(key) {
			if i+1 >= len(args) {
				return usageError("%s requires a value", key)
			}
			val = args[i+1]
			i++
			hasVal = true
		}

		switch key {
		case "--protocol":
			p.Protocol = val
		case "--country":
			p.Country = val
		case "--countries":
			p.Countries = splitList(val)
		case "--preferred-countries":
			p.PreferredCountries = splitList(val)
		case "--custom-dns":
			p.CustomDNS = splitList(val)
		case "--killswitch":
			b, e := boolArg(val, hasVal, raw)
			if e != nil {
				return e
			}
			p.KillSwitch = b
		case "--no-killswitch":
			p.KillSwitch = boolp(false)
		case "--reconnect":
			b, e := boolArg(val, hasVal, raw)
			if e != nil {
				return e
			}
			p.Reconnect = b
		case "--no-reconnect":
			p.Reconnect = boolp(false)
		case "--netshield":
			n, e := atoiArg(val, "--netshield")
			if e != nil {
				return e
			}
			p.NetShield = &n
		case "--vpn-accelerator":
			b, e := boolArg(val, hasVal, raw)
			if e != nil {
				return e
			}
			p.VPNAccelerator = b
		case "--no-vpn-accelerator":
			p.VPNAccelerator = boolp(false)
		case "--moderate-nat":
			b, e := boolArg(val, hasVal, raw)
			if e != nil {
				return e
			}
			p.ModerateNAT = b
		case "--no-moderate-nat":
			p.ModerateNAT = boolp(false)
		case "--port-forwarding":
			b, e := boolArg(val, hasVal, raw)
			if e != nil {
				return e
			}
			p.PortForwarding = b
		case "--no-port-forwarding":
			p.PortForwarding = boolp(false)
		case "--filter-country":
			p.Filters.Country = val
		case "--free-only":
			p.Filters.FreeOnly = true
		case "--online-only":
			p.Filters.OnlineOnly = true
		case "--p2p":
			p.Filters.P2P = true
		case "--streaming":
			p.Filters.Streaming = true
		case "--secure-core":
			p.Filters.SecureCore = true
		case "--tor":
			p.Filters.Tor = true
		default:
			return usageError("unknown profile flag: %s", raw)
		}
	}

	cfg.Profiles[name] = p
	if e := saveConfig(cfg); e != nil {
		return e
	}
	if a.opts.Format == "text" {
		fmt.Fprintf(a.out, "Saved profile %s.\n", name)
	}
	return a.emitProfileAck("profiles_add", strPtr(name))
}

func (a *app) profilesRemove(cfg *config.Config, args []string) *cliError {
	if len(args) < 1 {
		return usageError("usage: pvpnctl profiles remove <name>")
	}
	name := args[0]
	if _, ok := cfg.Profiles[name]; !ok {
		return usageError("no such profile: %s", name)
	}
	delete(cfg.Profiles, name)
	if cfg.DefaultProfile == name {
		cfg.DefaultProfile = ""
	}
	if e := saveConfig(cfg); e != nil {
		return e
	}
	if a.opts.Format == "text" {
		fmt.Fprintf(a.out, "Removed profile %s.\n", name)
	}
	return a.emitProfileAck("profiles_remove", strPtr(name))
}

func (a *app) profilesSetDefault(cfg *config.Config, args []string) *cliError {
	if len(args) < 1 {
		return usageError("usage: pvpnctl profiles set-default <name>")
	}
	name := args[0]
	if _, ok := cfg.Profiles[name]; !ok {
		return usageError("no such profile: %s", name)
	}
	cfg.DefaultProfile = name
	if e := saveConfig(cfg); e != nil {
		return e
	}
	if a.opts.Format == "text" {
		fmt.Fprintf(a.out, "Default profile set to %s.\n", name)
	}
	ack := profileAck{Action: "profiles_set_default", Profile: strPtr(name), DefaultProfile: strPtr(name)}
	switch a.opts.Format {
	case "json":
		if err := emitJSON(a.out, okEnvelope(ack)); err != nil {
			return runtimeError("write output: %v", err)
		}
	case "template":
		if err := renderTemplate(a.out, a.opts.Template, "profiles", ack); err != nil {
			return runtimeError("%v", err)
		}
	}
	return nil
}

func saveConfig(cfg *config.Config) *cliError {
	if err := cfg.Save(); err != nil {
		return runtimeError("saving config: %v", err)
	}
	return nil
}

func boolp(v bool) *bool { return &v }

// takesValue reports whether a flag requires a value argument.
func takesValue(key string) bool {
	switch key {
	case "--protocol", "--country", "--countries", "--preferred-countries",
		"--custom-dns", "--netshield", "--filter-country":
		return true
	}
	return false
}

// splitFlag splits --name=value / --name value. hasVal reports whether an
// explicit value was attached with '='. Value-taking flags may also take a
// separate value argument (see takesValue); boolean flags are bare or
// --name=bool / --no-name.
func splitFlag(a string) (key, val string, hasVal bool) {
	if i := strings.IndexByte(a, '='); i >= 0 {
		return a[:i], a[i+1:], true
	}
	return a, "", false
}

func splitList(s string) []string {
	if s == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func boolArg(val string, hasVal bool, orig string) (*bool, *cliError) {
	if !hasVal {
		return boolp(true), nil
	}
	switch strings.ToLower(val) {
	case "true", "1", "yes", "on":
		return boolp(true), nil
	case "false", "0", "no", "off":
		return boolp(false), nil
	default:
		return nil, usageError("invalid bool for %s: %q", orig, val)
	}
}

func atoiArg(s, name string) (int, *cliError) {
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, usageError("invalid integer for %s: %q", name, s)
	}
	return n, nil
}

func boolPtr(v *bool) string {
	if v == nil {
		return "inherit"
	}
	if *v {
		return "true"
	}
	return "false"
}

func intPtr(v *int) string {
	if v == nil {
		return "inherit"
	}
	return fmt.Sprintf("%d", *v)
}
