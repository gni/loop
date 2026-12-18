package repl

import (
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"

	"loop/pkg/agent"
	"loop/pkg/config"
	"loop/pkg/domain/limits"
	"loop/pkg/terminal"
	"loop/pkg/ui"
	"loop/pkg/ui/commands"
	"loop/pkg/ui/interactive"
	isettings "loop/pkg/ui/interactive/settings"
	"loop/pkg/ui/interceptor"
	"loop/pkg/ui/slash"
	"loop/pkg/ui/style"
)

// handleActiveTurnSlashCommand runs local control and live-settings slash
// commands immediately while generation or /compress is in flight so users are
// never locked waiting for the active request to finish. Returns true if the
// command was handled directly (and must not be queued).
func handleActiveTurnSlashCommand(
	kiReader *interceptor.KeyInterceptorReader,
	parts []string,
	cancelFunc func(),
	abortOperation func(cancelFunc func(), clearQueue bool),
	showNotice func(notice string),
) bool {
	if kiReader == nil || kiReader.Agent == nil || len(parts) == 0 {
		return false
	}
	a := kiReader.Agent
	cmd := strings.ToLower(parts[0])
	// While generating, /stop cancels the foreground operation. Other task
	// shortcuts still go through the normal background-task dispatcher.
	if cmd == "/cancel" || (cmd == "/stop" && len(parts) == 1) {
		abortOperation(cancelFunc, true)
		return true
	}
	if canonical := slash.Builtin(cmd); canonical != "" {
		cmd = canonical
	}

	switch cmd {
	case "/queue":
		if len(parts) == 1 {
			if kiReader.QueueLen() == 0 {
				showNotice("prompt queue is empty.")
				return true
			}
			if history := ui.GetUI().GetChatHistory(); history != nil && !a.LiveSettings().NativeScroll {
				if history.OpenQueueMenu() {
					kiReader.RedrawTypeAhead()
					return true
				}
			}
			openActiveTurnQueueModal(kiReader, showNotice)
			return true
		}
		if len(parts) == 2 {
			if notice, handled := kiReader.ControlQueue(parts[1]); handled {
				showNotice(notice)
				return true
			}
		}
		return false

	case "/toggle":
		kiReader.HandleCtrlO()
		kiReader.RedrawTypeAhead()
		return true

	case "/thinking", "/guided", "/auto":
		return handleActiveTurnBoolToggle(kiReader, cmd, parts[1:], showNotice)

	case "/effort":
		if len(parts) < 2 {
			kiReader.HandleCtrlR()
			showNotice("reasoning effort: " + a.LiveSettings().ReasoningEffort)
			return true
		}
		effort, err := config.ParseReasoningEffort(parts[1])
		if err != nil {
			showNotice(err.Error())
			return true
		}
		if err := a.UpdateLiveSettings(func(next *agent.LiveSettings) {
			next.ReasoningEffort = effort
		}); err != nil {
			showNotice(err.Error())
			return true
		}
		if saveErr := a.SaveConfig(); saveErr != nil {
			refreshActiveTurnChrome(kiReader)
			showNotice(fmt.Sprintf("reasoning effort: %s (could not save: %v)", effort, saveErr))
			return true
		}
		refreshActiveTurnChrome(kiReader)
		showNotice("reasoning effort: " + effort)
		return true

	case "/theme":
		if len(parts) == 1 {
			kiReader.HandleCtrlY()
			showNotice("theme: " + a.LiveSettings().Theme)
			return true
		}
		canon := style.CanonicalThemeName(parts[1])
		if canon == "" {
			// Theme management commands need the full terminal after this turn.
			return false
		}
		if err := a.UpdateLiveSettings(func(next *agent.LiveSettings) {
			next.Theme = canon
			if !style.IsSyntaxDisabled(next.SyntaxTheme) {
				next.SyntaxTheme = "auto"
			}
		}); err != nil {
			showNotice(err.Error())
			return true
		}
		saveErr := a.SaveConfig()
		live := a.LiveSettings()
		resolved := style.ResolveConfiguredTheme(live.Theme, live.SyntaxTheme)
		kiReader.SetTheme(resolved)
		if kiReader.OnThemeChanged != nil {
			kiReader.OnThemeChanged(canon, resolved)
		} else {
			refreshActiveTurnChrome(kiReader)
		}
		if saveErr != nil {
			showNotice(fmt.Sprintf("theme: %s (could not save: %v)", canon, saveErr))
		} else {
			showNotice("theme: " + canon)
		}
		return true

	case "/debug":
		if notice, handled := commands.HandleActiveTurnDebugCommand(a, parts); handled {
			showNotice(notice)
			return true
		}
		return false

	case "/config", "/set":
		if cmd == "/config" && len(parts) == 1 {
			openActiveTurnConfigModal(kiReader, showNotice, "general")
			return true
		}
		if cmd == "/config" && len(parts) == 2 {
			if resolved, ok := isettings.ResolveConfigCategory(parts[1]); ok {
				openActiveTurnConfigModal(kiReader, showNotice, resolved)
				return true
			}
		}
		if cmd == "/config" && len(parts) >= 2 && strings.EqualFold(parts[1], "show") {
			// Queue /config show [limits] so it prints cleanly into the transcript after the turn.
			return false
		}
		applied, structural, notice := commands.ApplyActiveTurnConfigSet(a, parts)
		if structural {
			return false
		}
		if applied {
			live := a.LiveSettings()
			resolved := style.ResolveConfiguredTheme(live.Theme, live.SyntaxTheme)
			kiReader.SetTheme(resolved)
			kiReader.PendingThemeRefresh.Store(true)
			refreshActiveTurnChrome(kiReader)
		}
		if notice != "" {
			showNotice(notice)
		} else {
			kiReader.RedrawTypeAhead()
		}
		return true
	}

	return false
}

func handleActiveTurnBoolToggle(kiReader *interceptor.KeyInterceptorReader, cmd string, args []string, showNotice func(string)) bool {
	var enabled bool
	if len(args) > 0 {
		var err error
		enabled, err = config.ParseBoolValue(args[0])
		if err != nil {
			// Queue /guided plan and /thinking high for the idle dispatcher.
			// Only /auto is exclusive to active turns.
			if cmd != "/auto" {
				return false
			}
			showNotice("usage: /auto [on|off]")
			return true
		}
	}
	var label string
	if err := kiReader.Agent.UpdateLiveSettings(func(next *agent.LiveSettings) {
		var target *bool
		switch cmd {
		case "/thinking":
			label, target = "thinking", &next.ShowThinking
		case "/guided":
			label, target = "guided mode", &next.GuidedMode
		case "/auto":
			label, target = "auto approve", &next.AutoApprove
		}
		if len(args) == 0 {
			enabled = !*target
		}
		*target = enabled
	}); err != nil {
		showNotice(err.Error())
		return true
	}
	saveErr := kiReader.Agent.SaveConfig()
	refreshActiveTurnChrome(kiReader)
	state := "off"
	if enabled {
		state = "on"
	}
	if saveErr != nil {
		showNotice(fmt.Sprintf("%s: %s (could not save: %v)", label, state, saveErr))
	} else {
		showNotice(fmt.Sprintf("%s: %s", label, state))
	}
	return true
}

func refreshActiveTurnChrome(kiReader *interceptor.KeyInterceptorReader) {
	if kiReader == nil || kiReader.Agent == nil {
		return
	}
	live := kiReader.Agent.LiveSettings()
	theme := style.ResolveConfiguredTheme(live.Theme, live.SyntaxTheme)
	ui.SetCollapseStatus(live.CollapseResults)
	ui.DrawStaticPromptSeparator(kiReader.W, live.ShowThinking, live.ReasoningEffort, theme)
	ui.DrawStatusBar(os.Stderr, theme)
	kiReader.RedrawTypeAhead()
}

func openActiveTurnConfigModal(kiReader *interceptor.KeyInterceptorReader, showNotice func(string), section string) {
	if kiReader == nil || kiReader.Agent == nil {
		return
	}
	if !ui.GetUI().TryBeginActiveModal() {
		showNotice("another menu is already open")
		return
	}
	a := kiReader.Agent
	go func() {
		modalEnded := false
		endModal := func() {
			if !modalEnded {
				modalEnded = true
				ui.GetUI().EndActiveModal()
			}
		}
		defer endModal()

		cfg, err := a.Configuration()
		if err != nil || cfg == nil {
			endModal()
			if err != nil {
				showNotice(err.Error())
			}
			return
		}

		live := a.LiveSettings()
		activeTheme := style.ResolveConfiguredTheme(live.Theme, live.SyntaxTheme)

		ui.TerminalMu.Lock()
		resumeMouse := terminal.Default().SuspendMouseTracking()
		ui.TerminalMu.Unlock()
		restoreMouse := func() {
			ui.TerminalMu.Lock()
			resumeMouse()
			ui.TerminalMu.Unlock()
		}

		input, output, cleanup := interactive.GetInteractiveIO(kiReader)
		var next *config.Config
		var runErr error
		func() {
			defer restoreMouse()
			defer cleanup()
			next, runErr = isettings.RunInteractiveConfigCategory(cfg, activeTheme, input, output, section)
		}()

		notice := ""
		if runErr != nil {
			if errors.Is(runErr, interactive.ErrSelectionCancelled) {
				notice = "Settings changes discarded (Esc saves)"
			} else {
				notice = fmt.Sprintf("settings menu failed: %v", runErr)
			}
		} else if next != nil && !reflect.DeepEqual(cfg, next) {
			applied, hasStructural, applyErr := a.ApplyLiveConfigFields(next)
			didApply := applied
			if applyErr != nil {
				notice = applyErr.Error()
			} else if hasStructural {
				// If the background turn finished while the menu was open, apply
				// structural changes too; otherwise preserve the applied live ones.
				if fullErr := a.UpdateConfig(next); agent.ConfigApplied(fullErr) {
					didApply = true
					appliedCfg, cfgErr := a.Configuration()
					if cfgErr != nil || appliedCfg == nil {
						appliedCfg = next
					}
					limits.Set(appliedCfg.Limits)
					if saveErr := a.SaveConfig(); saveErr != nil {
						notice = fmt.Sprintf("config applied in memory, but could not save to %s: %v", a.SaveConfigPath(), saveErr)
					} else {
						notice = "config updated. saved to " + a.SaveConfigPath()
					}
				} else if applied {
					if saveErr := a.SaveConfig(); saveErr != nil {
						notice = fmt.Sprintf("live settings applied, but could not save (%v); model/provider/MCP/TLS changes require idle", saveErr)
					} else {
						notice = "live settings saved; model/provider/MCP/TLS changes require idle"
					}
				} else if fullErr != nil {
					notice = fullErr.Error()
				} else {
					notice = "model/provider/MCP/TLS changes require idle (wait or press Esc)"
				}
			} else if applied {
				if saveErr := a.SaveConfig(); saveErr != nil {
					notice = fmt.Sprintf("settings applied in memory, but could not save to %s: %v", a.SaveConfigPath(), saveErr)
				} else {
					notice = "config updated. saved to " + a.SaveConfigPath()
				}
			}

			updatedLive := a.LiveSettings()
			ui.SetCollapseStatus(updatedLive.CollapseResults)
			resolvedTheme := style.ResolveConfiguredTheme(updatedLive.Theme, updatedLive.SyntaxTheme)
			ui.GetUI().SetActiveThemeName(updatedLive.Theme)
			kiReader.SetTheme(resolvedTheme)
			kiReader.PendingThemeRefresh.Store(true)
			if didApply {
				if history := ui.GetUI().GetChatHistory(); history != nil {
					history.SetPageSize(next.HistoryPageSize)
				}
			}
		}

		ui.GetUI().ReleaseActiveModalUI()

		if history := ui.GetUI().GetChatHistory(); history != nil && !a.LiveSettings().NativeScroll {
			ui.RestoreAfterModal(os.Stderr, a, kiReader)
			if kiReader.ActiveTurn.Load() {
				// Avoid taking sr.mu from the modal goroutine while the active
				// turn goroutine may hold sr.mu and wait on ui.TerminalMu.
				kiReader.PendingThemeRefresh.Store(true)
				ui.TerminalMu.Lock()
				_ = history.RedrawLocked()
				ui.TerminalMu.Unlock()
			} else {
				history.RepaintTurns()
			}
		} else {
			ui.RedrawScreen(os.Stderr, a, kiReader)
		}
		if notice != "" {
			showNotice(notice)
		}
		endModal()
	}()
}

func openActiveTurnQueueModal(kiReader *interceptor.KeyInterceptorReader, showNotice func(string)) {
	if kiReader == nil || kiReader.Agent == nil {
		return
	}
	if !ui.GetUI().TryBeginActiveModal() {
		if showNotice != nil {
			showNotice("another menu is already open")
		}
		return
	}
	a := kiReader.Agent
	go func() {
		modalEnded := false
		endModal := func() {
			if !modalEnded {
				modalEnded = true
				ui.GetUI().EndActiveModal()
			}
		}
		defer endModal()

		live := a.LiveSettings()
		activeTheme := style.ResolveConfiguredTheme(live.Theme, live.SyntaxTheme)

		ui.TerminalMu.Lock()
		resumeMouse := terminal.Default().SuspendMouseTracking()
		ui.TerminalMu.Unlock()
		restoreMouse := func() {
			ui.TerminalMu.Lock()
			resumeMouse()
			ui.TerminalMu.Unlock()
		}

		input, output, cleanup := interactive.GetInteractiveIO(kiReader)
		var deleted int
		var runErr error
		func() {
			defer restoreMouse()
			defer cleanup()
			deleted, runErr = interactive.RunQueueManager(
				activeTheme,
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
		}()

		ui.GetUI().StateMu.Lock()
		ui.GetUI().State.QueuedPromptsCount = kiReader.QueueLen()
		ui.GetUI().HoverTarget = 0
		ui.GetUI().LastStatusBarText = ""
		ui.GetUI().StateMu.Unlock()

		ui.GetUI().ReleaseActiveModalUI()

		if history := ui.GetUI().GetChatHistory(); history != nil && !a.LiveSettings().NativeScroll {
			ui.RestoreAfterModal(os.Stderr, a, kiReader)
			if kiReader.ActiveTurn.Load() {
				// Avoid taking sr.mu from the modal goroutine while the active
				// turn goroutine may hold sr.mu and wait on ui.TerminalMu.
				kiReader.PendingThemeRefresh.Store(true)
				ui.TerminalMu.Lock()
				_ = history.RedrawLocked()
				ui.TerminalMu.Unlock()
			} else {
				history.RepaintTurns()
			}
		} else {
			ui.RedrawScreen(os.Stderr, a, kiReader)
		}
		if runErr != nil && showNotice != nil {
			showNotice(fmt.Sprintf("queue menu failed: %v", runErr))
		} else if deleted > 0 && showNotice != nil {
			showNotice(fmt.Sprintf("removed %d queued prompt(s)", deleted))
		}
		endModal()
	}()
}
