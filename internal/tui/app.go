package tui

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/YourDoritos/pvpn/internal/api"
	"github.com/YourDoritos/pvpn/internal/config"
	"github.com/YourDoritos/pvpn/internal/i18n"
	"github.com/YourDoritos/pvpn/internal/ipc"
	"github.com/YourDoritos/pvpn/internal/network"
	"github.com/YourDoritos/pvpn/internal/vpn"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

type View int

const (
	ViewLoading View = iota
	ViewLogin
	ViewServers
	ViewStatus
	ViewSettings
)

// Package-level program reference for sending messages from background goroutines.
var globalProgram *tea.Program

// SetProgram stores the tea.Program reference for async VPN state updates.
func SetProgram(p *tea.Program) {
	globalProgram = p
}

type App struct {
	width  int
	height int

	view     View
	login    LoginModel
	servers  ServersModel
	status   StatusModel
	settings SettingsModel

	// Daemon mode (Phase 3)
	daemonClient *ipc.Client
	daemonMode   bool

	// Standalone mode (Phase 1-2 compat)
	client     *api.Client
	store      *api.SessionStore
	cfg        *config.Config
	conn       *vpn.Connection
	vpnInfo    *api.VPNInfoResponse
	serverList []api.LogicalServer

	authenticated bool
}

type sessionRestoredMsg struct {
	VPNInfo    *api.VPNInfoResponse
	Servers    []api.LogicalServer
	Connected  bool
	StatusData *ipc.StatusData
}
type sessionExpiredMsg struct{}
type serversLoadedMsg struct {
	Servers []api.LogicalServer
	Err     error
}
type connectErrorMsg struct{ Err error }
type daemonEventMsg struct{ Event *ipc.Event }

func NewApp(client *api.Client, store *api.SessionStore, cfg *config.Config) App {
	// Set the language before building any view: the login model bakes
	// its placeholders in at construction.
	if cfg != nil {
		i18n.SetLanguage(cfg.UI.Language)
	}
	return App{
		view:   ViewLoading,
		client: client,
		store:  store,
		cfg:    cfg,
		login:  NewLoginModel(),
	}
}

const navHeight = 3 // tab border-top + tab content + tab border-bottom

func (a App) contentHeight() int {
	return a.height - navHeight
}

// inputFocused reports whether the visible view has a text field holding
// focus. Global single-key shortcuts (the 1/2/3 tab switches) must yield
// to it, or digits typed into a field are swallowed as navigation --
// which is exactly what issue #3 reported for the custom DNS field.
func (a App) inputFocused() bool {
	switch a.view {
	case ViewLogin:
		return a.login.InputFocused()
	case ViewSettings:
		return a.settings.InputFocused()
	case ViewServers:
		return a.servers.InputFocused()
	}
	return false
}

// syncLanguage applies the configured UI language whenever it differs from
// the one in use. Checking on every update, rather than only where the
// Settings tab changes it, also catches cfg.Reload() pulling in a value
// another pvpn instance saved.
func (a App) syncLanguage() {
	if a.cfg == nil {
		return
	}
	want := a.cfg.UI.Language
	if want == "" {
		want = i18n.Auto
	}
	if want != i18n.Preference() {
		i18n.SetLanguage(want)
	}
}

// IsDaemonMode returns true if the TUI is connected to the daemon via IPC.
func (a App) IsDaemonMode() bool {
	return a.daemonMode
}

func (a App) Init() tea.Cmd {
	return a.tryConnect()
}

// tryConnect tries daemon first, falls back to standalone.
func (a App) tryConnect() tea.Cmd {
	return func() tea.Msg {
		// Try daemon
		dc, err := ipc.Dial()
		if err == nil {
			// Daemon is running — get status
			status, err := dc.Status()
			if err != nil {
				dc.Close()
				return sessionExpiredMsg{}
			}
			if status.State == "not_authenticated" {
				return daemonConnectedMsg{client: dc, needLogin: true}
			}

			// Authenticated — fetch servers
			serversData, _ := dc.Servers()
			var servers []api.LogicalServer
			if serversData != nil {
				for _, s := range serversData.Servers {
					servers = append(servers, api.LogicalServer{
						Name:        s.Name,
						ExitCountry: s.Country,
						City:        s.City,
						Load:        s.Load,
						Tier:        s.Tier,
						Features:    s.Features,
						Status:      boolToStatus(s.Online),
					})
				}
			}

			return daemonConnectedMsg{
				client:  dc,
				status:  status,
				servers: servers,
			}
		}

		// No daemon — standalone mode
		if !a.client.IsAuthenticated() {
			return sessionExpiredMsg{}
		}
		ctx := context.Background()
		info, err := a.client.GetVPNInfo(ctx)
		if err != nil {
			// Only clear session on permanent auth errors, not transient failures
			if api.IsAuthError(err) {
				a.client.SetSession("", "", "")
				return sessionExpiredMsg{}
			}
			// Transient error — keep session, still show login so user can retry
			return sessionExpiredMsg{}
		}
		return sessionRestoredMsg{VPNInfo: info}
	}
}

type daemonConnectedMsg struct {
	client    *ipc.Client
	status    *ipc.StatusData
	servers   []api.LogicalServer
	needLogin bool
}

func (a App) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmds []tea.Cmd

	a.syncLanguage()

	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		a.width = msg.Width
		a.height = msg.Height
		a.login.SetSize(msg.Width, msg.Height) // login uses full height (no nav)
		a.servers.SetSize(msg.Width, a.contentHeight())
		a.status.SetSize(msg.Width, a.contentHeight())
		a.settings.SetSize(msg.Width, a.contentHeight())
		return a, nil

	case tea.KeyMsg:
		switch msg.String() {
		case "ctrl+c":
			// In daemon mode, just quit TUI — VPN keeps running
			if a.daemonMode {
				if a.daemonClient != nil {
					a.daemonClient.Close()
				}
				return a, tea.Quit
			}
			// Standalone: disconnect
			if a.conn != nil {
				a.conn.Disconnect()
			}
			return a, tea.Quit
		}

		// Global tab navigation
		if a.authenticated && !a.inputFocused() {
			switch msg.String() {
			case "1":
				a.view = ViewStatus
				if a.daemonMode {
					if a.status.state == "reconnecting" || a.status.state == "connecting" {
						return a, SpinnerTickCmd()
					}
					return a, a.pollDaemonStatus()
				}
				if a.conn != nil && a.conn.State() == vpn.StateConnected {
					return a, TickCmd()
				}
				if a.status.state == "reconnecting" || a.status.state == "connecting" {
					return a, SpinnerTickCmd()
				}
				return a, nil
			case "2":
				a.view = ViewServers
				return a, nil
			case "3":
				a.view = ViewSettings
				a.settings = NewSettingsModel()
				a.settings.SetSize(a.width, a.contentHeight())
				if a.daemonMode && a.daemonClient != nil {
					return a, a.fetchAccountInfo()
				}
				// Standalone: there is no daemon to ask, but the TUI owns
				// the API client here and already holds everything the row
				// needs. Without this the account row reads "not logged
				// in" for the whole session even when signed in (issue #1).
				a.settings.SetAccountInfo(a.accountInfo())
				return a, nil
			}
		}

	case daemonConnectedMsg:
		a.daemonMode = true
		a.daemonClient = msg.client
		if msg.needLogin {
			a.view = ViewLogin
			a.login = NewLoginModel()
			a.login.SetSize(a.width, a.height)
			return a, a.login.Init()
		}
		a.authenticated = true
		a.serverList = msg.servers
		a.vpnInfo = &api.VPNInfoResponse{VPN: api.VPNInfo{MaxTier: 2}} // daemon handles tier
		a.servers = NewServersModel(a.vpnInfo)
		a.servers.LoadFilters(a.cfg)
		a.servers.SetSize(a.width, a.contentHeight())
		if len(msg.servers) > 0 {
			a.servers.SetServers(msg.servers)
		}

		// Start listening for daemon events
		a.startDaemonEvents()

		// If already connected, show status
		if msg.status != nil && msg.status.State == "Connected" {
			a.view = ViewStatus
			a.status = NewStatusModel()
			a.status.SetSize(a.width, a.contentHeight())
			a.status.SetConnectedFromDaemon(msg.status)
			a.servers.SetVPNState("connected")
			a.servers.SetConnectedServer(msg.status.Server)
			return a, TickCmd()
		}

		a.view = ViewServers
		if len(msg.servers) == 0 {
			return a, a.loadServersDaemon()
		}
		return a, nil

	case sessionRestoredMsg:
		a.authenticated = true
		a.vpnInfo = msg.VPNInfo
		a.view = ViewServers
		a.servers = NewServersModel(a.vpnInfo)
		a.servers.LoadFilters(a.cfg)
		a.servers.SetSize(a.width, a.contentHeight())
		return a, a.loadServers()

	case sessionExpiredMsg:
		a.view = ViewLogin
		a.login = NewLoginModel()
		a.login.SetSize(a.width, a.height)
		return a, a.login.Init()

	case LoginSuccessMsg:
		a.authenticated = true
		a.vpnInfo = msg.VPNInfo
		a.view = ViewServers
		a.servers = NewServersModel(a.vpnInfo)
		a.servers.LoadFilters(a.cfg)
		a.servers.SetSize(a.width, a.contentHeight())
		if a.daemonMode {
			return a, a.loadServersDaemon()
		}
		return a, a.loadServers()

	case serversLoadedMsg:
		if msg.Err != nil {
			a.servers.SetError(msg.Err)
		} else {
			a.serverList = msg.Servers
			a.servers.SetServers(msg.Servers)
		}
		return a, nil

	case ConnectRequestMsg:
		a.view = ViewStatus
		a.status = NewStatusModel()
		a.status.SetSize(a.width, a.contentHeight())
		a.status.SetConnecting(msg.Server.Name, msg.Server.ExitCountry)
		a.servers.SetVPNState("connecting")
		a.servers.SetConnectedServer(msg.Server.Name)
		if a.daemonMode {
			return a, tea.Batch(a.connectDaemon(msg.Server, msg.Profile), SpinnerTickCmd())
		}
		// Standalone mode applies the active profile locally; daemon
		// mode applies it inside pvpnd.
		profile := msg.Profile
		if profile == "" && a.cfg != nil {
			profile = a.cfg.DefaultProfile
		}
		return a, tea.Batch(connectToServer(a.client, a.cfg, msg.Server, profile), SpinnerTickCmd())

	case ConnectedMsg:
		a.conn = msg.Conn
		a.status.SetConnected(msg.Info)
		a.servers.SetVPNState("connected")
		if globalProgram != nil {
			msg.Conn.OnStateChange(func(state vpn.State) {
				globalProgram.Send(VPNStateChangedMsg{State: state})
			})
		}
		return a, TickCmd()

	case VPNStateChangedMsg:
		switch msg.State {
		case vpn.StateReconnecting:
			a.view = ViewStatus
			a.status.SetReconnecting()
			a.servers.SetVPNState("connecting")
			return a, SpinnerTickCmd()
		case vpn.StateConnected:
			if a.conn != nil {
				a.status.SetConnected(a.conn.Info())
			}
			a.servers.SetVPNState("connected")
			return a, TickCmd()
		case vpn.StateDisconnected:
			a.conn = nil
			a.status.SetDisconnected()
			a.servers.SetVPNState("disconnected")
			a.view = ViewServers
			return a, nil
		}

	case daemonEventMsg:
		return a.handleDaemonEvent(msg.Event)

	case connectErrorMsg:
		a.status.SetError(msg.Err)
		return a, nil

	case DisconnectedMsg:
		a.conn = nil
		a.status.SetDisconnected()
		a.servers.SetVPNState("disconnected")
		a.servers.SetConnectedServer("")
		a.view = ViewServers
		return a, nil

	case daemonStatusMsg:
		a.status.SetFromDaemonStatus(msg.data)
		if msg.data.State == "Connected" {
			return a, TickCmd()
		}
		return a, nil

	case accountInfoMsg:
		a.settings.SetAccountInfo(msg.username, msg.planName)
		return a, nil

	case LogoutMsg:
		a.authenticated = false
		a.vpnInfo = nil
		a.serverList = nil
		a.conn = nil
		a.view = ViewLogin
		a.login = NewLoginModel()
		a.login.SetSize(a.width, a.height)
		return a, a.login.Init()
	}

	var cmd tea.Cmd
	switch a.view {
	case ViewLogin:
		if a.daemonMode {
			a.login, cmd = a.login.UpdateDaemon(msg, a.daemonClient)
		} else {
			a.login, cmd = a.login.Update(msg, a.client, a.store)
		}
		cmds = append(cmds, cmd)
	case ViewServers:
		a.servers, cmd = a.servers.Update(msg, a.cfg)
		cmds = append(cmds, cmd)
	case ViewStatus:
		if a.daemonMode {
			a.status, cmd = a.status.UpdateDaemon(msg, a.daemonClient)
		} else {
			a.status, cmd = a.status.Update(msg, a.conn)
		}
		cmds = append(cmds, cmd)
	case ViewSettings:
		a.settings, cmd = a.settings.Update(msg, a.cfg, a.daemonClient)
		cmds = append(cmds, cmd)
	}

	return a, tea.Batch(cmds...)
}

func (a App) View() string {
	if a.width == 0 {
		return ""
	}
	a.syncLanguage()

	var content string
	switch a.view {
	case ViewLoading:
		content = lipgloss.Place(a.width, a.height,
			lipgloss.Center, lipgloss.Center,
			StyleBox.Width(40).Render(
				lipgloss.JoinVertical(lipgloss.Left,
					lipgloss.NewStyle().Bold(true).Foreground(ColorPrimary).Render("pVPN"),
					"",
					StyleDim.Render(i18n.T("app.connecting")),
				),
			),
		)
	case ViewLogin:
		content = a.login.View()
	case ViewServers:
		content = a.servers.View()
	case ViewStatus:
		content = a.status.View()
	case ViewSettings:
		content = a.settings.ViewWithConfig(a.cfg)
	}

	if a.authenticated && a.view != ViewLogin && a.view != ViewLoading {
		nav := a.renderNav("")
		return lipgloss.JoinVertical(lipgloss.Left, nav, content)
	}

	return content
}

func (a App) renderNav(extra string) string {
	return RenderNav(a.width, a.view, extra)
}

// RenderNav draws the brand and tab bar.
//
// Exported so tools/screenshot puts the real tab bar in the README images
// rather than a second copy of it that can drift from this one.
func RenderNav(width int, active View, extra string) string {
	brand := lipgloss.NewStyle().
		Bold(true).
		Foreground(ColorPrimary).
		Padding(0, 1).
		Render("pVPN")

	tabs := []struct {
		key   string
		label string
		view  View
	}{
		{"1", i18n.T("nav.status"), ViewStatus},
		{"2", i18n.T("nav.servers"), ViewServers},
		{"3", i18n.T("nav.settings"), ViewSettings},
	}

	activeTab := lipgloss.NewStyle().
		Foreground(ColorFg).
		Bold(true).
		Padding(0, 1).
		Border(lipgloss.RoundedBorder()).
		BorderForeground(ColorAccent)

	inactiveTab := lipgloss.NewStyle().
		Foreground(ColorFgDim).
		Padding(0, 1).
		Border(lipgloss.RoundedBorder()).
		BorderForeground(ColorBorder)

	var parts []string
	for _, t := range tabs {
		label := fmt.Sprintf("%s %s", t.key, t.label)
		if active == t.view {
			parts = append(parts, activeTab.Render(label))
		} else {
			parts = append(parts, inactiveTab.Render(label))
		}
	}

	tabBar := lipgloss.JoinHorizontal(lipgloss.Center, parts...)
	nav := lipgloss.JoinHorizontal(lipgloss.Center, brand, "  ", tabBar, extra)
	return lipgloss.NewStyle().
		Width(width).
		Render(nav)
}

// --- Standalone mode functions ---

func (a App) loadServers() tea.Cmd {
	return func() tea.Msg {
		ctx := context.Background()
		resp, err := a.client.GetServers(ctx)
		if err != nil {
			return serversLoadedMsg{Err: err}
		}
		return serversLoadedMsg{Servers: resp.LogicalServers}
	}
}

func connectToServer(client *api.Client, cfg *config.Config, server *api.LogicalServer, profile string) tea.Cmd {
	return func() tea.Msg {
		ctx := context.Background()

		// Apply a named profile (connection + feature overrides). This is
		// in-memory only; connectToServer reloads + re-saves base config
		// at the end, so profile settings are not persisted.
		cfg.ApplyProfile(profile)

		dnsBackend, err := network.DetectBackend()
		if err != nil {
			return connectErrorMsg{Err: fmt.Errorf("detect network backend: %w", err)}
		}

		kp, err := api.GenerateKeyPair()
		if err != nil {
			return connectErrorMsg{Err: fmt.Errorf("generate keys: %w", err)}
		}

		certFeatures := api.CertificateFeatures{
			NetShieldLevel: cfg.Features.NetShield,
			SplitTCP:       cfg.Features.VPNAccelerator,
			RandomNAT:      !cfg.Features.ModerateNAT,
			PortForwarding: cfg.Features.PortForwarding,
		}

		cert, err := client.RequestCert(ctx, kp, certFeatures)
		if err != nil {
			return connectErrorMsg{Err: fmt.Errorf("request certificate: %w", err)}
		}

		conn := vpn.NewConnection(client, dnsBackend)
		conn.EnableReconnect(cfg.Connection.Reconnect)

		if err := conn.Connect(ctx, server, kp, cert, certFeatures, cfg.Connection.KillSwitch, cfg.Connection.Protocol, cfg.DNS.CustomDNS); err != nil {
			return connectErrorMsg{Err: err}
		}

		cfg.Reload()
		cfg.Server.LastServer = server.Name
		cfg.Server.LastCountry = server.ExitCountry
		cfg.AddHistory(server.Name)
		cfg.Save()

		return ConnectedMsg{Info: conn.Info(), Conn: conn}
	}
}

// --- Daemon mode functions ---

func (a *App) startDaemonEvents() {
	if a.daemonClient == nil {
		return
	}
	a.daemonClient.SetEventHandler(func(evt *ipc.Event) {
		if globalProgram != nil {
			globalProgram.Send(daemonEventMsg{Event: evt})
		}
	})
}

func (a App) handleDaemonEvent(evt *ipc.Event) (tea.Model, tea.Cmd) {
	switch evt.Type {
	case "state-changed":
		var data ipc.StateChangedData
		json.Unmarshal(evt.Data, &data)
		switch data.State {
		case "Connecting":
			if a.view != ViewStatus {
				a.view = ViewStatus
				a.status = NewStatusModel()
				a.status.SetSize(a.width, a.contentHeight())
			}
			a.status.SetConnecting(data.Server, data.Country)
			a.servers.SetVPNState("connecting")
			return a, SpinnerTickCmd()
		case "Connected":
			// State event only carries server/country/entryCountry. Fire
			// pollDaemonStatus alongside the tick so ServerIP, ForwardedPort
			// and the daemon's authoritative Duration repopulate the view
			// without waiting for the next 2s tick.
			a.status.SetConnectedDaemon(data.Server, data.Country, data.EntryCountry)
			a.servers.SetVPNState("connected")
			a.servers.SetConnectedServer(data.Server)
			return a, tea.Batch(a.pollDaemonStatus(), TickCmd())
		case "Reconnecting":
			a.view = ViewStatus
			a.status.SetReconnecting()
			a.servers.SetVPNState("connecting")
			return a, SpinnerTickCmd()
		case "Disconnected":
			a.status.SetDisconnected()
			a.servers.SetVPNState("disconnected")
			a.servers.SetConnectedServer("")
			a.view = ViewServers
			return a, nil
		case "Error", "error":
			a.status.SetError(fmt.Errorf("%s", data.Error))
			return a, nil
		}
	case "stats-update":
		var data ipc.StatsUpdateData
		json.Unmarshal(evt.Data, &data)
		a.status.SetDaemonStats(data.RxBytes, data.TxBytes, data.Handshake)
	case "log":
		// Could show in a log panel
	}
	return a, nil
}

func (a App) loadServersDaemon() tea.Cmd {
	dc := a.daemonClient
	return func() tea.Msg {
		data, err := dc.Servers()
		if err != nil {
			return serversLoadedMsg{Err: err}
		}
		var servers []api.LogicalServer
		for _, s := range data.Servers {
			servers = append(servers, api.LogicalServer{
				Name:        s.Name,
				ExitCountry: s.Country,
				City:        s.City,
				Load:        s.Load,
				Tier:        s.Tier,
				Features:    s.Features,
				Status:      boolToStatus(s.Online),
			})
		}
		return serversLoadedMsg{Servers: servers}
	}
}

func (a App) connectDaemon(server *api.LogicalServer, profile string) tea.Cmd {
	dc := a.daemonClient
	name := server.Name
	return func() tea.Msg {
		if err := dc.ConnectWithProfile(name, "", profile); err != nil {
			return connectErrorMsg{Err: err}
		}
		return nil // state changes come via events
	}
}

type accountInfoMsg struct {
	username string
	planName string
}

type daemonStatusMsg struct{ data *ipc.StatusData }

// accountInfo returns the signed-in login and plan title from local
// state. In daemon mode the same values arrive over IPC; in standalone
// the TUI holds them already, so nothing has to be fetched. LoginEmail
// is persisted in the session file, so it survives a restart.
func (a App) accountInfo() (username, planName string) {
	if a.client != nil {
		username = a.client.LoginEmail()
	}
	if a.vpnInfo != nil {
		planName = a.vpnInfo.VPN.PlanTitle
	}
	return username, planName
}

func (a App) fetchAccountInfo() tea.Cmd {
	dc := a.daemonClient
	return func() tea.Msg {
		status, err := dc.Status()
		if err != nil {
			return nil
		}
		return accountInfoMsg{username: status.Username, planName: status.PlanName}
	}
}

func (a App) pollDaemonStatus() tea.Cmd {
	dc := a.daemonClient
	return func() tea.Msg {
		status, err := dc.Status()
		if err != nil {
			return nil
		}
		return daemonStatusMsg{data: status}
	}
}

func boolToStatus(online bool) int {
	if online {
		return 1
	}
	return 0
}
