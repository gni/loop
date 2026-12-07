package commands

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"loop/pkg/agent"
	"loop/pkg/agent/swarm"
	"loop/pkg/db"
	"loop/pkg/diagnostics"
	domaintool "loop/pkg/domain/tool"
	"loop/pkg/ui"
	"loop/pkg/ui/interactive"
	"loop/pkg/ui/interceptor"
	"loop/pkg/ui/render"
	"loop/pkg/ui/style"
)

// IsHelpCommand reports whether a trimmed user input line invokes the help reference.
func IsHelpCommand(trimmed string) bool {
	lower := strings.ToLower(strings.TrimSpace(trimmed))
	switch lower {
	case "help", "?", "/help", "/commands", "/h", "/?":
		return true
	default:
		return strings.HasPrefix(lower, "/help ")
	}
}

var builtinSlashCommandNames = map[string]struct{}{
	"/doctor": {}, "/changes": {}, "/find": {}, "/latest": {}, "/attach": {},
	"/exit": {}, "/quit": {}, "/nostop": {}, "/loop": {},
	"/guided": {}, "/guide": {}, "/plan": {}, "/rollback": {}, "/undo": {},
	"/tree": {}, "/branch": {}, "/fork": {}, "/clone": {}, "/rename": {}, "/name": {},
	"/copy": {}, "/clip": {}, "/export": {}, "/thinking": {}, "/reasoning": {},
	"/model": {}, "/new": {}, "/resume": {}, "/hotkeys": {}, "/keys": {},
	"/toggle": {}, "/collapse": {}, "/expand": {}, "/queue": {}, "/queues": {},
	"/task": {}, "/tasks": {}, "/stop_task": {}, "/task_kill": {}, "/taskkill": {},
	"/kill": {}, "/stop": {}, "/task_stop": {}, "/taskstop": {},
	"/get_task_status": {}, "/task_status": {}, "/taskstatus": {},
	"/task_view": {}, "/taskview": {}, "/status": {}, "/ps": {},
	"/task_list": {}, "/tasklist": {}, "/task_clear": {}, "/taskclear": {},
	"/help": {}, "/h": {}, "/commands": {}, "/?": {},
	"/config": {}, "/set": {}, "/theme": {}, "/themes": {},
	"/provider": {}, "/providers": {}, "/p": {},
	"/skills": {}, "/skill": {}, "/rewind": {}, "/clear": {}, "/clean": {}, "/reset": {},
	"/stats": {}, "/tokens": {}, "/token": {}, "/usage": {},
	"/session": {}, "/sessions": {}, "/compress": {}, "/compact": {},
	"/context": {}, "/ctx": {}, "/debug": {}, "/crypt": {}, "/mcp": {}, "/mcps": {},
	"/agent": {}, "/agents": {}, "/reload": {}, "/plugins": {}, "/plugin": {},
	"/tools": {}, "/tool": {}, "/extensions": {}, "/extension": {},
}

// IsBuiltinSlashCommand reports whether trimmed is a single-line invocation of
// a built-in slash command. Used so pasting a command such as
// "/config native_scroll true" executes it while keeping pasted file paths or
// multi-line snippets literal.
func IsBuiltinSlashCommand(trimmed string) bool {
	trimmed = strings.TrimSpace(trimmed)
	if trimmed == "" || !strings.HasPrefix(trimmed, "/") || strings.ContainsAny(trimmed, "\r\n") {
		return false
	}
	parts := strings.Fields(trimmed)
	if len(parts) == 0 {
		return false
	}
	_, ok := builtinSlashCommandNames[parts[0]]
	return ok
}

func runWithCommandSpinner(a *agent.Agent, fallbackTheme style.UITheme, label string, fn func()) {
	start := time.Now()
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(style.ActivitySpinnerInterval)
		defer ticker.Stop()
		frame := 0
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				activeTheme := fallbackTheme
				showMicros := false
				if a != nil {
					live := a.LiveSettings()
					activeTheme = style.ResolveConfiguredTheme(live.Theme, live.SyntaxTheme)
					showMicros = live.ShowMicroseconds
				}
				elapsed := style.FormatElapsedDuration(time.Since(start), showMicros)
				text := style.NewStyle().Foreground(activeTheme.Border).Render(fmt.Sprintf("%s (%s)", label, elapsed))
				ui.DrawStaticStatsLine(os.Stderr, activeTheme, style.ActivitySpinnerFrame(activeTheme, frame), text)
				frame++
			}
		}
	}()
	fn()
	close(stop)
	<-done
	ui.DrawStaticStatsLine(os.Stderr, fallbackTheme, "", "")
}

func commandContext(a *agent.Agent, reader *interceptor.KeyInterceptorReader) context.Context {
	if reader != nil && reader.InputContext != nil {
		return reader.InputContext
	}
	if a != nil && a.Lifetime != nil {
		return a.Lifetime
	}
	return context.Background()
}

func syncCommandStatus(
	a *agent.Agent,
	messages *[]db.Message,
	theme style.UITheme,
	statusWriter io.Writer,
	kiReader *interceptor.KeyInterceptorReader,
	calcHistoryTokens func() (int, int, bool),
	refreshConsole bool,
) {
	if a == nil || a.Config == nil || calcHistoryTokens == nil {
		return
	}
	pTok, cTok, estimated := calcHistoryTokens()
	var msgs []db.Message
	if messages != nil {
		msgs = *messages
	}
	latestTurnTokens := a.GetLatestAssistantCompletionTokens(msgs)
	statusLimit := a.GetStatusContextLimit(pTok)

	ui.GetUI().StateMu.Lock()
	ui.GetUI().LastStatusBarText = ""
	ui.GetUI().StateMu.Unlock()

	live := a.LiveSettings()
	ui.UpdateStatus(live.Model, pTok, cTok, latestTurnTokens, statusLimit, false, 0, getActiveTasks(a), live.ShowTokens, estimated)
	if refreshConsole {
		ui.RefreshConsoleAfterTurn(os.Stderr, a, kiReader)
	}
	ui.DrawStatusBar(statusWriter, theme)
}

func HandleSlashCommand(
	a *agent.Agent,
	line string,
	messages *[]db.Message,
	allowedTools []string,
	theme *style.UITheme,
	w io.Writer,
	currentSessionID *string,
	rlHistory interceptor.PromptHistory,
	mam *swarm.MultiAgentManager,
	kiReader *interceptor.KeyInterceptorReader,
) (bool, bool) {
	trimmed := strings.TrimSpace(line)
	isHelp := IsHelpCommand(trimmed)
	if !strings.HasPrefix(trimmed, "/") && !isHelp {
		return false, false
	}
	if isHelp {
		render.RenderHelp(w, *theme)
		return true, false
	}

	parts := strings.Fields(line)
	cmdName := parts[0]

	calcHistoryTokens := func() (int, int, bool) {
		var msgs []db.Message
		if messages != nil {
			msgs = *messages
		}
		return interceptor.CalculateActiveTokenUsage(a, msgs, allowedTools, mam)
	}

	switch cmdName {
	case "/doctor":
		offline := len(parts) > 1 && (parts[1] == "offline" || parts[1] == "--offline")
		fmt.Fprintln(w, "Loop health check")
		runWithCommandSpinner(a, *theme, "running health checks", func() {
			diagnostics.RunWithProgress(commandContext(a, kiReader), a.Config, a.ConfigPath, a.WorkspaceRoot, offline, func(c diagnostics.Check) {
				diagnostics.WriteCheck(w, c)
			})
		})
		return true, false
	case "/changes":
		handleChangesCommand(commandContext(a, kiReader), a, len(parts) > 1 && parts[1] == "diff", w, *theme)
		return true, false
	case "/attach":
		handleAttachCommand(a, line, *theme, w, kiReader)
		return true, false

	case "/find", "/latest":
		if a != nil && a.LiveSettings().NativeScroll {
			fmt.Fprintln(w, "native_scroll is active: use your terminal's scrollback and search (or run /config native_scroll false for in-app history search)")
			return true, false
		}
		history := ui.GetUI().GetChatHistory()
		if history == nil {
			fmt.Fprintln(w, "chat navigation is only available in an interactive conversation")
			return true, false
		}
		if cmdName == "/latest" || (len(parts) == 2 && parts[1] == "clear") {
			history.Latest()
			return true, false
		}
		if len(parts) < 2 {
			fmt.Fprintln(w, "usage: /find <text> | next | prev | clear")
			return true, false
		}
		query := strings.Join(parts[1:], " ")
		literal := parts[1] == "--"
		if literal {
			query = strings.Join(parts[2:], " ")
			if query == "" {
				fmt.Fprintln(w, "usage: /find -- <text>")
				return true, false
			}
		}
		direction := 0
		if !literal && query == "next" {
			query = ""
			direction = 1
		} else if !literal && query == "prev" {
			query = ""
			direction = -1
		}
		if err := history.Find(query, direction); err != nil {
			fmt.Fprintln(w, err)
		}
		return true, false
	case "/exit", "/quit":
		if a != nil {
			a.KillAllTasks()
		}
		return true, true
	case "/nostop", "/loop":
		handleNostopCommand(a, parts, theme, w, kiReader)
		return true, false
	case "/guided", "/guide":
		handleGuidedCommand(a, parts, theme, w, kiReader)
		return true, false
	case "/plan":
		handleGuidedCommand(a, []string{"/guided", "plan"}, theme, w, kiReader)
		return true, false
	case "/rollback":
		handleRollbackCommand(a, theme, w)
		return true, false
	case "/undo":
		handleUndoCommand(a, messages, currentSessionID, theme, w, kiReader)
		return true, false
	case "/tree":
		handleTreeCommand(a, parts, currentSessionID, theme, w)
		return true, false
	case "/branch":
		handleBranchCommand(a, parts, messages, currentSessionID, theme, w, kiReader)
		return true, false
	case "/fork", "/clone":
		handleForkCommand(a, parts, messages, currentSessionID, theme, w)
		return true, false
	case "/rename", "/name":
		if len(parts) < 2 {
			fmt.Fprintln(w, "usage: /rename <new_name>")
			return true, false
		}
		handleSessionCommand(a, append([]string{"/session", "rename"}, parts[1:]...), messages, currentSessionID, theme, w, kiReader, calcHistoryTokens)
		return true, false
	case "/copy", "/clip":
		handleCopyCommand(parts, messages, w)
		return true, false
	case "/export":
		handleExportCommand(a, parts, messages, currentSessionID, w)
		return true, false
	case "/thinking", "/reasoning":
		handleThinkingCommand(a, parts, w)
		return true, false
	case "/model":
		handleModelCommand(a, parts, messages, theme, w, kiReader, calcHistoryTokens)
		return true, false
	case "/new":
		handleSessionCommand(a, []string{"/session", "new"}, messages, currentSessionID, theme, w, kiReader, calcHistoryTokens)
		return true, false
	case "/resume":
		handleSessionCommand(a, append([]string{"/session", "load"}, parts[1:]...), messages, currentSessionID, theme, w, kiReader, calcHistoryTokens)
		return true, false
	case "/hotkeys", "/keys":
		render.RenderHotkeys(w, *theme)
		return true, false
	case "/toggle", "/collapse", "/expand":
		if err := a.UpdateLiveSettings(func(next *agent.LiveSettings) {
			switch cmdName {
			case "/collapse":
				next.CollapseResults = true
			case "/expand":
				next.CollapseResults = false
			default:
				next.CollapseResults = !next.CollapseResults
			}
		}); err != nil {
			fmt.Fprintln(w, err)
			return true, false
		}
		saveErr := saveConfigUpdate(a, w)
		ui.SetCollapseStatus(a.LiveSettings().CollapseResults)
		if saveErr != nil {
			ui.RedrawScreenWithNotice(w, a, kiReader, configUpdateNotice(saveErr, a.SaveConfigPath()))
		} else {
			ui.RedrawScreen(w, a, kiReader)
		}
		return true, false
	case "/queue", "/queues":
		if kiReader == nil {
			fmt.Fprintln(w, "queue is not available.")
			return true, false
		}
		if len(parts) > 1 {
			sub := strings.ToLower(parts[1])
			if sub != "list" {
				if notice, handled := kiReader.ControlQueue(sub); handled {
					fmt.Fprintln(w, notice)
					return true, false
				}
				fmt.Fprintln(w, "usage: /queue [list|undo|clear]")
				return true, false
			}
		}
		prompts := kiReader.GetQueuedPrompts()
		if len(prompts) == 0 {
			fmt.Fprintln(w, "prompt queue is empty. (type and press Enter during generation to queue prompts)")
			return true, false
		}
		if len(parts) == 1 {
			input, output, cleanup := interactive.GetInteractiveIO(sessionInputReader(kiReader))
			deleted, err := interactive.RunQueueManager(
				*theme,
				input,
				output,
				func() []interactive.QueueItem {
					raw := kiReader.GetQueuedPrompts()
					items := make([]interactive.QueueItem, len(raw))
					for i, p := range raw {
						items[i] = interactive.QueueItem{ID: p.ID, Text: p.Text}
					}
					return items
				},
				func(id uint64) bool {
					ok := kiReader.RemoveQueuedPromptByID(id)
					if ok {
						kiReader.NotifyQueueChanged()
					}
					return ok
				},
				func() int {
					n := kiReader.ClearQueue()
					if n > 0 {
						kiReader.NotifyQueueChanged()
					}
					return n
				},
			)
			cleanup()
			if err == nil {
				ui.RestoreAfterModal(w, a, kiReader)
				if deleted > 0 {
					fmt.Fprintf(w, "removed %d queued prompt(s).\n", deleted)
				}
				return true, false
			}
		}
		fmt.Fprintf(w, "prompt queue (%d item(s)):\n", len(prompts))
		for i, p := range prompts {
			fmt.Fprintf(w, "  %d. %s\n", i+1, p.Text)
		}
		return true, false
	case "/task", "/tasks":
		if cmdName == "/tasks" && len(parts) == 1 {
			handleTaskCommand(a, []string{"/task", "list"}, theme, w, kiReader)
		} else {
			handleTaskCommand(a, parts, theme, w, kiReader)
		}
		return true, false
	case "/stop_task", "/task_kill", "/taskkill", "/kill", "/stop", "/task_stop", "/taskstop":
		handleTaskCommand(a, append([]string{"/task", "kill"}, parts[1:]...), theme, w, kiReader)
		return true, false
	case "/get_task_status", "/task_status", "/taskstatus", "/task_view", "/taskview", "/status":
		handleTaskCommand(a, append([]string{"/task", "status"}, parts[1:]...), theme, w, kiReader)
		return true, false
	case "/ps":
		if len(parts) > 1 {
			handleTaskCommand(a, append([]string{"/task", "status"}, parts[1:]...), theme, w, kiReader)
		} else {
			handleTaskCommand(a, []string{"/task", "list"}, theme, w, kiReader)
		}
		return true, false
	case "/task_list", "/tasklist":
		handleTaskCommand(a, []string{"/task", "list"}, theme, w, kiReader)
		return true, false
	case "/task_clear", "/taskclear":
		handleTaskCommand(a, []string{"/task", "clear"}, theme, w, kiReader)
		return true, false
	case "/help", "/h", "/commands", "?", "/?", "help":
		render.RenderHelp(w, *theme)
		return true, false
	case "/config", "/set":
		handleConfigCommand(a, cmdName, parts, messages, theme, w, kiReader, calcHistoryTokens)
		return true, false
	case "/theme", "/themes":
		handleThemeCommand(a, parts, messages, theme, w, kiReader, calcHistoryTokens)
		return true, false
	case "/provider", "/providers", "/p":
		ui.HandleProviderCommand(a, parts, messages, *theme, w, kiReader)
		return true, false
	case "/skills", "/skill":
		handleSkillsCommand(a, parts, messages, currentSessionID, theme, w, kiReader, calcHistoryTokens)
		return true, false
	case "/rewind", "/clear", "/clean", "/reset":
		handleClearCommand(a, messages, currentSessionID, rlHistory, kiReader, w)
		return true, false
	case "/stats", "/tokens", "/token", "/usage":
		handleStatsCommand(a, messages, theme, w)
		return true, false
	case "/session", "/sessions":
		handleSessionCommand(a, parts, messages, currentSessionID, theme, w, kiReader, calcHistoryTokens)
		return true, false
	case "/compress", "/compact":
		handleCompressCommand(a, parts, messages, currentSessionID, theme, w, kiReader, calcHistoryTokens)
		return true, false
	case "/context", "/ctx":
		handleContextCommand(a, parts, messages, theme, w, kiReader, calcHistoryTokens)
		return true, false
	case "/debug":
		handleDebugCommand(a, parts, w)
		return true, false
	case "/crypt":
		handleCryptCommand(a, parts, w)
		return true, false
	case "/mcp", "/mcps":
		ui.HandleMCPCommand(a, parts, messages, *theme, w, kiReader)
		return true, false
	case "/agent", "/agents":
		handleAgentCommand(a, line, parts, mam, theme, w, kiReader)
		return true, false
	case "/reload":
		handleReloadCommand(a, theme, w, kiReader)
		return true, false
	case "/plugins", "/plugin":
		handlePluginsCommand(a, theme, w)
		return true, false
	case "/tools", "/tool":
		handleToolsCommand(a, parts, messages, theme, w, kiReader, calcHistoryTokens)
		return true, false
	case "/extensions", "/extension":
		handleExtensionsCommand(a, theme, w)
		return true, false
	default:
		if HandlePromptTemplate(a, cmdName, strings.TrimSpace(strings.TrimPrefix(trimmed, cmdName)), messages, w) {
			return true, false
		}
		args, err := domaintool.SplitCommandArgs(strings.TrimSpace(strings.TrimPrefix(trimmed, cmdName)))
		if err != nil {
			fmt.Fprintln(w, err)
			return true, false
		}
		handledExt, errExt := ui.RunExtension(a, cmdName, args, messages, w)
		if handledExt {
			if errExt != nil {
				fmt.Fprintf(w, "extension error: %v\n", errExt)
			}
			return true, false
		}
		fmt.Fprintf(w, "unknown slash command: %s. type /help or ? for commands list.\n", cmdName)
		return true, false
	}
}

func getActiveTasks(a *agent.Agent) int {
	return ui.GetActiveTasks(a)
}
