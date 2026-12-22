package chrome

import (
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gni/loop/pkg/ui/style"
)

// StatusBarState represents the snapshot of metrics displayed in the status bar.
type StatusBarState struct {
	Workspace, SessionLabel string
	Model                   string
	PromptTokens            int
	CompletionTokens        int
	CurrentCompletionTokens int // Used to calculate current t/s speed
	ContextLimit            int
	StartTime               time.Time
	IsGenerating            bool
	TokenEstimate           bool
	LastTps                 float64
	HasLastTps              bool
	ActiveTasksCount        int
	ActiveSubagentsCount    int
	SubagentsTotalCount     int
	PlanCompleted           int
	PlanTotal               int
	ShowTokens              bool
	HideWorkspace           bool
	HideSession             bool
	QueuedPromptsCount      int
	GitBranch               string
	SessionCost             float64
	HasSessionCost          bool
	Currency                string
}

// formatCompactTokens formats a token count concisely without dead whitespace padding
// (for example "0", "950", "33.2k", "~33.2k", "128k", "1.2M").
func formatCompactTokens(tokens int, estimate bool) string {
	if tokens < 0 {
		tokens = 0
	}
	prefix := ""
	if estimate && tokens > 0 {
		prefix = "~"
	}
	switch {
	case tokens >= 1_000_000:
		return fmt.Sprintf("%s%.1fM", prefix, float64(tokens)/1_000_000.0)
	case tokens >= 100_000:
		return fmt.Sprintf("%s%.0fk", prefix, float64(tokens)/1000.0)
	case tokens >= 1000:
		return fmt.Sprintf("%s%.1fk", prefix, float64(tokens)/1000.0)
	default:
		return fmt.Sprintf("%s%d", prefix, tokens)
	}
}

// formatCompactLimit formats a context window limit concisely (for example "128k", "1M").
func formatCompactLimit(limit int) string {
	if limit <= 0 {
		return "-"
	}
	switch {
	case limit >= 1_000_000:
		if limit%1_000_000 == 0 {
			return fmt.Sprintf("%dM", limit/1_000_000)
		}
		return fmt.Sprintf("%.1fM", float64(limit)/1_000_000.0)
	case limit >= 1000:
		k := int(math.Round(float64(limit) / 1000.0))
		if k >= 1000 {
			return "1M"
		}
		return fmt.Sprintf("%dk", k)
	default:
		return fmt.Sprintf("%d", limit)
	}
}

// formatCompactPercent formats context fill percentage concisely (for example "0%", "0.4%", "27%", "~27%").
func formatCompactPercent(pct float64, estimate bool) string {
	if pct < 0 {
		pct = 0
	}
	if pct > 999 {
		pct = 999
	}
	prefix := ""
	if estimate && pct > 0 {
		prefix = "~"
	}
	if pct > 0 && pct < 1 {
		return fmt.Sprintf("%s%.1f%%", prefix, pct)
	}
	return fmt.Sprintf("%s%.0f%%", prefix, math.Round(pct))
}

func formatCompactTps(tps float64) string {
	if tps >= 100 {
		return fmt.Sprintf("%.0f", min(9999.0, math.Round(tps)))
	}
	return fmt.Sprintf("%.1f", tps)
}

func formatCompactCost(currency string, cost float64) string {
	if cost < 0 {
		cost = 0
	}
	sym := strings.TrimSpace(currency)
	if sym == "" {
		sym = "$"
	}
	sep := ""
	if utf8.RuneCountInString(sym) > 1 {
		sep = " "
	}
	var num string
	switch {
	case cost >= 1:
		num = fmt.Sprintf("%.2f", cost)
	case cost >= 0.01:
		num = fmt.Sprintf("%.3f", cost)
	default:
		num = fmt.Sprintf("%.4f", cost)
	}
	if sym == "€" {
		num = strings.Replace(num, ".", ",", 1)
	}
	return sym + sep + num
}

// contextGaugeBar returns a progress bar of barCells cells and its threshold style.
func contextGaugeBar(pct float64, barCells int, theme style.UITheme) (string, style.Style) {
	barTint := theme.Primary
	metricTint := theme.Text
	switch {
	case pct >= 90:
		barTint = theme.Error
		metricTint = theme.Error
	case pct >= 75:
		barTint = theme.Warning
		metricTint = theme.Warning
	}

	if barCells < 1 {
		barCells = 5
	}
	filled := int(math.Round((pct / 100.0) * float64(barCells)))
	if pct > 0 && filled == 0 {
		filled = 1
	}
	if filled > barCells {
		filled = barCells
	}
	if filled < 0 {
		filled = 0
	}
	filledPart := style.NewStyle().Foreground(barTint).Render(strings.Repeat("▰", filled))
	emptyPart := style.NewStyle().Foreground(theme.Border).Render(strings.Repeat("▱", barCells-filled))
	return filledPart + emptyPart, style.NewStyle().Foreground(metricTint)
}

// FormatStatusBarLeft renders compact token metrics, context usage, and speed within width.
func FormatStatusBarLeft(state StatusBarState, theme style.UITheme, width int) string {
	return formatStatusBarLeftForBudget(state, theme, width, width)
}

func formatStatusBarLeftForBudget(state StatusBarState, theme style.UITheme, _ int, maxCells int) string {
	if !state.ShowTokens {
		return ""
	}

	div := style.NewStyle().Foreground(theme.Border).Render(" │ ")
	labelStyle := style.NewStyle().Foreground(theme.TextMuted)
	valStyle := style.NewStyle().Foreground(theme.Text)
	speedStyle := style.NewStyle().Foreground(theme.TextMuted)

	inTok := formatCompactTokens(state.PromptTokens, state.TokenEstimate)
	outTok := formatCompactTokens(state.CompletionTokens, false)
	ioLine := " " + labelStyle.Render("↑") + valStyle.Render(inTok) + " " + labelStyle.Render("↓") + valStyle.Render(outTok)

	hasTps := (state.IsGenerating || state.HasLastTps) && state.LastTps > 0
	tpsSeg := ""
	if hasTps {
		tpsSeg = div + valStyle.Render(formatCompactTps(state.LastTps)) + speedStyle.Render("t/s")
	}
	hasCost := state.HasSessionCost
	costSeg := ""
	if hasCost {
		costSeg = div + style.NewStyle().Foreground(theme.Primary).Render(formatCompactCost(state.Currency, state.SessionCost))
	}

	tryBuild := func(build func() string) (string, bool, string) {
		cand := build()
		if maxCells <= 0 || style.CellWidth(cand) <= maxCells {
			return cand, true, cand
		}
		return "", false, cand
	}

	if state.ContextLimit > 0 {
		// CompletionTokens is cumulative session usage and must not be treated
		// as tokens resident in the model's current context window.
		contextTokens := state.PromptTokens + state.CurrentCompletionTokens
		pct := (float64(contextTokens) / float64(state.ContextLimit)) * 100.0
		ctxEst := state.IsGenerating || state.TokenEstimate

		usedTok := formatCompactTokens(contextTokens, ctxEst)
		limitTok := formatCompactLimit(state.ContextLimit)
		pctTok := formatCompactPercent(pct, ctxEst)
		// Match bar fill and threshold colors to the displayed rounded percentage
		// so values like 29.97% (displayed as 30%) never under-fill the bar.
		displayPct := pct
		if displayPct >= 1 {
			displayPct = math.Round(displayPct)
		}
		var bar10, bar5 string
		var ctxStyle style.Style
		bar10Ready, bar5Ready := false, false
		getBar10 := func() string {
			if !bar10Ready {
				bar10, ctxStyle = contextGaugeBar(displayPct, 10, theme)
				bar10Ready = true
			}
			return bar10
		}
		getBar5 := func() string {
			if !bar5Ready {
				bar5, ctxStyle = contextGaugeBar(displayPct, 5, theme)
				bar5Ready = true
			}
			return bar5
		}
		_, ctxStyle = contextGaugeBar(displayPct, 5, theme)
		ctxFull10 := func() string { return getBar10() + " " + ctxStyle.Render(pctTok+" "+usedTok+"/"+limitTok) }
		ctxFull5 := func() string { return getBar5() + " " + ctxStyle.Render(pctTok+" "+usedTok+"/"+limitTok) }
		ctxPctRatio := func() string { return ctxStyle.Render(pctTok + " " + usedTok + "/" + limitTok) }
		ctxRatio := func() string { return ctxStyle.Render(usedTok + "/" + limitTok) }
		ctxPct := func() string { return ctxStyle.Render(pctTok) }

		attempts := make([]func() string, 0, 16)
		if hasCost && hasTps {
			attempts = append(attempts,
				func() string { return ioLine + div + ctxFull10() + costSeg + tpsSeg },
				func() string { return ioLine + div + ctxFull5() + costSeg + tpsSeg },
				func() string { return ioLine + div + ctxPctRatio() + costSeg + tpsSeg },
			)
		}
		if hasCost {
			attempts = append(attempts,
				func() string { return ioLine + div + ctxFull10() + costSeg },
				func() string { return ioLine + div + ctxFull5() + costSeg },
				func() string { return ioLine + div + ctxPctRatio() + costSeg },
			)
		}
		if hasTps {
			attempts = append(attempts,
				func() string { return ioLine + div + ctxFull10() + tpsSeg },
				func() string { return ioLine + div + ctxFull5() + tpsSeg },
				func() string { return ioLine + div + ctxPctRatio() + tpsSeg },
			)
		}
		attempts = append(attempts,
			func() string { return ioLine + div + ctxFull10() },
			func() string { return ioLine + div + ctxFull5() },
			func() string { return ioLine + div + ctxPctRatio() },
		)
		if hasCost {
			attempts = append(attempts, func() string { return ioLine + div + ctxPct() + costSeg })
		}
		if hasTps {
			attempts = append(attempts, func() string { return ioLine + div + ctxPct() + tpsSeg })
		}
		attempts = append(attempts,
			func() string { return ioLine + div + ctxRatio() },
			func() string { return ioLine + div + ctxPct() },
			func() string { return ioLine + " " + ctxPct() },
			func() string { return ioLine },
			func() string { return " " + ctxPct() },
		)
		last := ""
		for _, build := range attempts {
			if cand, ok, rendered := tryBuild(build); ok {
				return cand
			} else {
				last = rendered
			}
		}
		return last
	}
	attempts := make([]func() string, 0, 4)
	if hasCost && hasTps {
		attempts = append(attempts, func() string { return ioLine + costSeg + tpsSeg })
	}
	if hasCost {
		attempts = append(attempts, func() string { return ioLine + costSeg })
	}
	if hasTps {
		attempts = append(attempts, func() string { return ioLine + tpsSeg })
	}
	attempts = append(attempts, func() string { return ioLine })
	last := ""
	for _, build := range attempts {
		if cand, ok, rendered := tryBuild(build); ok {
			return cand
		} else {
			last = rendered
		}
	}
	return last
}

type statusBarBadge struct {
	target   HoverTarget
	rendered string
	width    int
}

type statusBarBadgeHit struct {
	target HoverTarget
	offset int
	width  int
}

func buildStatusBarBadges(state StatusBarState, theme style.UITheme, compact bool, hovered HoverTarget) []statusBarBadge {
	var badges []statusBarBadge
	if state.QueuedPromptsCount > 0 {
		tag := fmt.Sprintf("[☰ %d]", state.QueuedPromptsCount)
		queueStyle := style.NewStyle().Foreground(theme.Highlight).Bold(true)
		if hovered == HoverQueueBadge {
			queueStyle = style.HoverButtonStyle(theme, theme.Highlight)
		}
		rendered := queueStyle.Render(tag)
		badges = append(badges, statusBarBadge{
			target:   HoverQueueBadge,
			rendered: rendered,
			width:    style.CellWidth(rendered),
		})
	}

	if state.PlanTotal > 0 {
		tag := fmt.Sprintf("[✓ plan:%d/%d]", state.PlanCompleted, state.PlanTotal)
		if compact {
			tag = fmt.Sprintf("[✓ %d/%d]", state.PlanCompleted, state.PlanTotal)
		}
		planColor := theme.Highlight
		if state.PlanCompleted >= state.PlanTotal {
			planColor = theme.Success
		}
		planStyle := style.NewStyle().Foreground(planColor).Bold(true)
		if hovered == HoverPlanBadge {
			planStyle = style.HoverButtonStyle(theme, planColor)
		}
		rendered := planStyle.Render(tag)
		badges = append(badges, statusBarBadge{
			target:   HoverPlanBadge,
			rendered: rendered,
			width:    style.CellWidth(rendered),
		})
	}

	if state.ActiveTasksCount > 0 {
		tag := fmt.Sprintf("[◫ tasks:%d]", state.ActiveTasksCount)
		if compact {
			tag = fmt.Sprintf("[◫ %d]", state.ActiveTasksCount)
		}
		tasksStyle := style.NewStyle().Foreground(theme.Secondary).Bold(true)
		if hovered == HoverTasksBadge {
			tasksStyle = style.HoverButtonStyle(theme, theme.Secondary)
		}
		rendered := tasksStyle.Render(tag)
		badges = append(badges, statusBarBadge{
			target:   HoverTasksBadge,
			rendered: rendered,
			width:    style.CellWidth(rendered),
		})
	}

	if state.ActiveSubagentsCount > 0 || state.SubagentsTotalCount > 0 {
		count := state.SubagentsTotalCount
		tagColor := theme.Secondary
		tag := fmt.Sprintf("[◈ agents:%d]", count)
		if compact {
			tag = fmt.Sprintf("[◈ %d]", count)
		}
		if state.ActiveSubagentsCount > 0 {
			count = state.ActiveSubagentsCount
			tagColor = theme.Primary
			tag = fmt.Sprintf("[◈ agents:%d]", count)
			if compact {
				tag = fmt.Sprintf("[◈ %d]", count)
			}
		}
		subStyle := style.NewStyle().Foreground(tagColor).Bold(true)
		if hovered == HoverSubagentsBadge {
			subStyle = style.HoverButtonStyle(theme, tagColor)
		}
		rendered := subStyle.Render(tag)
		badges = append(badges, statusBarBadge{
			target:   HoverSubagentsBadge,
			rendered: rendered,
			width:    style.CellWidth(rendered),
		})
	}
	return badges
}

func statusBarBadgesWidth(badges []statusBarBadge) int {
	total := 0
	for _, b := range badges {
		total += b.width + 1
	}
	return total
}

func joinStatusBarBadges(badges []statusBarBadge) (string, []statusBarBadgeHit) {
	if len(badges) == 0 {
		return "", nil
	}
	parts := make([]string, len(badges))
	var hits []statusBarBadgeHit
	offset := 0
	for i, b := range badges {
		if b.target != HoverNone {
			hits = append(hits, statusBarBadgeHit{
				target: b.target,
				offset: offset,
				width:  b.width,
			})
		}
		parts[i] = b.rendered
		offset += b.width + 1
	}
	return strings.Join(parts, " ") + " ", hits
}

func fitStatusBarBadges(state StatusBarState, theme style.UITheme, width, maxCells int, hovered HoverTarget) (string, []statusBarBadgeHit) {
	if maxCells <= 0 {
		return "", nil
	}
	if width >= 60 {
		if full := buildStatusBarBadges(state, theme, false, hovered); len(full) > 0 && statusBarBadgesWidth(full) <= maxCells {
			return joinStatusBarBadges(full)
		}
	}
	compact := buildStatusBarBadges(state, theme, true, hovered)
	if len(compact) == 0 {
		return "", nil
	}
	if statusBarBadgesWidth(compact) <= maxCells {
		return joinStatusBarBadges(compact)
	}
	var fitted []statusBarBadge
	used := 0
	for _, b := range compact {
		add := b.width + 1
		if used+add > maxCells {
			continue
		}
		fitted = append(fitted, b)
		used += add
	}
	return joinStatusBarBadges(fitted)
}

func formatStatusBarRightWithBudget(state StatusBarState, theme style.UITheme, width, maxCells int, hovered HoverTarget) (string, []statusBarBadgeHit) {
	if maxCells <= 0 {
		return "", nil
	}
	modelStyle := style.NewStyle().Foreground(theme.TextMuted).Italic(true)

	badgePart, badgeHits := fitStatusBarBadges(state, theme, width, maxCells, hovered)
	badgeWidth := style.CellWidth(badgePart)

	cleanModel := strings.TrimSpace(style.SanitizeTerminalText(state.Model))
	if width < 48 || cleanModel == "" {
		return badgePart, badgeHits
	}

	remForModel := maxCells - badgeWidth - 1 // trailing " "
	if remForModel < 4 {
		return badgePart, badgeHits
	}
	modelCap := min(remForModel, max(12, width/3))
	if width < 70 {
		modelCap = min(remForModel, 16)
	}
	truncatedModel := style.TruncateCells(cleanModel, modelCap)
	return badgePart + modelStyle.Render(truncatedModel) + " ", badgeHits
}

func formatWorkspaceSessionPrefix(state StatusBarState, theme style.UITheme, width int, hasTrailingMetrics bool) string {
	wsRaw := ""
	if !state.HideWorkspace {
		wsRaw = strings.TrimSpace(style.SanitizeTerminalText(state.Workspace))
	}
	sessRaw := ""
	if !state.HideSession {
		sessRaw = strings.TrimSpace(style.SanitizeTerminalText(state.SessionLabel))
	}
	if wsRaw == "" && sessRaw == "" {
		return ""
	}

	div := ""
	if hasTrailingMetrics {
		div = style.NewStyle().Foreground(theme.Border).Render(" │")
	}
	wsStyle := style.NewStyle().Foreground(theme.TextMuted)
	sessStyle := style.NewStyle().Foreground(theme.TextMuted)
	iconStyle := style.NewStyle().Foreground(theme.Border)

	if width < 70 {
		budget := max(6, min(14, width/4))
		if wsRaw != "" && sessRaw != "" {
			combined := wsRaw + "/" + sessRaw
			return " " + iconStyle.Render("⌂ ") + wsStyle.Render(style.TruncateCells(combined, budget)) + div
		}
		if wsRaw != "" {
			return " " + iconStyle.Render("⌂ ") + wsStyle.Render(style.TruncateCells(wsRaw, budget)) + div
		}
		return " " + iconStyle.Render("§ ") + sessStyle.Render(style.TruncateCells(sessRaw, budget)) + div
	}

	wsMax := 14
	sessMax := 10
	if width < 95 {
		wsMax = 12
		sessMax = 8
	}

	var parts []string
	if wsRaw != "" {
		parts = append(parts, iconStyle.Render("⌂ ")+wsStyle.Render(style.TruncateCells(wsRaw, wsMax)))
	}
	if sessRaw != "" {
		parts = append(parts, iconStyle.Render("§ ")+sessStyle.Render(style.TruncateCells(sessRaw, sessMax)))
	}
	return " " + strings.Join(parts, style.NewStyle().Foreground(theme.Border).Render(" │ ")) + div
}

// FormatStatusBarLine combines left and right status segments responsively across terminal widths.
func FormatStatusBarLine(state StatusBarState, theme style.UITheme, width int) string {
	line, _ := FormatStatusBarLineLayout(state, theme, width, 0, false)
	return line
}

// StatusBarHitboxes holds the 1-based hitboxes for clickable status bar badges.
type StatusBarHitboxes struct {
	Queue     *Hitbox
	Plan      *Hitbox
	Tasks     *Hitbox
	Subagents *Hitbox
}

// FormatStatusBarLineLayout renders the status bar line and returns the 1-based
// hitbox for the queue badge when present.
func FormatStatusBarLineLayout(state StatusBarState, theme style.UITheme, width, row int, hoverQueue bool) (string, *Hitbox) {
	hovered := HoverNone
	if hoverQueue {
		hovered = HoverQueueBadge
	}
	line, hitboxes := FormatStatusBarLineHitboxes(state, theme, width, row, hovered)
	return line, hitboxes.Queue
}

// FormatStatusBarLineHitboxes renders the status bar line and returns the
// 1-based hitboxes for clickable badges (queue, plan/todo, and tasks).
func FormatStatusBarLineHitboxes(state StatusBarState, theme style.UITheme, width, row int, hovered HoverTarget) (string, StatusBarHitboxes) {
	if width <= 1 {
		return "", StatusBarHitboxes{}
	}
	available := width - 1
	prefixPart := formatWorkspaceSessionPrefix(state, theme, width, state.ShowTokens)
	prefixLen := style.CellWidth(prefixPart)

	badgeReserve := 0
	if width >= 60 {
		if full := buildStatusBarBadges(state, theme, false, hovered); len(full) > 0 {
			badgeReserve = statusBarBadgesWidth(full) + 1
		}
	}
	if badgeReserve == 0 {
		if compact := buildStatusBarBadges(state, theme, true, hovered); len(compact) > 0 {
			badgeReserve = statusBarBadgesWidth(compact) + 1
		}
	}

	modelReserve := 0
	cleanModel := strings.TrimSpace(style.SanitizeTerminalText(state.Model))
	if width >= 48 && cleanModel != "" {
		wantModel := min(style.CellWidth(cleanModel), max(10, min(20, width/4)))
		modelReserve = wantModel + 2 // gap + trailing space
	}

	reserveRight := badgeReserve + modelReserve
	metricsBudget := available - prefixLen - reserveRight
	if metricsBudget < 18 && badgeReserve > 0 {
		if compact := buildStatusBarBadges(state, theme, true, hovered); len(compact) > 0 {
			badgeReserve = statusBarBadgesWidth(compact) + 1
			reserveRight = badgeReserve + modelReserve
			metricsBudget = available - prefixLen - reserveRight
		}
	}
	if metricsBudget < 18 && modelReserve > 0 {
		minModel := min(style.CellWidth(cleanModel), 8) + 2
		if available-prefixLen-badgeReserve-minModel >= 14 {
			modelReserve = minModel
		} else {
			modelReserve = 0
		}
		reserveRight = badgeReserve + modelReserve
		metricsBudget = available - prefixLen - reserveRight
	}

	metricsPart := ""
	if state.ShowTokens {
		metricsPart = formatStatusBarLeftForBudget(state, theme, width, max(1, metricsBudget))
	}
	leftPart := prefixPart + metricsPart

	leftLen := style.CellWidth(leftPart)
	if leftLen > available {
		return style.TruncateCells(leftPart, available), StatusBarHitboxes{}
	}

	remRight := available - leftLen - 1
	rightPart, badgeHits := formatStatusBarRightWithBudget(state, theme, width, remRight, hovered)
	rightLen := style.CellWidth(rightPart)
	if leftLen+rightLen > available {
		rightPart = ""
		rightLen = 0
		badgeHits = nil
	}

	padding := max(0, available-leftLen-rightLen)
	var hitboxes StatusBarHitboxes
	if row > 0 {
		for _, h := range badgeHits {
			startCol := leftLen + padding + h.offset + 1
			hb := &Hitbox{
				Target:   h.target,
				Row:      row,
				StartCol: startCol,
				EndCol:   min(available, startCol+h.width-1),
			}
			switch h.target {
			case HoverQueueBadge:
				hitboxes.Queue = hb
			case HoverPlanBadge:
				hitboxes.Plan = hb
			case HoverTasksBadge:
				hitboxes.Tasks = hb
			case HoverSubagentsBadge:
				hitboxes.Subagents = hb
			}
		}
	}
	return leftPart + strings.Repeat(" ", padding) + rightPart, hitboxes
}

// FormatStatusBarSeparatorLayout formats the status separator with hover highlight
// (and optional inline tooltip expansion when expandTooltips is true) and returns
// the 1-based hitbox for the collapse toggle indicator.
func FormatStatusBarSeparatorLayout(width, row int, indicator string, collapsed, hovered, expandTooltips bool, theme style.UITheme) (string, *Hitbox) {
	available := width - 1
	if available <= 0 {
		return "", nil
	}
	borderStyle := style.NewStyle().Foreground(theme.Border)
	collapseStyle := style.NewStyle().Foreground(theme.TextMuted)
	if hovered {
		collapseStyle = style.HoverButtonStyle(theme, theme.Primary)
	}

	if indicator == "" {
		return borderStyle.Render(strings.Repeat("─", available)), nil
	}
	if indicator == "›" {
		indicator = "▸"
	}
	display := indicator
	padHit := 2
	if hovered && expandTooltips {
		if collapsed || indicator == "▸" {
			display = " ▸ output: folded "
		} else {
			display = " ▾ output: open "
		}
		padHit = 0
	}
	indicatorLen := style.CellWidth(display)
	if indicatorLen >= available {
		return collapseStyle.Render(style.TruncateCells(display, available)), nil
	}
	dashesCount := available - indicatorLen - 1
	var hb *Hitbox
	if row > 0 {
		startCol := max(1, available-indicatorLen+1-padHit)
		hb = &Hitbox{
			Target:   HoverCollapseBadge,
			Row:      row,
			StartCol: startCol,
			EndCol:   available,
		}
	}
	if dashesCount <= 0 {
		return collapseStyle.Render(display), hb
	}
	return borderStyle.Render(strings.Repeat("─", dashesCount)) + " " + collapseStyle.Render(display), hb
}
