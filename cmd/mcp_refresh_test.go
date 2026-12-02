package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jeffreytse/grimoire/internal/agent"
)

func setCLIVersion(t *testing.T, v string) {
	t.Helper()
	orig := cliVersion
	cliVersion = v
	t.Cleanup(func() { cliVersion = orig })
}

func resetStatusFlags(t *testing.T) {
	t.Helper()
	orig1, orig2 := flagMCPSetupNoStatus, flagMCPSetupStatusLine
	flagMCPSetupNoStatus, flagMCPSetupStatusLine = false, false
	t.Cleanup(func() { flagMCPSetupNoStatus, flagMCPSetupStatusLine = orig1, orig2 })
}

func dropStatusLine(t *testing.T, settings string) {
	t.Helper()
	if _, err := agent.RemoveStatusLine(settings); err != nil {
		t.Fatal(err)
	}
	if s, _ := agent.StatusLineState(settings); s != agent.StatusLineNone {
		t.Fatalf("status line still set: %s", s)
	}
}

// An upgrade re-applies a recorded setup once, adding what the new version
// brings (here the badge, as if the older version never wrote it).
func TestRefresh_UpgradeReappliesRecordedSetup(t *testing.T) {
	_, home := setupMCPSetupEnv(t, true)
	resetStatusFlags(t)
	setCLIVersion(t, "v0.3.0")
	if err := runMCPInstall(nil, nil); err != nil {
		t.Fatal(err)
	}
	settings := filepath.Join(home, ".claude", "settings.json")
	dropStatusLine(t, settings)

	if n := refreshSetupsIfUpgraded(); n != "" {
		t.Fatalf("same version must not refresh, got %q", n)
	}

	setCLIVersion(t, "v0.3.1")
	n := refreshSetupsIfUpgraded()
	if !strings.Contains(n, "updated to v0.3.1") || !strings.Contains(n, "Claude Code") {
		t.Fatalf("notice = %q", n)
	}
	if s, _ := agent.StatusLineState(settings); s != agent.StatusLineOurs {
		t.Fatalf("badge not restored: %s", s)
	}
	if n := refreshSetupsIfUpgraded(); n != "" {
		t.Fatalf("second run must be a no-op, got %q", n)
	}
}

// --no-statusline survives a refresh.
func TestRefresh_KeepsOptOuts(t *testing.T) {
	_, home := setupMCPSetupEnv(t, true)
	resetStatusFlags(t)
	setCLIVersion(t, "v0.3.0")
	flagMCPSetupNoStatus = true
	if err := runMCPInstall(nil, nil); err != nil {
		t.Fatal(err)
	}
	flagMCPSetupNoStatus = false
	setCLIVersion(t, "v0.3.1")
	refreshSetupsIfUpgraded()
	if s, _ := agent.StatusLineState(filepath.Join(home, ".claude", "settings.json")); s != agent.StatusLineNone {
		t.Fatalf("--no-statusline ignored on refresh: %s", s)
	}
}

// Another tool's status line is never chained by a refresh; the notice says
// how to chain it.
func TestRefresh_OtherStatusLineHinted(t *testing.T) {
	_, home := setupMCPSetupEnv(t, true)
	resetStatusFlags(t)
	settings := filepath.Join(home, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(settings), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, []byte(`{"statusLine":{"type":"command","command":"ccline"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	setCLIVersion(t, "v0.3.0")
	if err := runMCPInstall(nil, nil); err != nil {
		t.Fatal(err)
	}
	setCLIVersion(t, "v0.3.1")
	n := refreshSetupsIfUpgraded()
	if !strings.Contains(n, "used by ccline") || !strings.Contains(n, "--statusline") {
		t.Fatalf("notice missing chain hint: %q", n)
	}
	if s, other := agent.StatusLineState(settings); s != agent.StatusLineOther || other != "ccline" {
		t.Fatalf("other status line changed: %s %q", s, other)
	}
}

// A setup made before setup.json existed is found from its instruction line;
// what it lacks now (the badge) is treated as left out on purpose.
func TestRefresh_MigratesUnrecordedSetup(t *testing.T) {
	_, home := setupMCPSetupEnv(t, true)
	resetStatusFlags(t)
	setCLIVersion(t, "v0.3.0")
	if err := runMCPInstall(nil, nil); err != nil {
		t.Fatal(err)
	}
	settings := filepath.Join(home, ".claude", "settings.json")
	dropStatusLine(t, settings)
	if err := os.Remove(setupStateFile()); err != nil {
		t.Fatal(err)
	}

	setCLIVersion(t, "v0.3.1")
	if n := refreshSetupsIfUpgraded(); !strings.Contains(n, "Claude Code") {
		t.Fatalf("migrated setup not refreshed: %q", n)
	}
	st, found, err := loadSetupState()
	if err != nil || !found || st.Version != "v0.3.1" || len(st.Setups) != 1 {
		t.Fatalf("state = %+v found=%v err=%v", st, found, err)
	}
	if r := st.Setups[0]; r.Agent != "claude" || !r.NoStatus || r.NoHook || r.NoAllow {
		t.Fatalf("migrated record = %+v", r)
	}
	if s, _ := agent.StatusLineState(settings); s != agent.StatusLineNone {
		t.Fatalf("badge re-added to a migrated setup without one: %s", s)
	}
}

func TestRefresh_DevBuildAndUninstall(t *testing.T) {
	setupMCPSetupEnv(t, true)
	resetStatusFlags(t)
	setCLIVersion(t, "v0.3.0")
	if err := runMCPInstall(nil, nil); err != nil {
		t.Fatal(err)
	}
	setCLIVersion(t, "dev")
	if n := refreshSetupsIfUpgraded(); n != "" {
		t.Fatalf("dev build refreshed: %q", n)
	}
	setCLIVersion(t, "v0.3.0")
	if err := runMCPUninstall(nil, nil); err != nil {
		t.Fatal(err)
	}
	if st, _, _ := loadSetupState(); len(st.Setups) != 0 {
		t.Fatalf("uninstall left records: %+v", st.Setups)
	}
}
