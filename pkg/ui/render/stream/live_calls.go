package stream

import (
	"fmt"
	"strings"

	"github.com/gni/loop/pkg/domain/evidence"
	domaintool "github.com/gni/loop/pkg/domain/tool"
	"github.com/gni/loop/pkg/ui/render"
	"github.com/gni/loop/pkg/ui/render/markdown"
	"github.com/gni/loop/pkg/ui/render/syntax"
	"github.com/gni/loop/pkg/ui/style"
)

// liveCallView records what the terminal has already displayed for a call.
// Tool arguments can be previewed during generation. Execution
// results for all tools are published by the engine, never by this preview.
type liveCallView struct {
	name             string
	path             string
	titleLine        int
	headerShown      bool
	lastRenderedPath string
	bytes            int // Bytes actually shown, not hidden by collapse.
	receivedBytes    int
	compactTail      []rune
	compactLine      int // -1: no row; -2: emitted but not trackable.
	endsWithNewline  bool
	codeLine         strings.Builder
	codeLineOverflow bool
	bashLineIndex    int
	bashLineStarted  bool
	bashHighlighter  *syntax.BashCommandHighlighter
	language         string
	fullContent      strings.Builder // Semantic source, including hidden chunks.
	editDiff         string
	diffRendered     bool
	result           string
	output           string
	arguments        string
	lineChanges      *evidence.LineChanges
	resultRecorded   bool
	streamComplete   bool
	completed        bool
	failed           bool
}

// SetLiveCollapse changes the presentation of subsequent tool and reasoning
// chunks without restarting the stream or changing tool arguments.
func (sr *StreamRenderer) SetLiveCollapse(collapsed bool) {
	sr.mu.Lock()
	defer sr.mu.Unlock()
	if sr.liveCollapse == collapsed {
		return
	}
	sr.liveCollapse = collapsed
	if sr.inThinking && !collapsed && sr.reasoningCollapsed {
		sr.reasoningCollapsed = false
		sr.reasoningSummaryLine = -1
		if sr.markdownEnabled {
			sr.rehydrateLiveThinkingLocked()
		}
	}
}

// IsLiveCollapsed reports whether live tool previews are currently collapsed.
func (sr *StreamRenderer) IsLiveCollapsed() bool {
	sr.mu.Lock()
	defer sr.mu.Unlock()
	return sr.liveCollapse
}

// SetInteractiveQuestions gives the question menu ownership of question text.
// Automatic answers still need their question displayed by the live preview.
func (sr *StreamRenderer) SetInteractiveQuestions(enabled bool) {
	sr.mu.Lock()
	sr.interactiveQuestions = enabled
	sr.mu.Unlock()
}

// safeLiveLabel strips ANSI escape sequences, control characters, and bidi
// overrides from model-supplied labels while keeping grapheme clusters intact.
func safeLiveLabel(value string) string {
	cleaned := strings.ReplaceAll(style.SanitizeTerminalText(value), "\n", "")
	return strings.TrimSpace(style.TruncateCells(cleaned, 240))
}

// ShowLiveToolContent is called in model-stream order. It never writes a file
// and never runs a tool. It appends actual decoded text deltas, rather than
// rewriting an arbitrarily sized block of terminal rows. Writes stream even
// before their filename arrives; edits retain their target-based diff preview.
func (sr *StreamRenderer) ShowLiveToolContent(index int, name, path, delta string) {
	name = safeLiveLabel(name)
	if name == "" {
		return
	}
	normName := domaintool.NormalizeName(name)
	sr.runBeforeWrite()
	sr.mu.Lock()
	defer sr.mu.Unlock()
	if sr.liveCallViews == nil {
		sr.liveCallViews = make(map[int]*liveCallView)
	}
	view := sr.liveCallViews[index]
	if view == nil {
		view = &liveCallView{name: normName, titleLine: -1, compactLine: -1, endsWithNewline: true}
		sr.liveCallViews[index] = view
	}
	rawPath := path
	path = safeLiveLabel(path)
	if path != "" && normName != "ask_user" {
		view.path = path
	}
	// A call whose preview was closed by early execution or a later call
	// must not reopen when the provider sends trailing argument fragments.
	if view.headerShown && sr.liveActiveCall != index {
		return
	}
	name = normName
	if name == "bash" && delta == "" && rawPath != "" && view.fullContent.Len() == 0 {
		delta = style.StripAnsi(strings.ToValidUTF8(rawPath, ""))
	}
	view.receivedBytes += len(delta)
	view.fullContent.WriteString(delta)
	if !view.headerShown && (name == "write" || name == "edit") {
		if view.path == "" && view.fullContent.Len() == 0 {
			return
		}
		// A write or edit can start with an unnamed heading as soon as content
		// arrives. Keep its eventual filename in this same call instead of
		// appending a second heading below the source.
		delta = view.fullContent.String()
	}
	if !view.headerShown {
		isInteractiveAsk := name == "ask_user" && sr.interactiveQuestions
		sr.endThinking()
		if sr.pendingThoughtTextGap {
			if !isInteractiveAsk {
				fmt.Fprint(sr.w, "\n")
			}
			sr.pendingThoughtTextGap = false
		} else if sr.hasWrittenText {
			// Assistant prose and the following tool are separate blocks.
			sr.finishLiveTextLocked()
			if !isInteractiveAsk {
				fmt.Fprint(sr.w, "\n")
			}
		}
		sr.finishLiveTextLocked()
		sr.hasWrittenText = false
		if sr.liveActiveCall >= 0 {
			if old := sr.liveCallViews[sr.liveActiveCall]; old != nil {
				sr.endLiveCallLocked(sr.liveActiveCall, old)
				// The reserved row becomes the preceding call's result.
				// Leave a blank separator before the next preview.
				if !isInteractiveAsk {
					fmt.Fprint(sr.w, "\n")
				}
			}
		} else if sr.liveResultGap {
			// Early execution already closed the previous preview to publish
			// its verified result. Add the same separator as the normal path.
			if !isInteractiveAsk {
				fmt.Fprint(sr.w, "\n")
			}
		}
		sr.liveResultGap = false
		titlePath := view.path
		if name == "ask_user" && sr.interactiveQuestions {
			// Skip the "? ask_user" tool header for interactive questions; the
			// single live drafting line transitions straight into the Question card.
			view.titleLine = -1
		} else {
			if name == "ask_user" {
				titlePath = ""
			}
			title := sr.liveToolTitle(name, titlePath)
			view.titleLine = GetNewlineCount(sr.w)
			if name == "bash" {
				fmt.Fprint(sr.w, title)
			} else {
				fmt.Fprintln(sr.w, title)
			}
		}
		view.headerShown = true
		sr.liveReplayEvents = append(sr.liveReplayEvents, liveReplayEvent{kind: "tool", index: index})
		view.lastRenderedPath = view.path
		view.endsWithNewline = name != "bash"
		sr.liveActiveCall = index
		sr.liveVisibleCall = index
	} else if view.path != "" && view.path != view.lastRenderedPath {
		if ReplaceTrackedStreamLine(sr.w, view.titleLine, sr.liveToolTitle(name, view.path)) {
			view.lastRenderedPath = view.path
		}
	}
	if name == "edit" && view.diffRendered {
		return
	}
	if (sr.liveCollapse && name != "bash" && name != "todo" && (name == "write" || delta != "" || view.compactLine != -1)) || name == "edit" || name == "ask_user" || name == "subagent" {
		// Keep only a bounded excerpt for the compact progress row.
		// Edit and ask_user always use this single-line live stream while
		// receiving arguments (both collapsed and uncollapsed), then transition
		// to the full diff or complete question card once ready.
		for _, r := range delta {
			view.compactTail = append(view.compactTail, r)
			if len(view.compactTail) > 96 {
				view.compactTail = view.compactTail[len(view.compactTail)-96:]
			}
		}
		// Never stream a hidden file body: keep one mutable progress row.
		// An unfinished visible line from before Ctrl+O must be terminated
		// before drawing the progress indicator.
		if !view.endsWithNewline {
			fmt.Fprint(sr.w, "\n")
			view.endsWithNewline = true
			view.codeLine.Reset()
			view.codeLineOverflow = false
			sr.requestLiveSyntaxRefreshLocked()
		}
		sr.showCollapsedLiveCallLocked(index, view)
		return
	}
	if view.compactLine != -1 {
		// Expanding during a call resumes new content. The final redraw
		// restores any earlier bytes deliberately hidden by collapse.
		view.compactLine = -1
		sr.requestLiveSyntaxRefreshLocked()
	}
	if delta == "" {
		return
	}
	// The stream collector has already decoded JSON string escapes and
	// filtered terminal control characters. Preserve real newlines here.
	if name == "write" {
		sr.writeLiveCodeLocked(view, delta)
		view.endsWithNewline = strings.HasSuffix(delta, "\n")
	} else if name == "bash" {
		sr.writeLiveBashLocked(view, delta)
	} else {
		fmt.Fprint(sr.w, delta)
		view.endsWithNewline = strings.HasSuffix(delta, "\n")
	}
	view.bytes += len(delta)
}

func formatAskUserHeaderLine(theme style.UITheme) string {
	badge := style.NewStyle().Foreground(theme.Highlight).Bold(true).Render("?")
	title := style.NewStyle().Foreground(theme.Primary).Bold(true).Render("Question")
	return badge + " " + title
}

func formatAskUserDraftLine(theme style.UITheme, clean string, maxExcerpt int) string {
	header := formatAskUserHeaderLine(theme)
	muted := style.NewStyle().Foreground(theme.TextMuted)
	if clean != "" && maxExcerpt > 0 {
		return header + muted.Render(": "+clean)
	}
	return header + muted.Render("…")
}

// showCollapsedLiveCallLocked updates a single compact progress row instead of
// streaming file content. The source still accumulates in the tool sequencer.
func (sr *StreamRenderer) showCollapsedLiveCallLocked(index int, view *liveCallView) {
	clean := safeLiveLabel(strings.Join(strings.Fields(string(view.compactTail)), " "))
	maxExcerpt := 72
	if width := markdown.RenderWidth(sr.w); width > 0 && width < 100 {
		maxExcerpt = max(0, width-28)
	}
	clean = render.TailCells(clean, maxExcerpt)
	var line string
	if view.name == "ask_user" {
		if !sr.interactiveQuestions {
			return
		}
		line = formatAskUserDraftLine(sr.theme, clean, maxExcerpt)
	} else if view.name == "subagent" {
		label := "↳ drafting task…"
		if clean != "" && maxExcerpt > 0 {
			label = "↳ drafting task: " + clean
		}
		line = style.NewStyle().Foreground(sr.theme.TextMuted).Render(label)
	} else {
		label := fmt.Sprintf("↳ receiving %s #%d (%d bytes)", view.name, index+1, view.receivedBytes)
		if clean != "" && maxExcerpt > 0 {
			label = fmt.Sprintf("↳ receiving %s #%d: %s", view.name, index+1, clean)
		}
		line = style.NewStyle().Foreground(sr.theme.TextMuted).Render(label)
	}
	if view.compactLine != -1 {
		// If the row scrolled away, leave the earlier progress text alone.
		if view.compactLine >= 0 {
			_ = ReplaceTrackedStreamLine(sr.w, view.compactLine, line)
		}
		return
	}
	view.compactLine = GetNewlineCount(sr.w)
	if view.compactLine < 0 {
		view.compactLine = -2 // Printed once on a non-repaintable writer.
	}
	fmt.Fprintln(sr.w, line)
	view.endsWithNewline = true
}

// ShowLiveEditDiff replaces the single-line "↳ receiving edit" progress row
// with the theme-styled diff once an edit call's arguments are complete (when
// uncollapsed). When collapsed, the diff is retained for replay and the compact
// progress row stays in place for the final one-line summary.
func (sr *StreamRenderer) ShowLiveEditDiff(index int, path, diff string) {
	if diff == "" {
		return
	}
	sr.mu.Lock()
	defer sr.mu.Unlock()
	view := sr.liveCallViews[index]
	if view == nil || view.name != "edit" || !view.headerShown {
		return
	}
	if safePath := safeLiveLabel(path); safePath != "" {
		view.path = safePath
		if safePath != view.lastRenderedPath && view.titleLine >= 0 {
			if ReplaceTrackedStreamLine(sr.w, view.titleLine, sr.liveToolTitle("edit", safePath)) {
				view.lastRenderedPath = safePath
			}
		}
	}
	view.editDiff = diff
	if sr.liveCollapse {
		return
	}
	if sr.liveActiveCall != index {
		return
	}
	styledLines := render.FormatEditDiffLines(diff, sr.theme)
	if len(styledLines) == 0 {
		return
	}
	sr.replaceCompactRowWithLinesLocked(view, styledLines, true)
	view.diffRendered = true
	view.bytes = len(diff)
	view.endsWithNewline = true
}

// HasRenderedEditDiff reports whether an edit preview already painted its full
// diff lines on screen, so finalization only needs to write the summary row.
func (sr *StreamRenderer) HasRenderedEditDiff(index int) bool {
	sr.mu.Lock()
	defer sr.mu.Unlock()
	view := sr.liveCallViews[index]
	return view != nil && view.diffRendered
}

// ReplaceCompactEditOutput replaces an edit's compact progress row in place
// with the finalized multi-line output (diff + summary) when the progress row
// is still the latest row on screen (for example in XML mode or when live diff
// preview was unavailable).
func (sr *StreamRenderer) ReplaceCompactEditOutput(index int, rendered string) bool {
	trimmed := strings.TrimRight(rendered, "\r\n")
	if trimmed == "" {
		return false
	}
	lines := strings.Split(trimmed, "\n")
	sr.mu.Lock()
	defer sr.mu.Unlock()
	view := sr.liveCallViews[index]
	if view == nil || view.name != "edit" || view.compactLine == -1 {
		return false
	}
	if view.compactLine == -2 {
		// Non-repaintable writer: emit the finalized output directly only if
		// no later call preview sits beneath this call.
		for idx, other := range sr.liveCallViews {
			if idx > index && other != nil && other.headerShown && !other.resultRecorded {
				return false
			}
		}
		delete(sr.writeResultLines, index)
		view.compactLine = -1
		for _, line := range lines {
			fmt.Fprintln(sr.w, line)
		}
		view.result = lines[len(lines)-1]
		view.diffRendered = !sr.liveCollapse
		view.endsWithNewline = true
		return true
	}
	if GetNewlineCount(sr.w) != view.compactLine+1 {
		return false
	}
	if !sr.replaceCompactRowWithLinesLocked(view, lines, false) {
		return false
	}
	delete(sr.writeResultLines, index)
	view.result = lines[len(lines)-1]
	view.diffRendered = !sr.liveCollapse
	view.endsWithNewline = true
	return true
}

// replaceCompactRowWithLinesLocked replaces view.compactLine with lines[0] when
// it is the last rendered row and appends lines[1:] directly below it.
func (sr *StreamRenderer) replaceCompactRowWithLinesLocked(view *liveCallView, lines []string, appendOnFailure bool) bool {
	if len(lines) == 0 {
		return false
	}
	replaced := false
	if view.compactLine >= 0 && GetNewlineCount(sr.w) == view.compactLine+1 {
		first := lines[0]
		width := markdown.RenderWidth(sr.w)
		if width > 0 && style.CellWidth(first) >= width {
			wrapped := style.HardWrapAnsiLine(first, width)
			if len(wrapped) > 0 && ReplaceTrackedStreamLine(sr.w, view.compactLine, wrapped[0]) {
				replaced = true
				for _, extra := range wrapped[1:] {
					fmt.Fprintln(sr.w, extra)
				}
				sr.requestLiveSyntaxRefreshLocked()
			}
		} else if ReplaceTrackedStreamLine(sr.w, view.compactLine, first) {
			replaced = true
		}
		if replaced {
			view.compactLine = -1
			for _, line := range lines[1:] {
				fmt.Fprintln(sr.w, line)
			}
			return true
		}
	}
	if !appendOnFailure {
		return false
	}
	view.compactLine = -1
	for _, line := range lines {
		fmt.Fprintln(sr.w, line)
	}
	return false
}

// writeLiveBashLocked streams every incoming bash command fragment immediately
// as it arrives, then recolors each completed line in place (including embedded
// heredocs like `python3 - <<'PY'`) once a newline or tool completion arrives.
func (sr *StreamRenderer) liveToolTitle(name, path string) string {
	symbol := render.RenderToolSymbol(name, render.ToolStatusPending, sr.theme)
	if name == "bash" {
		return render.FormatBashCommandLine(symbol, "", sr.theme) + " "
	}
	return render.FormatToolTitleForWidth(symbol, name, path, sr.theme, markdown.RenderWidth(sr.w))
}

// BeginToolExecution repeats a heading only if another call's preview now
// occupies the output tail. Execution output stays attached to its own call.
func (sr *StreamRenderer) BeginToolExecution(index int, name, arguments string) {
	sr.mu.Lock()
	defer sr.mu.Unlock()
	view := sr.liveCallViews[index]
	if view == nil {
		return
	}
	if view.headerShown && (name == "write" || name == "edit") {
		return
	}
	if view.headerShown && sr.liveVisibleCall == index {
		if view.lastRenderedPath == "" && view.titleLine >= 0 && name != "bash" && name != "ask_user" {
			if target := safeLiveLabel(render.ExtractToolTarget(name, arguments)); target != "" {
				symbol := render.RenderToolSymbol(name, render.ToolStatusPending, sr.theme)
				if ReplaceTrackedStreamLine(sr.w, view.titleLine, render.FormatToolTitleForWidth(symbol, name, target, sr.theme, markdown.RenderWidth(sr.w))) {
					view.path = target
					view.lastRenderedPath = target
				}
			}
		}
		return
	}
	sr.finishLiveTextLocked()
	target := render.ExtractToolTarget(name, arguments)
	safeTarget := safeLiveLabel(target)
	view.titleLine = GetNewlineCount(sr.w)
	symbol := render.RenderToolSymbol(name, render.ToolStatusPending, sr.theme)
	if name == "bash" {
		fmt.Fprintln(sr.w, render.FormatBashCommandLineStyled(symbol, target, sr.theme, sr.bashSyntaxColor))
	} else {
		fmt.Fprintln(sr.w, render.FormatToolTitleForWidth(symbol, name, safeTarget, sr.theme, markdown.RenderWidth(sr.w)))
	}
	view.headerShown = true
	if safeTarget != "" {
		view.path = safeTarget
	}
	view.lastRenderedPath = safeTarget
	sr.liveVisibleCall = index
}

func (sr *StreamRenderer) EndLiveToolContent() {
	sr.mu.Lock()
	defer sr.mu.Unlock()
	if sr.liveActiveCall >= 0 {
		if view := sr.liveCallViews[sr.liveActiveCall]; view != nil {
			sr.endLiveCallLocked(sr.liveActiveCall, view)
			sr.liveResultGap = true
		}
	}
	sr.liveActiveCall = -1
}

// endLiveCallLocked reserves a single completion row for a streamed write
// or edit. The engine replaces this row with a verified summary, not a second
// copy of the edit diff. Failed operations still show their full error.
func formatQueuedLiveCallLabel(name string, index, receivedBytes int, editDiff string) string {
	if name == "edit" && editDiff != "" {
		added, removed := render.CountDiffLines(editDiff)
		if added > 0 || removed > 0 {
			return fmt.Sprintf("↳ queued edit #%d (+%d -%d)", index+1, added, removed)
		}
	}
	return fmt.Sprintf("↳ queued %s #%d (%d bytes)", name, index+1, receivedBytes)
}

func (sr *StreamRenderer) endLiveCallLocked(index int, view *liveCallView) {
	view.streamComplete = true
	if view.compactLine != -1 && (view.name == "write" || view.name == "edit" || view.name == "subagent" || (view.name == "ask_user" && sr.interactiveQuestions)) {
		if view.name == "ask_user" {
			if view.compactLine >= 0 && !view.completed && !view.failed {
				_ = ReplaceTrackedStreamLine(sr.w, view.compactLine, formatAskUserHeaderLine(sr.theme))
			}
			return
		}
		if view.compactLine >= 0 && !view.completed && !view.failed {
			queued := style.NewStyle().Foreground(sr.theme.TextMuted).Render(formatQueuedLiveCallLabel(view.name, index, view.receivedBytes, view.editDiff))
			_ = ReplaceTrackedStreamLine(sr.w, view.compactLine, queued)
		}
		if view.name == "subagent" {
			return
		}
		// The compact progress row becomes this call's verified result.
		// Reusing it avoids a spare row between progress and completion,
		// and lets the engine skip its normal inter-tool spacing here.
		if sr.writeResultLines == nil {
			sr.writeResultLines = make(map[int]int)
		}
		sr.writeResultLines[index] = view.compactLine
		return
	}
	if view.name == "write" && view.codeLine.Len() > 0 {
		sr.flushLiveCodeLineLocked(view)
	}
	if view.name == "bash" && (view.bashLineStarted || view.codeLineOverflow) {
		sr.flushLiveBashLineLocked(view, false)
	}
	if !view.endsWithNewline {
		fmt.Fprint(sr.w, "\n")
		view.endsWithNewline = true
	}
	if (view.name != "write" && view.name != "edit") || view.bytes == 0 {
		return
	}
	if sr.writeResultLines == nil {
		sr.writeResultLines = make(map[int]int)
	}
	if line := GetNewlineCount(sr.w); line >= 0 {
		sr.writeResultLines[index] = line
	}
	fmt.Fprint(sr.w, "\n")
}

// RecordToolResult retains the authoritative output of an early call until its
// assistant response and tool result have reached committed history.
func (sr *StreamRenderer) RecordToolResult(index int, arguments, output string, failed bool) {
	sr.mu.Lock()
	defer sr.mu.Unlock()
	if view := sr.liveCallViews[index]; view != nil {
		view.arguments = arguments
		view.output = output
		view.failed = failed
		view.completed = true
		view.resultRecorded = true
	}
}

// HasPreviewAfter reports whether any unexecuted call after index has already
// displayed a live preview on screen.
func (sr *StreamRenderer) HasPreviewAfter(index int) bool {
	sr.mu.Lock()
	defer sr.mu.Unlock()
	for idx, view := range sr.liveCallViews {
		if idx > index && view != nil && view.headerShown && !view.resultRecorded {
			return true
		}
	}
	return false
}

// ResetUnexecutedPreviews clears live display state for calls at or after
// fromIndex after an earlier parallel repaint replaced the active step from
// committed history, so subsequent calls print their own tracked headers.
func (sr *StreamRenderer) ResetUnexecutedPreviews(fromIndex int) {
	sr.mu.Lock()
	defer sr.mu.Unlock()
	for idx, view := range sr.liveCallViews {
		if idx < fromIndex || view == nil || view.resultRecorded {
			continue
		}
		view.titleLine = -1
		view.lastRenderedPath = ""
		view.bytes = 0
		view.compactLine = -1
		view.diffRendered = false
		if view.name == "write" || view.name == "edit" {
			view.headerShown = false
		}
		delete(sr.writeResultLines, idx)
	}
	if sr.liveActiveCall >= fromIndex {
		sr.liveActiveCall = -1
	}
	if sr.liveVisibleCall >= fromIndex {
		sr.liveVisibleCall = -1
	}
}

// RecordToolLineChanges retains authoritative full-edit line counts for replay
// even when the displayed diff was truncated or spilled.
func (sr *StreamRenderer) RecordToolLineChanges(index int, stats *evidence.LineChanges) {
	if stats == nil {
		return
	}
	sr.mu.Lock()
	defer sr.mu.Unlock()
	if view := sr.liveCallViews[index]; view != nil {
		copied := *stats
		view.lineChanges = &copied
	}
}
