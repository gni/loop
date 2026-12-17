package render

import (
	"fmt"
	"io"
	"sort"
	"strings"

	"loop/pkg/agent"
	"loop/pkg/config"
	"loop/pkg/db"
	"loop/pkg/domain/message"
	"loop/pkg/domain/model"
	"loop/pkg/ui/render/markdown"
	"loop/pkg/ui/style"
)

type UsageTotals struct {
	Input      int     `json:"input"`
	Output     int     `json:"output"`
	CacheRead  int     `json:"cacheRead"`
	CacheWrite int     `json:"cacheWrite"`
	Cost       float64 `json:"cost"`
	CostKnown  bool    `json:"-"`
}

type PricingLookup func(providerName, modelID string) *model.Pricing

func AddUsageToTotals(t *UsageTotals, m message.Message, defaultModel string, lookup PricingLookup) {
	inTok, outTok, crTok, cwTok := m.PromptTokens, m.CompletionTokens, m.CacheReadTokens, m.CacheWriteTokens
	var recordedCost *float64
	if m.Usage != nil {
		inTok, outTok, crTok, cwTok = m.Usage.Input, m.Usage.Output, m.Usage.CacheRead, m.Usage.CacheWrite
		recordedCost = m.Usage.Cost
	}
	if recordedCost == nil {
		recordedCost = m.Cost
	}
	t.Input += inTok
	t.Output += outTok
	t.CacheRead += crTok
	t.CacheWrite += cwTok
	if recordedCost != nil {
		t.Cost += *recordedCost
		t.CostKnown = true
		return
	}
	if lookup != nil && inTok+outTok+crTok+cwTok > 0 {
		modelID := m.Model
		if modelID == "" && m.Role == "assistant" {
			modelID = m.Name
		}
		if modelID == "" {
			modelID = defaultModel
		}
		if p := lookup(m.Provider, modelID); p != nil {
			if c := p.Cost(inTok, outTok, crTok, cwTok); c != nil {
				t.Cost += *c
				t.CostKnown = true
			}
		}
	}
}

type UsageCostBreakdownEntry struct {
	Key        string
	Cost       float64
	CostKnown  bool
	Input      int
	Output     int
	CacheRead  int
	CacheWrite int
	Tokens     int
	RateLabel  string
}

type usageBucketKey struct {
	provider string
	model    string
	subagent bool
}

func GetUsageCostBreakdown(
	messages []db.Message,
	subagentRuns []agent.SubagentRunRecord,
	defaultModel string,
	lookup PricingLookup,
) []UsageCostBreakdownEntry {
	totals := map[usageBucketKey]*UsageTotals{}
	providersByModel := map[string]map[string]bool{}
	recordProvider := func(mod, prov string) {
		if prov == "" || mod == "" {
			return
		}
		if providersByModel[mod] == nil {
			providersByModel[mod] = make(map[string]bool)
		}
		providersByModel[mod][prov] = true
	}

	for _, m := range messages {
		var key usageBucketKey
		switch m.Role {
		case "assistant":
			mod := m.Model
			if mod == "" {
				mod = m.Name
			}
			if mod == "" {
				mod = defaultModel
			}
			if mod == "" {
				mod = "unknown"
			}
			key = usageBucketKey{provider: m.Provider, model: mod}
			recordProvider(mod, m.Provider)
		case "tool", "toolResult", "system":
			if m.Usage == nil && m.PromptTokens+m.CompletionTokens+m.CacheReadTokens+m.CacheWriteTokens == 0 {
				continue
			}
			key = usageBucketKey{model: "Tools/summaries"}
		default:
			continue
		}
		t := totals[key]
		if t == nil {
			t = &UsageTotals{}
			totals[key] = t
		}
		AddUsageToTotals(t, m, defaultModel, lookup)
	}

	for _, r := range subagentRuns {
		if r.PromptTokens+r.CompletionTokens == 0 && r.Cost == 0 {
			continue
		}
		mod := r.Model
		if mod == "" {
			mod = defaultModel
		}
		if mod == "" {
			mod = "unknown"
		}
		key := usageBucketKey{provider: r.Provider, model: mod, subagent: true}
		recordProvider(mod, r.Provider)
		t := totals[key]
		if t == nil {
			t = &UsageTotals{}
			totals[key] = t
		}
		t.Input += r.PromptTokens
		t.Output += r.CompletionTokens
		t.CacheRead += r.CacheReadTokens
		t.CacheWrite += r.CacheWriteTokens
		if r.Cost > 0 {
			t.Cost += r.Cost
			t.CostKnown = true
		} else if lookup != nil {
			if p := lookup(r.Provider, mod); p != nil {
				if c := p.Cost(r.PromptTokens, r.CompletionTokens, r.CacheReadTokens, r.CacheWriteTokens); c != nil {
					t.Cost += *c
					t.CostKnown = true
				}
			}
		}
	}

	out := make([]UsageCostBreakdownEntry, 0, len(totals))
	for key, t := range totals {
		totalTok := t.Input + t.Output
		if t.Cost == 0 && totalTok == 0 {
			continue
		}
		label := key.model
		if key.provider != "" && len(providersByModel[key.model]) > 1 {
			label = key.provider + ":" + key.model
		} else if key.provider != "" && key.subagent {
			label = key.provider + ":" + key.model
		}
		if key.subagent {
			label += " (sub)"
		}
		rateLabel := ""
		if lookup != nil && key.model != "Tools/summaries" {
			if p := lookup(key.provider, key.model); p != nil {
				rateLabel = config.FormatPricingSummary(*p)
			}
		}
		out = append(out, UsageCostBreakdownEntry{
			Key:        label,
			Cost:       t.Cost,
			CostKnown:  t.CostKnown,
			Input:      t.Input,
			Output:     t.Output,
			CacheRead:  t.CacheRead,
			CacheWrite: t.CacheWrite,
			Tokens:     totalTok,
			RateLabel:  rateLabel,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Cost != out[j].Cost {
			return out[i].Cost > out[j].Cost
		}
		return out[i].Tokens > out[j].Tokens
	})
	return out
}

func RenderStats(w io.Writer, a *agent.Agent, msgs []db.Message, theme style.UITheme) {
	titleStyle := style.NewStyle().Foreground(theme.Secondary).Bold(true)
	valueStyle := style.NewStyle().Foreground(theme.Text)
	mutedStyle := style.NewStyle().Foreground(theme.TextMuted)

	printUsageHeader(w, theme)

	defaultModel := ""
	var subRuns []agent.SubagentRunRecord
	var lookup PricingLookup
	var tr *agent.TimingRecorder
	if a != nil {
		live := a.LiveSettings()
		defaultModel = live.Model
		subRuns = a.SubagentRuns()
		lookup = a.PricingForModel
		tr = a.Timing
	}

	breakdown := GetUsageCostBreakdown(msgs, subRuns, defaultModel, lookup)
	var totalIn, totalOut, totalCacheRead, totalCacheWrite int
	totalCost := 0.0
	anyCostKnown := false
	for _, e := range breakdown {
		totalIn += e.Input
		totalOut += e.Output
		totalCacheRead += e.CacheRead
		totalCacheWrite += e.CacheWrite
		totalCost += e.Cost
		if e.CostKnown {
			anyCostKnown = true
		}
	}

	fmt.Fprintf(w, "  %s:\n", titleStyle.Render("Session Usage & Cost"))
	fmt.Fprintf(w, "    Input Tokens:       %s\n", valueStyle.Render(fmt.Sprintf("%d", totalIn)))
	fmt.Fprintf(w, "    Output Tokens:      %s\n", valueStyle.Render(fmt.Sprintf("%d", totalOut)))
	if totalCacheRead > 0 || totalCacheWrite > 0 {
		fmt.Fprintf(w, "    Cache Read/Write:   %s\n", valueStyle.Render(fmt.Sprintf("%d / %d", totalCacheRead, totalCacheWrite)))
	}
	fmt.Fprintf(w, "    Total Tokens:       %s\n", valueStyle.Render(fmt.Sprintf("%d", totalIn+totalOut)))
	if anyCostKnown {
		fmt.Fprintf(w, "    Total Cost (Est):   %s\n\n", style.NewStyle().Foreground(theme.Primary).Bold(true).Render(fmt.Sprintf("$%.4f", totalCost)))
	} else {
		fmt.Fprintf(w, "    Total Cost (Est):   %s\n\n", mutedStyle.Render("not priced (run /model price or /price to set USD/1M rates)"))
	}

	if len(breakdown) > 0 {
		fmt.Fprintf(w, "  %s:\n", titleStyle.Render("Breakdown By Model"))
		for _, e := range breakdown {
			key := style.TruncateCells(SanitizeTerminalText(e.Key), 28)
			costStr := mutedStyle.Render("  unpriced")
			if e.CostKnown {
				costStr = fmt.Sprintf("$%.4f", e.Cost)
			}
			line := fmt.Sprintf("    %s  %-10s  in:%d  out:%d", padRightCells(key, 28), costStr, e.Input, e.Output)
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
