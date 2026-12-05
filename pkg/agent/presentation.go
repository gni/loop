package agent

import (
	"io"
	"loop/pkg/domain/evidence"
	"loop/pkg/ui/style"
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
	SetPrompt(prompt string)
}

type TurnLoader interface {
	Pause()
	Resume()
}

type SubagentCancellationDecision uint8

const (
	SubagentCancellationContinue SubagentCancellationDecision = iota
	SubagentCancellationSkipCurrent
	SubagentCancellationStopAll
)

type AgentUI interface {
	DrawStatusBar(w io.Writer, theme style.UITheme)
	DrawPromptSeparator(w io.Writer, showThinking bool, reasoningEffort string, theme style.UITheme, spinnerFrame string)
	NewStreamRenderer(w io.Writer, theme style.UITheme, showThinking bool, streamWrites bool, agentName string) StreamRenderer
	SetCollapseStatus(collapsed bool)
	UpdateStatus(model string, promptTokens, completionTokens, currentCompletionTokens int, contextLimit int, isGenerating bool, tps float64, activeTasks int, showTokens bool)
	UpdatePlanStatus(completed, total int)
	DrawStatsLine(w io.Writer, theme style.UITheme, spinnerFrame string, statsText string)
	AskForApproval(w io.Writer, theme style.UITheme, allowSession bool) (bool, bool)
	AskUserQuestion(w io.Writer, theme style.UITheme, question string, options []string, recommended string) (string, error)
	AskForSubagentCancellation(w io.Writer, theme style.UITheme, agentName string) SubagentCancellationDecision
	RenderToolHeader(w io.Writer, theme style.UITheme, toolName string, toolArgs string)
	RenderToolOutput(w io.Writer, output string, isError bool, collapseResults bool, theme style.UITheme, toolName string, toolArgs string, bodyWasStreamed bool)
	SetCursorHidden(hidden bool)
	RenderGenerationError(w io.Writer, message string, theme style.UITheme)
}

// Optional renderer capabilities keep terminal-specific replay and preview
// behavior out of the required execution and headless rendering contracts.
type LiveCollapsePresenter interface{ SetLiveCollapse(bool) }
type LiveThemePresenter interface{ SetTheme(style.UITheme) }
type PendingWritePresenter interface{ MarkPendingWriteResults(string) }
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
type ProgressCallTracker interface{ TrackProgressCall(int) }

func (a *Agent) ShouldShowThinking() bool {
	live := a.LiveSettings()
	if !live.ShowThinking {
		return false
	}
	effort := strings.ToLower(strings.TrimSpace(live.ReasoningEffort))
	return effort != "off" && effort != "none"
}

func (a *Agent) NewTurnStreamRenderer(w io.Writer, theme style.UITheme, agentName, prompt string) StreamRenderer {
	live := a.LiveSettings()
	var sr StreamRenderer
	if a != nil && a.UI != nil {
		sr = a.UI.NewStreamRenderer(w, theme, a.ShouldShowThinking(), live.StreamWrites, agentName)
	} else {
		sr = &FallbackStreamRenderer{w: w}
	}
	sr.SetPrompt(prompt)
	if presenter, ok := sr.(interface{ SetLiveCollapse(bool) }); ok && a != nil {
		presenter.SetLiveCollapse(live.CollapseResults)
	}
	if presenter, ok := sr.(interface{ SetInteractiveQuestions(bool) }); ok {
		presenter.SetInteractiveQuestions(a != nil && a.UI != nil && a.Inquirer == nil &&
			live.AskUserMode != "auto_recommended")
	}
	return sr
}
