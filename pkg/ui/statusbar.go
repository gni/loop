package ui

import (
	"io"

	"github.com/gni/loop/pkg/agent"
	"github.com/gni/loop/pkg/config"
	"github.com/gni/loop/pkg/terminal"
	"github.com/gni/loop/pkg/ui/render/chrome"
	"github.com/gni/loop/pkg/ui/style"
)

type StatusBarState = chrome.StatusBarState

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

func UpdateSubagentsStatus(active, total int) {
	getUI().UpdateSubagentsStatus(active, total)
}

func (ui *AgentUIImpl) UpdateSubagentsStatus(active, total int) {
	ui.StateMu.Lock()
	ui.State.ActiveSubagentsCount = active
	ui.State.SubagentsTotalCount = total
	ui.StateMu.Unlock()
}

func UpdateSessionCost(cost float64, known bool) {
	getUI().UpdateSessionCost(cost, known)
}

func (ui *AgentUIImpl) UpdateSessionCost(cost float64, known bool) {
	ui.StateMu.Lock()
	ui.State.SessionCost = cost
	ui.State.HasSessionCost = known
	ui.StateMu.Unlock()
}

func UpdateStatus(model string, promptTokens, completionTokens, currentCompletionTokens int, contextLimit int, isGenerating bool, tps float64, activeTasks int, showTokens bool, tokenEstimate ...bool) {
	getUI().UpdateStatus(model, promptTokens, completionTokens, currentCompletionTokens, contextLimit, isGenerating, tps, activeTasks, showTokens, tokenEstimate...)
}

func (ui *AgentUIImpl) UpdateStatus(model string, promptTokens, completionTokens, currentCompletionTokens int, contextLimit int, isGenerating bool, tps float64, activeTasks int, showTokens bool, tokenEstimate ...bool) {
	estimated := isGenerating
	if len(tokenEstimate) > 0 {
		estimated = tokenEstimate[0]
	}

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
	getUI().DrawStatusBar(w, theme)
}

func (ui *AgentUIImpl) DrawStatusBar(w io.Writer, theme UITheme) {
	TerminalMu.Lock()
	defer TerminalMu.Unlock()
	ui.drawStatusBarLocked(w, theme)
}

func DrawStatusBarLocked(w io.Writer, theme UITheme) {
	getUI().drawStatusBarLocked(w, theme)
}

func (ui *AgentUIImpl) drawStatusBarLocked(w io.Writer, theme UITheme) {
	if terminal.Default().InAltScreen() {
		return
	}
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
	hoverCollapse := ui.HoverTarget == chrome.HoverCollapseBadge
	hoverQueue := ui.HoverTarget == chrome.HoverQueueBadge
	hoverPlan := ui.HoverTarget == chrome.HoverPlanBadge
	hoverTasks := ui.HoverTarget == chrome.HoverTasksBadge
	hoverSubagents := ui.HoverTarget == chrome.HoverSubagentsBadge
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
			hoverSubagents = false
		}
	}
	lastText := ui.LastStatusBarText
	ui.StateMu.Unlock()

	badgeRow := height
	if nativeScroll {
		badgeRow = 0
	}
	hoveredBadge := chrome.HoverNone
	switch {
	case hoverQueue:
		hoveredBadge = chrome.HoverQueueBadge
	case hoverPlan:
		hoveredBadge = chrome.HoverPlanBadge
	case hoverTasks:
		hoveredBadge = chrome.HoverTasksBadge
	case hoverSubagents:
		hoveredBadge = chrome.HoverSubagentsBadge
	}
	newStatusBarText, badgeHitboxes := chrome.FormatStatusBarLineHitboxes(stateSnapshot, theme, width, badgeRow, hoveredBadge)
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
	if hoverSubagents {
		hoverTag += ":SH"
	}
	deltaKey := newStatusBarText + indicator + hoverTag

	if deltaKey == lastText {
		ui.StateMu.Lock()
		ui.StatusQueueHitbox = badgeHitboxes.Queue
		ui.StatusPlanHitbox = badgeHitboxes.Plan
		ui.StatusTasksHitbox = badgeHitboxes.Tasks
		ui.StatusSubagentsHitbox = badgeHitboxes.Subagents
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
	hb := chrome.DrawStatusBarWithHover(agent.UnwrapWriter(w), theme, width, height, scrollBottom, indicator, collapse, hoverCollapse, expandTooltips, newStatusBarText)
	ui.StateMu.Lock()
	ui.StatusHitbox = hb
	ui.StatusQueueHitbox = badgeHitboxes.Queue
	ui.StatusPlanHitbox = badgeHitboxes.Plan
	ui.StatusTasksHitbox = badgeHitboxes.Tasks
	ui.StatusSubagentsHitbox = badgeHitboxes.Subagents
	ui.StateMu.Unlock()
}
