package tui

import (
	"strings"
	"testing"

	"github.com/YourDoritos/pvpn/internal/config"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// Profile picker: enter on the Profile row opens a picker popup
// (mirroring the language picker); selecting applies and auto-saves;
// esc cancels without changing anything. Left/right keep the older
// quick-cycle behaviour.

func profileCfg() *config.Config {
	cfg := config.DefaultConfig()
	cfg.Profiles = map[string]config.Profile{
		"work": {},
		"home": {},
	}
	return cfg
}

func TestProfilePicker_SelectAppliesAndSaves(t *testing.T) {
	cfgDir := setupAutosaveDirs(t)
	cfg := profileCfg()
	m := modelAt(t, "profile")

	m, _ = m.Update(key("enter"), cfg, nil)
	if !m.profilePicking || !m.InputFocused() {
		t.Fatal("enter on the Profile row should open the picker and hold focus")
	}
	view := ansi.Strip(m.ViewWithConfig(cfg))
	for _, want := range []string{"Choose profile", "none", "home", "work"} {
		if !strings.Contains(view, want) {
			t.Errorf("picker is missing %q:\n%s", want, view)
		}
	}

	// none, home, work: two steps down is "work".
	m, _ = m.Update(key("j"), cfg, nil)
	m, _ = m.Update(key("j"), cfg, nil)
	m, _ = m.Update(key("enter"), cfg, nil)
	if m.profilePicking {
		t.Error("picker should close after a selection")
	}
	if cfg.DefaultProfile != "work" {
		t.Fatalf("selection not applied: cfg.DefaultProfile = %q, want work", cfg.DefaultProfile)
	}
	// Auto-save: the choice must already be on disk (no manual "s").
	saved, err := config.Load()
	if err != nil {
		t.Fatalf("load saved config: %v", err)
	}
	if saved.DefaultProfile != "work" {
		t.Errorf("auto-save did not persist profile: on disk = %q (dir %s)", saved.DefaultProfile, cfgDir)
	}
	if !strings.Contains(ansi.Strip(m.ViewWithConfig(cfg)), "work") {
		t.Error("settings row should show the selected profile")
	}
}

func TestProfilePicker_EscCancels(t *testing.T) {
	setupAutosaveDirs(t)
	cfg := profileCfg()
	cfg.DefaultProfile = "home"
	m := modelAt(t, "profile")

	m, _ = m.Update(key("enter"), cfg, nil)
	m, _ = m.Update(key("j"), cfg, nil)
	m, _ = m.Update(key("esc"), cfg, nil)
	if m.profilePicking {
		t.Error("esc should close the picker")
	}
	if cfg.DefaultProfile != "home" {
		t.Errorf("esc must not change the profile, got %q", cfg.DefaultProfile)
	}
}

func TestProfilePicker_OpensOnCurrentChoice(t *testing.T) {
	setupAutosaveDirs(t)
	cfg := profileCfg()
	cfg.DefaultProfile = "work"
	m := modelAt(t, "profile")

	m, _ = m.Update(key("enter"), cfg, nil)
	if got := profileNames(cfg)[m.profileCursor]; got != "work" {
		t.Errorf("picker should open on current profile, opened on %q", got)
	}
}

func TestProfileRow_LeftRightCycle(t *testing.T) {
	setupAutosaveDirs(t)
	cfg := profileCfg()
	m := modelAt(t, "profile")

	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyRight}, cfg, nil)
	if cfg.DefaultProfile != "home" {
		t.Errorf("right should cycle none -> home, got %q", cfg.DefaultProfile)
	}
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyRight}, cfg, nil)
	if cfg.DefaultProfile != "work" {
		t.Errorf("right should cycle home -> work, got %q", cfg.DefaultProfile)
	}
	if m.profilePicking {
		t.Error("left/right must not open the picker")
	}
}
