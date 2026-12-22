package stream

import (
	"fmt"
	"io"
	"strings"

	"github.com/gni/loop/pkg/agent"
	domaintool "github.com/gni/loop/pkg/domain/tool"
	"github.com/gni/loop/pkg/ui/render"
	"github.com/gni/loop/pkg/ui/render/markdown"
	"github.com/gni/loop/pkg/ui/render/syntax"
	"github.com/gni/loop/pkg/ui/style"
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
}

func (sr *StreamRenderer) WriteToolCall(string) {}

func (sr *StreamRenderer) GetToolTitleLineNumber(index int) int {
	sr.mu.Lock()
	defer sr.mu.Unlock()

	if view := sr.liveCallViews[index]; view != nil && view.headerShown {
		if view.titleLine >= 0 || !sr.trackedRowsInvalidated || sr.liveVisibleCall == index {
			return max(0, view.titleLine)
		}
	}
	return -1
}

func (sr *StreamRenderer) DidStreamToolBody(index int) bool {
	sr.mu.Lock()
	defer sr.mu.Unlock()

	view := sr.liveCallViews[index]
	return view != nil && ((view.name == "write" || view.name == "edit" || view.name == "todo") && (view.bytes > 0 || view.compactLine != -1 || view.diffRendered) || (domaintool.NormalizeName(view.name) == "ask_user" && sr.interactiveQuestions && view.headerShown && view.completed && !view.failed))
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
			view.path = safeLiveLabel(target)
			status := render.ToolStatusSuccess
			if isError {
				status = render.ToolStatusError
			}
			if view.titleLine >= 0 {
				_ = ReplaceTrackedStreamLine(sr.w, view.titleLine, render.FormatToolTitleForWidth(render.RenderToolSymbol(normTool, status, sr.theme), normTool, "", sr.theme, width))
			}
			if view.compactLine >= 0 && sr.interactiveQuestions && isError {
				_ = ReplaceTrackedStreamLine(sr.w, view.compactLine, style.NewStyle().Foreground(sr.theme.Error).Render("  × failed"))
			}
			return
		}
		if normTool == "subagent" && view.compactLine >= 0 {
			note := "↳ completed"
			noteStyle := style.NewStyle().Foreground(sr.theme.TextMuted)
			if isError {
				note = "↳ failed"
				noteStyle = style.NewStyle().Foreground(sr.theme.Error)
			}
			_ = ReplaceTrackedStreamLine(sr.w, view.compactLine, noteStyle.Render(note))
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
			if normTool == "bash" {
				if safeTarget != "" {
					formatted := render.FormatBashCommandLineWithOptions(render.RenderToolSymbol(normTool, status, sr.theme), target, sr.theme, sr.bashSyntaxColor, sr.liveCollapse)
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
	}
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
		if ReplaceTrackedStreamLine(sr.w, position, "└  "+label) {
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
