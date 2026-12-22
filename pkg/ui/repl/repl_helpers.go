package repl

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"sync"
	"time"

	"github.com/gni/loop/pkg/agent"
	"github.com/gni/loop/pkg/db"
	"github.com/gni/loop/pkg/terminal"
	"github.com/gni/loop/pkg/ui"
	"github.com/gni/loop/pkg/ui/commands"
	"github.com/gni/loop/pkg/ui/interceptor"
	"github.com/gni/loop/pkg/ui/slash"
	"github.com/gni/loop/pkg/ui/style"
)

func configureREPLCallbacks(kiReader *interceptor.KeyInterceptorReader, _ *style.UITheme) {
	resolveTheme := func() style.UITheme {
		live := kiReader.Agent.LiveSettings()
		return style.ResolveConfiguredTheme(live.Theme, live.SyntaxTheme)
	}

	kiReader.OnQueueChanged = func() {
		ui.GetUI().StateMu.Lock()
		ui.GetUI().State.QueuedPromptsCount = kiReader.QueueLen()
		ui.GetUI().StateMu.Unlock()
		if history := ui.GetUI().GetChatHistory(); history != nil {
			history.RefreshQueueMenu()
		}
		if !ui.GetUI().IsInModal() {
			ui.TerminalMu.Lock()
			if !ui.GetUI().IsInModal() {
				ui.DrawConsoleStaticControlsLocked(kiReader.W, kiReader.Agent, kiReader, true)
			}
			ui.TerminalMu.Unlock()
			return
		}
		ui.DrawStatusBar(kiReader.W, resolveTheme())
	}
	kiReader.OnOpenSubagentsModalSync = func() {
		openSubagentsInspectorSync(kiReader)
	}
	kiReader.OnOpenSubagentsModal = func() {
		openActiveTurnSubagentsInspector(kiReader, func(notice string) {
			if notice == "" {
				return
			}
			ui.GetUI().SetPromptHint(notice, 2*time.Second, func() {
				if kiReader.InputContext != nil && kiReader.InputContext.Err() != nil {
					return
				}
				kiReader.RedrawTypeAhead()
			})
			kiReader.RedrawTypeAhead()
		})
	}
	kiReader.OnOpenQueueModal = func() {
		if history := ui.GetUI().GetChatHistory(); history != nil && !kiReader.Agent.LiveSettings().NativeScroll {
			if history.ToggleQueueMenu() {
				return
			}
		}
		openActiveTurnQueueModal(kiReader, func(notice string) {
			if notice == "" {
				return
			}
			ui.GetUI().SetPromptHint(notice, 2*time.Second, func() {
				if kiReader.InputContext != nil && kiReader.InputContext.Err() != nil {
					return
				}
				kiReader.RedrawTypeAhead()
			})
			kiReader.RedrawTypeAhead()
		})
	}
	kiReader.OnRedrawTypeAhead = func() {
		if ui.GetUI().IsInModal() {
			return
		}
		ui.TerminalMu.Lock()
		defer ui.TerminalMu.Unlock()
		if ui.GetUI().IsInModal() {
			return
		}
		ui.DrawConsoleStaticControlsLocked(kiReader.W, kiReader.Agent, kiReader, true)
	}
	kiReader.OnClearPromptHint = func() { ui.GetUI().ClearPromptHint() }
	kiReader.OnRedrawScreen = func() { ui.RedrawScreen(kiReader.W, kiReader.Agent, kiReader) }
	kiReader.OnDrawStaticControls = func(targetWriter io.Writer) {
		if ui.GetUI().IsInModal() {
			return
		}
		ui.TerminalMu.Lock()
		defer ui.TerminalMu.Unlock()
		if ui.GetUI().IsInModal() {
			return
		}
		ui.DrawConsoleStaticControlsLocked(targetWriter, kiReader.Agent, kiReader, true)
	}
	kiReader.OnRedrawPromptSeparator = func() {
		live := kiReader.Agent.LiveSettings()
		ui.DrawStaticPromptSeparator(kiReader.W, live.ShowThinking, live.ReasoningEffort, style.ResolveConfiguredTheme(live.Theme, live.SyntaxTheme))
	}
	kiReader.OnRedrawStatusBar = func() {
		ui.DrawStatusBar(os.Stderr, resolveTheme())
	}
	kiReader.OnThemeChanged = func(name string, newTheme style.UITheme) {
		ui.GetUI().SetActiveThemeName(name)
		ui.GetUI().StateMu.Lock()
		ui.GetUI().LastStatusBarText = ""
		ui.GetUI().StateMu.Unlock()
		if !kiReader.ActiveTurn.Load() && kiReader.IsAtMainPrompt.Load() {
			ui.GetUI().SetPromptHint(fmt.Sprintf("theme: %s", name), 2*time.Second, func() {
				if kiReader.InputContext != nil && kiReader.InputContext.Err() != nil {
					return
				}
				if kiReader.IsAtMainPrompt.Load() {
					ui.RefreshConsoleAfterPromptCancellation(os.Stderr, kiReader.Agent, kiReader)
				}
			})
		}
		if kiReader.ActiveTurn.Load() {
			kiReader.PendingThemeRefresh.Store(true)
			live := kiReader.Agent.LiveSettings()
			ui.DrawStaticPromptSeparator(kiReader.W, live.ShowThinking, live.ReasoningEffort, newTheme)
			ui.DrawStatusBar(os.Stderr, newTheme)
			return
		}
		ui.RedrawScreen(kiReader.W, kiReader.Agent, kiReader)
	}
	kiReader.OnClearCancelFunc = func() {
		ui.GetUI().SetActiveCancel(nil)
	}
	kiReader.OnLockTerminal = func(fn func()) {
		ui.TerminalMu.Lock()
		defer ui.TerminalMu.Unlock()
		fn()
	}
}

func startREPLInputReader(kiReader *interceptor.KeyInterceptorReader) <-chan byte {
	rawChan := make(chan byte, 1000)
	go func() {
		defer close(rawChan)
		var done <-chan struct{}
		if kiReader.InputContext != nil {
			done = kiReader.InputContext.Done()
		}
		buf := make([]byte, 1024)
		for {
			select {
			case <-done:
				return
			default:
			}
			n, err := kiReader.R.Read(buf)
			if err != nil {
				if errors.Is(err, io.EOF) || errors.Is(err, io.ErrClosedPipe) || errors.Is(err, os.ErrClosed) {
					return
				}
				timer := time.NewTimer(50 * time.Millisecond)
				select {
				case <-done:
					timer.Stop()
					return
				case <-timer.C:
				}
				continue
			}
			for i := range n {
				select {
				case <-done:
					return
				case rawChan <- buf[i]:
				}
			}
		}
	}()

	return rawChan
}

func startREPLSystemNotifications(a *agent.Agent, kiReader *interceptor.KeyInterceptorReader) {
	go func() {
		var done <-chan struct{}
		if kiReader.InputContext != nil {
			done = kiReader.InputContext.Done()
		}
		for {
			select {
			case <-done:
				return
			case event, ok := <-a.SystemEvents:
				if !ok {
					return
				}
				live := a.LiveSettings()
				theme := style.ResolveConfiguredTheme(live.Theme, live.SyntaxTheme)
				ui.DrawStatusBar(os.Stderr, theme)
				if !strings.HasPrefix(event, "Background task ") {
					a.SetPendingSystemEvent(event)
				}
				if event != "" && kiReader.IsAtMainPrompt.Load() {
					ui.GetUI().SetPromptHint(fmt.Sprintf("[%s]", event), 3*time.Second, func() {
						if kiReader.InputContext != nil && kiReader.InputContext.Err() != nil {
							return
						}
						if kiReader.IsAtMainPrompt.Load() {
							ui.RefreshConsoleAfterPromptCancellation(os.Stderr, a, kiReader)
						}
					})
					ui.RefreshConsoleAfterPromptCancellation(os.Stderr, a, kiReader)
				}
			}
		}
	}()
}

func watchREPLResizes(a *agent.Agent, kiReader *interceptor.KeyInterceptorReader) func() {
	sigChan := make(chan os.Signal, 1)
	resizeDone := make(chan struct{})
	var mu sync.Mutex
	closed := false
	var debounceTimer *time.Timer
	terminal.NotifyResize(sigChan)
	go func() {
		for {
			select {
			case <-resizeDone:
				return
			case <-sigChan:
				mu.Lock()
				if closed {
					mu.Unlock()
					return
				}
				if debounceTimer != nil {
					debounceTimer.Stop()
				}
				debounceTimer = time.AfterFunc(100*time.Millisecond, func() {
					mu.Lock()
					if closed {
						mu.Unlock()
						return
					}
					defer mu.Unlock()

					terminal.RefreshDimensions()
					if ui.GetUI().IsInModal() {
						return
					}
					if !ui.GetUI().IsTurnActive() {
						if kiReader.IsAtMainPrompt.Load() {
							ui.RedrawScreen(os.Stderr, a, kiReader)
						}
					} else {
						ui.HandleResize(os.Stderr, a, kiReader)
					}
				})
				mu.Unlock()
			}
		}
	}()
	return func() {
		signal.Stop(sigChan)
		mu.Lock()
		closed = true
		if debounceTimer != nil {
			debounceTimer.Stop()
			debounceTimer = nil
		}
		mu.Unlock()
		close(resizeDone)
	}
}

func dispatchREPLSlashCommand(a *agent.Agent, line string, messages *[]db.Message, allowedTools []string, theme *style.UITheme, ppWriter *ui.PromptPreservingWriter, currentSessionID *string, hist interceptor.PromptHistory, kiReader *interceptor.KeyInterceptorReader) (string, bool, bool, bool) {
	trimmedLine := strings.TrimSpace(line)
	if strings.HasPrefix(trimmedLine, "/") || commands.IsHelpCommand(trimmedLine) {
		parts := strings.Fields(trimmedLine)
		if len(parts) > 0 {
			if expanded, isTpl := commands.ExpandPromptTemplate(a, parts[0], strings.TrimSpace(strings.TrimPrefix(trimmedLine, parts[0]))); isTpl {
				line = expanded
				return line, true, false, false
			}
		}
		isAsyncSlash := len(parts) > 0 && slash.Builtin(strings.ToLower(parts[0])) == "/compact"
		if !isAsyncSlash {
			// Suspend mouse tracking while canonical slash commands run so wheel
			// scrolling never echoes raw SGR mouse sequences into canonical stdin.
			ui.TerminalMu.Lock()
			resumeMouse := terminal.Default().SuspendMouseTracking()
			ui.TerminalMu.Unlock()
			defer func() {
				ui.TerminalMu.Lock()
				resumeMouse()
				ui.TerminalMu.Unlock()
			}()
		}

		ppWriter.BeginScrollEntry()
		handled, quit := commands.HandleSlashCommand(a, line, messages, allowedTools, theme, ppWriter, currentSessionID, hist, kiReader)
		if !isAsyncSlash {
			kiReader.Drain()
		}
		if handled {
			return line, false, true, quit
		}
	}

	return line, false, false, false
}

// shouldRecordSessionHistory reports whether a submitted line belongs in the
// current session's in-memory Up/Down prompt history (including slash commands
// like /config or /agent, while excluding destructive/control shortcuts).
func shouldRecordSessionHistory(line string) bool {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || trimmed == "/" || strings.HasPrefix(trimmed, "/system_event ") {
		return false
	}
	if !strings.HasPrefix(trimmed, "/") {
		return true
	}
	fields := strings.Fields(trimmed)
	if len(fields) == 0 {
		return false
	}
	cmd := strings.ToLower(fields[0])
	if cmd == "/cancel" || (cmd == "/stop" && len(fields) == 1) {
		return false
	}
	if canonical := slash.Builtin(cmd); canonical != "" {
		cmd = canonical
	}
	switch cmd {
	case "/exit", "/quit", "/clear":
		return false
	case "/provider":
		// Skip recording literal API keys passed positionally to /provider add.
		if len(fields) >= 5 && strings.EqualFold(fields[1], "add") && !strings.HasPrefix(strings.ToLower(fields[4]), "env:") {
			return false
		}
	case "/agent":
		// Skip recording literal API keys passed positionally to /agent endpoint.
		if len(fields) >= 6 && strings.EqualFold(fields[1], "endpoint") && !strings.HasPrefix(strings.ToLower(fields[5]), "env:") {
			return false
		}
	}
	return true
}
