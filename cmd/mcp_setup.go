package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/jeffreytse/grimoire/internal/agent"
	"github.com/jeffreytse/grimoire/internal/skills"
	"github.com/jeffreytse/grimoire/internal/tui"
)

// MCP mode: the agent reaches grimoire skills through `grimoire mcp serve`
// instead of skills linked into its skills directory. `grimoire mcp install`
// registers the server with each agent and writes the instruction that makes
// the agent consult it.

var (
	flagMCPSetupTarget      string
	flagMCPSetupScope       string
	flagMCPSetupNoConfigure bool
	flagMCPSetupNoHook      bool
	flagMCPSetupNoAllow     bool
	flagMCPSetupStatusLine  bool
	flagMCPSetupNoStatus    bool
	flagMCPSetupDryRun      bool
)

// mcpAgent describes how to set up MCP mode for one agent. Registration
// goes through the agent's own CLI (add/remove), or through its config file
// when the CLI has no non-interactive add (fileRegister/fileUnregister).
// Each entry was checked against the real CLI: register, re-register, list.
type mcpAgent struct {
	key, display, bin string
	scopes            []string
	add               func(scope, serve string) []string
	remove            func(scope string) []string
	existsMarker      string // CLI output meaning "already registered" on add
	fileRegister      func(scope, serve string) (bool, error)
	fileUnregister    func(scope string) (bool, error)
	configPath        func(scope string) string // the file fileRegister edits
	// cliFallback registers through the agent's config file when its CLI is
	// not on PATH (Claude Code used only from the desktop app or an IDE).
	cliFallback *jsonServerFile
	verify      string
}

// claudeMCPFile is where Claude Code keeps MCP servers: ~/.claude.json at
// user scope, .mcp.json at project scope. The entry matches what
// `claude mcp add` writes.
var claudeMCPFile = mcpServersFile("claude", func(serve string) map[string]any {
	return map[string]any{"type": "stdio", "command": serve, "args": []string{"mcp", "serve"}, "env": map[string]any{}}
})

// useCLIFallback reports whether a registers through its config file because
// its CLI is missing.
func (a *mcpAgent) useCLIFallback() bool {
	if a.cliFallback == nil {
		return false
	}
	_, err := mcpLookPath(a.bin)
	return err != nil
}

var mcpAgents = []mcpAgent{
	{
		key: "claude", display: "Claude Code", bin: "claude", scopes: []string{"user", "project"},
		add: func(scope, serve string) []string {
			return []string{"mcp", "add", "-s", scope, "grimoire", "--", serve, "mcp", "serve"}
		},
		remove:       func(scope string) []string { return []string{"mcp", "remove", "-s", scope, "grimoire"} },
		existsMarker: "already exists",
		cliFallback:  &claudeMCPFile,
		verify:       "/mcp in a new session",
	},
	{
		key: "codex", display: "Codex", bin: "codex", scopes: []string{"user"},
		add:    func(_, serve string) []string { return []string{"mcp", "add", "grimoire", "--", serve, "mcp", "serve"} },
		remove: func(string) []string { return []string{"mcp", "remove", "grimoire"} },
		verify: "codex mcp list",
	},
	{
		key: "gemini", display: "Gemini CLI", bin: "gemini", scopes: []string{"user", "project"},
		add: func(scope, serve string) []string {
			return []string{"mcp", "add", "-s", scope, "grimoire", serve, "mcp", "serve"}
		},
		remove: func(scope string) []string { return []string{"mcp", "remove", "-s", scope, "grimoire"} },
		// Gemini keeps all MCP servers disabled in folders the user hasn't trusted.
		verify: "gemini mcp list (servers stay disabled until you trust the folder in Gemini)",
	},
	{
		key: "copilot", display: "GitHub Copilot CLI", bin: "copilot", scopes: []string{"user"},
		add:          func(_, serve string) []string { return []string{"mcp", "add", "grimoire", "--", serve, "mcp", "serve"} },
		remove:       func(string) []string { return []string{"mcp", "remove", "grimoire"} },
		existsMarker: "already exists",
		verify:       "copilot mcp list",
	},
	{
		key: "opencode", display: "OpenCode", bin: "opencode", scopes: []string{"user", "project"},
		fileRegister:   registerOpenCodeMCP,
		fileUnregister: unregisterOpenCodeMCP,
		configPath:     func(scope string) string { return openCodeFile.path(scope) },
		verify:         "opencode mcp list",
	},
	// Pi, Kimi, OMP, Antigravity: documented "mcpServers" JSON files. Their
	// CLIs are not needed for registration (bin is only used by --target all).
	fileAgent("pi", "Pi", "pi", []string{"user", "project"}, piEntry, "pi mcp list"),
	fileAgent("kimi", "Kimi Code", "kimi", []string{"user", "project"}, commandArgsEntry, "/mcp in a new kimi session"),
	fileAgent("omp", "OMP", "omp", []string{"user", "project"}, func(serve string) map[string]any {
		e := commandArgsEntry(serve)
		e["type"] = "stdio"
		return e
	}, "/mcp in a new omp session"),
	fileAgent("antigravity", "Antigravity", "agy", []string{"user"}, commandArgsEntry, "/mcp in a new agy session"),
	// Claude Desktop: the desktop app, for people who don't work in a terminal
	// agent. No CLI on PATH, so --target all skips it; name it explicitly.
	fileAgent("claude-desktop", "Claude Desktop", "", []string{"user"}, desktopEntry, "quit and reopen Claude Desktop, then look for grimoire in its connectors"),
}

// piSkillTools are declared to Pi's model directly. Pi's default exposure,
// codemode, makes MCP tools reachable only from scripts and leaves them out of
// the tool list, so the model rarely looked a skill up. The other grimoire
// tools stay in codemode: they are used less and would crowd the tool list.
var piSkillTools = []string{"grimoire_search_skills", "grimoire_get_skill", "grimoire_list_skills"}

// piEntry is commandArgsEntry with Pi's toolExposure for the skill tools.
func piEntry(serve string) map[string]any {
	e := commandArgsEntry(serve)
	exposure := map[string]any{}
	for _, t := range piSkillTools {
		exposure[t] = "direct"
	}
	e["toolExposure"] = exposure
	return e
}

// desktopEntry is commandArgsEntry with an absolute command: desktop apps
// don't inherit the shell's PATH (macOS GUI apps start with a minimal one),
// so a bare "grimoire" would fail to start there.
func desktopEntry(serve string) map[string]any {
	return commandArgsEntry(absoluteCommand(serve))
}

// absoluteCommand resolves cmd to an absolute path: through PATH, else this
// binary's own path; unchanged when neither resolves.
func absoluteCommand(cmd string) string {
	if filepath.IsAbs(cmd) {
		return cmd
	}
	if p, err := exec.LookPath(cmd); err == nil {
		if abs, err := filepath.Abs(p); err == nil {
			return abs
		}
	}
	if exe, err := os.Executable(); err == nil {
		return exe
	}
	return cmd
}

func fileAgent(key, display, bin string, scopes []string, entry func(string) map[string]any, verify string) mcpAgent {
	f := mcpServersFile(key, entry)
	return mcpAgent{
		key: key, display: display, bin: bin, scopes: scopes,
		fileRegister: f.register, fileUnregister: f.unregister, configPath: f.path, verify: verify,
	}
}

func mcpAgentKeys() []string {
	keys := make([]string, len(mcpAgents))
	for i := range mcpAgents {
		keys[i] = mcpAgents[i].key
	}
	return keys
}

func findMCPAgent(key string) *mcpAgent {
	for i := range mcpAgents {
		if mcpAgents[i].key == key {
			return &mcpAgents[i]
		}
	}
	return nil
}

func (a *mcpAgent) supports(scope string) bool {
	for _, s := range a.scopes {
		if s == scope {
			return true
		}
	}
	return false
}

var mcpInstallCmd = &cobra.Command{
	Use:   "install",
	Short: "Set up grimoire in MCP mode for AI agents",
	Long: `Register the grimoire MCP server with AI agents and tell them to use it.

  1. Fetches the grimoire skills package if it is not present yet.
  2. Registers "grimoire mcp serve" with each agent (its own CLI, or its
     config file for OpenCode).
  3. Writes the grimoire instruction to the agent's instruction file,
     replacing a skills-mode start-best-practice trigger. Re-running is safe:
     nothing is duplicated.
  4. Adds a prompt hook that runs on every prompt and puts the best-matching
     skills (or the skill named as grimoire:<name>) in front of the model, so
     the lookup happens even when the model would skip it:
       claude, codex  UserPromptSubmit in .claude/settings.json, .codex/hooks.json
       gemini         BeforeAgent in .gemini/settings.json
       opencode       plugin plugins/grimoire.js
       pi             extension extensions/grimoire.ts (project scope: after
                      you trust the folder)
       antigravity    SessionStart (injects the instruction) + PreInvocation
                      in ~/.gemini/config/hooks.json
       omp            extension extensions/grimoire.ts
       kimi           UserPromptSubmit in ~/.kimi-code/config.toml (user
                      scope only; Kimi ignores session-start output)
       copilot        SessionStart + UserPromptSubmit in
                      ~/.copilot/hooks/grimoire.json (flat output)
     Codex runs the hook only after you trust it in /hooks. --no-hook skips it.
  5. Claude Code, Antigravity: pre-approves the read-only skill tools
     (grimoire_search_skills, grimoire_get_skill, grimoire_list_skills) in
     permissions.allow, so lookups never wait on an approval prompt and work
     in headless runs. Tools that change config or packages still ask.
     --no-allow skips it.

Agents and scopes:
  claude    user, project   (instructions: CLAUDE.md)
  codex     user            (~/.codex/AGENTS.md)
  gemini    user, project   (GEMINI.md)
  copilot   user            (~/.copilot/copilot-instructions.md)
  opencode  user, project   (opencode.json + AGENTS.md)
  pi        user, project   (mcp.json + AGENTS.md)
  kimi      user, project   (mcp.json + AGENTS.md)
  omp       user, project   (mcp.json + AGENTS.md)
  antigravity user          (~/.gemini/config/mcp_config.json; no instruction
                            file — the SessionStart hook injects it)

No skills are linked into the agent's skills directory. Start a new agent
session afterwards.`,
	Example: `  grimoire mcp install                          # Claude Code, all projects
  grimoire mcp install --target codex,gemini
  grimoire mcp install --target all             # every supported agent on PATH
  grimoire mcp install --scope project          # this repo only`,
	RunE: runMCPInstall,
}

var mcpUninstallCmd = &cobra.Command{
	Use:   "uninstall",
	Short: "Remove grimoire MCP mode from AI agents",
	Long: `Unregister the grimoire MCP server from each agent and remove the grimoire
instruction from its instruction file. The skills package and config are kept.`,
	RunE: runMCPUninstall,
}

func init() {
	for _, c := range []*cobra.Command{mcpInstallCmd, mcpUninstallCmd} {
		c.Flags().StringVar(&flagMCPSetupTarget, "target", "claude",
			"agents, comma-separated: "+strings.Join(mcpAgentKeys(), ", ")+", or all (those on PATH)")
		c.Flags().StringVar(&flagMCPSetupScope, "scope", "user", scopeHelp)
		c.Flags().BoolVar(&flagMCPSetupDryRun, "dry-run", false, "list the commands and files that would change, without changing anything")
		mcpCmd.AddCommand(c)
	}
	mcpInstallCmd.Flags().BoolVar(&flagMCPSetupNoConfigure, "no-configure", false, "do not write the grimoire instruction or hook")
	mcpInstallCmd.Flags().BoolVar(&flagMCPSetupNoHook, "no-hook", false, "do not add the prompt hook (Claude Code, Codex, Gemini CLI)")
	mcpInstallCmd.Flags().BoolVar(&flagMCPSetupNoAllow, "no-allow", false, "do not pre-approve grimoire's read-only skill tools (Claude Code, Antigravity)")
	mcpInstallCmd.Flags().BoolVar(&flagMCPSetupStatusLine, "statusline", false, "chain an existing Claude Code status line so the [GRIMOIRE] badge is shown after it")
	mcpInstallCmd.Flags().BoolVar(&flagMCPSetupNoStatus, "no-statusline", false, "do not add the [GRIMOIRE] badge to the Claude Code status line")
}

// mcpRunCmd runs an external command in dir and returns combined output.
// Tests replace it.
var mcpRunCmd = func(dir, name string, args ...string) (string, error) {
	c := exec.Command(name, args...)
	c.Dir = dir
	out, err := c.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// mcpLookPath is exec.LookPath; tests replace it.
var mcpLookPath = exec.LookPath

// resolveMCPAgents validates flags and returns the agents to act on.
// "all" selects every supported agent whose CLI is on PATH and that supports
// the scope; naming an agent explicitly that lacks the scope is an error.
func resolveMCPAgents() ([]*mcpAgent, error) {
	scope, err := normalizeScope(flagMCPSetupScope)
	if err != nil {
		return nil, err
	}
	flagMCPSetupScope = scope
	var out []*mcpAgent
	if flagMCPSetupTarget == "all" {
		for i := range mcpAgents {
			a := &mcpAgents[i]
			// An agent without a CLI (Claude Desktop) can't be detected; name it.
			if a.bin == "" {
				continue
			}
			if _, err := mcpLookPath(a.bin); err == nil && a.supports(flagMCPSetupScope) {
				out = append(out, a)
			}
		}
		if len(out) == 0 {
			return nil, fmt.Errorf("no supported agent found on PATH (supported: %s)", strings.Join(mcpAgentKeys(), ", "))
		}
		return out, nil
	}
	seen := map[string]bool{}
	for _, key := range strings.Split(flagMCPSetupTarget, ",") {
		key = strings.TrimSpace(key)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		a := findMCPAgent(key)
		if a == nil {
			return nil, fmt.Errorf("unsupported --target %q — supported: %s, all (other MCP clients: grimoire mcp config --target <client>)",
				key, strings.Join(mcpAgentKeys(), ", "))
		}
		if !a.supports(flagMCPSetupScope) {
			return nil, fmt.Errorf("%s supports --scope %s only", a.display, strings.Join(a.scopes, ", "))
		}
		out = append(out, a)
	}
	if len(out) == 0 {
		return nil, errors.New("--target is empty")
	}
	return out, nil
}

// grimoireServeCommand is the command agents should launch: plain
// "grimoire" when it resolves on PATH, else this binary's absolute path.
func grimoireServeCommand() string {
	if _, err := mcpLookPath("grimoire"); err == nil {
		return "grimoire"
	}
	if exe, err := os.Executable(); err == nil {
		if abs, err := filepath.EvalSymlinks(exe); err == nil {
			return abs
		}
		return exe
	}
	return "grimoire"
}

func runMCPInstall(_ *cobra.Command, _ []string) error {
	targets, err := resolveMCPAgents()
	if err != nil {
		return err
	}
	serve := grimoireServeCommand()
	if flagMCPSetupDryRun {
		printMCPPlan(targets, serve, true)
		return nil
	}

	if len(skills.AllSkillsPackages()) == 0 {
		fmt.Println("  Fetching grimoire skills…")
		if _, err := performUpdate(false, false); err != nil {
			return fmt.Errorf("fetching skills: %w", err)
		}
	}
	fetchProjectPackages()
	fmt.Printf("  %s  skills package ready\n\n", tui.IconOK)

	var failed []string
	for _, a := range targets {
		fmt.Printf("  %s\n", tui.StyleBold.Render(a.display))
		if err := installMCPAgent(a, serve); err != nil {
			fmt.Fprintf(os.Stderr, "  %s  %v\n", tui.IconWarn, err)
			failed = append(failed, a.key)
			continue
		}
		if err := recordSetup(currentSetupRecord(a.key)); err != nil {
			fmt.Fprintf(os.Stderr, "  %s  recording setup for upgrades: %v\n", tui.IconWarn, err)
		}
		fmt.Printf("     verify: %s\n", a.verify)
	}
	fmt.Println("\n  Start a new agent session to pick up the grimoire server and instruction.")
	if len(failed) > 0 {
		return fmt.Errorf("setup incomplete for: %s", strings.Join(failed, ", "))
	}
	return nil
}

func installMCPAgent(a *mcpAgent, serve string) error {
	scope := flagMCPSetupScope
	switch {
	case a.fileRegister != nil:
		changed, err := a.fileRegister(scope, serve)
		if err != nil {
			return err
		}
		reportChange(changed, fmt.Sprintf("registered MCP server (%s scope)", scope), "MCP server already registered")
	case a.useCLIFallback():
		p := a.cliFallback.path(scope)
		changed, err := a.cliFallback.register(scope, serve)
		if err != nil {
			return fmt.Errorf("%s CLI not found in PATH, and writing %s failed: %w", a.bin, p, err)
		}
		reportChange(changed, fmt.Sprintf("%s CLI not found — registered MCP server in %s", a.bin, p),
			"MCP server already registered in "+p)
	default:
		args := a.add(scope, serve)
		manual := a.bin + " " + strings.Join(args, " ")
		if _, err := mcpLookPath(a.bin); err != nil {
			return fmt.Errorf("%s CLI not found in PATH — install it, then rerun, or register manually: %s", a.bin, manual)
		}
		out, err := mcpRunCmd(getProjectDir(), a.bin, args...)
		switch {
		case err == nil:
			fmt.Printf("  %s  registered MCP server (%s scope)\n", tui.IconOK, scope)
		case a.existsMarker != "" && strings.Contains(out, a.existsMarker):
			fmt.Printf("  %s  MCP server already registered (%s scope)\n", tui.IconSkip, scope)
		case a.key == "gemini" && strings.Contains(out, "untrusted workspace"):
			// Gemini refuses project settings until the user trusts the folder;
			// grimoire must not bypass that (GEMINI_CLI_TRUST_WORKSPACE).
			return errors.New("gemini won't change settings in an untrusted folder — open gemini here and trust the folder, then rerun (or use --scope user)")
		default:
			return fmt.Errorf("registering with %s failed: %v: %s — register manually: %s", a.bin, err, out, manual)
		}
	}
	return configureMCPAgent(a, serve)
}

// configureMCPAgent writes everything after server registration: the
// instruction, tool approvals, status line badge and hooks, following the
// --no-* flags. It is idempotent, so a refresh after an upgrade reuses it.
func configureMCPAgent(a *mcpAgent, serve string) error {
	scope := flagMCPSetupScope
	if flagMCPSetupNoConfigure {
		return nil
	}
	path := agent.MCPInstructionFile(a.key, scope, getProjectDir())
	switch {
	case path != "":
		changed, err := agent.ConfigureMCPInstruction(path)
		if err != nil {
			return fmt.Errorf("writing %s: %w", path, err)
		}
		reportChange(changed, "added grimoire instruction to "+path, "grimoire instruction already in "+path)
	case a.key == "antigravity" && !flagMCPSetupNoHook:
		// No instruction file: the SessionStart hook injects the line.
	case a.key == "claude-desktop":
		// No instruction file or hooks: grimoire's MCP server instructions
		// tell Claude when to route through it.
		fmt.Printf("  %s  Claude Desktop needs no instruction file — grimoire's server tells Claude when to use it\n", tui.IconSkip)
	default:
		fmt.Printf("  %s  %s has no %s-level instruction file — add this line to a project AGENTS.md yourself:\n       %s\n",
			tui.IconSkip, a.display, scope, agent.MCPTriggerLine)
	}

	if !flagMCPSetupNoAllow {
		if err := installToolAllow(a.key, scope); err != nil {
			return err
		}
	}
	if !flagMCPSetupNoStatus {
		if err := installStatusLine(a.key, scope, serve); err != nil {
			return err
		}
	}
	if flagMCPSetupNoHook {
		return nil
	}
	return installPromptHook(a.key, scope, serve)
}

// installStatusLine adds the [GRIMOIRE] badge to Claude Code's status line.
// Another tool's status line is chained only with --statusline.
func installStatusLine(ag, scope, serve string) error {
	return installStatusLineFor(ag, scope, serve, flagMCPSetupStatusLine, mcpStatusLineRerun(scope))
}

// mcpStatusLineRerun is the command that chains another tool's status line
// behind the badge in MCP mode.
func mcpStatusLineRerun(scope string) string {
	return "grimoire mcp install --target claude --scope " + scope + " --statusline"
}

// installStatusLineFor adds the badge to ag's status line (Claude Code only),
// chaining another tool's status line only when chain is set. rerun is the
// command shown when another tool's status line is left alone.
func installStatusLineFor(ag, scope, serve string, chain bool, rerun string) error {
	if ag != "claude" {
		return nil
	}
	p := agent.StatusLineFile(scope, getProjectDir())
	changed, other, err := agent.ConfigureStatusLine(p, serve, chain)
	if err != nil {
		return fmt.Errorf("adding status line badge to %s: %w", p, err)
	}
	if other != "" {
		fmt.Printf("  %s  [GRIMOIRE] badge not added: the status line is already used by %s\n", tui.IconWarn, other)
		fmt.Printf("       to show the badge after it, run: %s\n", rerun)
		return nil
	}
	reportChange(changed, "added [GRIMOIRE] status line badge to "+p, "status line badge already in "+p)
	return nil
}

// removeStatusLine undoes installStatusLine, restoring a chained status line.
func removeStatusLine(ag, scope string) {
	if ag != "claude" {
		return
	}
	p := agent.StatusLineFile(scope, getProjectDir())
	changed, err := agent.RemoveStatusLine(p)
	switch {
	case err != nil:
		fmt.Fprintf(os.Stderr, "  %s  %v\n", tui.IconWarn, err)
	case changed:
		fmt.Printf("  %s  removed status line badge from %s\n", tui.IconOK, p)
	}
}

// installPromptHook adds the hook that puts matching skills in front of the
// model on every prompt, in whatever form the agent supports. Agents without
// a usable prompt hook are skipped.
func installPromptHook(ag, scope, serve string) error {
	dir := getProjectDir()
	switch ag {
	case "opencode":
		p := agent.OpenCodePluginFile(scope, dir)
		changed, err := agent.ConfigureOpenCodePlugin(p, serve)
		if err != nil {
			return fmt.Errorf("adding prompt hook plugin: %w", err)
		}
		reportChange(changed, "added prompt hook plugin "+p, "prompt hook plugin already at "+p)
	case "omp":
		p := agent.OMPExtensionFile(scope, dir)
		changed, err := agent.ConfigureOMPExtension(p, serve)
		if err != nil {
			return fmt.Errorf("adding prompt hook extension: %w", err)
		}
		reportChange(changed, "added prompt hook extension "+p, "prompt hook extension already at "+p)
	case "kimi":
		if scope == "project" {
			fmt.Printf("  %s  Kimi Code reads hooks only from your user config — rerun with --scope user for automatic routing\n", tui.IconSkip)
			return nil
		}
		p := agent.KimiConfigFile()
		changed, err := agent.ConfigureKimiHook(p, serve)
		if err != nil {
			return fmt.Errorf("adding prompt hook: %w", err)
		}
		reportChange(changed, "added prompt hook to "+p, "prompt hook already in "+p)
	case "copilot":
		p := agent.CopilotHooksFile(scope, dir)
		changed, err := agent.ConfigureCopilotHooks(p, serve)
		if err != nil {
			return fmt.Errorf("adding hooks to %s: %w", p, err)
		}
		reportChange(changed, "added session + prompt hooks "+p, "session + prompt hooks already at "+p)
	case "pi":
		p := agent.PiExtensionFile(scope, dir)
		changed, err := agent.ConfigurePiExtension(p, serve)
		if err != nil {
			return fmt.Errorf("adding prompt hook extension: %w", err)
		}
		reportChange(changed, "added prompt hook extension "+p, "prompt hook extension already at "+p)
		if changed && scope == "project" {
			fmt.Printf("  %s  Pi loads project extensions only after you trust the folder when Pi asks\n", tui.IconWarn)
		}
	case "antigravity":
		p := agent.AntigravityHooksFile(scope, dir)
		changed, err := agent.ConfigureAntigravityHooks(p, serve)
		if err != nil {
			return fmt.Errorf("adding hooks to %s: %w", p, err)
		}
		reportChange(changed, "added session + prompt hooks to "+p+" (they inject the grimoire instruction)",
			"session + prompt hooks already in "+p)
	default:
		h, ok := agent.PromptHookFor(ag)
		if !ok {
			return nil
		}
		settings := agent.PromptHookFile(ag, scope, dir)
		changed, err := agent.ConfigurePromptHook(settings, h, agent.PromptHookCommand(serve))
		if err != nil {
			return fmt.Errorf("adding prompt hook to %s: %w", settings, err)
		}
		reportChange(changed, "added prompt hook to "+settings, "prompt hook already in "+settings)
		sessionChanged, err := agent.ConfigureSessionHook(settings, h, agent.SessionHookCommand(serve))
		if err != nil {
			return fmt.Errorf("adding session hook to %s: %w", settings, err)
		}
		if h.SessionEvent != "" {
			reportChange(sessionChanged, "added session hook (injects the grimoire router) to "+settings,
				"session hook already in "+settings)
		}
		usedChanged, err := agent.ConfigureSkillUsedHook(settings, ag, agent.SkillUsedHookCommand(serve))
		if err != nil {
			return fmt.Errorf("adding skill-used hook to %s: %w", settings, err)
		}
		if usedChanged {
			reportChange(true, "added skill-used hook (per-session status line badge) to "+settings, "")
		}
		changed = changed || sessionChanged || usedChanged
		if changed && h.Trust != "" {
			fmt.Printf("  %s  %s\n", tui.IconWarn, h.Trust)
		}
	}
	return nil
}

// removePromptHook undoes installPromptHook. Errors are reported, not fatal.
func removePromptHook(ag, scope string) {
	dir := getProjectDir()
	var (
		changed bool
		err     error
		where   string
	)
	switch ag {
	case "opencode":
		where = agent.OpenCodePluginFile(scope, dir)
		changed, err = agent.RemoveOpenCodePlugin(where)
	case "omp":
		where = agent.OMPExtensionFile(scope, dir)
		changed, err = agent.RemoveOMPExtension(where)
	case "kimi":
		if scope == "project" {
			return
		}
		where = agent.KimiConfigFile()
		changed, err = agent.RemoveKimiHook(where)
	case "copilot":
		where = agent.CopilotHooksFile(scope, dir)
		changed, err = agent.RemoveCopilotHooks(where)
	case "pi":
		where = agent.PiExtensionFile(scope, dir)
		changed, err = agent.RemovePiExtension(where)
	case "antigravity":
		where = agent.AntigravityHooksFile(scope, dir)
		changed, err = agent.RemoveAntigravityHooks(where)
	default:
		h, ok := agent.PromptHookFor(ag)
		if !ok {
			return
		}
		where = agent.PromptHookFile(ag, scope, dir)
		changed, err = agent.RemovePromptHook(where, h)
	}
	switch {
	case err != nil:
		fmt.Fprintf(os.Stderr, "  %s  %v\n", tui.IconWarn, err)
	case changed:
		fmt.Printf("  %s  removed grimoire hooks from %s\n", tui.IconOK, where)
	}
}

func reportChange(changed bool, did, already string) {
	if changed {
		fmt.Printf("  %s  %s\n", tui.IconOK, did)
	} else {
		fmt.Printf("  %s  %s\n", tui.IconSkip, already)
	}
}

func runMCPUninstall(_ *cobra.Command, _ []string) error {
	targets, err := resolveMCPAgents()
	if err != nil {
		return err
	}
	scope := flagMCPSetupScope
	if flagMCPSetupDryRun {
		printMCPPlan(targets, grimoireServeCommand(), false)
		return nil
	}
	for _, a := range targets {
		fmt.Printf("  %s\n", tui.StyleBold.Render(a.display))
		switch {
		case a.fileUnregister != nil:
			changed, err := a.fileUnregister(scope)
			if err != nil {
				fmt.Fprintf(os.Stderr, "  %s  %v\n", tui.IconWarn, err)
			} else if changed {
				fmt.Printf("  %s  unregistered MCP server (%s scope)\n", tui.IconOK, scope)
			}
		case a.useCLIFallback():
			changed, err := a.cliFallback.unregister(scope)
			if err != nil {
				fmt.Fprintf(os.Stderr, "  %s  %v\n", tui.IconWarn, err)
			} else if changed {
				fmt.Printf("  %s  unregistered MCP server from %s\n", tui.IconOK, a.cliFallback.path(scope))
			}
		default:
			if _, err := mcpLookPath(a.bin); err != nil {
				fmt.Printf("  %s  %s CLI not found; skipped server removal\n", tui.IconSkip, a.bin)
				break
			}
			if out, err := mcpRunCmd(getProjectDir(), a.bin, a.remove(scope)...); err != nil {
				fmt.Printf("  %s  MCP server not removed (%s scope): %s\n", tui.IconSkip, scope, out)
			} else {
				fmt.Printf("  %s  unregistered MCP server (%s scope)\n", tui.IconOK, scope)
			}
		}
		removePromptHook(a.key, scope)
		removeToolAllow(a.key, scope)
		removeStatusLine(a.key, scope)
		if err := forgetSetup(a.key, scope, getProjectDir()); err != nil {
			fmt.Fprintf(os.Stderr, "  %s  %v\n", tui.IconWarn, err)
		}
		path := agent.MCPInstructionFile(a.key, scope, getProjectDir())
		if path == "" {
			continue
		}
		changed, err := agent.RemoveMCPInstruction(path)
		if err != nil {
			return fmt.Errorf("updating %s: %w", path, err)
		}
		if changed {
			fmt.Printf("  %s  removed grimoire instruction from %s\n", tui.IconOK, path)
		}
	}
	return nil
}

// ── Config-file registration ─────────────────────────────────────────────────
// For agents without a non-interactive `mcp add`, grimoire edits their JSON
// config directly, touching only the "grimoire" entry. JSONC files are left
// alone (rewriting them would drop comments); the user gets the entry to paste.

// jsonServerFile describes one agent's MCP config file: where it lives, which
// key holds the server map, and the entry for grimoire.
type jsonServerFile struct {
	path   func(scope string) string
	mapKey string
	entry  func(serve string) map[string]any
	seed   map[string]any // initial content for a new file
}

func loadJSONConfig(path string, seed map[string]any, pasteHint string) (map[string]any, error) {
	raw, err := os.ReadFile(path)
	// An agent may create its config as an empty file (Antigravity does);
	// treat that like a missing one.
	empty := err == nil && strings.TrimSpace(string(raw)) == ""
	if os.IsNotExist(err) || empty {
		jsonc := strings.TrimSuffix(path, ".json") + ".jsonc"
		if _, statErr := os.Stat(jsonc); statErr == nil && !empty {
			return nil, fmt.Errorf("found %s — add this yourself (grimoire won't rewrite JSONC comments): %s", jsonc, pasteHint)
		}
		cfg := map[string]any{}
		for k, v := range seed {
			cfg[k] = v
		}
		return cfg, nil
	}
	if err != nil {
		return nil, err
	}
	cfg := map[string]any{}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", path, err)
	}
	return cfg, nil
}

func writeJSONConfig(path string, cfg map[string]any) error {
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

// serverMap returns cfg[key] as a map (empty when absent). A non-object value
// is an error rather than something to overwrite.
func serverMap(cfg map[string]any, key, path string) (map[string]any, error) {
	v, present := cfg[key]
	if !present {
		return map[string]any{}, nil
	}
	servers, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf(`%s: %q is not an object — fix it by hand`, path, key)
	}
	return servers, nil
}

func (f jsonServerFile) register(scope, serve string) (bool, error) {
	path := f.path(scope)
	want := f.entry(serve)
	hint, _ := json.Marshal(map[string]any{f.mapKey: map[string]any{"grimoire": want}})
	cfg, err := loadJSONConfig(path, f.seed, string(hint))
	if err != nil {
		return false, err
	}
	servers, err := serverMap(cfg, f.mapKey, path)
	if err != nil {
		return false, err
	}
	// Compare through JSON so a file-loaded entry ([]any) matches the wanted one.
	have, _ := json.Marshal(servers["grimoire"])
	wantJSON, _ := json.Marshal(want)
	if servers["grimoire"] != nil && bytes.Equal(have, wantJSON) {
		return false, nil
	}
	servers["grimoire"] = want
	cfg[f.mapKey] = servers
	return true, writeJSONConfig(path, cfg)
}

func (f jsonServerFile) unregister(scope string) (bool, error) {
	path := f.path(scope)
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return false, nil
	}
	cfg, err := loadJSONConfig(path, nil, "")
	if err != nil {
		return false, err
	}
	servers, err := serverMap(cfg, f.mapKey, path)
	if err != nil {
		return false, err
	}
	if _, ok := servers["grimoire"]; !ok {
		return false, nil
	}
	delete(servers, "grimoire")
	if len(servers) == 0 {
		delete(cfg, f.mapKey)
	}
	return true, writeJSONConfig(path, cfg)
}

func commandArgsEntry(serve string) map[string]any {
	return map[string]any{"command": serve, "args": []string{"mcp", "serve"}}
}

// mcpServersFile builds the jsonServerFile for agents using the common
// {"mcpServers": {...}} shape (paths from agent.MCPServersFile).
func mcpServersFile(ag string, entry func(string) map[string]any) jsonServerFile {
	return jsonServerFile{
		path:   func(scope string) string { return agent.MCPServersFile(ag, scope, getProjectDir()) },
		mapKey: "mcpServers",
		entry:  entry,
	}
}

// OpenCode: `opencode mcp add` is interactive, so grimoire edits opencode.json:
//
//	"mcp": { "grimoire": { "type": "local", "command": [...], "enabled": true } }
//
// Checked with `opencode mcp list` (shows grimoire connected).
var openCodeFile = jsonServerFile{
	path: func(scope string) string {
		if scope == "project" {
			return filepath.Join(getProjectDir(), "opencode.json")
		}
		return filepath.Join(agent.OpenCodeConfigDir(), "opencode.json")
	},
	mapKey: "mcp",
	entry: func(serve string) map[string]any {
		return map[string]any{"type": "local", "command": []string{serve, "mcp", "serve"}, "enabled": true}
	},
	seed: map[string]any{"$schema": "https://opencode.ai/config.json"},
}

func registerOpenCodeMCP(scope, serve string) (bool, error) {
	return openCodeFile.register(scope, serve)
}
func unregisterOpenCodeMCP(scope string) (bool, error) { return openCodeFile.unregister(scope) }

// installToolAllow pre-approves grimoire's read-only skill tools in the
// agent's permission allow list, so a skill lookup never waits on an
// approval prompt (headless runs refuse unapproved MCP tools outright).
func installToolAllow(ag, scope string) error {
	p := agent.ToolAllowFile(ag, scope, getProjectDir())
	if p == "" {
		return nil
	}
	changed, err := agent.ConfigureToolAllow(p, agent.ToolAllowRules(ag))
	if err != nil {
		return fmt.Errorf("pre-approving grimoire skill tools in %s: %w", p, err)
	}
	reportChange(changed, "pre-approved read-only grimoire skill tools in "+p,
		"read-only grimoire skill tools already approved in "+p)
	return nil
}

// removeToolAllow undoes installToolAllow. Errors are reported, not fatal.
func removeToolAllow(ag, scope string) {
	p := agent.ToolAllowFile(ag, scope, getProjectDir())
	if p == "" {
		return
	}
	changed, err := agent.RemoveToolAllow(p, agent.ToolAllowRules(ag))
	switch {
	case err != nil:
		fmt.Fprintf(os.Stderr, "  %s  %v\n", tui.IconWarn, err)
	case changed:
		fmt.Printf("  %s  removed grimoire tool approvals from %s\n", tui.IconOK, p)
	}
}
