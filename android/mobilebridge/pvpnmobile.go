// Package pvpnmobile is a gomobile-friendly facade over internal/api for
// the Android app in android/. It exists because gomobile bind cannot
// expose the api package directly: its types use Go channels, contexts
// and nested structs that have no Java equivalent.
//
// The facade speaks JSON strings in both directions. Every method
// returns an envelope {"ok":bool, ...} and never returns a Go error,
// so the Kotlin side has exactly one error path to handle.
//
// Free accounts: the account's MaxTier (0 for free) caps which servers
// are listed and connectable. ConnectConfig additionally refuses any
// server above the account tier, and certificates are requested with
// every paid feature switched off.
package pvpnmobile

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/YourDoritos/pvpn/internal/api"
	"golang.zx2c4.com/wireguard/device"
)

// The Android app identifies with the same linux-vpn version pair the
// Linux client uses: probing the live API (2026-12-10) showed
// android-vpn@* auth/info attempts are answered 401 regardless of
// User-Agent, while linux-vpn@<core> returns SRP params. Pin both
// headers to the compiled-in core version (api.BuiltinCoreVersion,
// currently 6.3.0) so the Android build is correct even if the shared
// defaults change. Env overrides (PVPN_APPVERSION/PVPN_USERAGENT) are
// not applicable on Android and are intentionally not consulted;
// pinning also disables the runtime 5003 self-heal (appversion.go) —
// a floor raise above the pinned version needs an app update, which
// ships a new .so anyway.
func init() {
	api.PinAppVersion(
		"linux-vpn@"+api.BuiltinCoreVersion,
		"ProtonVPN/"+api.BuiltinCoreVersion+" (Linux; go-pvpn)",
	)
}

const (
	callTimeout   = 90 * time.Second
	wgPort        = 51820 // matches internal/vpn (kernel WireGuard endpoint)
	vpnAddress    = "10.2.0.2/32"
	protonDNS     = "10.2.0.1"
	certRenewBy   = 10 * time.Minute // renew certs this long before RefreshAt
	androidDevice = "pvpn-android"
)

// Client is the Android-side handle. Construct with NewClient, keep one
// instance for the lifetime of the app process.
type Client struct {
	client *api.Client

	mu        sync.Mutex
	kp        *api.KeyPair
	cert      *api.CertificateResponse
	tier      int
	tierKnown bool
	planTitle string
	servers   []api.LogicalServer

	// Live tunnel (tunnel.go); nil when disconnected.
	tunnelDev  *device.Device
	tunnelBind *peekingBind
}

// NewClient creates a client. sessionJSON is "" for a fresh login, or a
// JSON api.Session previously returned by SessionJSON (stored encrypted
// by the app; never keep it in plaintext preferences).
func NewClient(sessionJSON string) (*Client, error) {
	var session *api.Session
	if sessionJSON != "" {
		var s api.Session
		if err := json.Unmarshal([]byte(sessionJSON), &s); err != nil {
			return nil, fmt.Errorf("parse session: %w", err)
		}
		session = &s
	}
	c := &Client{client: api.NewClient(session)}
	return c, nil
}

// SessionJSON returns the current session (including tokens rotated by
// an automatic refresh) as JSON. Call this after every operation and
// persist the result encrypted; it is the only credential material.
func (c *Client) SessionJSON() string {
	s := c.client.GetSession()
	b, err := json.Marshal(s)
	if err != nil {
		return "{}"
	}
	return string(b)
}

// IsAuthenticated reports whether a session is present.
func (c *Client) IsAuthenticated() bool {
	return c.client.IsAuthenticated()
}

// Login authenticates with Proton SRP. The result carries
// "needs2fa":true when a TOTP code is required next.
func (c *Client) Login(username, password string) string {
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	auth, err := c.client.Login(ctx, username, password)
	if err != nil {
		return errJSON(err)
	}
	// Tokens changed under us; a cached tier/cert from a previous
	// account must not leak into this session.
	c.mu.Lock()
	c.tierKnown = false
	c.kp, c.cert = nil, nil
	c.servers = nil
	c.mu.Unlock()
	return okJSON(map[string]interface{}{
		"needs2fa": api.Needs2FA(auth),
		"email":    username,
	})
}

// Location returns the IP/country/ISP Proton sees for this device:
// our real IP before connecting, the VPN exit IP after. Powers the
// big "unprotected/protected" header on the home screen. Note the
// API socket is unprotected, so after the tunnel is up this call is
// routed through it like any other app traffic (which is exactly
// what we want to display).
func (c *Client) Location() string {
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	loc, err := c.client.GetLocation(ctx)
	if err != nil {
		return errJSON(err)
	}
	return okJSON(map[string]interface{}{
		"ip": loc.IP, "country": loc.Country, "isp": loc.ISP,
	})
}

// Submit2FA completes login for accounts with TOTP enabled.
func (c *Client) Submit2FA(code string) string {
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	if err := c.client.Submit2FA(ctx, code); err != nil {
		return errJSON(err)
	}
	return okJSON(nil)
}

// Logout invalidates the session server-side and clears local state.
func (c *Client) Logout() string {
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	dev := func() *device.Device {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.tierKnown = false
		c.kp, c.cert = nil, nil
		c.servers = nil
		out := c.tunnelDev
		c.tunnelDev, c.tunnelBind = nil, nil
		return out
	}()
	if dev != nil {
		dev.Close()
	}
	_ = c.client.Logout(ctx)
	return okJSON(nil)
}

// AccountInfo returns plan_title, max_tier, max_connect and is_free
// (max_tier == 0). Fetched once per login and cached.
func (c *Client) AccountInfo() string {
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	info, err := c.accountInfo(ctx)
	if err != nil {
		return errJSON(err)
	}
	return okJSON(info)
}

func (c *Client) accountInfo(ctx context.Context) (map[string]interface{}, error) {
	c.mu.Lock()
	if c.tierKnown {
		out := map[string]interface{}{
			"plan_title": c.planTitle, "max_tier": c.tier,
			"max_connect": 0, "is_free": c.tier == api.ServerTierFree,
		}
		c.mu.Unlock()
		return out, nil
	}
	c.mu.Unlock()

	resp, err := c.client.GetVPNInfo(ctx)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.tier, c.tierKnown, c.planTitle = resp.VPN.MaxTier, true, resp.VPN.PlanTitle
	c.mu.Unlock()
	return map[string]interface{}{
		"plan_title": resp.VPN.PlanTitle, "max_tier": resp.VPN.MaxTier,
		"max_connect": resp.VPN.MaxConnect, "is_free": resp.VPN.MaxTier == api.ServerTierFree,
	}, nil
}

func (c *Client) userTier(ctx context.Context) (int, error) {
	info, err := c.accountInfo(ctx)
	if err != nil {
		return 0, err
	}
	return info["max_tier"].(int), nil
}

// Servers fetches the logical server list and returns only online
// servers the account may use (EffectiveTier <= account MaxTier, so a
// free account only ever sees Tier-0 servers), best first.
func (c *Client) Servers() string {
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	tier, err := c.userTier(ctx)
	if err != nil {
		return errJSON(err)
	}
	resp, err := c.client.GetServers(ctx)
	if err != nil {
		return errJSON(err)
	}
	filtered := api.FilterServers(resp.LogicalServers, api.ServerFilter{OnlineOnly: true}, tier)

	c.mu.Lock()
	c.servers = resp.LogicalServers
	c.mu.Unlock()

	out := make([]map[string]interface{}, 0, len(filtered))
	for _, s := range filtered {
		out = append(out, map[string]interface{}{
			"name": s.Name, "country": s.ExitCountry, "city": s.City,
			"load": s.Load, "tier": s.Tier, "features": s.Features,
			"entry_country": s.EntryCountry,
		})
	}
	return okJSON(map[string]interface{}{
		"servers": out, "count": len(out), "max_tier": tier,
	})
}

// ConnectConfig builds a WireGuard (wg-quick) configuration for the
// named server: fresh-or-cached certificate, plain WireGuard/UDP to
// the physical server on port 51820, Proton DNS, full-tunnel routes.
// Paid certificate features are all off (NetShield 0, no SplitTCP, no
// port forwarding), which is also what a free account is granted.
func (c *Client) ConnectConfig(serverName string) string {
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()

	tier, err := c.userTier(ctx)
	if err != nil {
		return errJSON(err)
	}
	server, err := c.findServer(ctx, serverName)
	if err != nil {
		return errJSON(err)
	}
	// Defense in depth: FilterServers already hides servers above the
	// account tier, but refuse here too so a free account can never be
	// handed a paid server's keys even if the list was cached from a
	// different account.
	if server.EffectiveTier() > tier {
		return errJSON(fmt.Errorf("server %s requires a paid plan", server.Name))
	}
	phys := server.BestServer()
	if phys == nil {
		return errJSON(fmt.Errorf("server %s has no online physical server", server.Name))
	}
	kp, err := c.certificate(ctx)
	if err != nil {
		return errJSON(err)
	}
	cfg := fmt.Sprintf("[Interface]\nPrivateKey = %s\nAddress = %s\nDNS = %s\nMTU = 1420\n\n[Peer]\nPublicKey = %s\nEndpoint = %s:%d\nAllowedIPs = 0.0.0.0/0\nPersistentKeepalive = 25\n",
		kp.WireGuardPrivateKey, vpnAddress, protonDNS,
		phys.X25519PublicKey, phys.EntryIP, wgPort)
	return okJSON(map[string]interface{}{
		"config": cfg, "server": server.Name,
		"country": server.ExitCountry, "city": server.City,
		"endpoint":    fmt.Sprintf("%s:%d", phys.EntryIP, wgPort),
		"private_key": kp.WireGuardPrivateKey,
		"public_key":  phys.X25519PublicKey,
		"address":     vpnAddress,
		"dns":         protonDNS,
		"mtu":         1420,
	})
}

func (c *Client) findServer(ctx context.Context, name string) (*api.LogicalServer, error) {
	c.mu.Lock()
	cached := c.servers
	c.mu.Unlock()
	if s := api.FindServerByName(cached, name); s != nil {
		return s, nil
	}
	resp, err := c.client.GetServers(ctx)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.servers = resp.LogicalServers
	c.mu.Unlock()
	if s := api.FindServerByName(resp.LogicalServers, name); s != nil {
		return s, nil
	}
	return nil, fmt.Errorf("server %s not found", name)
}

// certificate returns a cached keypair+certificate, renewing when the
// cert is within certRenewBy of its refresh time. Certificates are
// valid 7 days and not bound to a server (same as the Linux daemon's
// reuse in internal/vpn), so reconnects do not burn the rate-limited
// /vpn/v1/certificate endpoint.
func (c *Client) certificate(ctx context.Context) (*api.KeyPair, error) {
	c.mu.Lock()
	if c.kp != nil && c.cert != nil && time.Until(c.cert.RefreshAt()) > certRenewBy {
		kp := c.kp
		c.mu.Unlock()
		return kp, nil
	}
	c.mu.Unlock()

	kp, err := api.GenerateKeyPair()
	if err != nil {
		return nil, err
	}
	req := &api.CertificateRequest{
		ClientPublicKey:     kp.PublicKeyPEM,
		ClientPublicKeyMode: "EC",
		Mode:                "persistent",
		DeviceName:          androidDevice,
		Duration:            "10080 min", // 7 days, matches Linux client
		Features: api.CertificateFeatures{
			NetShieldLevel: 0,
			RandomNAT:      true,
			SplitTCP:       false,
			PortForwarding: false,
		},
	}
	cert, err := c.client.RequestCertificate(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("request certificate: %w", err)
	}
	c.mu.Lock()
	c.kp, c.cert = kp, cert
	c.mu.Unlock()
	return kp, nil
}

func okJSON(data map[string]interface{}) string {
	env := map[string]interface{}{"ok": true}
	for k, v := range data {
		env[k] = v
	}
	b, _ := json.Marshal(env)
	return string(b)
}

func errJSON(err error) string {
	b, _ := json.Marshal(map[string]interface{}{
		"ok": false, "error": err.Error(),
	})
	return string(b)
}
