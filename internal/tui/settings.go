package tui

import (
	"fmt"
	"net"
	"sort"
	"strings"

	"github.com/YourDoritos/pvpn/internal/config"
	"github.com/YourDoritos/pvpn/internal/i18n"
	"github.com/YourDoritos/pvpn/internal/ipc"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// settingItem.label and the entries of choices are i18n keys, looked up
// when the view renders so a language switch shows up immediately. The
// protocol names are product names and are not translated.
type settingItem struct {
	label   string
	key     string
	kind    string // "bool", "choice", "dns", "action"
	choices []string
}

var settingItems = []settingItem{
	{label: "settings.protocol", key: "protocol", kind: "choice"},
	// Fork feature: named profiles. The picker values fill in at
	// runtime from cfg.Profiles (plus "" = none).
	{label: "settings.profile", key: "profile", kind: "choice"},
	{label: "settings.killswitch", key: "killswitch", kind: "bool"},
	{label: "settings.vpn_accelerator", key: "vpn_accelerator", kind: "bool"},
	{label: "settings.moderate_nat", key: "moderate_nat", kind: "bool"},
	{label: "settings.port_forwarding", key: "port_forwarding", kind: "bool"},
	{label: "settings.netshield", key: "netshield", kind: "choice", choices: []string{"settings.netshield_off", "settings.netshield_malware", "settings.netshield_all"}},
	{label: "settings.reconnect", key: "reconnect", kind: "bool"},
	{label: "settings.auto_connect", key: "auto_connect", kind: "bool"},
	{label: "settings.dns", key: "dns", kind: "dns"},
	{label: "settings.language", key: "language", kind: "choice"},
	{label: "", key: "separator", kind: "separator"},
	{label: "settings.account", key: "logout", kind: "action"},
}

var protocolNames = []string{"Smart", "WireGuard", "Stealth"}

// languageOptions lists what the language picker offers: following the
// system first, then every bundled translation. It is built from the
// locale files, so a new translation appears here without code changes.
func languageOptions() []string {
	opts := []string{i18n.Auto}
	for _, l := range i18n.Languages() {
		opts = append(opts, l.Code)
	}
	return opts
}

// languageLabel is how an option reads in the picker and on the settings
// row. Each language is shown in its own name, so someone who lands in a
// language they can't read can still find theirs.
func languageLabel(opt string) string {
	if opt == "" || opt == i18n.Auto {
		return i18n.T("settings.language_system", i18n.Name(i18n.Detect()))
	}
	return i18n.Name(opt)
}

// pickerMaxRows is how many languages the picker shows before scrolling.
const pickerMaxRows = 10

// settingsLabelWidth is the width of the label column: the longest label
// in the current language. German labels run past the old fixed 20.
func settingsLabelWidth() int {
	w := 20
	for _, item := range settingItems {
		if item.label == "" {
			continue
		}
		if lw := lipgloss.Width(i18n.T(item.label)); lw > w {
			w = lw
		}
	}
	return w
}

// padLabel pads s to width display columns. fmt's %-20s counts bytes,
// which comes up short for labels with umlauts.
func padLabel(s string, width int) string {
	if gap := width - lipgloss.Width(s); gap > 0 {
		return s + strings.Repeat(" ", gap)
	}
	return s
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

	// Language picker popup
	langPicking bool
	langCursor  int
	langScroll  int

	// Profile picker popup (mirrors the language picker)
	profilePicking bool
	profileCursor  int
	profileScroll  int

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
func (m SettingsModel) InputFocused() bool {
	return m.dnsEditing || m.langPicking || m.profilePicking
}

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
		// So does the language picker. Auto-save on selection (fork
		// semantics): handleLanguagePicker only mutates cfg, so persist
		// here when it actually changed — upstream's save-on-s flow is
		// not the fork's contract.
		if m.langPicking {
			before := ""
			if cfg != nil {
				before = cfg.UI.Language
			}
			m2 := m.handleLanguagePicker(msg, cfg)
			if cfg != nil && cfg.UI.Language != before {
				m2.save(cfg, dc)
			}
			return m2, nil
		}
		// And so does the profile picker.
		if m.profilePicking {
			before := ""
			if cfg != nil {
				before = cfg.DefaultProfile
			}
			m2 := m.handleProfilePicker(msg, cfg)
			if cfg != nil && cfg.DefaultProfile != before {
				m2.save(cfg, dc)
			}
			return m2, nil
		}

		switch msg.String() {
		case "up", "k":
			m.moveCursor(-1)
		case "down", "j":
			m.moveCursor(1)
		case "enter", " ":
			m2, cmd, changed := m.handleAction(cfg, dc)
			// Auto-save (fork): a change made here is persisted
			// immediately by handleAction's caller contract. Actions
			// that don't alter the config (opening the DNS editor or
			// the language picker, logout) must not rewrite the file.
			// The language picker saves itself when a choice is made
			// (handleLanguagePicker), so it must not double-save here.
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
	case "language":
		if cfg == nil {
			return m, nil, false
		}
		m.openLanguagePicker(cfg)
		return m, nil, false
	case "profile":
		if cfg == nil {
			return m, nil, false
		}
		m.openProfilePicker(cfg)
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
				m.dnsErr = i18n.T("settings.invalid_ip", strings.Join(invalid, ", "))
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

// openLanguagePicker shows the picker with the current choice selected.
func (m *SettingsModel) openLanguagePicker(cfg *config.Config) {
	m.langPicking = true
	m.langCursor = 0
	for i, o := range languageOptions() {
		if o == cfg.UI.Language {
			m.langCursor = i
			break
		}
	}
	m.langScroll = 0
	m.clampLanguageScroll()
}

func (m SettingsModel) handleLanguagePicker(msg tea.KeyMsg, cfg *config.Config) SettingsModel {
	opts := languageOptions()
	switch msg.String() {
	case "up", "k":
		if m.langCursor > 0 {
			m.langCursor--
		}
	case "down", "j":
		if m.langCursor < len(opts)-1 {
			m.langCursor++
		}
	case "home", "g":
		m.langCursor = 0
	case "end", "G":
		m.langCursor = len(opts) - 1
	case "enter", " ":
		// Apply right away so the user sees the choice; like every other
		// setting it is written to disk with s.
		cfg.UI.Language = opts[m.langCursor]
		i18n.SetLanguage(cfg.UI.Language)
		m.langPicking = false
		m.saved = false
		m.saveErr = nil
	case "esc", "escape", "q":
		m.langPicking = false
	}
	m.clampLanguageScroll()
	return m
}

// clampLanguageScroll keeps the picker's cursor inside the visible window.
func (m *SettingsModel) clampLanguageScroll() {
	if m.langCursor < m.langScroll {
		m.langScroll = m.langCursor
	}
	if m.langCursor >= m.langScroll+pickerMaxRows {
		m.langScroll = m.langCursor - pickerMaxRows + 1
	}
}

// viewLanguagePicker renders the language picker popup in place of the
// settings box.
func (m SettingsModel) viewLanguagePicker(cfg *config.Config) string {
	opts := languageOptions()
	end := m.langScroll + pickerMaxRows
	if end > len(opts) {
		end = len(opts)
	}

	var rows []string
	for i := m.langScroll; i < end; i++ {
		opt := opts[i]
		label := languageLabel(opt)
		if opt != i18n.Auto {
			label += StyleDim.Render("  " + opt)
		}
		mark := "  "
		if opt == cfg.UI.Language || (opt == i18n.Auto && cfg.UI.Language == "") {
			mark = StyleSuccess.Render("✓ ")
		}
		if i == m.langCursor {
			rows = append(rows, StyleSelected.Render("> ")+mark+StyleSelected.Render(label))
		} else {
			rows = append(rows, "  "+mark+StyleNormal.Render(label))
		}
	}

	var scroll string
	if len(opts) > pickerMaxRows {
		scroll = StyleDim.Render(fmt.Sprintf("[%d/%d]", m.langCursor+1, len(opts)))
	}

	content := lipgloss.JoinVertical(lipgloss.Left,
		StyleTitle.Render(i18n.T("settings.language_title")), "",
		lipgloss.JoinVertical(lipgloss.Left, rows...),
		scroll, "",
		StyleHelp.Render(i18n.T("settings.help_language")),
	)
	box := StyleActiveBox.Width(56).Render(content)
	return lipgloss.Place(m.width, m.height-1, lipgloss.Center, lipgloss.Center, box)
}

// openProfilePicker shows the profile picker with the current default
// selected (index 0 is "" = no profile, from profileNames).
func (m *SettingsModel) openProfilePicker(cfg *config.Config) {
	m.profilePicking = true
	m.profileCursor = 0
	for i, name := range profileNames(cfg) {
		if name == cfg.DefaultProfile {
			m.profileCursor = i
			break
		}
	}
	m.profileScroll = 0
	m.clampProfileScroll()
}

func (m SettingsModel) handleProfilePicker(msg tea.KeyMsg, cfg *config.Config) SettingsModel {
	opts := profileNames(cfg)
	switch msg.String() {
	case "up", "k":
		if m.profileCursor > 0 {
			m.profileCursor--
		}
	case "down", "j":
		if m.profileCursor < len(opts)-1 {
			m.profileCursor++
		}
	case "home", "g":
		m.profileCursor = 0
	case "end", "G":
		m.profileCursor = len(opts) - 1
	case "enter", " ":
		if cfg != nil && m.profileCursor >= 0 && m.profileCursor < len(opts) {
			cfg.DefaultProfile = opts[m.profileCursor]
		}
		m.profilePicking = false
		m.saved = false
		m.saveErr = nil
	case "esc", "escape", "q":
		m.profilePicking = false
	}
	m.clampProfileScroll()
	return m
}

// clampProfileScroll keeps the profile picker's cursor in its window.
func (m *SettingsModel) clampProfileScroll() {
	if m.profileCursor < m.profileScroll {
		m.profileScroll = m.profileCursor
	}
	if m.profileCursor >= m.profileScroll+pickerMaxRows {
		m.profileScroll = m.profileCursor - pickerMaxRows + 1
	}
}

// viewProfilePicker renders the profile picker popup in place of the
// settings box: profile names (plus "none" for no profile), with the
// active default marked.
func (m SettingsModel) viewProfilePicker(cfg *config.Config) string {
	opts := profileNames(cfg)
	end := m.profileScroll + pickerMaxRows
	if end > len(opts) {
		end = len(opts)
	}

	var rows []string
	for i := m.profileScroll; i < end; i++ {
		label := opts[i]
		if label == "" {
			label = i18n.T("settings.profile_none")
		}
		mark := "  "
		if opts[i] == cfg.DefaultProfile {
			mark = StyleSuccess.Render("✓ ")
		}
		if i == m.profileCursor {
			rows = append(rows, StyleSelected.Render("> ")+mark+StyleSelected.Render(label))
		} else {
			rows = append(rows, "  "+mark+StyleNormal.Render(label))
		}
	}

	var scroll string
	if len(opts) > pickerMaxRows {
		scroll = StyleDim.Render(fmt.Sprintf("[%d/%d]", m.profileCursor+1, len(opts)))
	}

	content := lipgloss.JoinVertical(lipgloss.Left,
		StyleTitle.Render(i18n.T("settings.profile_title")), "",
		lipgloss.JoinVertical(lipgloss.Left, rows...),
		scroll, "",
		StyleHelp.Render(i18n.T("settings.help_profile")),
	)
	box := StyleActiveBox.Width(56).Render(content)
	return lipgloss.Place(m.width, m.height-1, lipgloss.Center, lipgloss.Center, box)
}

func (m SettingsModel) ViewWithConfig(cfg *config.Config) string {
	if m.langPicking && cfg != nil {
		return m.viewLanguagePicker(cfg)
	}
	if m.profilePicking && cfg != nil {
		return m.viewProfilePicker(cfg)
	}
	title := StyleTitle.Render(i18n.T("settings.title"))
	labelW := settingsLabelWidth()

	var rows []string
	for i, item := range settingItems {
		if item.kind == "separator" {
			rows = append(rows, "")
			continue
		}

		var line string
		if item.key == "logout" {
			line = m.renderAccountRow(labelW)
		} else {
			value := getSettingValue(cfg, item, m.dnsEditing && m.cursor == i, m.dnsInput)
			line = padLabel(i18n.T(item.label), labelW) + "  " + value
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
		statusLine = StyleError.Render(i18n.T("settings.save_failed", m.saveErr))
	case m.saved:
		statusLine = StyleSuccess.Render(i18n.T("settings.saved"))
	}

	// Auto-save (fork): changes persist as soon as they're made; the
	// upstream help keys still mention "[s] Save", so append the
	// auto-save note (its own i18n key) rather than the fork's old
	// hard-coded English line.
	helpText := i18n.T("settings.help") + " · " + i18n.T("settings.help_autosave")
	if m.dnsEditing {
		helpText = i18n.T("settings.help_dns") + " · " + i18n.T("settings.help_autosave")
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

func (m SettingsModel) renderAccountRow(labelW int) string {
	label := padLabel(i18n.T("settings.account"), labelW)
	if m.username == "" {
		return label + "  " + StyleDim.Render(i18n.T("settings.not_logged_in"))
	}
	obfuscated := obfuscateUsername(m.username)
	plan := m.planName
	if plan == "" {
		plan = i18n.T("settings.plan_unknown")
	}
	// Two lines, not one. The settings box is 60 columns; label, address,
	// plan and hint on a single row come to about 75, and the overflow wrapped
	// out past the box border instead of inside it.
	return label + "  " + StyleValue.Render(obfuscated) + "  " + StyleDim.Render("("+plan+")") +
		// The extra 2 make up for the "> " / "  " cursor prefix the view
		// puts in front of the first line only.
		"\n" + strings.Repeat(" ", labelW+2) + "  " + StyleWarning.Render(i18n.T("settings.logout_hint"))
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
			name = i18n.T("settings.profile_none")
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
		return StyleValue.Render(protocolNames[idx])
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
	case "language":
		return StyleValue.Render(languageLabel(cfg.UI.Language))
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
		return StyleDim.Render(i18n.T("settings.dns_proton"))
	}
	return "?"
}

func boolValue(v bool) string {
	if v {
		return StyleSuccess.Render(i18n.T("settings.on"))
	}
	return StyleDim.Render(i18n.T("settings.off"))
}

func choiceValue(idx int, choices []string) string {
	if idx < 0 || idx >= len(choices) {
		return "?"
	}
	return StyleValue.Render(i18n.T(choices[idx]))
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
