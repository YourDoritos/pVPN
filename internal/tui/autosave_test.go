package tui

// Auto-save: every actual change in Settings is persisted immediately,
// without pressing "s". Non-changed actions (opening the DNS editor,
// navigating, logout) must not rewrite the config. The manual "s" key
// still works. Save failures are reported and never destroy in-memory
// state or clear user input.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/YourDoritos/pvpn/internal/config"
	tea "github.com/charmbracelet/bubbletea"
)

func setupAutosaveDirs(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	cfgDir := filepath.Join(dir, "cfg")
	dataDir := filepath.Join(dir, "data")
	if err := os.MkdirAll(cfgDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(config.SetDirsForTest(cfgDir, dataDir))
	return cfgDir
}

func modelAt(t *testing.T, key string) SettingsModel {
	t.Helper()
	m := NewSettingsModel()
	m.SetSize(100, 40)
	for m.cursor < len(settingItems) && settingItems[m.cursor].key != key {
		m.cursor++
	}
	if m.cursor >= len(settingItems) || settingItems[m.cursor].key != key {
		t.Fatalf("no setting row with key %q", key)
	}
	return m
}

func configFileExists(cfgDir string) bool {
	_, err := os.Stat(filepath.Join(cfgDir, "config.toml"))
	return err == nil
}

// Toggling a bool with enter persists it to disk without pressing "s".
func TestAutoSave_TogglePersistsWithoutManualSave(t *testing.T) {
	cfgDir := setupAutosaveDirs(t)
	cfg := config.DefaultConfig()
	startCursor := modelAt(t, "killswitch").cursor
	m := modelAt(t, "killswitch")

	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter}, cfg, nil)

	if !updated.saved {
		t.Fatal("expected saved=true after auto-save")
	}
	if updated.saveErr != nil {
		t.Fatalf("unexpected save error: %v", updated.saveErr)
	}
	if updated.cursor != startCursor {
		t.Fatalf("cursor moved: %d -> %d (not destructive in UI)", startCursor, updated.cursor)
	}
	if cfg.Connection.KillSwitch {
		t.Fatal("killswitch should have been toggled off in memory")
	}
	fresh, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if fresh.Connection.KillSwitch {
		t.Fatal("killswitch change was not persisted to disk")
	}
	if !configFileExists(cfgDir) {
		t.Fatal("config file was not written")
	}
}

// Space behaves like enter.
func TestAutoSave_SpacePersists(t *testing.T) {
	setupAutosaveDirs(t)
	cfg := config.DefaultConfig()
	m := modelAt(t, "moderate_nat")

	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeySpace}, cfg, nil)

	fresh, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if !fresh.Features.ModerateNAT {
		t.Fatal("space toggle was not auto-saved")
	}
	if !updated.saved {
		t.Fatal("expected saved=true")
	}
}

// Left/right adjustments persist.
func TestAutoSave_AdjustPersists(t *testing.T) {
	setupAutosaveDirs(t)
	cfg := config.DefaultConfig()
	m := modelAt(t, "netshield")

	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyRight}, cfg, nil)

	fresh, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if fresh.Features.NetShield != 1 {
		t.Fatalf("netshield adjust not persisted, got %d", fresh.Features.NetShield)
	}
	if !updated.saved {
		t.Fatal("expected saved=true")
	}
}

// A no-op keypress must not rewrite the config file or flip the saved flag.
func TestAutoSave_NoChangeDoesNotWrite(t *testing.T) {
	cfgDir := setupAutosaveDirs(t)
	cfg := config.DefaultConfig()
	m := modelAt(t, "killswitch")

	// Navigation alone must not save.
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyDown}, cfg, nil)
	if configFileExists(cfgDir) {
		t.Fatal("navigating wrote the config file")
	}

	// Logout changes nothing in the config.
	lm := modelAt(t, "logout")
	updated, _ = lm.Update(tea.KeyMsg{Type: tea.KeyEnter}, cfg, nil)
	if configFileExists(cfgDir) {
		t.Fatal("logout wrote the config file")
	}
	if updated.saved {
		t.Fatal("logout should not mark settings saved")
	}
}

// Opening the DNS editor changes nothing on disk and preserves the value.
func TestAutoSave_OpeningDNSEditorDoesNotSaveOrWipe(t *testing.T) {
	cfgDir := setupAutosaveDirs(t)
	cfg := config.DefaultConfig()
	cfg.DNS.CustomDNS = []string{"1.1.1.1"}
	m := modelAt(t, "dns")

	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter}, cfg, nil)

	if !updated.dnsEditing {
		t.Fatal("editor should be open")
	}
	if len(cfg.DNS.CustomDNS) != 1 || cfg.DNS.CustomDNS[0] != "1.1.1.1" {
		t.Fatalf("opening editor wiped DNS: %v", cfg.DNS.CustomDNS)
	}
	if configFileExists(cfgDir) {
		t.Fatal("opening the editor wrote the config file")
	}
	if updated.saved {
		t.Fatal("opening the editor should not mark settings saved")
	}
}

// Confirming a valid DNS value auto-saves; an invalid one does not.
func TestAutoSave_DNS(t *testing.T) {
	setupAutosaveDirs(t)
	cfg := config.DefaultConfig()
	m := modelAt(t, "dns")

	// open editor
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter}, cfg, nil)
	// type 1.1.1.1
	for _, r := range "1.1.1.1" {
		m, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}}, cfg, nil)
	}
	// confirm
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter}, cfg, nil)

	if m.dnsEditing {
		t.Fatal("editor should close on confirm")
	}
	fresh, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(fresh.DNS.CustomDNS) != 1 || fresh.DNS.CustomDNS[0] != "1.1.1.1" {
		t.Fatalf("custom DNS not auto-saved: %v", fresh.DNS.CustomDNS)
	}

	// invalid input is kept in the editor and never persisted
	m2 := modelAt(t, "dns")
	m2, _ = m2.Update(tea.KeyMsg{Type: tea.KeyEnter}, cfg, nil)
	for _, r := range "999.999.999.999" {
		m2, _ = m2.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}}, cfg, nil)
	}
	inputBefore := m2.dnsInput
	m2, _ = m2.Update(tea.KeyMsg{Type: tea.KeyEnter}, cfg, nil)
	if !m2.dnsEditing {
		t.Fatal("invalid DNS should keep the editor open")
	}
	if m2.dnsInput != inputBefore {
		t.Fatalf("invalid input was destructively cleared: %q -> %q", inputBefore, m2.dnsInput)
	}
	fresh2, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(fresh2.DNS.CustomDNS) != 1 || fresh2.DNS.CustomDNS[0] != "1.1.1.1" {
		t.Fatalf("invalid DNS clobbered saved value: %v", fresh2.DNS.CustomDNS)
	}
}

// Manual "s" save still works (and can retry after a failed write).
func TestAutoSave_ManualSaveStillWorks(t *testing.T) {
	cfgDir := setupAutosaveDirs(t)
	cfg := config.DefaultConfig()
	m := NewSettingsModel()
	m.SetSize(100, 40)

	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'s'}}, cfg, nil)

	if !updated.saved {
		t.Fatal("manual s: save failed")
	}
	if updated.saveErr != nil {
		t.Fatalf("unexpected save error: %v", updated.saveErr)
	}
	if !configFileExists(cfgDir) {
		t.Fatal("manual save did not write config")
	}
}

// A failed auto-save is reported, keeps in-memory changes, and doesn't
// clear user input; a later retry can succeed.
func TestAutoSave_SaveErrorIsNonDestructive(t *testing.T) {
	dir := t.TempDir()
	missingCfgDir := filepath.Join(dir, "does-not-exist")
	dataDir := filepath.Join(dir, "data")
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(config.SetDirsForTest(missingCfgDir, dataDir))

	cfg := config.DefaultConfig()
	m := modelAt(t, "killswitch")

	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter}, cfg, nil)

	if updated.saveErr == nil {
		t.Fatal("saveErr should be set when the write fails")
	}
	if updated.saved {
		t.Fatal("saved should be false when save fails")
	}
	if cfg.Connection.KillSwitch {
		t.Fatal("in-memory change must not be reverted on save error")
	}
	if view := updated.ViewWithConfig(cfg); !strings.Contains(view, "Could not save:") {
		t.Fatalf("save error not rendered:\n%s", view)
	}

	// Retry once the directory exists: manual 's' succeeds.
	if err := os.MkdirAll(missingCfgDir, 0o750); err != nil {
		t.Fatal(err)
	}
	retried, _ := updated.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'s'}}, cfg, nil)
	if retried.saveErr != nil || !retried.saved {
		t.Fatalf("retry after fixing dir failed: saved=%v err=%v", retried.saved, retried.saveErr)
	}
}
