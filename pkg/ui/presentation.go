package ui

import (
	"io"
	"strings"

	"loop/pkg/agent"
	"loop/pkg/config"
	"loop/pkg/db"
	"loop/pkg/terminal"
	"loop/pkg/ui/render"
	"loop/pkg/ui/style"
)

func PrintSessionHistory(w io.Writer, messages []db.Message, theme UITheme, cfg *config.Config) {
	PrintSessionHistoryWithActiveCalls(w, messages, theme, cfg, nil, nil)
}

func PrintSessionHistoryWithActiveCalls(w io.Writer, messages []db.Message, theme UITheme, cfg *config.Config, activeToolCallIDs map[string]bool, liveToolStatuses map[string]string) {
	PrintSessionHistoryWithOptions(w, messages, theme, cfg, activeToolCallIDs, liveToolStatuses, nil, nil)
}

func PrintSessionHistoryWithOptions(
	w io.Writer,
	messages []db.Message,
	theme UITheme,
	cfg *config.Config,
	activeToolCallIDs map[string]bool,
	liveToolStatuses map[string]string,
	collapseOverrides map[string]bool,
	onCollapsible func(id string, collapsed bool, phase render.CollapsiblePhase),
) {
	ui := getUI()
	isGen := false
	collapse := false
	if ui != nil {
		ui.StateMu.Lock()
		isGen = ui.State.IsGenerating || ui.ActiveCancelFunc != nil
		collapse = ui.CollapseResults
		ui.StateMu.Unlock()
	}
	hooks := render.HistoryRenderHooks{
		RenderMarkdown:       render.RenderMarkdownContent,
		RenderReasoning:      render.RenderReasoningMarkdownContent,
		ActiveToolCallIDs:    activeToolCallIDs,
		LiveToolStatuses:     liveToolStatuses,
		CollapseOverrides:    collapseOverrides,
		OnCollapsibleSection: onCollapsible,
	}
	if cfg != nil && !cfg.MarkdownRender {
		hooks.RenderMarkdown = render.RenderRawMarkdownContent
		hooks.RenderReasoning = render.RenderRawReasoningContent
	}
	render.PrintSessionHistory(w, messages, theme, cfg, isGen, collapse, hooks)
}

func getWriterHeight(w io.Writer) int {
	type heightGetter interface {
		Height() int
	}
	type wrapper interface {
		Unwrap() io.Writer
	}

	curr := w
	for curr != nil {
		if hg, ok := curr.(heightGetter); ok {
			return hg.Height()
		}
		if wr, ok := curr.(wrapper); ok {
			curr = wr.Unwrap()
		} else {
			break
		}
	}
	return 0
}

func getWriterWidth(w io.Writer) int {
	type widthGetter interface {
		Width() int
	}
	type wrapper interface {
		Unwrap() io.Writer
	}

	curr := w
	for curr != nil {
		if wg, ok := curr.(widthGetter); ok {
			return wg.Width()
		}
		if wr, ok := curr.(wrapper); ok {
			curr = wr.Unwrap()
		} else {
			break
		}
	}
	return 0
}

func clampStaticStatsText(spinnerFrame, textToDraw string, width int) string {
	textToDraw = style.SanitizeSingleLineANSI(textToDraw)
	if textToDraw == "" || width <= 1 {
		return textToDraw
	}
	limit := width - 1
	if spinnerFrame != "" {
		spinnerWidth := style.CellWidth(style.SanitizeSingleLineANSI(spinnerFrame))
		limit -= spinnerWidth + 1
	}
	if limit <= 0 {
		return ""
	}
	return style.TruncateCells(textToDraw, limit)
}

func DrawStaticStatsLine(w io.Writer, theme UITheme, spinnerFrame string, statsText string) {
	TerminalMu.Lock()
	defer TerminalMu.Unlock()
	DrawStaticStatsLineLocked(w, theme, spinnerFrame, statsText)
}

func DrawStaticStatsLineLocked(w io.Writer, theme UITheme, spinnerFrame string, statsText string) {
	ui := getUI()
	inAlt := terminal.Default().InAltScreen()
	ui.StateMu.Lock()
	if spinnerFrame != "" {
		ui.LiveSpinnerFrame = spinnerFrame
		ui.LiveStatsText = statsText
	} else {
		ui.LiveSpinnerFrame = ""
		ui.LiveStatsText = ""
		if statsText != "" && ui.ActivityStatsText == "" {
			clean := style.StripAnsi(statsText)
			if !strings.HasPrefix(clean, "(") || strings.Contains(clean, "out •") || strings.Contains(clean, "out ·") {
				ui.LastStatsText = statsText
			}
		}
	}
	blocked := !ui.Enabled || ui.InApprovalPrompt || ui.InInteractiveMenu || inAlt
	textToDraw := statsText
	if ui.ActivityStatsText != "" {
		spinnerFrame = ""
		textToDraw = ui.ActivityStatsText
	}
	pasteLinesOffset := ui.PasteLinesOffset
	history := ui.ChatHistory
	ui.StateMu.Unlock()
	if blocked {
		return
	}

	width := getWriterWidth(w)
	height := getWriterHeight(w)
	if width <= 0 || height <= 0 {
		termW, termH := GetTerminalSize()
		if width <= 0 {
			width = termW
		}
		if height <= 0 {
			height = termH
		}
	}

	if history != nil {
		if drawnHint := history.DrawnHintLocked(); drawnHint != "" {
			textToDraw = drawnHint
			spinnerFrame = ""
		}
	}
	textToDraw = clampStaticStatsText(spinnerFrame, textToDraw, width)
	render.DrawStaticStatsLine(agent.UnwrapWriter(w), theme, spinnerFrame, textToDraw, height, pasteLinesOffset)
}

// RedrawCurrentStatsLineLocked repaints whichever stats line is currently
// active (activity banner, live spinner/elapsed timer, or saved turn stats)
// without overwriting LastStatsText or dropping the active spinner frame.
func RedrawCurrentStatsLineLocked(w io.Writer, theme UITheme) {
	ui := getUI()
	inAlt := terminal.Default().InAltScreen()
	ui.StateMu.Lock()
	blocked := !ui.Enabled || ui.InApprovalPrompt || ui.InInteractiveMenu || inAlt
	spinnerFrame, textToDraw := ui.currentStatsLineLocked()
	pasteLinesOffset := ui.PasteLinesOffset
	history := ui.ChatHistory
	ui.StateMu.Unlock()
	if blocked {
		return
	}

	width := getWriterWidth(w)
	height := getWriterHeight(w)
	if width <= 0 || height <= 0 {
		termW, termH := GetTerminalSize()
		if width <= 0 {
			width = termW
		}
		if height <= 0 {
			height = termH
		}
	}

	if history != nil {
		if drawnHint := history.DrawnHintLocked(); drawnHint != "" {
			textToDraw = drawnHint
			spinnerFrame = ""
		}
	}
	textToDraw = clampStaticStatsText(spinnerFrame, textToDraw, width)
	render.DrawStaticStatsLine(agent.UnwrapWriter(w), theme, spinnerFrame, textToDraw, height, pasteLinesOffset)
}

func DrawStaticPromptSeparator(w io.Writer, showThinking bool, reasoningEffort string, theme UITheme) {
	TerminalMu.Lock()
	defer TerminalMu.Unlock()
	DrawStaticPromptSeparatorLocked(w, showThinking, reasoningEffort, theme)
}

func DrawStaticPromptSeparatorLocked(w io.Writer, showThinking bool, reasoningEffort string, theme UITheme) {
	DrawStaticPromptSeparatorWithSpinnerLocked(w, showThinking, reasoningEffort, theme, "")
}

func DrawStaticPromptSeparatorWithSpinner(w io.Writer, showThinking bool, reasoningEffort string, theme UITheme, spinnerFrame string) {
	TerminalMu.Lock()
	defer TerminalMu.Unlock()
	DrawStaticPromptSeparatorWithSpinnerLocked(w, showThinking, reasoningEffort, theme, spinnerFrame)
}

func DrawStaticPromptSeparatorWithSpinnerLocked(w io.Writer, showThinking bool, reasoningEffort string, theme UITheme, spinnerFrame string) {
	ui := getUI()
	inAlt := terminal.Default().InAltScreen()
	ui.StateMu.Lock()
	blocked := !ui.Enabled || ui.InApprovalPrompt || ui.InInteractiveMenu || inAlt
	pasteLinesOffset := ui.PasteLinesOffset
	showReasoning := true
	showBranch := true
	showAutoBadge := true
	autoApprove := false
	slashMenuOpen := ui.SlashMenuOpen
	activeThemeName := ui.ActiveThemeName
	if activeThemeName == "" {
		activeThemeName = "studio"
	}
	hovered := ui.HoverTarget
	expandTooltips := true
	if ui.Config != nil {
		showReasoning = ui.Config.ShowReasoningBadge
		showBranch = ui.Config.ShowGitBranch
		showAutoBadge = ui.Config.ShowAutoBadge
		autoApprove = ui.Config.AutoApprove
		expandTooltips = ui.Config.HoverTooltips
		if ui.Config.NativeScroll {
			hovered = render.HoverNone
		}
	}
	ui.StateMu.Unlock()
	if blocked {
		return
	}

	height := getWriterHeight(w)
	if height <= 0 {
		_, h := GetTerminalSize()
		height = h
	}

	width, _ := GetTerminalSize()
	branch := ""
	if showBranch {
		branch = CachedGitBranch()
	}
	if !showReasoning {
		reasoningEffort = "hidden"
	}
	hitboxes := render.DrawStaticPromptSeparatorWithHover(agent.UnwrapWriter(w), showThinking, reasoningEffort, showAutoBadge, autoApprove, slashMenuOpen, activeThemeName, hovered, expandTooltips, theme, width, height, pasteLinesOffset, branch)
	ui.StateMu.Lock()
	ui.PromptHitboxes = hitboxes
	ui.StateMu.Unlock()
}
