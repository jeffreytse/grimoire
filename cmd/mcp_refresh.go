package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jeffreytse/grimoire/internal/agent"
	"github.com/jeffreytse/grimoire/internal/skills"
)

// Refresh after an upgrade. Upgrading grimoire (self-update, the install
// script, a package manager) only replaces the binary, so settings a newer
// version adds (the status line badge, a new hook) would never reach a setup
// made by an older one. `grimoire mcp install` records each setup and its
// --no-* choices in setup.json; the first session hook or `mcp serve` run of
// a different version re-applies them. Server registration is not redone:
// it would mean running the agent's CLI from inside the agent.

// setupRecord is one `grimoire mcp install` of an agent at a scope.
type setupRecord struct {
	Agent       string `json:"agent"`
	Scope       string `json:"scope"`
	Project     string `json:"project,omitempty"` // project scope only
	NoConfigure bool   `json:"no_configure,omitempty"`
	NoHook      bool   `json:"no_hook,omitempty"`
	NoAllow     bool   `json:"no_allow,omitempty"`
	NoStatus    bool   `json:"no_statusline,omitempty"`
}

// setupState is setup.json: the version that last configured the setups.
type setupState struct {
	Version string        `json:"version"`
	Setups  []setupRecord `json:"setups"`
}

func setupStateFile() string { return filepath.Join(skills.GrimoireHome(), "setup.json") }

// loadSetupState reads setup.json; found is false when it does not exist.
func loadSetupState() (st setupState, found bool, err error) {
	raw, err := os.ReadFile(setupStateFile())
	if os.IsNotExist(err) {
		return setupState{}, false, nil
	}
	if err != nil {
		return setupState{}, false, err
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		return setupState{}, true, fmt.Errorf("parsing %s: %w", setupStateFile(), err)
	}
	return st, true, nil
}

func saveSetupState(st setupState) error {
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	p := setupStateFile()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

func (r setupRecord) same(agentKey, scope, project string) bool {
	return r.Agent == agentKey && r.Scope == scope && (scope != "project" || r.Project == project)
}

// currentSetupRecord describes the install that just ran for agentKey.
func currentSetupRecord(agentKey string) setupRecord {
	r := setupRecord{
		Agent: agentKey, Scope: flagMCPSetupScope,
		NoConfigure: flagMCPSetupNoConfigure, NoHook: flagMCPSetupNoHook,
		NoAllow: flagMCPSetupNoAllow, NoStatus: flagMCPSetupNoStatus,
	}
	if r.Scope == "project" {
		r.Project = getProjectDir()
	}
	return r
}

// recordSetup stores r (replacing an earlier record of the same setup) and
// marks the setups as configured by this version.
func recordSetup(r setupRecord) error {
	st, found, err := loadSetupState()
	if err != nil {
		return err
	}
	if !found {
		// Older setups found here still need a refresh (Version ""); with
		// none, this install is the only setup and is already current.
		st = migrateSetups()
	}
	kept := st.Setups[:0]
	for _, s := range st.Setups {
		if !s.same(r.Agent, r.Scope, r.Project) {
			kept = append(kept, s)
		}
	}
	if !found && len(kept) == 0 {
		st.Version = cliVersion
	}
	kept = append(kept, r)
	st.Setups = kept
	return saveSetupState(st)
}

// forgetSetup drops the record of agentKey at scope (and project).
func forgetSetup(agentKey, scope, project string) error {
	st, found, err := loadSetupState()
	if err != nil || !found {
		return err
	}
	kept := st.Setups[:0]
	for _, s := range st.Setups {
		if !s.same(agentKey, scope, project) {
			kept = append(kept, s)
		}
	}
	st.Setups = kept
	return saveSetupState(st)
}

// migrateSetups finds user-scope setups made before setup.json existed (an
// MCP instruction line in the agent's instruction file) and records what each
// has now, so a refresh keeps what the user left out. Version stays "", so
// the setups are refreshed on the next run.
func migrateSetups() setupState {
	var st setupState
	dir := getProjectDir()
	for i := range mcpAgents {
		a := &mcpAgents[i]
		if !a.supports("user") {
			continue
		}
		instr := agent.MCPInstructionFile(a.key, "user", dir)
		if instr == "" || !fileContains(instr, agent.MCPTriggerLine) {
			continue
		}
		r := setupRecord{Agent: a.key, Scope: "user"}
		if p, _, _ := promptHookPath(a.key, "user", dir); p == "" || !hasGrimoireHook(p) {
			r.NoHook = true
		}
		if p := agent.ToolAllowFile(a.key, "user", dir); p != "" {
			if rules := agent.ToolAllowRules(a.key); len(rules) > 0 && !fileContains(p, rules[0]) {
				r.NoAllow = true
			}
		}
		if a.key == "claude" {
			switch s, _ := agent.StatusLineState(agent.StatusLineFile("user", dir)); s {
			case agent.StatusLineOurs, agent.StatusLineChained, agent.StatusLineOther:
				// Ours stays; another tool's is left alone and hinted at.
			default:
				r.NoStatus = true // the badge was installed and removed, or opted out
			}
		}
		st.Setups = append(st.Setups, r)
	}
	return st
}

func fileContains(path, s string) bool {
	b, err := os.ReadFile(path)
	return err == nil && strings.Contains(string(b), s)
}

func hasGrimoireHook(path string) bool {
	return fileContains(path, "hook prompt") || fileContains(path, `"hook"`)
}

// refreshLock keeps two sessions starting at once from both rewriting the
// agents' settings. A lock older than a minute is stale.
func refreshLock() (release func(), ok bool) {
	p := filepath.Join(skills.GrimoireHome(), "setup.lock")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return nil, false
	}
	for attempt := 0; attempt < 2; attempt++ {
		f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err == nil {
			_ = f.Close()
			return func() { _ = os.Remove(p) }, true
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, false
		}
		if fi, serr := os.Stat(p); serr == nil && time.Since(fi.ModTime()) > time.Minute {
			_ = os.Remove(p)
			continue
		}
		return nil, false
	}
	return nil, false
}

// refreshSetupsIfUpgraded re-applies recorded setups when this binary is a
// different version from the one that configured them. It prints nothing
// (stdout is the hook's output or the MCP channel) and returns a notice for
// the user, "" when nothing was refreshed.
func refreshSetupsIfUpgraded() string {
	if cliVersion == "dev" {
		return ""
	}
	st, found, err := loadSetupState()
	if err != nil {
		return ""
	}
	if found && st.Version == cliVersion {
		return ""
	}
	if !found {
		st = migrateSetups()
	}
	release, ok := refreshLock()
	if !ok {
		return ""
	}
	defer release()

	var names, hints []string
	if len(st.Setups) > 0 {
		names, hints = applySetups(st.Setups)
	}
	st.Version = cliVersion
	if err := saveSetupState(st); err != nil || len(st.Setups) == 0 {
		return ""
	}
	notice := fmt.Sprintf("grimoire ▸ updated to %s — refreshed setup for %s", cliVersion, strings.Join(names, ", "))
	return joinLines(append([]string{notice}, hints...)...)
}

// applySetups runs configureMCPAgent for each record with its own flags,
// returning the agents refreshed and hints for what it left alone.
func applySetups(setups []setupRecord) (names, hints []string) {
	saved := struct {
		scope, project                         string
		noConfigure, noHook, noAllow, noStatus bool
		chain                                  bool
		stdout                                 *os.File
	}{flagMCPSetupScope, flagProjectDir, flagMCPSetupNoConfigure, flagMCPSetupNoHook,
		flagMCPSetupNoAllow, flagMCPSetupNoStatus, flagMCPSetupStatusLine, os.Stdout}
	defer func() {
		flagMCPSetupScope, flagProjectDir = saved.scope, saved.project
		flagMCPSetupNoConfigure, flagMCPSetupNoHook = saved.noConfigure, saved.noHook
		flagMCPSetupNoAllow, flagMCPSetupNoStatus = saved.noAllow, saved.noStatus
		flagMCPSetupStatusLine, os.Stdout = saved.chain, saved.stdout
	}()
	if devnull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0); err == nil {
		defer func() { _ = devnull.Close() }()
		os.Stdout = devnull
	}

	serve := grimoireServeCommand()
	seen := map[string]bool{}
	for _, r := range setups {
		a := findMCPAgent(r.Agent)
		if a == nil {
			continue
		}
		if r.Scope == "project" {
			if fi, err := os.Stat(r.Project); err != nil || !fi.IsDir() {
				continue
			}
			flagProjectDir = r.Project
		} else {
			flagProjectDir = saved.project
		}
		flagMCPSetupScope = r.Scope
		flagMCPSetupNoConfigure, flagMCPSetupNoHook = r.NoConfigure, r.NoHook
		flagMCPSetupNoAllow, flagMCPSetupNoStatus = r.NoAllow, r.NoStatus
		flagMCPSetupStatusLine = false // never chain another tool's status line unasked
		if err := configureMCPAgent(a, serve); err != nil {
			fmt.Fprintf(os.Stderr, "grimoire: refreshing %s setup: %v\n", a.display, err)
			continue
		}
		if !seen[a.display] {
			seen[a.display] = true
			names = append(names, a.display)
		}
		if a.key == "claude" && !r.NoStatus && !r.NoConfigure {
			if s, other := agent.StatusLineState(agent.StatusLineFile(r.Scope, getProjectDir())); s == agent.StatusLineOther {
				hints = append(hints, fmt.Sprintf("grimoire ▸ [GRIMOIRE] badge not shown: the status line is used by %s — to add it after that, run: %s",
					other, mcpStatusLineRerun(r.Scope)))
			}
		}
	}
	return names, hints
}
