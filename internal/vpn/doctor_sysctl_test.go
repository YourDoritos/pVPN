package vpn

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Persisted sysctl originals must round-trip so emergency cleanup in
// a *different* process (after a daemon crash) can restore them.
// Uses a temp file as a fake sysctl target — writeSysctl is a plain
// file write, so no root needed.
func TestRestorePersistedSysctls_RoundTrip(t *testing.T) {
	dir := t.TempDir()
	origPath := sysctlOriginalsPath
	sysctlOriginalsPath = filepath.Join(dir, "sysctl-originals.json")
	t.Cleanup(func() { sysctlOriginalsPath = origPath })

	fakeSysctl := filepath.Join(dir, "arp_ignore")
	if err := os.WriteFile(fakeSysctl, []byte("0\n"), 0644); err != nil {
		t.Fatal(err)
	}
	persistSysctlOriginals(map[string]string{fakeSysctl: "0"})

	// Simulate the hardened value a crashed daemon left behind.
	if err := os.WriteFile(fakeSysctl, []byte("2\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := RestorePersistedSysctls(); err != nil {
		t.Fatalf("RestorePersistedSysctls: %v", err)
	}
	got, err := os.ReadFile(fakeSysctl)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(got)) != "0" {
		t.Fatalf("restored sysctl = %q, want 0", got)
	}
	if _, err := os.Stat(sysctlOriginalsPath); !os.IsNotExist(err) {
		t.Fatalf("originals record should be removed after successful restore (stat err=%v)", err)
	}

	// No record: no-op success.
	if err := RestorePersistedSysctls(); err != nil {
		t.Fatalf("restore with no record: %v", err)
	}
}

func TestRestorePrebootKillSwitch_StubsNFT(t *testing.T) {
	dir := t.TempDir()
	origRules, origState := prebootRulesPath, prebootStatePath
	prebootRulesPath = filepath.Join(dir, "preboot.nft")
	prebootStatePath = filepath.Join(dir, "killswitch.state")
	t.Cleanup(func() { prebootRulesPath, prebootStatePath = origRules, origState })

	// No flag: not attempted.
	attempted, err := RestorePrebootKillSwitch()
	if attempted || err != nil {
		t.Fatalf("no flag: attempted=%v err=%v, want false/nil", attempted, err)
	}

	if err := os.WriteFile(prebootRulesPath, []byte("table inet pvpn_killswitch {}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(prebootStatePath, []byte{}, 0644); err != nil {
		t.Fatal(err)
	}

	var gotArgs []string
	origRun := emergencyRunNFT
	emergencyRunNFT = func(stdin string, args ...string) ([]byte, error) {
		gotArgs = append([]string(nil), args...)
		return nil, nil
	}
	t.Cleanup(func() { emergencyRunNFT = origRun })

	attempted, err = RestorePrebootKillSwitch()
	if !attempted || err != nil {
		t.Fatalf("with flag+rules: attempted=%v err=%v, want true/nil", attempted, err)
	}
	if strings.Join(gotArgs, " ") != "-f "+prebootRulesPath {
		t.Fatalf("nft args = %v, want -f %s", gotArgs, prebootRulesPath)
	}
}
