package repl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/gni/loop/pkg/agent"
	"github.com/gni/loop/pkg/config"
	"github.com/gni/loop/pkg/db"
	"github.com/gni/loop/pkg/terminal"
	"github.com/gni/loop/pkg/ui"
	"github.com/gni/loop/pkg/ui/commands"
	"github.com/gni/loop/pkg/ui/interactive"
	isettings "github.com/gni/loop/pkg/ui/interactive/settings"
	"github.com/gni/loop/pkg/ui/interceptor"
	"github.com/gni/loop/pkg/ui/render"
	"github.com/gni/loop/pkg/ui/slash"
	"github.com/gni/loop/pkg/ui/style"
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

	case "/thinking", "/effort":
		if len(parts) < 2 {
			live := a.LiveSettings()
			showNotice(fmt.Sprintf("reasoning effort: %s (show thinking: %v)", live.ReasoningEffort, live.ShowThinking))
			return true
		}
		arg := strings.ToLower(strings.TrimSpace(parts[1]))
		if arg == "on" || arg == "true" || arg == "1" {
			return handleActiveTurnBoolToggle(kiReader, "/thinking", parts[1:], showNotice)
		}
		effort, err := config.ParseReasoningEffort(arg)
		if err != nil {
			showNotice(err.Error())
			return true
		}
		if err := a.UpdateLiveSettings(func(next *agent.LiveSettings) {
			next.ReasoningEffort = effort
			next.ShowThinking = effort != "off"
		}); err != nil {
			showNotice(err.Error())
			return true
		}
		saveErr := a.SaveConfig()
		refreshActiveTurnChrome(kiReader)
		if saveErr != nil {
			showNotice(fmt.Sprintf("reasoning effort: %s (could not save: %v)", effort, saveErr))
		} else {
			showNotice(fmt.Sprintf("reasoning effort: %s (show thinking: %v)", effort, effort != "off"))
		}
		return true

	case "/guided", "/auto":
		return handleActiveTurnBoolToggle(kiReader, cmd, parts[1:], showNotice)

	case "/theme":
		if len(parts) == 1 {
			showNotice(fmt.Sprintf("theme: %s (use /theme <name> or Ctrl+Y to cycle)", a.LiveSettings().Theme))
			return true
		}
		canon := style.CanonicalThemeName(parts[1])
		if canon == "" {
			// Other /theme arguments (e.g. list, next, prev) run after this turn.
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

	case "/price":
		if len(parts) == 1 {
			openActiveTurnPricingModal(kiReader, showNotice)
			return true
		}
		if len(parts) == 3 && strings.EqualFold(parts[1], "currency") {
			cfg, err := a.Configuration()
			if err != nil || cfg == nil {
				if err != nil {
					showNotice(err.Error())
				}
				return true
			}
			cfg.Currency = config.NormalizeCurrency(parts[2])
			applied, _, applyErr := a.ApplyLiveConfigFields(cfg)
			if applyErr != nil {
				showNotice(applyErr.Error())
				return true
			}
			if applied {
				refreshActiveTurnCost(a)
				if saveErr := a.SaveConfig(); saveErr != nil {
					refreshActiveTurnChrome(kiReader)
					showNotice(fmt.Sprintf("currency: %s (could not save: %v)", cfg.Currency, saveErr))
					return true
				}
			}
			refreshActiveTurnChrome(kiReader)
			showNotice("currency: " + cfg.Currency)
			return true
		}
		return false

	case "/model":
		if len(parts) == 2 && strings.EqualFold(parts[1], "price") {
			openActiveTurnPricingModal(kiReader, showNotice)
			return true
		}
		return false

	case "/agent":
		if len(parts) == 1 {
			if strings.EqualFold(parts[0], "/subagents") || strings.EqualFold(parts[0], "/subagent") {
				openActiveTurnSubagentsInspector(kiReader, showNotice)
				return true
			}
			openActiveTurnSubagentsModal(kiReader, showNotice)
			return true
		}
		if len(parts) >= 2 {
			switch strings.ToLower(parts[1]) {
			case "runs", "inspect", "show":
				openActiveTurnSubagentsInspector(kiReader, showNotice)
				return true
			}
		}
		return false

	case "/provider":
		if len(parts) == 1 {
			openActiveTurnProviderModal(kiReader, showNotice)
			return true
		}
		return false

	case "/tokens":
		if len(parts) == 1 {
			openActiveTurnStatsModal(kiReader, showNotice)
			return true
		}
		return false
	}

	return false
}

func handleActiveTurnBoolToggle(kiReader *interceptor.KeyInterceptorReader, cmd string, args []string, showNotice func(string)) bool {
	var enabled bool
	if len(args) > 0 {
		var err error
		enabled, err = config.ParseBoolValue(args[0])
		if err != nil {
			// Queue /guided subcommands (such as /guided plan) for the idle dispatcher.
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

func refreshActiveTurnCost(a *agent.Agent) {
	if a == nil {
		return
	}
	if msgs, ok := a.SessionMessagesSnapshot(); ok {
		cost, known := a.CalculateSessionCost(msgs)
		ui.UpdateSessionCost(cost, known)
	}
}

func finishActiveTurnModal(a *agent.Agent, kiReader *interceptor.KeyInterceptorReader) {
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
}

type activeTurnConfigModal struct {
	name         string
	cancelNotice string
	run          func(cfg *config.Config, theme style.UITheme, input io.Reader, output io.Writer) (*config.Config, error)
	savedNotice  func(cfg *config.Config, savePath string) string
	afterApply   func(a *agent.Agent)
}

func withActiveTurnModal(
	kiReader *interceptor.KeyInterceptorReader,
	showNotice func(string),
	run func(a *agent.Agent, activeTheme style.UITheme, input io.Reader, output io.Writer) string,
) {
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
		defer ui.GetUI().EndActiveModal()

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
		var notice string
		func() {
			defer restoreMouse()
			defer cleanup()
			notice = run(a, activeTheme, input, output)
		}()

		finishActiveTurnModal(a, kiReader)
		if notice != "" && showNotice != nil {
			showNotice(notice)
		}
	}()
}

func openActiveTurnConfigEditor(kiReader *interceptor.KeyInterceptorReader, showNotice func(string), spec activeTurnConfigModal) {
	withActiveTurnModal(kiReader, showNotice, func(a *agent.Agent, activeTheme style.UITheme, input io.Reader, output io.Writer) string {
		cfg, err := a.Configuration()
		if err != nil || cfg == nil {
			if err != nil {
				return err.Error()
			}
			return ""
		}

		next, runErr := spec.run(cfg, activeTheme, input, output)
		if runErr != nil {
			if errors.Is(runErr, interactive.ErrSelectionCancelled) {
				return spec.cancelNotice
			}
			return fmt.Sprintf("%s menu failed: %v", spec.name, runErr)
		}
		if next == nil || interactive.ConfigsEqual(cfg, next) {
			return ""
		}

		// Rebase only keys changed in the modal onto the latest live config so
		// concurrent toggles (Ctrl+O, Ctrl+Y, Ctrl+R, Ctrl+G) are preserved.
		if latest, latestErr := a.Configuration(); latestErr == nil && latest != nil {
			rebased, changed, rebaseErr := rebaseConfigDelta(cfg, next, latest)
			if rebaseErr != nil {
				return fmt.Sprintf("could not rebase %s changes: %v", spec.name, rebaseErr)
			}
			if !changed {
				return ""
			}
			next = rebased
		}

		notice := ""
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
				if saveErr := a.SaveConfig(); saveErr != nil {
					notice = fmt.Sprintf("%s applied in memory, but could not save to %s: %v", spec.name, a.SaveConfigPath(), saveErr)
				} else if spec.savedNotice != nil {
					notice = spec.savedNotice(appliedCfg, a.SaveConfigPath())
				} else {
					notice = spec.name + " updated. saved to " + a.SaveConfigPath()
				}
			} else if applied {
				if saveErr := a.SaveConfig(); saveErr != nil {
					notice = fmt.Sprintf("live %s applied, but could not save (%v); model/provider/MCP/TLS changes require idle", spec.name, saveErr)
				} else {
					notice = fmt.Sprintf("live %s saved; model/provider/MCP/TLS changes require idle", spec.name)
				}
			} else if fullErr != nil {
				notice = fullErr.Error()
			} else {
				notice = "model/provider/MCP/TLS changes require idle (wait or press Esc)"
			}
		} else if applied {
			if saveErr := a.SaveConfig(); saveErr != nil {
				notice = fmt.Sprintf("%s applied in memory, but could not save to %s: %v", spec.name, a.SaveConfigPath(), saveErr)
			} else if spec.savedNotice != nil {
				notice = spec.savedNotice(next, a.SaveConfigPath())
			} else {
				notice = spec.name + " updated. saved to " + a.SaveConfigPath()
			}
		}

		if didApply && spec.afterApply != nil {
			spec.afterApply(a)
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
		return notice
	})
}

func rebaseConfigDelta(before, after, latest *config.Config) (*config.Config, bool, error) {
	beforeRaw, err := json.Marshal(before)
	if err != nil {
		return nil, false, err
	}
	afterRaw, err := json.Marshal(after)
	if err != nil {
		return nil, false, err
	}
	var beforeMap, afterMap map[string]any
	if err := json.Unmarshal(beforeRaw, &beforeMap); err != nil {
		return nil, false, err
	}
	if err := json.Unmarshal(afterRaw, &afterMap); err != nil {
		return nil, false, err
	}
	latestClone, err := config.Clone(latest)
	if err != nil {
		return nil, false, err
	}
	latestRaw, err := json.Marshal(latestClone)
	if err != nil {
		return nil, false, err
	}
	var latestMap map[string]any
	if err := json.Unmarshal(latestRaw, &latestMap); err != nil {
		return nil, false, err
	}
	if !applyJSONObjectDelta(beforeMap, afterMap, latestMap) {
		return latestClone, false, nil
	}
	mergedRaw, err := json.Marshal(latestMap)
	if err != nil {
		return nil, false, err
	}
	var merged config.Config
	if err := json.Unmarshal(mergedRaw, &merged); err != nil {
		return nil, false, err
	}
	merged.ProjectBase = latestClone.ProjectBase
	merged.ProjectPath = latestClone.ProjectPath
	merged.ProjectResources = latestClone.ProjectResources
	merged.Sources = latestClone.Sources
	return &merged, true, nil
}

func applyJSONObjectDelta(before, after, target map[string]any) bool {
	changed := false
	for k, afterVal := range after {
		beforeVal, existed := before[k]
		if existed && reflect.DeepEqual(beforeVal, afterVal) {
			continue
		}
		beforeObj, bOK := beforeVal.(map[string]any)
		afterObj, aOK := afterVal.(map[string]any)
		if bOK && aOK {
			targetObj, tOK := target[k].(map[string]any)
			if !tOK {
				targetObj = make(map[string]any, len(afterObj))
			}
			if applyJSONObjectDelta(beforeObj, afterObj, targetObj) {
				target[k] = targetObj
				changed = true
			}
			continue
		}
		target[k] = afterVal
		changed = true
	}
	for k := range before {
		if _, exists := after[k]; !exists {
			if _, inTarget := target[k]; inTarget {
				delete(target, k)
				changed = true
			}
		}
	}
	return changed
}

func openActiveTurnConfigModal(kiReader *interceptor.KeyInterceptorReader, showNotice func(string), section string) {
	openActiveTurnConfigEditor(kiReader, showNotice, activeTurnConfigModal{
		name:         "config",
		cancelNotice: "Settings changes discarded (Esc saves)",
		run: func(cfg *config.Config, theme style.UITheme, input io.Reader, output io.Writer) (*config.Config, error) {
			return isettings.RunInteractiveConfigCategory(cfg, theme, input, output, section)
		},
	})
}

func openActiveTurnPricingModal(kiReader *interceptor.KeyInterceptorReader, showNotice func(string)) {
	a := kiReader.Agent
	openActiveTurnConfigEditor(kiReader, showNotice, activeTurnConfigModal{
		name:         "model pricing",
		cancelNotice: "Pricing changes discarded (Esc saves)",
		run: func(cfg *config.Config, theme style.UITheme, input io.Reader, output io.Writer) (*config.Config, error) {
			var msgPtr *[]db.Message
			if msgs, ok := a.SessionMessagesSnapshot(); ok {
				msgPtr = &msgs
			}
			candidates := commands.PricingCandidateModels(a, cfg, msgPtr)
			return interactive.RunInteractiveModelPricing(cfg, candidates, theme, input, output)
		},
		savedNotice: func(cfg *config.Config, _ string) string {
			return fmt.Sprintf("model pricing saved (%d model(s) configured)", len(cfg.ModelPricing))
		},
		afterApply: refreshActiveTurnCost,
	})
}

func openActiveTurnSubagentsModal(kiReader *interceptor.KeyInterceptorReader, showNotice func(string)) {
	a := kiReader.Agent
	openActiveTurnConfigEditor(kiReader, showNotice, activeTurnConfigModal{
		name:         "subagents",
		cancelNotice: "Subagent changes discarded (Esc saves)",
		run: func(cfg *config.Config, theme style.UITheme, input io.Reader, output io.Writer) (*config.Config, error) {
			var skills []string
			for _, s := range a.GetActiveSkills() {
				if !s.DisableModelInvocation {
					skills = append(skills, s.Name)
				}
			}
			slices.Sort(skills)
			return interactive.RunInteractiveSubagentsConfig(cfg, skills, theme, input, output)
		},
		savedNotice: func(cfg *config.Config, _ string) string {
			active := cfg.Subagents.ActiveProfile
			if active == "" {
				active = "default"
			}
			return fmt.Sprintf("agents saved (active=%s, mode=%s, max_parallel=%d, %d profiles)",
				active, cfg.Subagents.ExecutionMode, cfg.Subagents.MaxParallel, len(cfg.Subagents.Profiles))
		},
	})
}

func openActiveTurnProviderModal(kiReader *interceptor.KeyInterceptorReader, showNotice func(string)) {
	a := kiReader.Agent
	openActiveTurnConfigEditor(kiReader, showNotice, activeTurnConfigModal{
		name:         "provider",
		cancelNotice: "Provider changes discarded (Esc saves)",
		run: func(cfg *config.Config, theme style.UITheme, input io.Reader, output io.Writer) (*config.Config, error) {
			return interactive.RunInteractiveProviderConfig(cfg, theme, input, output, a.ConfigPath)
		},
	})
}

func openActiveTurnStatsModal(kiReader *interceptor.KeyInterceptorReader, showNotice func(string)) {
	render.RefreshStatsSessions()
	withActiveTurnModal(kiReader, showNotice, func(a *agent.Agent, _ style.UITheme, input io.Reader, output io.Writer) string {
		ctx := context.Background()
		if kiReader != nil && kiReader.InputContext != nil {
			ctx = kiReader.InputContext
		} else if a != nil && a.Lifetime != nil {
			ctx = a.Lifetime
		}
		err := interactive.RunAltScreenSession(ctx, input, output, func(sr *interactive.SessionReader, signals chan os.Signal) error {
			_, _ = io.WriteString(output, terminal.HideCursor)
			defer io.WriteString(output, terminal.ShowCursor)

			scroll := 0
			lastMaxScroll := 0
			draw := func() {
				live := a.LiveSettings()
				activeTheme := style.ResolveConfiguredTheme(live.Theme, live.SyntaxTheme)
				msgs, _ := a.SessionMessagesSnapshot()
				var buf bytes.Buffer
				render.RenderStats(&buf, a, msgs, activeTheme)
				allLines := strings.Split(strings.TrimRight(buf.String(), "\n"), "\n")
				_, termH := ui.GetTerminalSize()
				if termH <= 0 {
					termH = 32
				}
				viewH := max(1, termH-2)
				maxScroll := max(0, len(allLines)-viewH)
				lastMaxScroll = maxScroll
				scroll = max(0, min(scroll, maxScroll))
				end := min(len(allLines), scroll+viewH)
				var frame strings.Builder
				for _, line := range allLines[scroll:end] {
					frame.WriteString(line)
					frame.WriteString("\r\n")
				}
				muted := style.NewStyle().Foreground(activeTheme.TextMuted)
				footer := "  Esc / q / Enter close · refreshes live"
				if maxScroll > 0 {
					footer = fmt.Sprintf("  ↑↓/jk scroll (%d-%d/%d) · Esc / q / Enter close · refreshes live", scroll+1, end, len(allLines))
				}
				frame.WriteString(muted.Render(footer))
				_, _ = io.WriteString(output, terminal.BeginSyncOutput+"\x1b[H\x1b[2J"+frame.String()+terminal.EndSyncOutput)
			}

			draw()
			keyCh := make(chan string, 8)
			go func() {
				defer close(keyCh)
				for {
					key, resized, err := sr.ReadKeyOrResize(signals)
					if err != nil {
						return
					}
					if resized {
						terminal.RefreshDimensions()
						keyCh <- ""
						continue
					}
					keyCh <- string(key)
				}
			}()
			ticker := time.NewTicker(500 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case key, ok := <-keyCh:
					if !ok {
						return nil
					}
					switch key {
					case "":
						draw()
					case "\x1b", "q", "Q", "\r", "\n", "\x03", "\x04":
						return nil
					case "\x1b[A", "\x1bOA", "k":
						if scroll > 0 {
							scroll--
							draw()
						}
					case "\x1b[B", "\x1bOB", "j":
						if scroll < lastMaxScroll {
							scroll++
							draw()
						}
					case "\x1b[5~":
						scroll = max(0, scroll-10)
						draw()
					case "\x1b[6~":
						scroll = min(lastMaxScroll, scroll+10)
						draw()
					case "\x1b[H", "\x1bOH", "g":
						scroll = 0
						draw()
					case "\x1b[F", "\x1bOF", "G":
						scroll = lastMaxScroll
						draw()
					}
				case <-ticker.C:
					draw()
				}
			}
		}, nil)
		if err != nil {
			return fmt.Sprintf("stats viewer failed: %v", err)
		}
		return ""
	})
}

func openActiveTurnQueueModal(kiReader *interceptor.KeyInterceptorReader, showNotice func(string)) {
	withActiveTurnModal(kiReader, showNotice, func(_ *agent.Agent, activeTheme style.UITheme, input io.Reader, output io.Writer) string {
		deleted, runErr := interactive.RunQueueManager(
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

		ui.GetUI().StateMu.Lock()
		ui.GetUI().State.QueuedPromptsCount = kiReader.QueueLen()
		ui.GetUI().HoverTarget = 0
		ui.GetUI().LastStatusBarText = ""
		ui.GetUI().StateMu.Unlock()

		if runErr != nil {
			return fmt.Sprintf("queue menu failed: %v", runErr)
		}
		if deleted > 0 {
			return fmt.Sprintf("removed %d queued prompt(s)", deleted)
		}
		return ""
	})
}
