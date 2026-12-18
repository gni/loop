package render

import (
	"fmt"
	"io"
	"strings"

	"loop/pkg/agent"
	"loop/pkg/config"
	"loop/pkg/db"
	"loop/pkg/ui/render/markdown"
	"loop/pkg/ui/style"
)

func formatUsageCount(n int, estimated bool) string {
	if estimated {
		return fmt.Sprintf("~%d", n)
	}
	return fmt.Sprintf("%d", n)
}

func RenderStats(w io.Writer, a *agent.Agent, msgs []db.Message, theme style.UITheme) {
	titleStyle := style.NewStyle().Foreground(theme.Secondary).Bold(true)
	valueStyle := style.NewStyle().Foreground(theme.Text)
	mutedStyle := style.NewStyle().Foreground(theme.TextMuted)

	printUsageHeader(w, theme)

	currency := "$"
	var summary agent.SessionUsageSummary
	var tr *agent.TimingRecorder
	if a != nil {
		live := a.LiveSettings()
		currency = live.Currency
		summary = a.SummarizeSessionUsage(msgs)
		tr = a.Timing
	}

	fmt.Fprintf(w, "  %s:\n", titleStyle.Render("Session Usage & Cost"))
	fmt.Fprintf(w, "    Input Tokens:       %s\n", valueStyle.Render(formatUsageCount(summary.Input, summary.Estimated)))
	fmt.Fprintf(w, "    Output Tokens:      %s\n", valueStyle.Render(formatUsageCount(summary.Output, summary.Estimated)))
	if summary.CacheRead > 0 || summary.CacheWrite > 0 {
		fmt.Fprintf(w, "    Cache Read/Write:   %s\n", valueStyle.Render(fmt.Sprintf("%s / %d", formatUsageCount(summary.CacheRead, summary.Estimated), summary.CacheWrite)))
	}
	fmt.Fprintf(w, "    Total Tokens:       %s\n", valueStyle.Render(formatUsageCount(summary.Input+summary.Output, summary.Estimated)))
	if summary.CostKnown {
		costVal := config.FormatMoney(currency, summary.Cost, 4)
		if summary.Estimated {
			costVal = "~" + costVal
		}
		rendered := style.NewStyle().Foreground(theme.Primary).Bold(true).Render(costVal)
		if summary.Estimated {
			rendered += " " + mutedStyle.Render("(estimated: server did not report usage)")
		}
		fmt.Fprintf(w, "    Total Cost (Est):   %s\n\n", rendered)
	} else {
		fmt.Fprintf(w, "    Total Cost (Est):   %s\n\n", mutedStyle.Render("not priced (run /price or /model price to set per-1M rates)"))
	}

	if len(summary.Breakdown) > 0 {
		fmt.Fprintf(w, "  %s:\n", titleStyle.Render("Breakdown By Model"))
		for _, e := range summary.Breakdown {
			key := style.TruncateCells(SanitizeTerminalText(e.Key), 28)
			costStr := mutedStyle.Render("  unpriced")
			if e.CostKnown {
				costStr = config.FormatMoney(currency, e.Cost, 4)
				if e.Estimated {
					costStr = "~" + costStr
				}
			}
			line := fmt.Sprintf("    %s  %-10s  in:%s  out:%s",
				padRightCells(key, 28),
				costStr,
				formatUsageCount(e.Input, e.Estimated),
				formatUsageCount(e.Output, e.Estimated),
			)
			if e.CacheRead > 0 {
				line += fmt.Sprintf("  cache:%s", formatUsageCount(e.CacheRead, e.Estimated))
			}
			if e.RateLabel != "" {
				line += "  " + mutedStyle.Render("["+e.RateLabel+"]")
			}
			fmt.Fprintln(w, line)
		}
	}

	if tr != nil {
		fmt.Fprintf(w, "\n  %s:\n", titleStyle.Render("Timings"))
		for _, ns := range []string{"llm", "tool", "compaction"} {
			fmt.Fprintf(w, "    %-10s %dms\n", ns, tr.TotalMs(ns))
		}
	}

	printUsageFooter(w, theme)
}

func usageBoxInnerWidth(w io.Writer) int {
	return max(1, min(markdown.RenderWidth(w)-3, 99))
}

func printUsageHeader(w io.Writer, theme style.UITheme) {
	borderStyle := style.NewStyle().Foreground(theme.Border)
	headerStyle := style.NewStyle().Foreground(theme.Primary).Bold(true)
	inner := usageBoxInnerWidth(w)
	hline := strings.Repeat("─", inner)
	title := style.TruncateCells("TOKEN UTILIZATION & COST STATS", max(1, inner-4))
	vbar := borderStyle.Render("│")
	titleLine := vbar + "  " + headerStyle.Render(title) + strings.Repeat(" ", max(0, inner-2-style.CellWidth(title))) + vbar
	fmt.Fprintln(w, borderStyle.Render("╭"+hline+"╮"))
	fmt.Fprintln(w, titleLine)
	fmt.Fprintln(w, borderStyle.Render("├"+hline+"┤"))
}

func printUsageFooter(w io.Writer, theme style.UITheme) {
	borderStyle := style.NewStyle().Foreground(theme.Border)
	inner := usageBoxInnerWidth(w)
	fmt.Fprintln(w, borderStyle.Render("╰"+strings.Repeat("─", inner)+"╯"))
}
