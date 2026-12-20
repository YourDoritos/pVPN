package vpn

import (
	"errors"
	"strings"
	"testing"
)

// stubEmergencyNFT replaces the nft runner for one test.
func stubEmergencyNFT(t *testing.T, fn func(stdin string, args ...string) ([]byte, error)) {
	t.Helper()
	orig := emergencyRunNFT
	t.Cleanup(func() { emergencyRunNFT = orig })
	emergencyRunNFT = fn
}

func TestDeleteKillSwitchTable_AbsentIsSuccess(t *testing.T) {
	stubEmergencyNFT(t, func(stdin string, args ...string) ([]byte, error) {
		return []byte("Error: No such file or directory"), errors.New("exit 1")
	})
	if err := deleteKillSwitchTable(); err != nil {
		t.Fatalf("absent table delete = %v, want nil", err)
	}
	if KillSwitchPresent() {
		t.Fatal("KillSwitchPresent = true for absent table, want false")
	}
}

func TestDeleteKillSwitchTable_SurvivingTableIsError(t *testing.T) {
	stubEmergencyNFT(t, func(stdin string, args ...string) ([]byte, error) {
		if len(args) > 0 && args[0] == "list" {
			return []byte("table inet " + tableName + " {}"), nil
		}
		return []byte("permission denied"), errors.New("exit 1")
	})
	err := deleteKillSwitchTable()
	if err == nil {
		t.Fatal("surviving table after failed delete = nil, want error")
	}
	if !strings.Contains(err.Error(), tableName) {
		t.Fatalf("error %q does not name table %q", err, tableName)
	}
	if !KillSwitchPresent() {
		t.Fatal("KillSwitchPresent = false for loaded table, want true")
	}
}

func TestDeleteKillSwitchTable_DeletesByCorrectName(t *testing.T) {
	var gotArgs []string
	stubEmergencyNFT(t, func(stdin string, args ...string) ([]byte, error) {
		gotArgs = append([]string(nil), args...)
		return nil, nil
	})
	if err := deleteKillSwitchTable(); err != nil {
		t.Fatalf("delete = %v, want nil", err)
	}
	want := "delete table inet pvpn_killswitch"
	if strings.Join(gotArgs, " ") != want {
		t.Fatalf("nft args = %q, want %q", strings.Join(gotArgs, " "), want)
	}
}
