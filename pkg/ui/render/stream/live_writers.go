package stream

import (
	"fmt"
	"strings"

	"github.com/gni/loop/pkg/ui/render/markdown"
	"github.com/gni/loop/pkg/ui/render/syntax"
	"github.com/gni/loop/pkg/ui/style"
)

func (sr *StreamRenderer) writeLiveBashLocked(view *liveCallView, delta string) {
	const maxTrackedBashLine = 16384
	delta = strings.ReplaceAll(delta, "\r\n", "\n")
	delta = strings.ReplaceAll(delta, "\r", "\n")
	textStyle := style.NewStyle().Foreground(sr.theme.Text)
	for delta != "" {
		end := strings.IndexByte(delta, '\n')
		fragment := delta
		if end >= 0 {
			fragment = delta[:end]
		}
		if sr.liveCollapse && view.bashLineIndex > 0 {
			// When collapsed, keep multiline bash commands folded onto their
			// first line; full command text remains in view.fullContent for
			// expansion and completion updates the (+N lines) suffix in place.
			if end < 0 {
				return
			}
			view.bashLineIndex++
			delta = delta[end+1:]
			continue
		}
		if view.bashLineIndex == 0 && !view.bashLineStarted && !view.codeLineOverflow &&
			strings.TrimSpace(view.codeLine.String()) == "" && strings.TrimSpace(fragment) == "" {
			if end >= 0 {
				view.codeLine.Reset()
				delta = delta[end+1:]
				continue
			}
			view.codeLine.WriteString(fragment)
			view.endsWithNewline = false
			return
		}
		if fragment != "" {
			cleaned := cleanBashCommandChunk(fragment)
			if cleaned != "" {
				if !view.bashLineStarted {
					if view.bashLineIndex > 0 {
						fmt.Fprint(sr.w, "  ")
					}
					if pending := cleanBashCommandChunk(view.codeLine.String()); pending != "" {
						fmt.Fprint(sr.w, textStyle.Render(pending))
					}
					view.bashLineStarted = true
				}
				fmt.Fprint(sr.w, textStyle.Render(cleaned))
				if !view.codeLineOverflow {
					if view.codeLine.Len()+len(cleaned) > maxTrackedBashLine {
						view.codeLine.Reset()
						view.codeLineOverflow = true
					} else {
						view.codeLine.WriteString(cleaned)
					}
				}
			}
		}
		if end < 0 {
			view.endsWithNewline = false
			return
		}
		sr.flushLiveBashLineLocked(view, true)
		delta = delta[end+1:]
	}
}

func (sr *StreamRenderer) flushLiveBashLineLocked(view *liveCallView, withNewline bool) {
	line := view.codeLine.String()
	overflow := view.codeLineOverflow
	lineIdx := view.bashLineIndex
	view.codeLine.Reset()
	view.codeLineOverflow = false
	view.bashLineStarted = false
	view.bashLineIndex++

	defer func() {
		if withNewline {
			fmt.Fprint(sr.w, "\n")
			view.endsWithNewline = true
		} else {
			view.endsWithNewline = false
		}
	}()

	if !sr.bashSyntaxColor || style.IsSyntaxDisabled(sr.theme.ChromaStyle) {
		return
	}
	if overflow {
		sr.requestLiveSyntaxRefreshLocked()
		return
	}
	if view.bashHighlighter == nil {
		view.bashHighlighter = syntax.NewBashCommandHighlighter(sr.theme)
	}
	styled := view.bashHighlighter.HighlightLine(line)
	if line == "" {
		return
	}
	if !strings.Contains(styled, "\x1b[") {
		return
	}

	width := markdown.RenderWidth(sr.w)
	if width <= 2 {
		sr.requestLiveSyntaxRefreshLocked()
		return
	}
	for _, r := range line {
		if r < ' ' || r > '~' {
			sr.requestLiveSyntaxRefreshLocked()
			return
		}
	}

	var fullRow string
	if lineIdx == 0 {
		fullRow = sr.liveToolTitle("bash", "") + styled
	} else {
		fullRow = "  " + styled
	}

	totalCells := 2 + len(line)
	if totalCells < width {
		if painter, ok := style.FindWriter[interface{ RepaintActiveScrollLine(string) bool }](sr.w); ok && painter.RepaintActiveScrollLine(fullRow) {
			return
		}
		if !sr.trackedRowsInvalidated {
			if position := GetNewlineCount(sr.w); position >= 0 &&
				ReplaceTrackedStreamLine(sr.w, position, fullRow) {
				return
			}
		}
		sr.requestLiveSyntaxRefreshLocked()
		return
	}

	wrapped := style.HardWrapAnsiLine(fullRow, width)
	expectedRows := (totalCells + width - 1) / width
	if len(wrapped) == expectedRows {
		if painter, ok := style.FindWriter[interface{ ReplaceScrollBlockBack(int, []string) bool }](sr.w); ok && painter.ReplaceScrollBlockBack(len(wrapped)-1, wrapped) {
			return
		}
	}
	sr.requestLiveSyntaxRefreshLocked()
}

func (sr *StreamRenderer) resyncLiveBashStateLocked(view *liveCallView) {
	content := strings.ReplaceAll(strings.ReplaceAll(view.fullContent.String(), "\r\n", "\n"), "\r", "\n")
	view.bytes = view.receivedBytes
	view.bashLineIndex = 0
	view.bashLineStarted = false
	view.codeLine.Reset()
	view.codeLineOverflow = false
	if sr.bashSyntaxColor {
		view.bashHighlighter = syntax.NewBashCommandHighlighter(sr.theme)
	} else {
		view.bashHighlighter = nil
	}
	if content == "" {
		view.endsWithNewline = false
		return
	}
	hasTrailingNL := strings.HasSuffix(content, "\n")
	lines := strings.Split(content, "\n")
	for len(lines) > 0 && strings.TrimSpace(lines[0]) == "" {
		lines = lines[1:]
	}
	if len(lines) == 0 {
		view.endsWithNewline = false
		return
	}
	completedLines := lines
	if hasTrailingNL {
		completedLines = lines[:len(lines)-1]
	} else if len(lines) > 0 {
		completedLines = lines[:len(lines)-1]
		// The final partial line was already painted by ReplayActiveTurn.
		view.codeLineOverflow = true
		view.bashLineStarted = true
	}
	for _, line := range completedLines {
		cleaned := cleanBashCommandChunk(line)
		if view.bashHighlighter != nil {
			_ = view.bashHighlighter.HighlightLine(cleaned)
		}
		view.bashLineIndex++
	}
	view.endsWithNewline = hasTrailingNL
}

func cleanBashCommandChunk(s string) string {
	return strings.Map(func(r rune) rune {
		if (r < 32 && r != '\t') || r == 127 {
			return -1
		}
		return r
	}, s)
}

// writeLiveCodeLocked prints every incoming fragment immediately. Once a
// newline arrives, the completed logical line can be recolored in place.
func (sr *StreamRenderer) writeLiveCodeLocked(view *liveCallView, delta string) {
	const maxTrackedLine = 4096
	for delta != "" {
		end := strings.IndexByte(delta, '\n')
		fragment := delta
		if end >= 0 {
			fragment = delta[:end]
		}
		if fragment != "" {
			fmt.Fprint(sr.w, fragment)
			if !view.codeLineOverflow {
				if view.codeLine.Len()+len(fragment) > maxTrackedLine {
					view.codeLine.Reset()
					view.codeLineOverflow = true
				} else {
					view.codeLine.WriteString(fragment)
				}
			}
		}
		if end < 0 {
			return
		}
		sr.flushLiveCodeLineLocked(view)
		fmt.Fprint(sr.w, "\n")
		delta = delta[end+1:]
	}
}

// flushLiveCodeLineLocked recolors only the current visible row. The plain
// text is already on screen; a failed repaint must never duplicate the body.
func (sr *StreamRenderer) flushLiveCodeLineLocked(view *liveCallView) {
	line := view.codeLine.String()
	overflow := view.codeLineOverflow
	view.codeLine.Reset()
	view.codeLineOverflow = false
	if style.IsSyntaxDisabled(sr.theme.ChromaStyle) {
		return
	}
	if overflow {
		sr.requestLiveSyntaxRefreshLocked()
		return
	}
	if line == "" {
		return
	}

	width := markdown.RenderWidth(sr.w)
	if width <= 1 || len(line) >= width {
		sr.requestLiveSyntaxRefreshLocked()
		return
	}
	for _, r := range line {
		// Tabs, control characters and wide glyphs do not have a reliable
		// one-byte-per-cell mapping for single-row terminal replacement.
		if r < ' ' || r > '~' {
			sr.requestLiveSyntaxRefreshLocked()
			return
		}
	}

	// Use the streamed file extension, as in the previously working live
	// write renderer. Do not run a second lexer-resolution path here.
	language := DetectLangFromPath(view.path)
	if language == "plaintext" {
		if view.language == "" {
			view.language = DetectLangFromContent(line)
		}
		if view.language != "" {
			language = view.language
		}
	}
	var colored strings.Builder
	if err := syntax.HighlightWithoutTrailingNewline(&colored, line, language, sr.theme.ChromaStyle); err != nil {
		sr.requestLiveSyntaxRefreshLocked()
		return
	}
	// If a destination arrived after the source, the history renderer will
	// have a more reliable lexer than the live preview had at this point.
	if view.path == "" {
		sr.requestLiveSyntaxRefreshLocked()
	}
	if !strings.Contains(colored.String(), "\x1b[") {
		if language != "plaintext" {
			sr.requestLiveSyntaxRefreshLocked()
		}
		return
	}
	// Prefer the direct terminal row repaint. Unlike printing cursor controls
	// through the stream, it preserves the writer's tracking and scroll state.
	if painter, ok := style.FindWriter[interface{ RepaintActiveScrollLine(string) bool }](sr.w); ok && painter.RepaintActiveScrollLine(colored.String()) {
		return
	}
	// One last tracked-row attempt for non-interactive writers and terminals
	// that temporarily cannot repaint their current row.
	if !sr.trackedRowsInvalidated {
		if position := GetNewlineCount(sr.w); position >= 0 &&
			ReplaceTrackedStreamLine(sr.w, position, colored.String()) {
			return
		}
	}
	sr.requestLiveSyntaxRefreshLocked()
}

// requestLiveSyntaxRefreshLocked does not redraw while a model is streaming;
// doing so would replay incomplete tool arguments. The REPL consumes the flag
// after the turn, when saved history can be rendered correctly.
func (sr *StreamRenderer) requestLiveSyntaxRefreshLocked() {
	if refresher, ok := style.FindWriter[interface{ MarkSyntaxRefresh() }](sr.w); ok {
		refresher.MarkSyntaxRefresh()
	}
}

// liveToolTitle matches the final tool title's path formatting so previews
// do not alternate between absolute and relative paths during execution.
