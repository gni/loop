package ui

import (
	"io"

	"loop/pkg/agent"
	"loop/pkg/config"
	"loop/pkg/terminal"
	"loop/pkg/ui/render"
	"loop/pkg/ui/style"
)

type StatusBarState = render.StatusBarState

func GetTerminalSize() (int, int) {
	return style.GetTerminalSize()
}

func UpdatePlanStatus(completed, total int) {
	ui := getUI()
	ui.StateMu.Lock()
	ui.State.PlanCompleted = completed
	ui.State.PlanTotal = total
	ui.StateMu.Unlock()
}

func UpdateSessionCost(cost float64, known bool) {
	ui := getUI()
	ui.StateMu.Lock()
	ui.State.SessionCost = cost
	ui.State.HasSessionCost = known
	ui.StateMu.Unlock()
}

func UpdateStatus(model string, promptTokens, completionTokens, currentCompletionTokens int, contextLimit int, isGenerating bool, tps float64, activeTasks int, showTokens bool, tokenEstimate ...bool) {
	estimated := isGenerating
	if len(tokenEstimate) > 0 {
		estimated = tokenEstimate[0]
	}

	ui := getUI()
	ui.StateMu.Lock()
	ui.State.Model = model
	if promptTokens >= 0 {
		ui.State.PromptTokens = promptTokens
	}
	if completionTokens >= 0 {
		ui.State.CompletionTokens = completionTokens
	}
	ui.State.CurrentCompletionTokens = currentCompletionTokens
	ui.State.ContextLimit = contextLimit
	ui.State.IsGenerating = isGenerating
	ui.State.TokenEstimate = estimated
	ui.State.ActiveTasksCount = activeTasks
	ui.State.ShowTokens = showTokens
	if tps > 0 {
		ui.State.LastTps = tps
		ui.State.HasLastTps = true
	} else if !isGenerating {
		ui.State.HasLastTps = false
		ui.State.LastTps = 0
	}
	ui.StateMu.Unlock()
}

func DrawStatusBar(w io.Writer, theme UITheme) {
	TerminalMu.Lock()
	defer TerminalMu.Unlock()
	DrawStatusBarLocked(w, theme)
}

func DrawStatusBarLocked(w io.Writer, theme UITheme) {
	if terminal.Default().InAltScreen() {
		return
	}
	ui := getUI()
	ui.StateMu.Lock()
	blocked := !ui.Enabled || ui.InApprovalPrompt || ui.InInteractiveMenu
	ui.StateMu.Unlock()
	if blocked {
		return
	}

	width, height := GetTerminalSize()
	if height <= 3 {
		return
	}
	branch := CachedGitBranch()

	ui.StateMu.Lock()
	if !ui.Enabled || ui.InApprovalPrompt || ui.InInteractiveMenu || terminal.Default().InAltScreen() {
		ui.StateMu.Unlock()
		return
	}

	scrollBottom := style.ConsoleScrollBottom(height, ui.PasteLinesOffset)
	if ui.Config != nil && ui.Config.NativeScroll {
		scrollBottom = 0
	}
	if height != ui.LastH || ui.PasteLinesOffset != ui.LastPasteLinesOffset {
		ui.LastH = height
		ui.LastPasteLinesOffset = ui.PasteLinesOffset
		ui.LastStatusBarText = ""
	}

	ui.State.GitBranch = branch
	stateSnapshot := ui.State
	collapse := ui.CollapseResults
	showCollapse := true
	hoverCollapse := ui.HoverTarget == render.HoverCollapseBadge
	hoverQueue := ui.HoverTarget == render.HoverQueueBadge
	hoverPlan := ui.HoverTarget == render.HoverPlanBadge
	hoverTasks := ui.HoverTarget == render.HoverTasksBadge
	expandTooltips := true
	nativeScroll := false
	if ui.Config != nil {
		stateSnapshot.HideWorkspace = !ui.Config.ShowWorkspace
		stateSnapshot.HideSession = !ui.Config.ShowSession
		stateSnapshot.Currency = config.NormalizeCurrency(ui.Config.Currency)
		if !ui.Config.ShowCost {
			stateSnapshot.HasSessionCost = false
		}
		showCollapse = ui.Config.ShowCollapseBadge
		expandTooltips = ui.Config.HoverTooltips
		nativeScroll = ui.Config.NativeScroll
		if nativeScroll {
			hoverCollapse = false
			hoverQueue = false
			hoverPlan = false
			hoverTasks = false
		}
	}
	lastText := ui.LastStatusBarText
	ui.StateMu.Unlock()

	badgeRow := height
	if nativeScroll {
		badgeRow = 0
	}
	hoveredBadge := render.HoverNone
	switch {
	case hoverQueue:
		hoveredBadge = render.HoverQueueBadge
	case hoverPlan:
		hoveredBadge = render.HoverPlanBadge
	case hoverTasks:
		hoveredBadge = render.HoverTasksBadge
	}
	newStatusBarText, badgeHitboxes := render.FormatStatusBarLineHitboxes(stateSnapshot, theme, width, badgeRow, hoveredBadge)
	indicator := ""
	if showCollapse {
		indicator = "▾"
		if collapse {
			indicator = "▸"
		}
	}
	hoverTag := ""
	if hoverCollapse {
		if expandTooltips {
			hoverTag = ":HT"
		} else {
			hoverTag = ":H"
		}
	}
	if hoverQueue {
		hoverTag += ":QH"
	}
	if hoverPlan {
		hoverTag += ":PH"
	}
	if hoverTasks {
		hoverTag += ":TH"
	}
	deltaKey := newStatusBarText + indicator + hoverTag

	if deltaKey == lastText {
		ui.StateMu.Lock()
		ui.StatusQueueHitbox = badgeHitboxes.Queue
		ui.StatusPlanHitbox = badgeHitboxes.Plan
		ui.StatusTasksHitbox = badgeHitboxes.Tasks
		ui.StateMu.Unlock()
		return
	}

	ui.StateMu.Lock()
	if !ui.Enabled || ui.InApprovalPrompt || ui.InInteractiveMenu || terminal.Default().InAltScreen() {
		ui.StateMu.Unlock()
		return
	}
	ui.LastStatusBarText = deltaKey
	ui.StateMu.Unlock()

	// Pinned controls bypass transcript writers, which acquire TerminalMu and
	// would otherwise capture screen-control bytes as conversation output.
	hb := render.DrawStatusBarWithHover(agent.UnwrapWriter(w), theme, width, height, scrollBottom, indicator, collapse, hoverCollapse, expandTooltips, newStatusBarText)
	ui.StateMu.Lock()
	ui.StatusHitbox = hb
	ui.StatusQueueHitbox = badgeHitboxes.Queue
	ui.StatusPlanHitbox = badgeHitboxes.Plan
	ui.StatusTasksHitbox = badgeHitboxes.Tasks
	ui.StateMu.Unlock()
}
