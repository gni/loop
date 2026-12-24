package commands

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/gni/loop/pkg/agent"
	"github.com/gni/loop/pkg/db"
	"github.com/gni/loop/pkg/diagnostics"
	domaintool "github.com/gni/loop/pkg/domain/tool"
	"github.com/gni/loop/pkg/ui"
	"github.com/gni/loop/pkg/ui/interactive"
	"github.com/gni/loop/pkg/ui/interceptor"
	"github.com/gni/loop/pkg/ui/render"
	"github.com/gni/loop/pkg/ui/slash"
	"github.com/gni/loop/pkg/ui/style"
)

// IsHelpCommand reports whether a trimmed user input line invokes the help reference.
func IsHelpCommand(trimmed string) bool {
	lower := strings.ToLower(strings.TrimSpace(trimmed))
	return lower == "help" || lower == "?" || slash.Builtin(lower) == "/help" || strings.HasPrefix(lower, "/help ")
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
	return slash.Builtin(strings.ToLower(strings.Fields(trimmed)[0])) != ""
}

func runCommandModal(kiReader *interceptor.KeyInterceptorReader, fn func(io.Reader, io.Writer) error) error {
	input, output, cleanup := interactive.GetInteractiveIO(sessionInputReader(kiReader))
	defer cleanup()
	ui.ShutdownStatusBar(os.Stderr)
	err := fn(input, output)
	ui.InitStatusBar(os.Stderr)
	return err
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
	if a == nil || calcHistoryTokens == nil {
		return
	}
	if cfg, err := a.Configuration(); err != nil || cfg == nil {
		return
	}
	pTok, cTok, estimated := calcHistoryTokens()
	var msgs []db.Message
	if messages != nil {
		msgs = *messages
	}
	latestTurnTokens := 0
	if !estimated {
		latestTurnTokens = a.GetLatestAssistantCompletionTokens(msgs)
	}
	statusLimit := a.GetStatusContextLimit(pTok)

	ui.GetUI().StateMu.Lock()
	ui.GetUI().LastStatusBarText = ""
	ui.GetUI().StateMu.Unlock()

	live := a.LiveSettings()
	cost, costKnown := a.CalculateSessionCost(msgs)
	ui.UpdateSessionCost(cost, costKnown)
	ui.UpdateStatus(live.Model, pTok, cTok, latestTurnTokens, statusLimit, false, 0, ui.GetActiveTasks(a), live.ShowTokens, estimated)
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
	kiReader *interceptor.KeyInterceptorReader,
) (bool, bool) {
	trimmed := strings.TrimSpace(line)
	if !strings.HasPrefix(trimmed, "/") {
		if !IsHelpCommand(trimmed) {
			return false, false
		}
		trimmed = "/help"
	}
	parts := strings.Fields(trimmed)
	cmdName := slash.Builtin(strings.ToLower(parts[0]))

	calcHistoryTokens := func() (int, int, bool) {
		var msgs []db.Message
		if messages != nil {
			msgs = *messages
		}
		return interceptor.CalculateActiveTokenUsage(a, msgs, allowedTools)
	}

	switch cmdName {
	case "/doctor":
		cfg, err := a.Configuration()
		if err != nil {
			fmt.Fprintln(w, err)
			return true, false
		}
		offline := len(parts) > 1 && (parts[1] == "offline" || parts[1] == "--offline")
		fmt.Fprintln(w, "Loop health check")
		runWithCommandSpinner(a, *theme, "running health checks", func() {
			diagnostics.RunWithProgress(commandContext(a, kiReader), cfg, a.ConfigPath, a.WorkspaceRoot, offline, func(c diagnostics.Check) {
				diagnostics.WriteCheck(w, c)
			})
		})
		return true, false
	case "/changes":
		handleChangesCommand(commandContext(a, kiReader), a, len(parts) > 1 && parts[1] == "diff", w, *theme)
		return true, false
	case "/attach":
		handleAttachCommand(a, trimmed[len(parts[0]):], *theme, w, kiReader)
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
	case "/exit":
		if a != nil {
			a.KillAllTasks()
		}
		return true, true
	case "/nostop":
		handleNostopCommand(a, parts, theme, w, kiReader)
		return true, false
	case "/guided":
		handleGuidedCommand(a, parts, theme, w, kiReader)
		return true, false
	case "/auto":
		handleAutoCommand(a, parts, theme, w, kiReader)
		return true, false
	case "/plan":
		handleGuidedCommand(a, []string{"/guided", "plan"}, theme, w, kiReader)
		return true, false
	case "/undo":
		handleUndoCommand(a, messages, currentSessionID, theme, w, kiReader)
		return true, false
	case "/rollback":
		handleRollbackCommand(a, parts, w)
		return true, false
	case "/branch":
		handleBranchCommand(a, parts, messages, currentSessionID, theme, w, kiReader)
		return true, false
	case "/fork":
		handleForkCommand(a, parts, messages, currentSessionID, theme, w)
		return true, false
	case "/rename":
		if len(parts) < 2 {
			fmt.Fprintln(w, "usage: /rename <new_name>")
			return true, false
		}
		handleSessionCommand(a, append([]string{"/session", "rename"}, parts[1:]...), messages, currentSessionID, theme, w, kiReader, calcHistoryTokens)
		return true, false
	case "/thinking":
		handleThinkingCommand(a, parts, *theme, w)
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
	case "/hotkeys":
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
	case "/queue":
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
			ui.RestoreAfterModal(w, a, kiReader)
			if err != nil {
				if !errors.Is(err, interactive.ErrSelectionCancelled) {
					fmt.Fprintf(w, "queue menu failed: %v\n", err)
				}
				return true, false
			}
			if deleted > 0 {
				fmt.Fprintf(w, "removed %d queued prompt(s).\n", deleted)
			}
			return true, false
		}
		fmt.Fprintf(w, "prompt queue (%d item(s)):\n", len(prompts))
		for i, p := range prompts {
			fmt.Fprintf(w, "  %d. %s\n", i+1, p.Text)
		}
		return true, false
	case "/task":
		handleTaskCommand(a, parts, theme, w, kiReader)
		return true, false
	case "/kill", "/status", "/ps", "/task_list", "/task_clear":
		sub := strings.TrimPrefix(cmdName[1:], "task_")
		if cmdName == "/ps" {
			sub = "list"
			if len(parts) > 1 {
				sub = "status"
			}
		}
		handleTaskCommand(a, append([]string{"/task", sub}, parts[1:]...), theme, w, kiReader)
		return true, false
	case "/help":
		render.RenderHelp(w, *theme)
		return true, false
	case "/config", "/set":
		handleConfigCommand(a, cmdName, parts, messages, theme, w, kiReader, calcHistoryTokens)
		return true, false
	case "/theme":
		handleThemeCommand(a, parts, messages, theme, w, kiReader, calcHistoryTokens)
		return true, false
	case "/provider":
		ui.HandleProviderCommand(a, parts, messages, *theme, w, kiReader)
		return true, false
	case "/skills":
		handleSkillsCommand(a, parts, messages, currentSessionID, theme, w, kiReader, calcHistoryTokens)
		return true, false
	case "/clear":
		handleClearCommand(a, messages, currentSessionID, rlHistory, kiReader, w)
		return true, false
	case "/tokens":
		handleStatsCommand(a, messages, theme, w)
		return true, false
	case "/price":
		handleModelPriceCommand(a, parts[1:], messages, theme, w, kiReader, calcHistoryTokens)
		return true, false
	case "/session":
		handleSessionCommand(a, parts, messages, currentSessionID, theme, w, kiReader, calcHistoryTokens)
		return true, false
	case "/compact":
		handleCompressCommand(a, parts, messages, currentSessionID, theme, w, kiReader, calcHistoryTokens)
		return true, false
	case "/context":
		handleContextCommand(a, parts, messages, theme, w, kiReader, calcHistoryTokens)
		return true, false
	case "/debug":
		handleDebugCommand(a, parts, w)
		return true, false
	case "/crypt":
		handleCryptCommand(a, parts, w)
		return true, false
	case "/mcp":
		ui.HandleMCPCommand(a, parts, messages, *theme, w, kiReader)
		return true, false
	case "/subagents":
		if len(parts) == 1 && kiReader != nil && kiReader.OnOpenSubagentsModalSync != nil {
			kiReader.OnOpenSubagentsModalSync()
			return true, false
		}
		handleAgentCommand(a, line, parts, messages, theme, w, kiReader, calcHistoryTokens)
		return true, false
	case "/agent":
		handleAgentCommand(a, line, parts, messages, theme, w, kiReader, calcHistoryTokens)
		return true, false
	case "/reload":
		handleReloadCommand(a, theme, w, kiReader)
		return true, false
	case "/plugins":
		handlePluginsCommand(a, theme, w)
		return true, false
	case "/tools":
		handleToolsCommand(a, parts, messages, theme, w, kiReader, calcHistoryTokens)
		return true, false
	case "/extensions":
		handleExtensionsCommand(a, theme, w)
		return true, false
	default:
		cmdName = parts[0]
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
