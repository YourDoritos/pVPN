package tui

import (
	"strings"
	"testing"

	"github.com/YourDoritos/pvpn/internal/config"
	"github.com/YourDoritos/pvpn/internal/i18n"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

func key(s string) tea.KeyMsg {
	switch s {
	case "enter":
		return tea.KeyMsg{Type: tea.KeyEnter}
	case "esc":
		return tea.KeyMsg{Type: tea.KeyEsc}
	}
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)}
}

// settingsOnLanguageRow returns a settings model with the cursor on the
// Language row.
func settingsOnLanguageRow(t *testing.T) SettingsModel {
	t.Helper()
	m := NewSettingsModel()
	m.SetSize(100, 40)
	for i, item := range settingItems {
		if item.key == "language" {
			m.cursor = i
			return m
		}
	}
	t.Fatal("no language row in settingItems")
	return m
}

func TestLanguagePicker_SelectApplies(t *testing.T) {
	t.Cleanup(func() { i18n.SetLanguage(i18n.Fallback) })
	cfg := config.DefaultConfig()
	m := settingsOnLanguageRow(t)

	m, _ = m.Update(key("enter"), cfg, nil)
	if !m.langPicking || !m.InputFocused() {
		t.Fatal("enter on the Language row should open the picker and hold focus")
	}
	view := ansi.Strip(m.ViewWithConfig(cfg))
	for _, want := range []string{"Choose language", "English", "Deutsch", "System ("} {
		if !strings.Contains(view, want) {
			t.Errorf("picker is missing %q:\n%s", want, view)
		}
	}

	// System, English, Deutsch: two steps down is German.
	m, _ = m.Update(key("j"), cfg, nil)
	m, _ = m.Update(key("j"), cfg, nil)
	m, _ = m.Update(key("enter"), cfg, nil)
	if m.langPicking {
		t.Error("picker should close after a selection")
	}
	if cfg.UI.Language != "de" || i18n.Current() != "de" {
		t.Errorf("selection not applied: cfg=%q current=%q", cfg.UI.Language, i18n.Current())
	}
	if !strings.Contains(ansi.Strip(m.ViewWithConfig(cfg)), "Einstellungen") {
		t.Error("settings should re-render in German straight away")
	}
}

func TestLanguagePicker_EscCancels(t *testing.T) {
	cfg := config.DefaultConfig()
	m := settingsOnLanguageRow(t)

	m, _ = m.Update(key("enter"), cfg, nil)
	m, _ = m.Update(key("j"), cfg, nil)
	m, _ = m.Update(key("esc"), cfg, nil)
	if m.langPicking {
		t.Error("esc should close the picker")
	}
	if cfg.UI.Language != i18n.Auto {
		t.Errorf("esc must not change the language, got %q", cfg.UI.Language)
	}
}

func TestLanguagePicker_OpensOnCurrentChoice(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.UI.Language = "de"
	m := settingsOnLanguageRow(t)
	m, _ = m.Update(key("enter"), cfg, nil)
	if got := languageOptions()[m.langCursor]; got != "de" {
		t.Errorf("picker should open on the current language, opened on %q", got)
	}
}

// Left/right used to cycle languages, which stops scaling past a handful.
func TestLanguageRow_LeftRightDoNothing(t *testing.T) {
	cfg := config.DefaultConfig()
	m := settingsOnLanguageRow(t)
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyRight}, cfg, nil)
	if cfg.UI.Language != i18n.Auto || m.langPicking {
		t.Errorf("right arrow changed the language row: %q picking=%v", cfg.UI.Language, m.langPicking)
	}
}

func TestLanguagePicker_ScrollKeepsCursorVisible(t *testing.T) {
	var m SettingsModel
	for _, c := range []int{0, 5, pickerMaxRows, 25, 3} {
		m.langCursor = c
		m.clampLanguageScroll()
		if m.langCursor < m.langScroll || m.langCursor >= m.langScroll+pickerMaxRows {
			t.Errorf("cursor %d outside window starting at %d", c, m.langScroll)
		}
	}
}
