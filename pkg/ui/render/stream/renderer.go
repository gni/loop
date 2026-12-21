package stream

import (
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/gni/loop/pkg/agent"
	"github.com/gni/loop/pkg/ui/render/markdown"
	"github.com/gni/loop/pkg/ui/style"
)

// StreamOptions contains presentation settings and an optional UI preparation hook.
// The renderer owns no interactive UI state.
type StreamOptions struct {
	Markdown         bool
	ShowMicroseconds bool
	BashSyntaxColor  bool
	BeforeWrite      func()
}

type StreamRenderer struct {
	beforeWrite               func()
	mu                        sync.Mutex
	w                         io.Writer
	theme                     style.UITheme
	inThinking                bool
	showThinking              bool
	showMicroseconds          bool
	reasoningStart            time.Time
	reasoningHasText          bool
	reasoningEndedWithNewline bool
	reasoningDuration         float64
	reasoningResetSequence    string
	reasoningSummaryLine      int
	reasoningCollapsed        bool
	reasoningNewlines         int
	reasoningLineCount        int
	reasoningSummaryLines     int
	pendingThoughtTextGap     bool

	lastEndedWithNewline bool
	markdownEnabled      bool
	bashSyntaxColor      bool
	hasWrittenText       bool
	hasWrittenThoughts   bool
	live                 *markdown.LiveMarkdownRenderer
	liveThinking         *markdown.LiveMarkdownRenderer
	writeResultLines     map[int]int
	sequentialResults    bool
	toolStates           map[string]agent.ToolLifecycleEvent
	toolIDs              map[int]string
	liveCallViews        map[int]*liveCallView
	liveActiveCall       int
	liveVisibleCall      int
	liveResultGap        bool
	liveCollapse         bool
	interactiveQuestions bool
	// Recorded model-visible fragments for active-turn redraws. A full
	// history replay uses these instead of the terminal write byte stream.
	liveReplayEvents        []liveReplayEvent
	liveReplayText          strings.Builder
	liveReplayTextFlushed   bool
	trackedRowsInvalidated  bool
	replayedSinceInvalidate bool
}

func NewStreamRenderer(w io.Writer, theme style.UITheme, showThinking bool, streamWrites bool, options StreamOptions) *StreamRenderer {
	sr := &StreamRenderer{
		w:                    w,
		theme:                theme,
		showThinking:         showThinking,
		markdownEnabled:      options.Markdown,
		bashSyntaxColor:      options.BashSyntaxColor,
		showMicroseconds:     options.ShowMicroseconds,
		beforeWrite:          options.BeforeWrite,
		lastEndedWithNewline: true,
		live:                 markdown.NewLiveMarkdownRenderer(w, theme),
		liveThinking:         markdown.NewLiveThinkingMarkdownRenderer(w, theme),
		writeResultLines:     make(map[int]int),
		toolStates:           make(map[string]agent.ToolLifecycleEvent),
		toolIDs:              make(map[int]string),
		liveCallViews:        make(map[int]*liveCallView),
		liveActiveCall:       -1,
		reasoningSummaryLine: -1,
	}
	return sr
}

// SetTheme updates the renderer's active theme mid-turn so live theme switches
// immediately apply to subsequent streamed prose, thinking, and tool previews.
func (sr *StreamRenderer) SetTheme(theme style.UITheme) {
	sr.mu.Lock()
	sr.theme = theme
	if sr.live != nil {
		sr.live.SetTheme(theme)
	}
	if sr.liveThinking != nil {
		sr.liveThinking.SetTheme(theme)
	}
	for _, view := range sr.liveCallViews {
		if view != nil && view.bashHighlighter != nil {
			view.bashHighlighter.SetTheme(theme)
		}
	}
	sr.mu.Unlock()
}

// runBeforeWrite invokes the immutable preparation hook outside sr.mu so UI
// callbacks cannot invert lock ordering with TerminalMu.
func (sr *StreamRenderer) runBeforeWrite() {
	if sr.beforeWrite != nil {
		sr.beforeWrite()
	}
}

func (sr *StreamRenderer) rehydrateLiveRendererLocked(
	kind string,
	build func(io.Writer, style.UITheme) *markdown.LiveMarkdownRenderer,
) (*markdown.LiveMarkdownRenderer, bool) {
	rebuilt := build(discardSizedWriter{width: markdown.RenderWidth(sr.w)}, sr.theme)
	if len(sr.liveReplayEvents) > 0 {
		last := sr.liveReplayEvents[len(sr.liveReplayEvents)-1]
		if last.kind == kind {
			rebuilt.Write(last.text)
		}
	}
	rebuilt.SetWriter(sr.w)
	return rebuilt, rebuilt.EndedWithNewline()
}

func (sr *StreamRenderer) rehydrateLiveMarkdownLocked() {
	sr.live, sr.lastEndedWithNewline = sr.rehydrateLiveRendererLocked("text", markdown.NewLiveMarkdownRenderer)
}

// InvalidateTrackedRows is called after an external full-screen replay.
// Old terminal row indexes are no longer valid, even though stream parsing
// state and the already displayed content must continue unchanged.
func (sr *StreamRenderer) InvalidateTrackedRows() {
	sr.mu.Lock()
	defer sr.mu.Unlock()
	sr.trackedRowsInvalidated = true
	replayed := sr.replayedSinceInvalidate
	sr.replayedSinceInvalidate = false
	sr.reasoningSummaryLine = -1
	if sr.inThinking {
		sr.reasoningCollapsed = sr.liveCollapse && sr.reasoningHasText
		if sr.liveCollapse && sr.reasoningHasText {
			sr.reasoningSummaryLines = sr.reasoningLineCount
			if position := GetNewlineCount(sr.w); position > 0 {
				sr.reasoningSummaryLine = position - 1
			}
			sr.reasoningEndedWithNewline = true
			sr.liveThinking.ResetAtLineStart()
		} else if !sr.liveCollapse && sr.markdownEnabled {
			sr.rehydrateLiveThinkingLocked()
		} else if !sr.liveCollapse && len(sr.liveReplayEvents) > 0 {
			last := sr.liveReplayEvents[len(sr.liveReplayEvents)-1]
			sr.reasoningEndedWithNewline = strings.HasSuffix(last.text, "\n")
		}
	} else if sr.markdownEnabled && !sr.liveReplayTextFlushed && len(sr.liveReplayEvents) > 0 && sr.liveReplayEvents[len(sr.liveReplayEvents)-1].kind == "text" {
		sr.rehydrateLiveMarkdownLocked()
	}
	hasCompactRow := func(v *liveCallView) bool {
		if v == nil || !v.headerShown || v.resultRecorded || v.completed || v.failed {
			return false
		}
		if v.name == "edit" {
			return sr.liveCollapse || v.editDiff == ""
		}
		return sr.liveCollapse && v.name != "bash" && v.name != "todo" && (v.name == "write" || v.receivedBytes > 0)
	}
	// Only the last unfinished compact call can still be updated. Its
	// heading and progress row are the final two rows of the replay.
	compactIndex := -1
	if len(sr.liveReplayEvents) > 0 {
		last := sr.liveReplayEvents[len(sr.liveReplayEvents)-1]
		if last.kind == "tool" {
			if view := sr.liveCallViews[last.index]; hasCompactRow(view) {
				compactIndex = last.index
			}
		}
	}
	_, compactResultPending := sr.writeResultLines[compactIndex]
	clear(sr.writeResultLines)
	if !replayed {
		// An external history repaint replaced the active turn without calling
		// ReplayActiveTurn (for example after stream replay closed). Unrecorded
		// live previews are no longer on screen, so finalization must render
		// full tool output instead of assuming a diff or compact row survived.
		for _, view := range sr.liveCallViews {
			view.titleLine = -1
			if !view.resultRecorded {
				view.diffRendered = false
				view.compactLine = -1
				view.bytes = 0
			}
		}
		return
	}
	for _, view := range sr.liveCallViews {
		view.titleLine = -1
		view.diffRendered = !sr.liveCollapse && view.name == "edit" && view.editDiff != "" && !view.resultRecorded
		// A snapshot already shows the compact row for a compact call.
		// Never print a second preview row on the next argument fragment.
		view.compactLine = -1
		if hasCompactRow(view) {
			view.compactLine = -2
		}
	}
	if view := sr.liveCallViews[compactIndex]; view != nil {
		if position := GetNewlineCount(sr.w); position >= 2 {
			view.titleLine = position - 2
			view.compactLine = position - 1
			if compactResultPending {
				sr.writeResultLines[compactIndex] = view.compactLine
			}
		}
	}
	// Resume the exact last source line, including content that was hidden
	// before expanding. The parser and tool execution state stay intact.
	if view := sr.liveCallViews[sr.liveActiveCall]; view != nil {
		view.codeLine.Reset()
		view.codeLineOverflow = false
		view.endsWithNewline = true
		if view.name == "bash" {
			sr.resyncLiveBashStateLocked(view)
		} else if view.name == "write" && !sr.liveCollapse {
			content := view.fullContent.String()
			view.bytes = view.receivedBytes
			view.endsWithNewline = content == "" || strings.HasSuffix(content, "\n")
			if !view.endsWithNewline {
				tail := content[strings.LastIndexByte(content, '\n')+1:]
				if len(tail) <= 4096 {
					view.codeLine.WriteString(tail)
				} else {
					view.codeLineOverflow = true
				}
			}
		}
	}
}

// SafeToReplay reports whether semantic replay covers the active output.
func (sr *StreamRenderer) SafeToReplay() bool {
	return true
}

func (sr *StreamRenderer) HasOutput() bool {
	sr.mu.Lock()
	defer sr.mu.Unlock()
	return sr.hasWrittenText || sr.hasWrittenThoughts
}

func (sr *StreamRenderer) Write(chunk string) {
	if strings.TrimLeft(chunk, "\r\n") != "" {
		sr.runBeforeWrite()
	}
	sr.mu.Lock()
	defer sr.mu.Unlock()
	sr.endThinking()

	// The UI owns spacing before an answer. Some model templates emit
	// leading newlines, including in separate chunks after </think>.
	// Keep indentation and all newlines within the answer unchanged.
	if !sr.hasWrittenText || sr.pendingThoughtTextGap {
		chunk = strings.TrimLeft(chunk, "\r\n")
	}
	if chunk == "" {
		return
	}
	if sr.liveActiveCall >= 0 {
		if view := sr.liveCallViews[sr.liveActiveCall]; view != nil {
			sr.endLiveCallLocked(sr.liveActiveCall, view)
			fmt.Fprint(sr.w, "\n")
		}
		sr.liveActiveCall = -1
	}

	if sr.pendingThoughtTextGap {
		fmt.Fprint(sr.w, "\n")
		sr.pendingThoughtTextGap = false
	}
	sr.hasWrittenText = true
	sr.appendLiveReplayTextLocked("text", chunk)
	sr.liveReplayTextFlushed = false
	if !sr.markdownEnabled {
		textStyle := style.NewStyle().Foreground(sr.theme.Text)
		startSeq, resetSeq := textStyle.GetSequence()
		if startSeq != "" {
			fmt.Fprint(sr.w, startSeq+chunk+resetSeq)
		} else {
			fmt.Fprint(sr.w, chunk)
		}
		sr.lastEndedWithNewline = strings.HasSuffix(chunk, "\n")
		return
	}
	sr.live.Write(chunk)
	sr.lastEndedWithNewline = sr.live.EndedWithNewline()
}

func (sr *StreamRenderer) finishLiveTextLocked() {
	sr.liveReplayTextFlushed = true
	if !sr.markdownEnabled {
		if sr.hasWrittenText && !sr.lastEndedWithNewline {
			fmt.Fprint(sr.w, "\n")
			sr.lastEndedWithNewline = true
		}
		return
	}
	if sr.hasWrittenText {
		sr.live.EnsureTrailingNewline()
	} else {
		sr.live.Flush()
	}
	sr.lastEndedWithNewline = sr.live.EndedWithNewline()
}

func (sr *StreamRenderer) Flush() {
	sr.mu.Lock()
	defer sr.mu.Unlock()
	sr.flushLocked()
}

func (sr *StreamRenderer) flushLocked() {
	sr.liveReplayTextFlushed = true
	sr.endThinking()
	sr.pendingThoughtTextGap = false
	// The terminal already reserves one blank row above the stats line.
	// Finalizing streamed text must not emit another blank terminal row.
	// StartToolCall still uses finishLiveTextLocked to separate text and tools.
	if !sr.markdownEnabled {
		return
	}
	sr.live.Flush()
	sr.lastEndedWithNewline = sr.live.EndedWithNewline()
}
