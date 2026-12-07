package commands

import (
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"loop/pkg/agent"
	"loop/pkg/agent/subagent"
	"loop/pkg/agent/swarm"
	"loop/pkg/ui"
	"loop/pkg/ui/interactive"
	iagent "loop/pkg/ui/interactive/agent"
	"loop/pkg/ui/interceptor"
	"loop/pkg/ui/style"
)

func removeAllSubagents(mam *swarm.MultiAgentManager) (int, error) {
	removed := 0
	var errs []error
	for _, name := range mam.ListAgents() {
		if err := mam.RemoveAgent(name); err != nil {
			errs = append(errs, fmt.Errorf("remove subagent %q: %w", name, err))
			continue
		}
		removed++
	}
	return removed, errors.Join(errs...)
}

func printSubagentRemoval(w io.Writer, mam *swarm.MultiAgentManager, action string) {
	removed, err := removeAllSubagents(mam)
	fmt.Fprintf(w, "%s %d subagents.\n", action, removed)
	if err != nil {
		fmt.Fprintf(w, "some subagents could not be removed: %v\n", err)
	}
}

func handleAgentCommand(a *agent.Agent, line string, parts []string, mam *swarm.MultiAgentManager, theme *style.UITheme, w io.Writer, kiReader *interceptor.KeyInterceptorReader) {
	if len(parts) < 2 {
		input, output, cleanup := interactive.GetInteractiveIO(sessionInputReader(kiReader))
		defer cleanup()

		ui.ShutdownStatusBar(os.Stderr)
		menuErr := iagent.RunInteractiveAgentManager(mam, *theme, input, output)
		ui.InitStatusBar(os.Stderr)
		if menuErr != nil {
			fmt.Fprintf(w, "agent menu: %v\n", menuErr)
		}

		ui.RestoreAfterModal(w, a, kiReader)
		return
	}

	switch parts[1] {
	case "list":
		agentsList := mam.ListAgents()
		if len(agentsList) == 0 {
			fmt.Fprintln(w, "no active multi-agents spawned. (default chat is routed to base agent)")
			return
		}
		fmt.Fprintln(w, style.NewStyle().Foreground(theme.Primary).Bold(true).Render("active agents:"))
		activeName := mam.ActiveAgentName()
		activeMarker := style.NewStyle().Foreground(theme.Success).Render("➔")

		for _, name := range agentsList {
			marker := " "
			if name == activeName {
				marker = activeMarker
			}
			parentStr := ""
			if parentName := mam.GetParentName(name); parentName != "" {
				parentStr = fmt.Sprintf(" (subagent of %s)", parentName)
			}
			fmt.Fprintf(w, "  %s %-15s : %s\n", marker, style.NewStyle().Foreground(theme.Secondary).Bold(true).Render(name), parentStr)
		}
		if activeName == "" {
			fmt.Fprintf(w, "  %s %-15s : (currently chatting with default base agent)\n", activeMarker, "base")
		}

	case "join":
		if len(parts) < 3 {
			fmt.Fprintln(w, "usage: /agent join <name> (use 'base' to return to base agent)")
			return
		}
		target := strings.TrimSpace(strings.Join(parts[2:], " "))
		if strings.EqualFold(target, "base") || strings.EqualFold(target, "main") {
			mam.JoinAgent("base")
			fmt.Fprintln(w, "switched back to default base agent.")
			return
		}
		if mam.JoinAgent(target) {
			fmt.Fprintf(w, "switched chat focus to agent '%s'.\n", mam.ActiveAgentName())
		} else {
			fmt.Fprintf(w, "error: agent '%s' not found.\n", target)
		}

	case "spawn":
		if len(parts) < 4 {
			fmt.Fprintln(w, "usage: /agent spawn <name> <prompt> [parent_name] [skill_name]")
			return
		}
		name := subagent.NormalizeAgentName(parts[2])
		if name == "" {
			name = parts[2]
		}
		promptStart := fieldStartIndex(line, 3)
		if promptStart == -1 {
			fmt.Fprintln(w, "error: failed to parse prompt")
			return
		}
		prompt := line[promptStart:]
		var parentName, skillName string

		activeSkills := a.GetActiveSkills()
		for {
			lastSpace := strings.LastIndex(prompt, " ")
			if lastSpace == -1 {
				break
			}
			lastWord := strings.TrimSpace(prompt[lastSpace+1:])

			isSkill := false
			for _, s := range activeSkills {
				if s.Name == lastWord {
					isSkill = true
					break
				}
			}
			if isSkill && skillName == "" {
				skillName = lastWord
				prompt = strings.TrimSpace(prompt[:lastSpace])
				continue
			}
			if resolvedParent, exists := mam.ResolveAgentName(lastWord); exists && parentName == "" {
				parentName = resolvedParent
				prompt = strings.TrimSpace(prompt[:lastSpace])
				continue
			}
			break
		}

		var skillNames []string
		if skillName != "" {
			skillNames = []string{skillName}
		}
		if err := mam.SpawnAgent(name, prompt, parentName, skillNames); err != nil {
			fmt.Fprintf(w, "error spawning agent: %v\n", err)
			return
		}

		info := fmt.Sprintf("independent agent '%s'", name)
		if parentName != "" {
			info = fmt.Sprintf("subagent '%s' under parent '%s'", name, parentName)
		}
		if skillName != "" {
			info += fmt.Sprintf(" with dedicated skill '%s'", skillName)
		}
		fmt.Fprintf(w, "successfully spawned %s.\n", info)

	case "skill":
		if len(parts) < 4 {
			fmt.Fprintln(w, "usage: /agent skill [list <agent_name> | load <agent_name> <skill_name> | clear <agent_name>]")
			return
		}
		op, agentName := parts[2], parts[3]
		switch op {
		case "list":
			skills, err := mam.ListAgentSkills(agentName)
			if err != nil {
				fmt.Fprintf(w, "error: %v\n", err)
				return
			}
			if len(skills) == 0 {
				fmt.Fprintf(w, "agent '%s' has no loaded skills.\n", agentName)
				return
			}
			fmt.Fprintf(w, "skills loaded for agent '%s':\n", agentName)
			for _, s := range skills {
				fmt.Fprintf(w, "  - %s: %s\n", style.NewStyle().Foreground(theme.Highlight).Bold(true).Render(s.Name), s.Description)
			}
		case "load":
			if len(parts) < 5 {
				fmt.Fprintln(w, "usage: /agent skill load <agent_name> <skill_name>")
				return
			}
			skillName := parts[4]
			if err := mam.LoadAgentSkill(agentName, skillName); err != nil {
				fmt.Fprintf(w, "error: %v\n", err)
			} else {
				fmt.Fprintf(w, "successfully loaded skill '%s' into agent '%s'.\n", skillName, agentName)
			}
		case "clear":
			if err := mam.ClearAgentSkills(agentName); err != nil {
				fmt.Fprintf(w, "error: %v\n", err)
			} else {
				fmt.Fprintf(w, "cleared all skills for agent '%s'.\n", agentName)
			}
		default:
			fmt.Fprintln(w, "unknown skill operation. usage: /agent skill [list <agent_name> | load <agent_name> <skill_name> | clear <agent_name>]")
		}

	case "remove":
		if len(parts) < 3 {
			fmt.Fprintln(w, "usage: /agent remove <name> (or /agent remove all)")
			return
		}
		target := strings.TrimSpace(strings.Join(parts[2:], " "))
		if strings.EqualFold(target, "all") || target == "*" {
			printSubagentRemoval(w, mam, "removed")
			return
		}
		displayTarget := target
		if resolved, exists := mam.ResolveAgentName(target); exists {
			displayTarget = resolved
		}
		if err := mam.RemoveAgent(target); err != nil {
			fmt.Fprintf(w, "error removing agent: %v\n", err)
		} else {
			fmt.Fprintf(w, "agent '%s' removed.\n", displayTarget)
		}

	case "clear":
		printSubagentRemoval(w, mam, "cleared")

	default:
		fmt.Fprintln(w, "unknown agent subcommand. usage: /agent [list | join <name> | spawn <name> <prompt> [parent_name] [skill_name] | remove <name> | skill [list/load/clear] ...]")
	}
}

func handleReloadCommand(a *agent.Agent, theme *style.UITheme, w io.Writer, kiReader *interceptor.KeyInterceptorReader) {
	_, allDirs := themeDirsForAgent(a)
	_, _ = style.LoadCustomThemes(allDirs...)
	if a != nil && theme != nil {
		live := a.LiveSettings()
		*theme = style.ResolveConfiguredTheme(live.Theme, live.SyntaxTheme)
		if kiReader != nil {
			kiReader.SetTheme(*theme)
			if kiReader.MAM != nil {
				kiReader.MAM.SetOutput(w, *theme)
			}
		}
	}
	if a.ReloadResources != nil {
		var reloadErr error
		activeTheme := style.GetTheme("plain")
		if theme != nil {
			activeTheme = *theme
		}
		runWithCommandSpinner(a, activeTheme, "reloading resources", func() {
			reloadErr = a.ReloadResources()
		})
		if reloadErr != nil {
			fmt.Fprintf(w, "reload failed: %v\n", reloadErr)
		} else {
			fmt.Fprintln(w, "reload ok")
		}
		return
	}
	a.ReloadSkills()
	if err := a.ReloadPlugins(); err != nil {
		fmt.Fprintf(w, "error reloading plugins: %v\n", err)
	} else {
		fmt.Fprintln(w, "reload ok")
	}
}

func handlePluginsCommand(a *agent.Agent, theme *style.UITheme, w io.Writer) {
	executors := a.Registry.GetAllExecutors()
	var pluginNames []string
	for name := range executors {
		if strings.HasPrefix(name, "plugin__") {
			pluginNames = append(pluginNames, name)
		}
	}
	sort.Strings(pluginNames)
	if len(pluginNames) == 0 {
		fmt.Fprintln(w, "no custom plugins registered.")
		return
	}
	fmt.Fprintln(w, style.NewStyle().Foreground(theme.Primary).Bold(true).Render("⊞ custom plugin tools:"))
	for _, name := range pluginNames {
		fmt.Fprintf(w, "  - %-25s : %s\n",
			style.NewStyle().Foreground(theme.Secondary).Bold(true).Render(name),
			executors[name].Definition().Function.Description,
		)
	}
}

func handleExtensionsCommand(a *agent.Agent, theme *style.UITheme, w io.Writer) {
	exts := ui.ListAgentExtensions(a)
	if len(exts) == 0 {
		fmt.Fprintln(w, "no custom slash command extensions found.")
		return
	}

	fmt.Fprintln(w, style.NewStyle().Foreground(theme.Primary).Bold(true).Render("⌁ custom slash command extensions:"))
	for _, ext := range exts {
		fmt.Fprintf(w, "  - %-20s : %s (%s)\n",
			style.NewStyle().Foreground(theme.Secondary).Bold(true).Render(ext.Name),
			ext.Path,
			ext.Location,
		)
	}
}

func fieldStartIndex(s string, fieldIndex int) int {
	inWord := false
	wordCount := 0
	for i, r := range s {
		if r == ' ' || r == '\t' || r == '\n' || r == '\r' {
			inWord = false
		} else if !inWord {
			if wordCount == fieldIndex {
				return i
			}
			wordCount++
			inWord = true
		}
	}
	return -1
}
