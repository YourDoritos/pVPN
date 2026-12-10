package tui

import (
	"fmt"
	"net"
	"sort"
	"strings"

	"github.com/YourDoritos/pvpn/internal/config"
	"github.com/YourDoritos/pvpn/internal/ipc"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

type settingItem struct {
	label   string
	key     string
	kind    string // "bool", "choice", "dns", "action"
	choices []string
}

var settingItems = []settingItem{
	{label: "Protocol", key: "protocol", kind: "choice", choices: []string{"Smart", "WireGuard", "Stealth"}},
	{label: "Profile", key: "profile", kind: "choice"},
	{label: "Kill Switch", key: "killswitch", kind: "bool"},
	{label: "VPN Accelerator", key: "vpn_accelerator", kind: "bool"},
	{label: "Moderate NAT", key: "moderate_nat", kind: "bool"},
	{label: "Port Forwarding", key: "port_forwarding", kind: "bool"},
	{label: "NetShield", key: "netshield", kind: "choice", choices: []string{"Off", "Malware", "Malware+Ads+Trackers"}},
	{label: "Auto Reconnect", key: "reconnect", kind: "bool"},
	{label: "Auto Connect", key: "auto_connect", kind: "bool"},
	{label: "DNS", key: "dns", kind: "dns", choices: []string{"Proton", "Custom"}},
	{label: "", key: "separator", kind: "separator"},
	{label: "Account", key: "logout", kind: "action"},
}

// LogoutMsg signals the app to return to the login screen.
type LogoutMsg struct{}

type SettingsModel struct {
	width, height int
	cursor        int
	saved         bool
	// DNS text input
	dnsEditing bool
	dnsInput   string
	dnsErr     string

	// saveErr holds the last failed write to the config file, so the view
	// can report it instead of showing "Settings saved!" regardless.
	saveErr error
	// Account info (populated from daemon)
	username string
	planName string
}

func NewSettingsModel() SettingsModel { return SettingsModel{} }

func (m *SettingsModel) SetSize(w, h int) { m.width = w; m.height = h }

// InputFocused reports whether a text field inside Settings currently has
// focus. While it does, the global 1/2/3 tab shortcuts in app.go must not
// consume key presses (issue #3).
func (m SettingsModel) InputFocused() bool { return m.dnsEditing }

func (m *SettingsModel) SetAccountInfo(username, planName string) {
	m.username = username
	m.planName = planName
}

func (m SettingsModel) Update(msg tea.Msg, cfg *config.Config, dc *ipc.Client) (SettingsModel, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyMsg:
		// DNS editing mode intercepts all keys
		if m.dnsEditing {
			m2, cmd := m.handleDNSInput(msg, cfg)
			if msg.String() == "enter" && !m2.dnsEditing {
				m2.save(cfg, dc)
			}
			return m2, cmd
		}

		switch msg.String() {
		case "up", "k":
			m.moveCursor(-1)
		case "down", "j":
			m.moveCursor(1)
		case "enter", " ":
			m2, cmd, changed := m.handleAction(cfg, dc)
			// Auto-save: a change made here is persisted immediately.
			// Actions that don't alter the config (opening the DNS
			// editor, logout) must not rewrite the file.
			if changed {
				m2.save(cfg, dc)
			}
			return m2, cmd
		case "left":
			if m.adjustSetting(cfg, -1) {
				m.saved = false
				m.saveErr = nil
				m.save(cfg, dc)
			}
		case "right":
			if m.adjustSetting(cfg, 1) {
				m.saved = false
				m.saveErr = nil
				m.save(cfg, dc)
			}
		case "s":
			// Manual save is kept alongside auto-save: re-writing the
			// current (unchanged) config is harmless, and it gives the
			// user a way to retry after a failed write.
			m.save(cfg, dc)
		}
	}
	return m, nil
}

func (m *SettingsModel) moveCursor(dir int) {
	m.cursor += dir
	if m.cursor < 0 {
		m.cursor = 0
	}
	if m.cursor >= len(settingItems) {
		m.cursor = len(settingItems) - 1
	}
	// Skip separators
	if settingItems[m.cursor].kind == "separator" {
		m.cursor += dir
		if m.cursor < 0 {
			m.cursor = 0
		}
		if m.cursor >= len(settingItems) {
			m.cursor = len(settingItems) - 1
		}
	}
}

// handleAction applies the action on the current row. The returned bool
// reports whether the config was actually changed; only then should the
// caller auto-save. Opening the DNS editor and logging out change nothing.
func (m SettingsModel) handleAction(cfg *config.Config, dc *ipc.Client) (SettingsModel, tea.Cmd, bool) {
	item := settingItems[m.cursor]

	switch item.key {
	case "dns":
		if cfg == nil {
			return m, nil, false
		}
		// Open the editor pre-filled with whatever is configured. It used
		// to clear a custom entry straight back to Proton, so correcting
		// a typo meant wiping the value and retyping it from scratch.
		// Clearing the field and confirming is how you go back to Proton.
		m.dnsEditing = true
		m.dnsInput = strings.Join(cfg.DNS.CustomDNS, " ")
		m.dnsErr = ""
		return m, nil, false
	case "logout":
		if dc != nil {
			return m, func() tea.Msg {
				dc.Logout()
				return LogoutMsg{}
			}, false
		}
		return m, nil, false
	default:
		changed := m.toggleSetting(cfg)
		if changed {
			m.saved = false
		}
		return m, nil, changed
	}
}

func (m SettingsModel) handleDNSInput(msg tea.KeyMsg, cfg *config.Config) (SettingsModel, tea.Cmd) {
	switch msg.String() {
	case "enter":
		input := strings.TrimSpace(m.dnsInput)
		if input == "" && cfg != nil {
			// Emptying the field is how the user returns to Proton DNS.
			cfg.DNS.CustomDNS = nil
			m.saved = false
			m.saveErr = nil
		}
		if input != "" && cfg != nil {
			servers, invalid := parseDNSInput(input)
			if len(invalid) > 0 {
				// Stay in the field so the address can be corrected
				// rather than losing it and leaving DNS half applied.
				m.dnsErr = fmt.Sprintf("not a valid IP address: %s", strings.Join(invalid, ", "))
				return m, nil
			}
			if len(servers) > 0 {
				cfg.DNS.CustomDNS = servers
				m.saved = false
				m.saveErr = nil
			}
		}
		m.dnsErr = ""
		m.dnsEditing = false
		m.dnsInput = ""
	case "esc", "escape":
		m.dnsEditing = false
		m.dnsInput = ""
	case "backspace":
		if len(m.dnsInput) > 0 {
			m.dnsInput = m.dnsInput[:len(m.dnsInput)-1]
		}
	default:
		ch := msg.String()
		if len(ch) == 1 {
			m.dnsInput += ch
		}
	}
	return m, nil
}

// parseDNSInput splits comma or space separated resolver addresses and
// returns the valid ones plus whatever failed to parse. Anything accepted
// here is handed straight to the resolver config, so an unvalidated typo
// produced a tunnel with silently broken DNS and no feedback.
func parseDNSInput(input string) (servers []string, invalid []string) {
	input = strings.ReplaceAll(input, ",", " ")
	for _, p := range strings.Fields(input) {
		if p == "" {
			continue
		}
		if net.ParseIP(p) == nil {
			invalid = append(invalid, p)
			continue
		}
		servers = append(servers, p)
	}
	return servers, invalid
}

// toggleSetting applies the enter/space action for the current row and
// reports whether the config was changed.
func (m *SettingsModel) toggleSetting(cfg *config.Config) bool {
	if cfg == nil {
		return false
	}
	item := settingItems[m.cursor]
	if item.kind == "separator" || item.kind == "action" {
		return false
	}
	switch item.key {
	case "protocol":
		switch cfg.Connection.Protocol {
		case "smart":
			cfg.Connection.Protocol = "wireguard"
		case "wireguard":
			cfg.Connection.Protocol = "stealth"
		default:
			cfg.Connection.Protocol = "smart"
		}
	case "profile":
		return m.adjustSetting(cfg, 1)
	case "killswitch":
		cfg.Connection.KillSwitch = !cfg.Connection.KillSwitch
	case "vpn_accelerator":
		cfg.Features.VPNAccelerator = !cfg.Features.VPNAccelerator
	case "moderate_nat":
		cfg.Features.ModerateNAT = !cfg.Features.ModerateNAT
	case "port_forwarding":
		cfg.Features.PortForwarding = !cfg.Features.PortForwarding
	case "netshield":
		cfg.Features.NetShield = (cfg.Features.NetShield + 1) % 3
	case "reconnect":
		cfg.Connection.Reconnect = !cfg.Connection.Reconnect
	case "auto_connect":
		cfg.Connection.AutoConnect = !cfg.Connection.AutoConnect
	default:
		return false
	}
	return true
}

// adjustSetting applies a left/right adjustment for the current row and
// reports whether the config was changed. Rows where left/right only opens
// the DNS editor return false.
func (m *SettingsModel) adjustSetting(cfg *config.Config, dir int) bool {
	if cfg == nil {
		return false
	}
	item := settingItems[m.cursor]
	if item.kind == "separator" || item.kind == "action" {
		return false
	}
	switch item.key {
	case "profile":
		profiles := profileNames(cfg)
		if len(profiles) == 0 {
			return false
		}
		old := cfg.DefaultProfile
		current := -1
		for i, name := range profiles {
			if name == cfg.DefaultProfile {
				current = i
				break
			}
		}
		current += dir
		if current < 0 {
			current = len(profiles) - 1
		}
		if current >= len(profiles) {
			current = 0
		}
		cfg.DefaultProfile = profiles[current%len(profiles)]
		return cfg.DefaultProfile != old
	case "netshield":
		old := cfg.Features.NetShield
		v := cfg.Features.NetShield + dir
		if v < 0 {
			v = 2
		}
		cfg.Features.NetShield = v % 3
		return cfg.Features.NetShield != old
	case "protocol":
		protos := []string{"smart", "wireguard", "stealth"}
		idx := 0
		for i, p := range protos {
			if cfg.Connection.Protocol == p {
				idx = i
				break
			}
		}
		idx += dir
		if idx < 0 {
			idx = len(protos) - 1
		}
		cfg.Connection.Protocol = protos[idx%len(protos)]
		return true
	case "dns":
		// Toggle between Proton and Custom via left/right
		if len(cfg.DNS.CustomDNS) > 0 {
			cfg.DNS.CustomDNS = nil
			m.saved = false
			m.saveErr = nil
			return true
		}
		m.dnsEditing = true
		m.dnsInput = ""
		m.dnsErr = ""
		return false
	}
	return false
}

func (m SettingsModel) ViewWithConfig(cfg *config.Config) string {
	title := StyleTitle.Render("Settings")

	var rows []string
	for i, item := range settingItems {
		if item.kind == "separator" {
			rows = append(rows, "")
			continue
		}

		var line string
		if item.key == "logout" {
			line = m.renderAccountRow()
		} else {
			value := getSettingValue(cfg, item, m.dnsEditing && m.cursor == i, m.dnsInput)
			line = fmt.Sprintf("%-20s  %s", item.label, value)
		}

		if i == m.cursor {
			rows = append(rows, StyleSelected.Render("> "+line))
		} else {
			rows = append(rows, StyleNormal.Render("  "+line))
		}
	}

	var statusLine string
	switch {
	case m.dnsErr != "":
		statusLine = StyleError.Render(m.dnsErr)
	case m.saveErr != nil:
		statusLine = StyleError.Render("Could not save: " + m.saveErr.Error())
	case m.saved:
		statusLine = StyleSuccess.Render("Settings saved!")
	}

	// Auto-save: changes persist as soon as they're made. Keep "s: save"
	// (and the same layout) for anyone used to the manual key, and say so
	// rather than claiming saving requires a keypress.
	helpText := "j/k: navigate  enter/space: toggle  left/right: adjust  s: save\nchanges are saved automatically"
	if m.dnsEditing {
		helpText = "DNS IPs (comma/space separated)  empty = Proton  enter: confirm  esc: cancel  saved automatically"
	}
	help := StyleHelp.Render(helpText)

	content := lipgloss.JoinVertical(lipgloss.Left,
		title, "",
		lipgloss.JoinVertical(lipgloss.Left, rows...), "",
		statusLine, "",
		help,
	)

	// 70, not 60: at 60 the box leaves 54 columns inside its padding, and
	// both the account row (label, address, plan: 55) and the key hint line
	// (62) wrapped out of it — the plan name and "s: save" fell onto lines of
	// their own. 70 fits the widest of them with a little room left.
	box := StyleBox.Width(70).Render(content)
	return lipgloss.Place(m.width, m.height-1, lipgloss.Center, lipgloss.Center, box)
}

func (m SettingsModel) renderAccountRow() string {
	if m.username == "" {
		return fmt.Sprintf("%-20s  %s", "Account", StyleDim.Render("not logged in"))
	}
	obfuscated := obfuscateUsername(m.username)
	plan := m.planName
	if plan == "" {
		plan = "Unknown"
	}
	// Two lines, not one. The settings box is 60 columns; label, address,
	// plan and hint on a single row come to about 75, and the overflow wrapped
	// out past the box border instead of inside it.
	return fmt.Sprintf("%-20s  %s  %s\n%-20s  %s",
		"Account",
		StyleValue.Render(obfuscated),
		StyleDim.Render("("+plan+")"),
		"",
		StyleWarning.Render("[enter to logout]"))
}

func obfuscateUsername(username string) string {
	if len(username) <= 6 {
		return username
	}
	show := 3
	if len(username) > 12 {
		show = 4
	}
	hidden := len(username) - show*2
	if hidden < 1 {
		hidden = 1
	}
	return username[:show] + strings.Repeat("*", hidden) + username[len(username)-show:]
}

func getSettingValue(cfg *config.Config, item settingItem, editing bool, dnsInput string) string {
	if cfg == nil {
		return StyleDim.Render("?")
	}
	switch item.key {
	case "profile":
		name := cfg.DefaultProfile
		if name == "" {
			name = "none"
		}
		return StyleValue.Render(name)
	case "protocol":
		idx := 0
		switch cfg.Connection.Protocol {
		case "wireguard":
			idx = 1
		case "stealth":
			idx = 2
		}
		return choiceValue(idx, item.choices)
	case "killswitch":
		return boolValue(cfg.Connection.KillSwitch)
	case "vpn_accelerator":
		return boolValue(cfg.Features.VPNAccelerator)
	case "moderate_nat":
		return boolValue(cfg.Features.ModerateNAT)
	case "port_forwarding":
		return boolValue(cfg.Features.PortForwarding)
	case "netshield":
		return choiceValue(cfg.Features.NetShield, item.choices)
	case "reconnect":
		return boolValue(cfg.Connection.Reconnect)
	case "auto_connect":
		return boolValue(cfg.Connection.AutoConnect)
	case "dns":
		if editing {
			cursor := lipgloss.NewStyle().Foreground(ColorAccent).Render("|")
			return StyleValue.Render(dnsInput) + cursor
		}
		if len(cfg.DNS.CustomDNS) > 0 {
			return StyleValue.Render(strings.Join(cfg.DNS.CustomDNS, ", "))
		}
		return StyleDim.Render("Proton (10.2.0.1)")
	}
	return "?"
}

func boolValue(v bool) string {
	if v {
		return StyleSuccess.Render("ON")
	}
	return StyleDim.Render("OFF")
}

func choiceValue(idx int, choices []string) string {
	if idx < 0 || idx >= len(choices) {
		return "?"
	}
	return StyleValue.Render(choices[idx])
}

func profileNames(cfg *config.Config) []string {
	if cfg == nil {
		return nil
	}
	names := []string{""} // empty = no profile
	for name := range cfg.Profiles {
		names = append(names, name)
	}
	sort.Strings(names[1:])
	return names
}

func (m *SettingsModel) save(cfg *config.Config, dc *ipc.Client) {
	if cfg == nil {
		return
	}
	if err := cfg.Save(); err != nil {
		m.saveErr = err
		m.saved = false
		return
	}
	m.saveErr = nil
	m.saved = true
	if dc != nil {
		go dc.NotifySettingsChanged()
	}
}
