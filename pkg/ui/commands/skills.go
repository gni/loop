package commands

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/gni/loop/pkg/agent"
	"github.com/gni/loop/pkg/agent/tool"
	"github.com/gni/loop/pkg/db"
	"github.com/gni/loop/pkg/ui/interceptor"
	"github.com/gni/loop/pkg/ui/render"
	"github.com/gni/loop/pkg/ui/style"
)

func handleSkillsCommand(
	a *agent.Agent,
	parts []string,
	messages *[]db.Message,
	currentSessionID *string,
	theme *style.UITheme,
	w io.Writer,
	kiReader *interceptor.KeyInterceptorReader,
	calcHistoryTokens func() (int, int, bool),
) {
	printSkillWarnings := func() {
		warnings := a.SkillWarnings()
		if len(warnings) == 0 {
			return
		}
		warnStyle := style.NewStyle().Foreground(theme.TextMuted).Italic(true)
		for _, warning := range warnings {
			fmt.Fprintln(w, warnStyle.Render(render.SanitizeTerminalText(warning)))
		}
	}
	printSkillsList := func() {
		activeSkills := a.GetActiveSkills()
		render.RenderSkills(w, activeSkills, *theme)
		if len(activeSkills) == 0 {
			dirs := a.ConfiguredSkillDirs()
			if len(dirs) > 0 {
				fmt.Fprintf(w, "searched: %s\n", strings.Join(dirs, ", "))
				fmt.Fprintln(w, "create a skill as <skill-dir>/<name>/SKILL.md or <skill-dir>/<name>.md, then run /skills reload.")
			}
		}
		printSkillWarnings()
	}

	if len(parts) > 1 {
		switch strings.ToLower(parts[1]) {
		case "load":
			if len(parts) < 3 {
				fmt.Fprintln(w, "usage: /skills load <skill-name>")
				return
			}
			if loadSkillIntoConversation(a, parts[2], messages, currentSessionID, w) {
				syncCommandStatus(a, messages, *theme, os.Stderr, kiReader, calcHistoryTokens, false)
			}
			return
		case "reload":
			if _, err := a.ReloadSkillsChecked(); err != nil {
				fmt.Fprintf(w, "could not reload skills: %v\n", err)
				return
			}
			fmt.Fprintln(w, "successfully reloaded all skills from disk.")
			printSkillWarnings()
			return
		case "list", "show":
			printSkillsList()
			return
		default:
			if hasActiveSkill(a.GetActiveSkills(), parts[1]) {
				if loadSkillIntoConversation(a, parts[1], messages, currentSessionID, w) {
					syncCommandStatus(a, messages, *theme, os.Stderr, kiReader, calcHistoryTokens, false)
				}
				return
			}
			fmt.Fprintf(w, "error: skill or subcommand '%s' not found. usage: /skills [list | load <name> | reload]\n", parts[1])
			return
		}
	}

	printSkillsList()
}

func hasActiveSkill(skills []tool.Skill, name string) bool {
	for _, s := range skills {
		if strings.EqualFold(s.Name, name) {
			return true
		}
	}
	return false
}

func loadSkillIntoConversation(
	a *agent.Agent,
	name string,
	messages *[]db.Message,
	currentSessionID *string,
	w io.Writer,
) bool {
	for _, s := range a.GetActiveSkills() {
		if !strings.EqualFold(s.Name, name) {
			continue
		}
		msg := db.Message{
			Role:        "system",
			ContextKind: "skill",
			SkillName:   s.Name,
			Content:     tool.FormatSkillInstructions(s),
		}
		alreadyLoaded := false
		if messages != nil {
			a.MessagesMu.RLock()
			for index := len(*messages) - 1; index >= 0; index-- {
				previous := (*messages)[index]
				if strings.EqualFold(previous.SkillName, s.Name) && !previous.IsError {
					alreadyLoaded = previous.Content == msg.Content
					break
				}
			}
			a.MessagesMu.RUnlock()
		}
		if alreadyLoaded {
			fmt.Fprintf(w, "skill '%s' is already loaded in this conversation.\n", s.Name)
			return false
		}
		id := ""
		if currentSessionID != nil {
			id = *currentSessionID
		}
		if err := a.AppendInteractiveMessage(messages, id, msg); err != nil {
			fmt.Fprintf(w, "skill '%s' loaded in memory, but could not save: %v\n", s.Name, err)
			return true
		}
		fmt.Fprintf(w, "loaded skill '%s' into the conversation context.\n", s.Name)
		return true
	}

	fmt.Fprintf(w, "error: skill '%s' not found.\n", name)
	return false
}
