package agent

import (
	"github.com/gni/loop/pkg/agent/tool"
	"github.com/gni/loop/pkg/domain/evidence"
	"github.com/gni/loop/pkg/ui/style"
	"io"
	"strings"
)

type StreamRenderer interface {
	Write(content string)
	WriteReasoning(content string)
	Flush()
	HasOutput() bool
	StartToolCall(toolName string, toolCallIndex int)
	WriteToolCall(content string)
	GetToolTitleLineNumber(index int) int
	DidStreamToolBody(index int) bool
	CompleteToolCall(index int, toolName string, toolArgs string, isError bool)
	GetReasoningDuration() float64
}

type TurnLoader interface {
	Pause()
	Resume()
}

type AgentUI interface {
	DrawStatusBar(w io.Writer, theme style.UITheme)
	DrawPromptSeparator(w io.Writer, showThinking bool, reasoningEffort string, theme style.UITheme, spinnerFrame string)
	NewStreamRenderer(w io.Writer, theme style.UITheme, showThinking bool, streamWrites bool, agentName string) StreamRenderer
	SetCollapseStatus(collapsed bool)
	UpdateStatus(model string, promptTokens, completionTokens, currentCompletionTokens int, contextLimit int, isGenerating bool, tps float64, activeTasks int, showTokens bool, tokenEstimate ...bool)
	UpdatePlanStatus(completed, total int)
	DrawStatsLine(w io.Writer, theme style.UITheme, spinnerFrame string, statsText string)
	AskForApproval(w io.Writer, theme style.UITheme, allowSession bool) (bool, bool)
	AskUserQuestion(w io.Writer, theme style.UITheme, question string, options []string, recommended string) (string, error)
	RenderToolHeader(w io.Writer, theme style.UITheme, toolName string, toolArgs string)
	RenderToolOutput(w io.Writer, output string, isError bool, collapseResults bool, theme style.UITheme, toolName string, toolArgs string, bodyWasStreamed bool)
	SetCursorHidden(hidden bool)
	RenderGenerationError(w io.Writer, message string, theme style.UITheme)
}

// Optional renderer capabilities keep terminal-specific replay and preview
// behavior out of the required execution and headless rendering contracts.
type LiveCollapsePresenter interface{ SetLiveCollapse(bool) }
type SessionCostUpdater interface {
	UpdateSessionCost(cost float64, known bool)
}
type LiveThemePresenter interface{ SetTheme(style.UITheme) }
type PendingWritePresenter interface{ MarkPendingWriteResults(string) }
type PendingWriteQuery interface{ HasPendingWriteResult(int) bool }
type WriteResultPresenter interface{ TryCompleteWriteResult(int, string) bool }
type EditPreviewPresenter interface {
	ShowLiveEditDiff(index int, path, diff string)
	HasRenderedEditDiff(index int) bool
	ReplaceCompactEditOutput(index int, rendered string) bool
}
type ReplaySafety interface{ SafeToReplay() bool }
type TrackedRowInvalidator interface{ InvalidateTrackedRows() }
type UnexecutedPreviewResetter interface{ ResetUnexecutedPreviews(int) }
type PreviewTailInspector interface{ HasPreviewAfter(int) bool }
type ToolResultRecorder interface {
	RecordToolResult(int, string, string, bool)
}
type ToolResultLineChangesRecorder interface {
	RecordToolLineChanges(int, *evidence.LineChanges)
}
type ToolOutputStatsPresenter interface {
	RenderToolOutputWithStats(w io.Writer, output string, isError bool, collapseResults bool, theme style.UITheme, toolName string, toolArgs string, bodyWasStreamed bool, lineChanges *evidence.LineChanges)
}
type RichQuestionPresenter interface {
	AskUserOptionsQuestion(w io.Writer, theme style.UITheme, question string, options []tool.AskUserOption, recommended string) (string, error)
}

func (a *Agent) ShouldShowThinking() bool {
	live := a.LiveSettings()
	if !live.ShowThinking {
		return false
	}
	effort := strings.ToLower(strings.TrimSpace(live.ReasoningEffort))
	return effort != "off" && effort != "none"
}

func (a *Agent) NewTurnStreamRenderer(w io.Writer, theme style.UITheme, agentName, _ string) StreamRenderer {
	live := a.LiveSettings()
	var sr StreamRenderer
	if a != nil && a.UI != nil {
		sr = a.UI.NewStreamRenderer(w, theme, a.ShouldShowThinking(), live.StreamWrites, agentName)
	} else if a != nil && a.subagentStream != nil {
		sr = a.subagentStream
	} else {
		sr = &FallbackStreamRenderer{w: w}
	}
	if presenter, ok := sr.(interface{ SetLiveCollapse(bool) }); ok && a != nil {
		presenter.SetLiveCollapse(live.CollapseResults)
	}
	if presenter, ok := sr.(interface{ SetInteractiveQuestions(bool) }); ok {
		mode := strings.ToLower(strings.TrimSpace(live.AskUserMode))
		presenter.SetInteractiveQuestions(a != nil && a.UI != nil && a.Inquirer == nil &&
			mode != "auto_recommended" && mode != "disabled")
	}
	return sr
}
