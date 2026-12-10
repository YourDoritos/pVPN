package config

import "log"

// ServerFilter is persisted profile condition state. It mirrors api.ServerFilter
// without importing api (api already imports config).
type ServerFilter struct {
	Country         string `toml:"country"`
	MinTier         int    `toml:"min_tier"`
	MaxTier         int    `toml:"max_tier"`
	Features        int    `toml:"features"`
	ExcludeFeatures int    `toml:"exclude_features"`
	OnlineOnly      bool   `toml:"online_only"`
	FreeOnly        bool   `toml:"free_only"`
	SecureCore      bool   `toml:"secure_core"`
	P2P             bool   `toml:"p2p"`
	Tor             bool   `toml:"tor"`
	Streaming       bool   `toml:"streaming"`
	SearchQuery     string `toml:"search_query"`
	ExcludeName     string `toml:"exclude_name"`
}

// Profile is a named, saved connection profile. It does not create concurrent
// tunnels; applying a profile prepares the single active pVPN connection.
type Profile struct {
	Protocol           string       `toml:"protocol"` // "smart" | "wireguard" | "stealth"; empty inherits
	Country            string       `toml:"country"`
	Countries          []string     `toml:"countries"`
	PreferredCountries []string     `toml:"preferred_countries"`
	KillSwitch         *bool        `toml:"killswitch"`
	Reconnect          *bool        `toml:"reconnect"`
	NetShield          *int         `toml:"netshield"`
	VPNAccelerator     *bool        `toml:"vpn_accelerator"`
	ModerateNAT        *bool        `toml:"moderate_nat"`
	PortForwarding     *bool        `toml:"port_forwarding"`
	CustomDNS          []string     `toml:"custom_dns"`
	Filters            ServerFilter `toml:"filters"`
}

func (c *Config) ApplyProfile(name string) {
	if name == "" {
		return
	}
	profile, ok := c.Profiles[name]
	if !ok {
		log.Printf("Unknown profile %q", name)
		return
	}
	if profile.Protocol != "" {
		c.Connection.Protocol = profile.Protocol
	}
	if profile.KillSwitch != nil {
		c.Connection.KillSwitch = *profile.KillSwitch
	}
	if profile.Reconnect != nil {
		c.Connection.Reconnect = *profile.Reconnect
	}
	if profile.NetShield != nil {
		c.Features.NetShield = *profile.NetShield
	}
	if profile.VPNAccelerator != nil {
		c.Features.VPNAccelerator = *profile.VPNAccelerator
	}
	if profile.ModerateNAT != nil {
		c.Features.ModerateNAT = *profile.ModerateNAT
	}
	if profile.PortForwarding != nil {
		c.Features.PortForwarding = *profile.PortForwarding
	}
	if profile.CustomDNS != nil {
		c.DNS.CustomDNS = append([]string(nil), profile.CustomDNS...)
	}
	// Ordered preferred-country fallback. An explicit
	// preferred_countries list wins; `countries` is used as the ordered
	// list when preferred_countries is unset.
	if profile.PreferredCountries != nil {
		c.Server.PreferredCountries = append([]string(nil), profile.PreferredCountries...)
	} else if profile.Countries != nil {
		c.Server.PreferredCountries = append([]string(nil), profile.Countries...)
	}
	if profile.Country != "" {
		c.Server.DefaultCountry = profile.Country
	}
}
