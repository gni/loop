package stream

import (
	"fmt"
	"io"
	"strings"

	"loop/pkg/agent"
	domaintool "loop/pkg/domain/tool"
	"loop/pkg/ui/render"
	"loop/pkg/ui/render/markdown"
	"loop/pkg/ui/render/syntax"
	"loop/pkg/ui/style"
)

// ObserveToolLifecycle keeps the renderer's per-call state keyed by the
// stable local ID. Provider indices are only used to look up the owning call.
func (sr *StreamRenderer) ObserveToolLifecycle(event agent.ToolLifecycleEvent) {
	sr.mu.Lock()
	defer sr.mu.Unlock()
	sr.toolStates[event.CallID] = event
	sr.toolIDs[event.Index] = event.CallID
}

// SetSequentialToolResults disables speculative result rows. Tool output then
// follows the owning preview directly, even if a previous preview scrolled out
// of the terminal's redrawable region.
func (sr *StreamRenderer) SetSequentialToolResults(enabled bool) {
	sr.mu.Lock()
	defer sr.mu.Unlock()
	sr.sequentialResults = enabled
}

func (sr *StreamRenderer) StartToolCall(toolName string, toolCallIndex int) {
	sr.mu.Lock()
	defer sr.mu.Unlock()
	if toolCallIndex < 0 {
		return
	}

	sr.endThinking()
	if sr.pendingThoughtTextGap {
		fmt.Fprint(sr.w, "\n")
		sr.pendingThoughtTextGap = false
	}
	// finishLiveTextLocked already ends the prior text on a fresh line.
	// Do not add a second newline before the streamed tool title.
	hadText := sr.hasWrittenText
	sr.finishLiveTextLocked()
	if hadText {
		// Separate assistant prose from any following tool, not just bash.
		fmt.Fprint(sr.w, "\n")
	}
	sr.hasWrittenText = false

	if sr.parser != nil {
		if sr.parser.ActiveToolName != "" && sr.parser.ActiveToolIndex == toolCallIndex {
			sr.parser.ActiveToolName = toolName
			return
		}
		if sr.parser.ActiveToolName != "" {
			previousWrite := sr.parser.ActiveToolName == "write" && sr.parser.TitlePrinted
			sr.flushActiveToolLocked()
			if previousWrite && toolName == "write" {
				// The previous preview has ended its line; leave one empty row
				// before starting another file's live content.
				fmt.Fprint(sr.w, "\n")
			}
		}
		sr.parser.ActiveToolIndex = toolCallIndex
		sr.parser.EnsureTrackingIndex()
		sr.parser.ToolTitleLineNumbers[toolCallIndex] = -1
		sr.parser.ToolTitlePrinted[toolCallIndex] = false
		sr.parser.ToolBodyStreamed[toolCallIndex] = false
		sr.parser.ActiveToolName = toolName
		sr.parser.TitlePrinted = false
		sr.parser.Path = ""
		sr.parser.PathPrinted = false
		sr.parser.IsContent = false
		sr.parser.IsPath = false
		sr.parser.OutputBuf.Reset()
		sr.parser.LineBuffer.Reset()
		sr.parser.InString = false
		sr.parser.InEscape = false
		sr.parser.resetEscapeState()
		sr.parser.CurrentKey = ""
		sr.parser.InValue = false
		sr.parser.Buf.Reset()
		sr.parser.GuessedLang = ""
		sr.parser.BodyEndsWithNewline = false
		sr.parser.NeedsLeadingNewline = false

		// Show a provisional write title as soon as the tool name arrives.
		// Waiting for its path or first content chunk can leave users staring
		// at an idle terminal while the model is actively generating.
		if sr.parser.StreamWrites && sr.parser.CanPrintTitle() {
			sr.parser.PrintStreamTitle(sr.w, sr.theme)
		}
	}
}

func (sr *StreamRenderer) WriteToolCall(content string) {
	if len(content) > 0 {
		sr.runBeforeWrite()
	}
	sr.mu.Lock()
	defer sr.mu.Unlock()

	if sr.parser != nil {
		sr.parser.Feed(content, sr.w, sr.theme)
	}
}

func (sr *StreamRenderer) GetToolTitleLineNumber(index int) int {
	sr.mu.Lock()
	defer sr.mu.Unlock()

	if view := sr.liveCallViews[index]; view != nil && view.headerShown {
		if view.titleLine >= 0 || !sr.trackedRowsInvalidated || sr.liveVisibleCall == index {
			return max(0, view.titleLine)
		}
		return -1
	}
	if sr.parser == nil || index < 0 || index >= len(sr.parser.ToolTitleLineNumbers) {
		return -1
	}
	// Line counts can be unavailable for direct terminal writers. Remember
	// that a title was printed even after Flush() switches the active index.
	if sr.parser.ToolTitlePrinted[index] && sr.parser.ToolTitleLineNumbers[index] < 0 {
		return 0
	}
	if sr.parser.TitlePrinted && sr.parser.ActiveToolIndex == index && sr.parser.ToolTitleLineNumbers[index] < 0 {
		return 0
	}
	return sr.parser.ToolTitleLineNumbers[index]
}

func (sr *StreamRenderer) DidStreamToolBody(index int) bool {
	sr.mu.Lock()
	defer sr.mu.Unlock()

	if view := sr.liveCallViews[index]; view != nil && ((view.name == "write" || view.name == "edit" || view.name == "todo") && (view.bytes > 0 || view.compactLine != -1 || view.diffRendered) || (domaintool.NormalizeName(view.name) == "ask_user" && sr.interactiveQuestions && view.headerShown && view.completed && !view.failed)) {
		return true
	}
	return sr.parser != nil && index >= 0 && index < len(sr.parser.ToolBodyStreamed) && sr.parser.ToolBodyStreamed[index]
}

func (sr *StreamRenderer) CompleteToolCall(index int, toolName string, toolArgs string, isError bool) {
	sr.mu.Lock()
	defer sr.mu.Unlock()

	if id, tracked := sr.toolIDs[index]; tracked {
		// Do not update the title of a different call if the provider's
		// streamed indices were inconsistent with its final response.
		if current, exists := sr.toolStates[id]; exists && current.Name != "" && current.Name != toolName {
			return
		}
	}
	width := markdown.RenderWidth(sr.w)
	if view := sr.liveCallViews[index]; view != nil && view.headerShown {
		view.completed = true
		view.failed = isError
		target := render.ExtractToolTarget(toolName, toolArgs)
		if target == "" {
			target = view.path
		}
		normTool := domaintool.NormalizeName(toolName)
		if normTool == "ask_user" {
			// The question card / Q&A body owns the complete question text.
			// Update the heading icon status and compact status row cleanly.
			view.path = safeLiveLabel(target)
			status := render.ToolStatusSuccess
			if isError {
				status = render.ToolStatusError
			}
			if view.titleLine >= 0 {
				_ = ReplaceTrackedStreamLine(sr.w, view.titleLine, render.FormatToolTitleForWidth(render.RenderToolSymbol(normTool, status, sr.theme), normTool, "", sr.theme, width))
			}
			if view.compactLine >= 0 && sr.interactiveQuestions {
				note := "↳ answered"
				if isError {
					note = "↳ failed"
				}
				_ = ReplaceTrackedStreamLine(sr.w, view.compactLine, style.NewStyle().Foreground(sr.theme.TextMuted).Render(note))
			}
			return
		}
		status := render.ToolStatusSuccess
		if isError {
			status = render.ToolStatusError
		}
		safeTarget := safeLiveLabel(target)
		if safeTarget != "" {
			view.path = safeTarget
		}
		if view.titleLine >= 0 {
			if toolName == "bash" {
				if safeTarget != "" {
					formatted := render.FormatBashCommandLineWithOptions(render.RenderToolSymbol(toolName, status, sr.theme), target, sr.theme, sr.bashSyntaxColor, sr.liveCollapse)
					if !strings.Contains(formatted, "\n") {
						if ReplaceTrackedStreamLine(sr.w, view.titleLine, formatted) {
							view.lastRenderedPath = safeTarget
						}
					}
				}
			} else if ReplaceTrackedStreamLine(sr.w, view.titleLine, render.FormatToolTitleForWidth(render.RenderToolSymbol(toolName, status, sr.theme), toolName, safeTarget, sr.theme, width)) {
				view.lastRenderedPath = safeTarget
			}
		}
		return
	}
	if sr.parser == nil || index < 0 || index >= len(sr.parser.ToolTitleLineNumbers) {
		return
	}
	if sr.parser.ToolTitleLineNumbers[index] < 0 {
		return
	}
	target := render.ExtractToolTarget(toolName, toolArgs)
	if target == "" && sr.parser.Path != "" {
		target = sr.parser.Path
	}
	status := render.ToolStatusSuccess
	if isError {
		status = render.ToolStatusError
	}
	symbol := render.RenderToolSymbol(toolName, status, sr.theme)
	if toolName == "bash" || render.IsCommandLikeTool(toolName) {
		if strings.TrimSpace(target) == "" {
			return
		}
		ReplaceTrackedStreamLine(sr.w, sr.parser.ToolTitleLineNumbers[index], render.FormatBashCommandLineWithOptions(symbol, target, sr.theme, sr.bashSyntaxColor, sr.liveCollapse))
		return
	}
	ReplaceTrackedStreamLine(sr.w, sr.parser.ToolTitleLineNumbers[index], render.FormatToolTitleForWidth(symbol, toolName, target, sr.theme, width))
}

// HasPendingWriteResult reports whether a streamed write or edit has an inline completion row.
func (sr *StreamRenderer) HasPendingWriteResult(index int) bool {
	sr.mu.Lock()
	defer sr.mu.Unlock()
	_, ok := sr.writeResultLines[index]
	return ok
}

// TryCompleteWriteResult resolves the reserved row belonging to this tool
// index. If it scrolled offscreen, the renderer still forgets the slot.
func (sr *StreamRenderer) TryCompleteWriteResult(index int, line string) bool {
	sr.mu.Lock()
	defer sr.mu.Unlock()
	position, exists := sr.writeResultLines[index]
	if view := sr.liveCallViews[index]; view != nil {
		view.result = line
	}
	if !exists || strings.ContainsAny(line, "\r\n") {
		return false
	}
	// This call has finished even if its row scrolled offscreen. Forget the
	// slot so deferred cleanup cannot mislabel a successful operation as
	// "Not executed" during a later resize or terminal repaint.
	delete(sr.writeResultLines, index)
	return ReplaceTrackedStreamLine(sr.w, position, line)
}

// MarkPendingWriteResults prevents unfinished preview rows from reporting a
// successful save when execution was interrupted or denied.
func (sr *StreamRenderer) MarkPendingWriteResults(label string) {
	sr.mu.Lock()
	defer sr.mu.Unlock()
	for index, position := range sr.writeResultLines {
		if ReplaceTrackedStreamLine(sr.w, position, "⎿  "+label) {
			delete(sr.writeResultLines, index)
		}
	}
}

// NewShellOutputWriter adds presentation colors without altering captured tool
// results. Its caller serializes stdout and stderr before writing here.
func (sr *StreamRenderer) NewShellOutputWriter(w io.Writer, arguments string) io.Writer {
	sr.mu.Lock()
	theme := sr.theme
	enabled := sr.bashSyntaxColor
	sr.mu.Unlock()
	if !enabled {
		return w
	}
	return syntax.NewShellOutputWriter(w, render.ExtractToolTarget("bash", arguments), theme)
}

// RenderShellOutputNotice uses the live cache's line count without loading or
// highlighting an entire command log just to show its collapsed state.
func (sr *StreamRenderer) RenderShellOutputNotice(w io.Writer, lines int, theme style.UITheme) {
	render.RenderCollapsedNotice(w, lines, theme)
}
