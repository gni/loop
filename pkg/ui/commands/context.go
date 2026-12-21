package commands

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/gni/loop/pkg/agent"
	"github.com/gni/loop/pkg/db"
	"github.com/gni/loop/pkg/ui/interceptor"
	"github.com/gni/loop/pkg/ui/style"
)

func handleContextCommand(
	a *agent.Agent,
	parts []string,
	messages *[]db.Message,
	theme *style.UITheme,
	w io.Writer,
	kiReader *interceptor.KeyInterceptorReader,
	calcHistoryTokens func() (int, int, bool),
) {
	pTok, _, _ := calcHistoryTokens()
	effLimit := a.GetEffectiveContextLimit(pTok)
	serverLimit := a.DetectedContextLimit()
	if serverLimit == 0 {
		if p, ok := a.LLMProvider.(*agent.OpenAICompatibleProvider); ok && !p.ThinkingProbeChecked() {
			p.ProbeServerCapabilities(commandContext(a, kiReader))
			serverLimit = a.DetectedContextLimit()
			effLimit = a.GetEffectiveContextLimit(pTok)
		}
	}
	ceilingLimit := a.GetContextCeiling()

	if len(parts) == 1 {
		cfg, cfgErr := a.Configuration()
		if cfgErr != nil {
			fmt.Fprintln(w, cfgErr)
			return
		}
		headerStyle := style.NewStyle().Foreground(theme.Primary).Bold(true)
		titleStyle := style.NewStyle().Foreground(theme.Highlight).Bold(true)
		valueStyle := style.NewStyle().Foreground(theme.Text)

		fmt.Fprintln(w, headerStyle.Render("╭───────────────────────────────────────────────────────────────────────────────────────────────────╮"))
		fmt.Fprintln(w, headerStyle.Render("│  CONTEXT WINDOW & ADAPTIVE SIZING CONFIGURATION                                                   │"))
		fmt.Fprintln(w, headerStyle.Render("├───────────────────────────────────────────────────────────────────────────────────────────────────┤"))
		fmt.Fprintf(w, "  %s:\n", titleStyle.Render("Context Status"))
		compactionLimit := a.CompactionLimit(ceilingLimit)
		thresholdPct := int(a.CompressionThreshold()*100.0 + 0.5)
		fmt.Fprintf(w, "    Current Prompt Tokens:  %s\n", valueStyle.Render(fmt.Sprintf("%d", pTok)))
		fmt.Fprintf(w, "    Auto-Compaction Limit:  %s tokens (%d%% threshold)\n", valueStyle.Render(fmt.Sprintf("%d", compactionLimit)), thresholdPct)
		fmt.Fprintf(w, "    Effective Active Tier:  %s tokens\n", valueStyle.Render(fmt.Sprintf("%d", effLimit)))
		fmt.Fprintf(w, "    Effective Ceiling:      %s tokens\n", valueStyle.Render(fmt.Sprintf("%d", ceilingLimit)))
		fmt.Fprintf(w, "    Configured Ceiling:     %s tokens\n", valueStyle.Render(fmt.Sprintf("%d", cfg.ContextWindowLimit)))
		if serverLimit > 0 {
			fmt.Fprintf(w, "    Server Detected Limit:  %s tokens\n", valueStyle.Render(fmt.Sprintf("%d", serverLimit)))
		}
		autoStr := "disabled"
		if cfg.AutoAdaptContext {
			autoStr = "enabled"
		}
		fmt.Fprintf(w, "    Auto-Adaptation:        %s\n", valueStyle.Render(autoStr))
		fmt.Fprintf(w, "    Minimum Window:         %s tokens\n", valueStyle.Render(fmt.Sprintf("%d", cfg.MinContextWindow)))
		fmt.Fprintln(w, headerStyle.Render("├───────────────────────────────────────────────────────────────────────────────────────────────────┤"))
		fmt.Fprintln(w, "  Commands:")
		fmt.Fprintln(w, "    /context auto            - enable dynamic context tier scaling")
		fmt.Fprintln(w, "    /context off             - disable dynamic tier scaling")
		fmt.Fprintln(w, "    /context <limit>         - set context ceiling (e.g. 8192, 16384, 32768)")
		fmt.Fprintln(w, headerStyle.Render("╰───────────────────────────────────────────────────────────────────────────────────────────────────╯"))
		return
	}

	next, err := a.Configuration()
	if err != nil {
		fmt.Fprintln(w, err)
		return
	}
	applyContext := func() bool {
		if err := a.UpdateConfig(next); err != nil {
			fmt.Fprintf(w, "context update: %v\n", err)
			if !agent.ConfigApplied(err) {
				return false
			}
		}
		saveConfigUpdate(a, w)
		syncCommandStatus(a, messages, *theme, os.Stderr, kiReader, calcHistoryTokens, true)
		return true
	}

	switch strings.ToLower(parts[1]) {
	case "auto", "on", "enable", "off", "disable":
		arg := strings.ToLower(parts[1])
		enable := arg == "auto" || arg == "on" || arg == "enable"
		next.AutoAdaptContext = enable
		if enable {
			p := strings.ToLower(strings.TrimSpace(next.ContextProfile))
			if p == "8k" || p == "local-8k" {
				next.ContextProfile = ""
			}
		}
		if !applyContext() {
			return
		}
		newLimit := a.GetEffectiveContextLimit(pTok)
		newCeiling := a.GetContextCeiling()
		if enable {
			fmt.Fprintf(w, "context auto-adaptation enabled (active tier: %d tokens, ceiling: %d tokens).\n", newLimit, newCeiling)
		} else {
			fmt.Fprintf(w, "context auto-adaptation disabled (ceiling: %d tokens).\n", newLimit)
		}

	default:
		newLimit, err := strconv.Atoi(parts[1])
		if err != nil || newLimit <= 0 {
			fmt.Fprintf(w, "Invalid context limit value: %v (must be positive integer or 'auto')\n", parts[1])
			return
		}
		next.ContextWindowLimit = newLimit
		if newLimit <= next.MinContextWindow {
			next.AutoAdaptContext = false
		}
		if !applyContext() {
			return
		}
		activeLimit := a.GetEffectiveContextLimit(pTok)
		fmt.Fprintf(w, "context window limit set to %d tokens (active limit: %d tokens, ceiling: %d tokens).\n", newLimit, activeLimit, a.GetContextCeiling())
	}
}
