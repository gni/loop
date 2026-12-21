package render

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gni/loop/pkg/agent"
	"github.com/gni/loop/pkg/config"
	"github.com/gni/loop/pkg/db"
	domaintool "github.com/gni/loop/pkg/domain/tool"
	"github.com/gni/loop/pkg/ui/render/markdown"
	"github.com/gni/loop/pkg/ui/style"
)

func formatUsageCount(n int, estimated bool) string {
	if estimated {
		return fmt.Sprintf("~%d", n)
	}
	return fmt.Sprintf("%d", n)
}

func formatCompactTokens(n int) string {
	if n >= 1_000_000 {
		return fmt.Sprintf("%.2fM", float64(n)/1_000_000.0)
	}
	if n >= 1000 {
		return fmt.Sprintf("%.1fk", float64(n)/1000.0)
	}
	return fmt.Sprintf("%d", n)
}

func formatTimingDuration(ms int64) string {
	if ms <= 0 {
		return "0s"
	}
	d := time.Duration(ms) * time.Millisecond
	if ms < 1000 {
		return fmt.Sprintf("%dms", ms)
	}
	return fmt.Sprintf("%s (%dms)", style.FormatElapsedDuration(d, false), ms)
}

func renderMeterBar(used, total, cells int, fill, empty style.Style) string {
	if cells <= 0 {
		return ""
	}
	filled := 0
	if total > 0 && used > 0 {
		filled = min(cells, max(1, int(float64(used)*float64(cells)/float64(total)+0.5)))
	}
	return fill.Render(strings.Repeat("▰", filled)) + empty.Render(strings.Repeat("▱", cells-filled))
}

func shortID(id string) string {
	id = strings.TrimSpace(id)
	if len(id) > 8 {
		return style.TruncateRunes(id, 8)
	}
	return id
}

type toolUsageStat struct {
	name string
	main int
	sub  int
	errs int
}

type toolRollup struct {
	items      []toolUsageStat
	mainCalls  int
	mainErrs   int
	subCalls   int
	subErrs    int
	userTurns  int
	asstTurns  int
	errorTurns int
}

func collectToolRollup(msgs []db.Message, subRuns []agent.SubagentRunRecord, activeByID map[string]agent.ActiveSubagentInfo) toolRollup {
	byName := make(map[string]*toolUsageStat)
	get := func(raw string) *toolUsageStat {
		name := domaintool.NormalizeName(raw)
		if name == "" {
			name = "unknown"
		}
		st := byName[name]
		if st == nil {
			st = &toolUsageStat{name: name}
			byName[name] = st
		}
		return st
	}

	var r toolRollup
	accumulate := func(list []db.Message, isSub bool) {
		callNames := make(map[string]string)
		for _, m := range list {
			switch m.Role {
			case "user":
				if !isSub && !m.IsContextSummary() && !m.IsManualSlashCommand() {
					r.userTurns++
				}
			case "assistant":
				if !isSub {
					r.asstTurns++
				}
				for _, tc := range m.ToolCalls {
					st := get(tc.Function.Name)
					if isSub {
						st.sub++
						r.subCalls++
					} else {
						st.main++
						r.mainCalls++
					}
					if tc.ID != "" {
						callNames[tc.ID] = st.name
					}
				}
			case "tool":
				if m.IsError {
					name := m.Name
					if mapped := callNames[m.ToolCallID]; mapped != "" {
						name = mapped
					}
					get(name).errs++
					if isSub {
						r.subErrs++
					} else {
						r.mainErrs++
					}
				}
			case "error":
				if !isSub {
					r.errorTurns++
				}
			}
		}
	}

	accumulate(msgs, false)
	for _, run := range subRuns {
		if len(run.Transcript) > 0 {
			accumulate(run.Transcript, true)
			continue
		}
		calls, errs := run.ToolCalls, run.ToolErrors
		if info, ok := activeByID[run.ID]; ok {
			if info.ToolCalls > calls {
				calls = info.ToolCalls
			}
			if info.ToolErrors > errs {
				errs = info.ToolErrors
			}
		}
		r.subCalls += calls
		r.subErrs += errs
	}

	r.items = make([]toolUsageStat, 0, len(byName))
	for _, st := range byName {
		r.items = append(r.items, *st)
	}
	slices.SortFunc(r.items, func(a, b toolUsageStat) int {
		ta, tb := a.main+a.sub, b.main+b.sub
		if c := cmp.Compare(tb, ta); c != 0 {
			return c
		}
		return cmp.Compare(a.name, b.name)
	})
	return r
}

type cachedSessionsSnapshot struct {
	fetchedAt time.Time
	sessions  []db.SessionInfo
	totalMsgs int
	totalTok  int
	ok        bool
}

var (
	statsSessionsMu    sync.Mutex
	statsSessionsCache cachedSessionsSnapshot
)

// RefreshStatsSessions refreshes the cached saved-sessions summary on demand
// (e.g. when opening /stats) so 500ms redraw ticks never poll disk.
func RefreshStatsSessions() {
	ctx, cancel := context.WithTimeout(context.Background(), 350*time.Millisecond)
	defer cancel()
	sessions, err := db.GetSessionsContext(ctx)
	snap := cachedSessionsSnapshot{fetchedAt: time.Now()}
	if err == nil {
		snap.ok = true
		snap.sessions = sessions
		for _, s := range sessions {
			snap.totalMsgs += s.MsgCount
			snap.totalTok += s.TotalTokens
		}
	}
	statsSessionsMu.Lock()
	statsSessionsCache = snap
	statsSessionsMu.Unlock()
}

func loadStatsSessionsSnapshot() cachedSessionsSnapshot {
	statsSessionsMu.Lock()
	snap := statsSessionsCache
	statsSessionsMu.Unlock()
	if !snap.fetchedAt.IsZero() && time.Since(snap.fetchedAt) < 60*time.Second {
		return snap
	}
	RefreshStatsSessions()
	statsSessionsMu.Lock()
	defer statsSessionsMu.Unlock()
	return statsSessionsCache
}

func RenderStats(w io.Writer, a *agent.Agent, msgs []db.Message, theme style.UITheme) {
	titleStyle := style.NewStyle().Foreground(theme.Secondary).Bold(true)
	primaryStyle := style.NewStyle().Foreground(theme.Primary).Bold(true)
	valueStyle := style.NewStyle().Foreground(theme.Text)
	mutedStyle := style.NewStyle().Foreground(theme.TextMuted)
	okStyle := style.NewStyle().Foreground(theme.Success)
	errStyle := style.NewStyle().Foreground(theme.Error)
	warnStyle := style.NewStyle().Foreground(theme.Highlight)
	barFill := style.NewStyle().Foreground(theme.Primary)
	barEmpty := style.NewStyle().Foreground(theme.Border)
	subBarFill := style.NewStyle().Foreground(theme.Secondary)

	printUsageHeader(w, theme)

	currency := "$"
	var summary agent.SessionUsageSummary
	var tr *agent.TimingRecorder
	var subRuns []agent.SubagentRunRecord
	var activeSubs []agent.ActiveSubagentInfo
	activeByID := make(map[string]agent.ActiveSubagentInfo)
	modelLabel, effort, subMode, activeProfile, sessionID := "", "", "", "default", ""
	bgTasks, pTok, statusLimit := 0, 0, 0

	if a != nil {
		live := a.LiveSettings()
		currency = live.Currency
		modelLabel = live.Model
		effort = live.ReasoningEffort
		sessionID = a.ActiveSessionID()
		if cfg, err := a.Configuration(); err == nil && cfg != nil {
			if cfg.ActiveProvider != "" && modelLabel != "" {
				modelLabel = cfg.ActiveProvider + ":" + modelLabel
			}
			subMode = cfg.Subagents.ExecutionMode
			if cfg.Subagents.ActiveProfile != "" {
				activeProfile = cfg.Subagents.ActiveProfile
			}
		}
		summary = a.SummarizeSessionUsage(msgs)
		tr = a.Timing
		subRuns = a.SubagentRuns()
		activeSubs = a.ActiveSubagents()
		for _, info := range activeSubs {
			activeByID[info.ID] = info
		}
		bgTasks = a.CountActiveTasks()
		pTok, _, _ = a.GetGlobalTokenUsage(msgs, nil)
		statusLimit = a.GetStatusContextLimit(pTok)
	}

	var subIn, subOut, subCacheRead, subCacheWrite int
	var subCost float64
	subEst := false
	subCompleted, subFailed := 0, 0
	for _, r := range subRuns {
		switch r.Status {
		case "completed":
			subCompleted++
		case "failed", "cancelled":
			subFailed++
		}
		in, out := r.PromptTokens, r.CompletionTokens
		if in+out == 0 {
			if info, ok := activeByID[r.ID]; ok && info.TokensUsed > 0 {
				in = info.TokensUsed
			} else if r.TokensUsed > 0 {
				in = r.TokensUsed
			}
		}
		subIn += in
		subOut += out
		subCacheRead += r.CacheReadTokens
		subCacheWrite += r.CacheWriteTokens
		subCost += r.Cost
		if r.Estimated {
			subEst = true
		}
	}

	rollup := collectToolRollup(msgs, subRuns, activeByID)
	totalCalls := rollup.mainCalls + rollup.subCalls
	totalErrs := rollup.mainErrs + rollup.subErrs
	totalTok := summary.Input + summary.Output
	mainIn := max(0, summary.Input-subIn)
	mainOut := max(0, summary.Output-subOut)
	mainTok := mainIn + mainOut
	subTok := subIn + subOut
	mainCost := max(0.0, summary.Cost-subCost)

	sessSnap := loadStatsSessionsSnapshot()
	inner := usageBoxInnerWidth(w)
	divider := style.NewStyle().Foreground(theme.Border).Render("  " + strings.Repeat("─", max(10, inner-4)))

	// 1. Session & Context overview
	fmt.Fprintf(w, "  %s\n", titleStyle.Render("Overview"))
	sessText := "(ephemeral)"
	if sessionID != "" {
		sessText = shortID(sessionID)
		for _, s := range sessSnap.sessions {
			if s.SessionID == sessionID && strings.TrimSpace(s.Name) != "" {
				sessText += " (" + SanitizeTerminalText(strings.TrimSpace(s.Name)) + ")"
				break
			}
		}
	}
	fmt.Fprintf(w, "    Session / Agent:    %s  ·  profile: %s\n", valueStyle.Render(sessText), primaryStyle.Render(SanitizeTerminalText(activeProfile)))
	if modelLabel != "" {
		meta := SanitizeTerminalText(modelLabel)
		if effort != "" {
			meta += "  ·  effort: " + effort
		}
		if subMode != "" {
			meta += "  ·  subagents: " + subMode
		}
		fmt.Fprintf(w, "    Model / Modes:      %s\n", valueStyle.Render(meta))
	}
	if statusLimit > 0 {
		pct := float64(pTok) * 100.0 / float64(statusLimit)
		meter := renderMeterBar(pTok, statusLimit, 12, barFill, barEmpty)
		fmt.Fprintf(w, "    Context Window:     %s %s\n", meter, valueStyle.Render(fmt.Sprintf("%s / %s (%.0f%%)", formatCompactTokens(pTok), formatCompactTokens(statusLimit), pct)))
	}
	fmt.Fprintf(w, "    Activity:           %s\n", valueStyle.Render(fmt.Sprintf(
		"%d msgs (%d user · %d asst)  ·  %d tool call(s) (%d err)  ·  %d bg task(s)",
		len(msgs), rollup.userTurns, rollup.asstTurns, totalCalls, totalErrs, bgTasks,
	)))
	if rollup.errorTurns > 0 {
		fmt.Fprintf(w, "    Error Events:       %s\n", errStyle.Render(fmt.Sprintf("%d turn error(s)", rollup.errorTurns)))
	}
	fmt.Fprintln(w, divider)

	// 2. Totals + Main vs Subagents comparison
	fmt.Fprintf(w, "  %s\n", titleStyle.Render("Totals (All Agents)"))
	inLine := formatUsageCount(summary.Input, summary.Estimated)
	if summary.Input > 0 && summary.CacheRead > 0 {
		hitPct := min(100.0, float64(summary.CacheRead)*100.0/float64(summary.Input))
		inLine += "  " + mutedStyle.Render(fmt.Sprintf("(cache hit: %.1f%%)", hitPct))
	}
	fmt.Fprintf(w, "    Input / Output:     %s  /  %s\n", valueStyle.Render(inLine), valueStyle.Render(formatUsageCount(summary.Output, summary.Estimated)))
	if summary.CacheRead > 0 || summary.CacheWrite > 0 {
		fmt.Fprintf(w, "    Cache Read/Write:   %s / %d\n", valueStyle.Render(formatUsageCount(summary.CacheRead, summary.Estimated)), summary.CacheWrite)
	}
	fmt.Fprintf(w, "    Total Tokens:       %s\n", primaryStyle.Render(formatUsageCount(totalTok, summary.Estimated)))
	if summary.CostKnown {
		costVal := config.FormatMoney(currency, summary.Cost, 4)
		if summary.Estimated {
			costVal = "~" + costVal
		}
		rendered := primaryStyle.Render(costVal)
		if summary.Estimated {
			rendered += " " + mutedStyle.Render("(estimated: server did not report usage)")
		}
		fmt.Fprintf(w, "    Total Cost (Est):   %s\n", rendered)
	} else {
		fmt.Fprintf(w, "    Total Cost (Est):   %s\n", mutedStyle.Render("not priced (run /price to set per-1M rates)"))
	}

	fmt.Fprintln(w)
	fmt.Fprintf(w, "  %s\n", titleStyle.Render("Main Agent vs All Subagents"))
	mainShare := 0.0
	subShare := 0.0
	if totalTok > 0 {
		mainShare = float64(mainTok) * 100.0 / float64(totalTok)
		subShare = float64(subTok) * 100.0 / float64(totalTok)
	}
	mainCostStr := mutedStyle.Render("unpriced")
	subCostStr := mutedStyle.Render("unpriced")
	if summary.CostKnown {
		mainCostStr = config.FormatMoney(currency, mainCost, 4)
		subCostStr = config.FormatMoney(currency, subCost, 4)
		if subEst {
			subCostStr = "~" + subCostStr
		}
	}
	fmt.Fprintf(w, "    Main Agent  %s %5.1f%%  %s tok  %s  tools:%d",
		renderMeterBar(mainTok, max(1, totalTok), 10, barFill, barEmpty),
		mainShare,
		padRightCells(formatCompactTokens(mainTok), 7),
		padRightCells(mainCostStr, 10),
		rollup.mainCalls,
	)
	if rollup.mainErrs > 0 {
		fmt.Fprintf(w, " %s", errStyle.Render(fmt.Sprintf("(%d err)", rollup.mainErrs)))
	}
	fmt.Fprintln(w)

	fmt.Fprintf(w, "    Subagents   %s %5.1f%%  %s tok  %s  tools:%d",
		renderMeterBar(subTok, max(1, totalTok), 10, subBarFill, barEmpty),
		subShare,
		padRightCells(formatCompactTokens(subTok), 7),
		padRightCells(subCostStr, 10),
		rollup.subCalls,
	)
	if rollup.subErrs > 0 {
		fmt.Fprintf(w, " %s", errStyle.Render(fmt.Sprintf("(%d err)", rollup.subErrs)))
	}
	if len(subRuns) > 0 {
		fmt.Fprintf(w, "  %s", mutedStyle.Render(fmt.Sprintf("runs:%d (%d live · %d ok · %d fail)", len(subRuns), len(activeSubs), subCompleted, subFailed)))
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, divider)

	// 3. Per-subagent detailed table
	if len(subRuns) > 0 {
		header := fmt.Sprintf("Subagents (%d run(s) · %d active · %d ok · %d failed)", len(subRuns), len(activeSubs), subCompleted, subFailed)
		fmt.Fprintf(w, "  %s\n", titleStyle.Render(header))
		const maxShown = 15
		start := 0
		if len(subRuns) > maxShown {
			start = len(subRuns) - maxShown
			fmt.Fprintf(w, "    %s\n", mutedStyle.Render(fmt.Sprintf("… %d earlier run(s) omitted (use /agent runs)", start)))
		}
		for _, r := range subRuns[start:] {
			status := r.Status
			step, maxSteps := r.Step, r.MaxSteps
			used, maxTok := r.TokensUsed, r.MaxTokens
			calls, errs := r.ToolCalls, r.ToolErrors
			curTool := r.CurrentTool
			dur := r.Duration
			if info, ok := activeByID[r.ID]; ok {
				status = info.Status
				step = max(step, info.Step)
				if info.MaxSteps > 0 {
					maxSteps = info.MaxSteps
				}
				used = max(used, info.TokensUsed)
				if info.MaxTokens > 0 {
					maxTok = info.MaxTokens
				}
				calls = max(calls, info.ToolCalls)
				errs = max(errs, info.ToolErrors)
				curTool = info.CurrentTool
				dur = time.Since(info.StartedAt)
			}
			if used == 0 && r.PromptTokens+r.CompletionTokens > 0 {
				used = r.PromptTokens + r.CompletionTokens
			}
			statusStyled := mutedStyle.Render(fmt.Sprintf("%-9s", status))
			switch status {
			case "completed":
				statusStyled = okStyle.Render(fmt.Sprintf("%-9s", status))
			case "failed", "cancelled":
				statusStyled = errStyle.Render(fmt.Sprintf("%-9s", status))
			case "running", "queued":
				statusStyled = warnStyle.Render(fmt.Sprintf("%-9s", status))
			}
			stepStr := fmt.Sprintf("s%d", max(0, step))
			if maxSteps > 0 {
				stepStr = fmt.Sprintf("s%d/%d", max(0, step), maxSteps)
			}
			tokStr := fmt.Sprintf("~%s", formatCompactTokens(used))
			if maxTok > 0 {
				tokStr += "/" + formatCompactTokens(maxTok)
			}
			toolStr := fmt.Sprintf("t:%d", calls)
			if errs > 0 {
				toolStr += fmt.Sprintf("!%d", errs)
			}
			line := fmt.Sprintf("    %-6s %s  %-7s %s %-6s %-6s %s",
				style.TruncateCells(SanitizeTerminalText(r.ID), 6),
				padRightCells(style.TruncateCells(SanitizeTerminalText(r.Name), 15), 15),
				style.TruncateCells(SanitizeTerminalText(r.TaskKind), 7),
				statusStyled,
				stepStr,
				toolStr,
				padRightCells(tokStr, 13),
			)
			if r.Cost > 0 {
				line += " " + padRightCells(config.FormatMoney(currency, r.Cost, 4), 8)
			}
			if dur > 0 {
				line += " " + mutedStyle.Render(style.FormatElapsedDuration(dur.Round(100*time.Millisecond), false))
			}
			if curTool != "" && (status == "running" || status == "queued") {
				line += " " + mutedStyle.Render(style.TruncateCells(SanitizeTerminalText(curTool), 16))
			}
			fmt.Fprintln(w, line)
		}
		fmt.Fprintln(w, divider)
	}

	// 4. Tools breakdown
	if len(rollup.items) > 0 {
		fmt.Fprintf(w, "  %s\n", titleStyle.Render(fmt.Sprintf("Tools Called (%d total · main:%d · sub:%d · err:%d)", totalCalls, rollup.mainCalls, rollup.subCalls, totalErrs)))
		maxCount := rollup.items[0].main + rollup.items[0].sub
		limit := min(len(rollup.items), 12)
		for _, st := range rollup.items[:limit] {
			tot := st.main + st.sub
			line := fmt.Sprintf("    %s %s %4d  %s",
				padRightCells(style.TruncateCells(SanitizeTerminalText(st.name), 18), 18),
				renderMeterBar(tot, max(1, maxCount), 8, barFill, barEmpty),
				tot,
				mutedStyle.Render(fmt.Sprintf("(main:%d sub:%d)", st.main, st.sub)),
			)
			if st.errs > 0 {
				line += " " + errStyle.Render(fmt.Sprintf("err:%d", st.errs))
			}
			fmt.Fprintln(w, line)
		}
		if len(rollup.items) > limit {
			fmt.Fprintf(w, "    %s\n", mutedStyle.Render(fmt.Sprintf("… %d more tool(s)", len(rollup.items)-limit)))
		}
		fmt.Fprintln(w, divider)
	}

	// 5. Breakdown by model
	if len(summary.Breakdown) > 0 {
		fmt.Fprintf(w, "  %s\n", titleStyle.Render("Breakdown By Model"))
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
		fmt.Fprintln(w, divider)
	}

	// 6. Saved sessions summary
	if sessSnap.ok && len(sessSnap.sessions) > 0 {
		fmt.Fprintf(w, "  %s\n", titleStyle.Render(fmt.Sprintf("Sessions (%d saved · %d msgs · %s recorded tok)", len(sessSnap.sessions), sessSnap.totalMsgs, formatCompactTokens(sessSnap.totalTok))))
		maxSess := min(len(sessSnap.sessions), 5)
		for _, s := range sessSnap.sessions[:maxSess] {
			mark := " "
			if s.SessionID == sessionID {
				mark = primaryStyle.Render("*")
			}
			label := strings.TrimSpace(s.Name)
			if label == "" {
				label = strings.TrimSpace(s.Preview)
			}
			label = strings.Join(strings.Fields(SanitizeTerminalText(label)), " ")
			if label == "" {
				label = "(untitled)"
			}
			fmt.Fprintf(w, "    %s %-8s  %4d msgs  %7s tok  %s\n",
				mark,
				shortID(s.SessionID),
				s.MsgCount,
				formatCompactTokens(s.TotalTokens),
				mutedStyle.Render(style.TruncateCells(label, max(12, inner-36))),
			)
		}
		fmt.Fprintln(w, divider)
	}

	// 7. Timings
	if tr != nil {
		fmt.Fprintf(w, "  %s\n", titleStyle.Render("Timings"))
		llmMs := tr.TotalMs("llm")
		toolMs := tr.TotalMs("tool")
		compMs := tr.TotalMs("compaction")
		fmt.Fprintf(w, "    %-12s %s\n", "llm", formatTimingDuration(llmMs))
		fmt.Fprintf(w, "    %-12s %s\n", "tool", formatTimingDuration(toolMs))
		fmt.Fprintf(w, "    %-12s %s\n", "compaction", formatTimingDuration(compMs))
		totalMs := llmMs + toolMs + compMs
		if totalMs > 0 {
			extra := fmt.Sprintf("    %-12s %s", "total", formatTimingDuration(totalMs))
			if rollup.asstTurns > 0 && llmMs > 0 {
				extra += "  " + mutedStyle.Render(fmt.Sprintf("(avg llm/turn: %s)", formatTimingDuration(llmMs/int64(rollup.asstTurns))))
			}
			fmt.Fprintln(w, extra)
		}
	}

	printUsageFooter(w, theme)
}

func usageBoxInnerWidth(w io.Writer) int {
	return max(1, min(markdown.RenderWidth(w)-3, 99))
}

func printBoxHeader(w io.Writer, title string, inner int, theme style.UITheme) {
	borderStyle := style.NewStyle().Foreground(theme.Border)
	headerStyle := style.NewStyle().Foreground(theme.Primary).Bold(true)
	hline := strings.Repeat("─", inner)
	truncated := style.TruncateCells(title, max(1, inner-4))
	vbar := borderStyle.Render("│")
	titleLine := vbar + "  " + headerStyle.Render(truncated) + strings.Repeat(" ", max(0, inner-2-style.CellWidth(truncated))) + vbar
	fmt.Fprintln(w, borderStyle.Render("╭"+hline+"╮"))
	fmt.Fprintln(w, titleLine)
	fmt.Fprintln(w, borderStyle.Render("├"+hline+"┤"))
}

func printBoxFooter(w io.Writer, inner int, theme style.UITheme) {
	borderStyle := style.NewStyle().Foreground(theme.Border)
	fmt.Fprintln(w, borderStyle.Render("╰"+strings.Repeat("─", inner)+"╯"))
}

func printUsageHeader(w io.Writer, theme style.UITheme) {
	printBoxHeader(w, "LOOP DASHBOARD · USAGE, AGENTS, TOOLS & SESSIONS", usageBoxInnerWidth(w), theme)
}

func printUsageFooter(w io.Writer, theme style.UITheme) {
	printBoxFooter(w, usageBoxInnerWidth(w), theme)
}
