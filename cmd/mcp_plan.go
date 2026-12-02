package cmd

import (
	"fmt"
	"strings"

	"github.com/jeffreytse/grimoire/internal/agent"
	"github.com/jeffreytse/grimoire/internal/tui"
)

// mcpPlan lists what `grimoire mcp install` (install) or `grimoire mcp
// uninstall` would do for one agent: each command it would run and each file
// it would edit, following the same flags as the real run. Nothing is read
// or written, so it can't say whether a step is already done.
func mcpPlan(a *mcpAgent, scope, serve string, install bool) []string {
	dir := getProjectDir()
	var steps []string
	switch {
	case a.configPath != nil:
		steps = append(steps, "edit "+a.configPath(scope)+" (grimoire server entry)")
	case a.useCLIFallback():
		steps = append(steps, "edit "+a.cliFallback.path(scope)+" (grimoire server entry; "+a.bin+" CLI not found)")
	case install:
		steps = append(steps, "run "+a.bin+" "+strings.Join(a.add(scope, serve), " "))
	default:
		steps = append(steps, "run "+a.bin+" "+strings.Join(a.remove(scope), " "))
	}
	// uninstall always cleans up everything install might have added.
	configure := !install || !flagMCPSetupNoConfigure
	if !configure {
		return steps
	}
	if p := agent.MCPInstructionFile(a.key, scope, dir); p != "" {
		steps = append(steps, "edit "+p+" (grimoire instruction)")
	}
	if !install || !flagMCPSetupNoAllow {
		if p := agent.ToolAllowFile(a.key, scope, dir); p != "" {
			steps = append(steps, "edit "+p+" (pre-approved read-only tools)")
		}
	}
	if a.key == "claude" && (!install || !flagMCPSetupNoStatus) {
		steps = append(steps, "edit "+agent.StatusLineFile(scope, dir)+" (status line badge)")
	}
	if install && flagMCPSetupNoHook {
		return steps
	}
	if p, verb, what := promptHookPath(a.key, scope, dir); p != "" {
		steps = append(steps, verb+" "+p+" ("+what+")")
	}
	return steps
}

// promptHookPath is the file where `grimoire mcp install` puts ag's hooks,
// with the verb and description the dry-run plan shows. p is "" when ag has
// no hook at scope.
func promptHookPath(ag, scope, dir string) (p, verb, what string) {
	switch ag {
	case "opencode":
		return agent.OpenCodePluginFile(scope, dir), "write", "prompt hook plugin"
	case "pi":
		return agent.PiExtensionFile(scope, dir), "write", "prompt hook extension"
	case "copilot":
		return agent.CopilotHooksFile(scope, dir), "write", "session and prompt hooks"
	case "omp":
		return agent.OMPExtensionFile(scope, dir), "write", "prompt hook extension"
	case "kimi":
		if scope == "user" {
			return agent.KimiConfigFile(), "edit", "prompt hook"
		}
		return "", "", ""
	case "antigravity":
		return agent.AntigravityHooksFile(scope, dir), "edit", "session and prompt hooks"
	}
	if _, ok := agent.PromptHookFor(ag); ok {
		return agent.PromptHookFile(ag, scope, dir), "edit", "prompt and session hooks"
	}
	return "", "", ""
}

func printMCPPlan(targets []*mcpAgent, serve string, install bool) {
	verb := "set up"
	if !install {
		verb = "remove"
	}
	fmt.Printf("  Dry run — nothing is changed. grimoire mcp %s would %s:\n\n",
		map[bool]string{true: "install", false: "uninstall"}[install], verb)
	for _, a := range targets {
		fmt.Printf("  %s (%s scope)\n", tui.StyleBold.Render(a.display), flagMCPSetupScope)
		for _, step := range mcpPlan(a, flagMCPSetupScope, serve, install) {
			fmt.Printf("     %s\n", step)
		}
	}
	if install {
		fmt.Println("\n  It also downloads the skill library first if it isn't there yet.")
	}
}
