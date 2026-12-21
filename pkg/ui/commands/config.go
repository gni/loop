package commands

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/gni/loop/pkg/agent"
	"github.com/gni/loop/pkg/config"
	"github.com/gni/loop/pkg/db"
	"github.com/gni/loop/pkg/terminal"
	"github.com/gni/loop/pkg/ui"
	"github.com/gni/loop/pkg/ui/interactive"
	isettings "github.com/gni/loop/pkg/ui/interactive/settings"
	"github.com/gni/loop/pkg/ui/interceptor"
	"github.com/gni/loop/pkg/ui/render"
	"github.com/gni/loop/pkg/ui/style"
)

func handleConfigCommand(
	a *agent.Agent,
	cmdName string,
	parts []string,
	messages *[]db.Message,
	theme *style.UITheme,
	w io.Writer,
	kiReader *interceptor.KeyInterceptorReader,
	calcHistoryTokens func() (int, int, bool),
) {
	cur, err := a.Configuration()
	if err != nil {
		fmt.Fprintln(w, err)
		return
	}
	if len(parts) > 1 && cmdName == "/config" && parts[1] == "show" {
		if len(parts) > 2 {
			if render.RenderConfigCategory(w, cur, parts[2], *theme) {
				return
			}
		}
		render.RenderConfig(w, cur, *theme)
		return
	}
	next, err := config.Clone(cur)
	if err != nil {
		fmt.Fprintln(w, err)
		return
	}
	initialCat := "general"
	categoryModal := false
	if cmdName == "/config" && len(parts) == 2 {
		if resolved, ok := isettings.ResolveConfigCategory(parts[1]); ok {
			initialCat = resolved
			categoryModal = true
		}
	}
	modal := len(parts) <= 1 || categoryModal
	if modal {
		err = runCommandModal(kiReader, func(input io.Reader, output io.Writer) error {
			var runErr error
			next, runErr = isettings.RunInteractiveConfigCategory(cur, *theme, input, output, initialCat)
			return runErr
		})
		if err != nil {
			if errors.Is(err, interactive.ErrSelectionCancelled) {
				ui.ShowTransientHint(w, a, kiReader, *theme, "Settings changes discarded (Esc saves)")
				ui.RestoreAfterModal(w, a, kiReader)
			} else {
				ui.RestoreAfterModal(w, a, kiReader)
				fmt.Fprintf(w, "settings menu failed: %v\n", err)
			}
			return
		}
		if next == nil || interactive.ConfigsEqual(cur, next) {
			ui.RestoreAfterModal(w, a, kiReader)
			return
		}
	} else {
		index := 1
		if cmdName == "/config" && parts[1] == "set" {
			index = 2
		}
		if len(parts) < index+2 {
			fmt.Fprintln(w, "usage: /config [set] <key> <value>")
			return
		}
		key, value := parts[index], strings.Join(parts[index+1:], " ")
		canonical, _, _ := config.CanonicalSetting(key, value)
		if canonical == "context_window_limit" && strings.EqualFold(value, "auto") {
			next.AutoAdaptContext = true
		} else if !setConfigValue(next, key, value, w) {
			return
		}
	}
	previous := *cur
	applyErr := a.UpdateConfig(next)
	if !agent.ConfigApplied(applyErr) {
		if modal {
			ui.RestoreAfterModal(w, a, kiReader)
		}
		fmt.Fprintf(w, "settings update failed: %v\n", applyErr)
		return
	}
	appliedCfg, cfgErr := a.Configuration()
	if cfgErr != nil || appliedCfg == nil {
		appliedCfg = next
	}
	ui.SetCollapseStatus(a.LiveSettings().CollapseResults)
	if history := ui.GetUI().GetChatHistory(); history != nil {
		history.SetPageSize(appliedCfg.HistoryPageSize)
	}
	saveErr := saveConfigUpdate(a, w)
	savePath := a.SaveConfigPath()
	notice := configUpdateNotice(saveErr, savePath)
	if applyErr != nil {
		notice += "\n" + applyErr.Error()
	}
	syncConfigTheme(a, theme, w, kiReader)
	if previous.NativeScroll && !appliedCfg.NativeScroll {
		if history := ui.GetUI().GetChatHistory(); history != nil && messages != nil {
			history.SetNotice(notice)
			if resetErr := history.ResetSession(a.ActiveSessionID(), *messages); resetErr != nil {
				history.SetNotice("")
				fmt.Fprintf(w, "could not redraw chat history: %v\n", resetErr)
			} else {
				syncCommandStatus(a, messages, *theme, os.Stderr, kiReader, calcHistoryTokens, true)
				return
			}
		}
	}
	if appliedCfg.NativeScroll {
		// Force-reset mouse tracking and full-screen margins even when native_scroll
		// was already true, so "/config native_scroll true" always unsticks terminals.
		if rawW := agent.UnwrapWriter(w); rawW != nil {
			ui.TerminalMu.Lock()
			_, _ = io.WriteString(rawW, terminal.DisableMouseTracking+terminal.ResetScrollRegion)
			ui.TerminalMu.Unlock()
		}
	}
	if redrawConfigIfNeeded(previous, *appliedCfg, a, theme, w, kiReader, notice, modal) {
		syncCommandStatus(a, messages, *theme, os.Stderr, kiReader, calcHistoryTokens, false)
		return
	}
	if modal {
		ui.RestoreAfterModal(w, a, kiReader)
	}
	if applyErr != nil {
		fmt.Fprintln(w, applyErr)
	}
	if saveErr == nil {
		fmt.Fprintf(w, "config updated. saved to %s\n", savePath)
	}
	syncCommandStatus(a, messages, *theme, w, kiReader, calcHistoryTokens, true)
}

func syncConfigTheme(a *agent.Agent, theme *style.UITheme, w io.Writer, kiReader *interceptor.KeyInterceptorReader) {
	live := a.LiveSettings()
	ui.GetUI().SetActiveThemeName(live.Theme)
	*theme = style.ResolveConfiguredTheme(live.Theme, live.SyntaxTheme)
	if kiReader != nil {
		kiReader.SetTheme(*theme)
	}
}

// redrawConfigIfNeeded redraws history only for settings that affect its appearance.
// The active renderer is never modified mid-turn; subsequent turns use the new config.
func redrawConfigIfNeeded(previous, current config.Config, a *agent.Agent, theme *style.UITheme, w io.Writer, kiReader *interceptor.KeyInterceptorReader, notice string, force bool) bool {
	syncConfigTheme(a, theme, w, kiReader)
	if kiReader == nil || (!force && !configAppearanceChanged(previous, current)) {
		return false
	}
	ui.RedrawScreenWithNotice(w, a, kiReader, notice)
	return true
}

func configAppearanceChanged(before, after config.Config) bool {
	return before.MarkdownRender != after.MarkdownRender ||
		before.BashSyntaxColor != after.BashSyntaxColor ||
		before.Theme != after.Theme ||
		before.SyntaxTheme != after.SyntaxTheme ||
		before.CollapseResults != after.CollapseResults ||
		before.ShowThinking != after.ShowThinking ||
		before.ReasoningEffort != after.ReasoningEffort ||
		before.ShowTokens != after.ShowTokens ||
		before.ShowCost != after.ShowCost ||
		before.Currency != after.Currency ||
		before.ShowWorkspace != after.ShowWorkspace ||
		before.ShowSession != after.ShowSession ||
		before.AutoApprove != after.AutoApprove ||
		before.ShowReasoningBadge != after.ShowReasoningBadge ||
		before.ShowCollapseBadge != after.ShowCollapseBadge ||
		before.ShowGitBranch != after.ShowGitBranch ||
		before.ShowStickyQuestion != after.ShowStickyQuestion ||
		before.ShowAutoBadge != after.ShowAutoBadge ||
		before.HoverTooltips != after.HoverTooltips ||
		before.NativeScroll != after.NativeScroll ||
		before.ShowMicroseconds != after.ShowMicroseconds
}

// ApplyActiveTurnConfigSet applies a "/config [set] <key> <value>" command
// during an active turn if the target key is a live UI/toggle setting.
// When structural is true, the key requires an idle turn and was not applied.
func ApplyActiveTurnConfigSet(a *agent.Agent, parts []string) (applied bool, structural bool, notice string) {
	if a == nil || len(parts) < 2 {
		return false, false, ""
	}
	cmdName := strings.ToLower(parts[0])
	index := 1
	if cmdName == "/config" && len(parts) > 1 && parts[1] == "set" {
		index = 2
	}
	if len(parts) < index+2 {
		return false, false, ""
	}
	next, err := a.Configuration()
	if err != nil {
		return false, false, fmt.Sprintf("could not read configuration: %v", err)
	}
	if next == nil {
		return false, false, "configuration is unavailable"
	}
	key, value := parts[index], strings.Join(parts[index+1:], " ")
	var errBuf strings.Builder
	canonical, _, _ := config.CanonicalSetting(key, value)
	if canonical == "context_window_limit" && strings.EqualFold(value, "auto") {
		next.AutoAdaptContext = true
	} else if !setConfigValue(next, key, value, &errBuf) {
		msg := strings.TrimSpace(errBuf.String())
		if msg == "" {
			msg = fmt.Sprintf("invalid config setting: %s", key)
		}
		return false, false, msg
	}
	didApply, hasStructural, applyErr := a.ApplyLiveConfigFields(next)
	if applyErr != nil {
		return false, false, applyErr.Error()
	}
	if hasStructural {
		return false, true, ""
	}
	if !didApply {
		return true, false, fmt.Sprintf("%s already set to %s", key, value)
	}
	ui.SetCollapseStatus(a.LiveSettings().CollapseResults)
	if history := ui.GetUI().GetChatHistory(); history != nil {
		history.SetPageSize(next.HistoryPageSize)
	}
	if saveErr := a.SaveConfig(); saveErr != nil {
		return true, false, fmt.Sprintf("applied %s = %s (could not save: %v)", key, value, saveErr)
	}
	return true, false, fmt.Sprintf("applied %s = %s", key, value)
}

func configUpdateNotice(saveErr error, path string) string {
	if saveErr != nil {
		return fmt.Sprintf("config applied in memory, but could not save to %s: %v", path, saveErr)
	}
	return "config updated. saved to " + path
}

// saveConfigUpdate reports an applied-but-not-persisted setting rather than success.
func saveConfigUpdate(a *agent.Agent, w io.Writer) error {
	if err := a.SaveConfig(); err != nil {
		fmt.Fprintf(w, "config applied in memory, but could not save to %s: %v\n", a.SaveConfigPath(), err)
		return err
	}
	return nil
}
