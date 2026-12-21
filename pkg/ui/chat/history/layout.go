package history

import (
	"fmt"
	"maps"

	"github.com/gni/loop/pkg/config"
	"github.com/gni/loop/pkg/domain/message"
	"github.com/gni/loop/pkg/ui"
	"github.com/gni/loop/pkg/ui/render"
	"github.com/gni/loop/pkg/ui/render/markdown"
	"github.com/gni/loop/pkg/ui/render/scrollback"
)

type cachedTurnLayout struct {
	key                appearanceKey
	rows               *scrollback.Scrollback
	collapsibles       []render.CollapsibleSpan
	collapsiblesSynced bool
	archived, failed   bool
}

type turnLayoutJob struct {
	historyPageJob
	turn         *displayTurn
	key          appearanceKey
	width        int
	alternate    *cachedTurnLayout
	collapsibles []render.CollapsibleSpan
	cancelled    bool
}

func (h *ChatHistory) cachedLayoutReady(turn *displayTurn, key appearanceKey) bool {
	return turn.alternate != nil && turn.alternate.key == key && turn.alternate.rows.Width == h.buffer.Width
}

// Finished turns are rebuilt ahead of the reader, never under ui.TerminalMu.
// One alternate per turn makes repeated collapse/expand a row-index swap.
func (h *ChatHistory) scheduleLayoutsLocked() {
	h.syncGlobalCollapseChangeLocked()
	if job := h.layoutJob; job != nil {
		if job.alternate == nil && (job.key != h.turnAppearanceKey(job.turn) || job.width != h.buffer.Width) && !job.cancelled {
			close(job.stop)
			job.cancelled = true
		}
		return
	}
	if h.closed.Load() || h.isNativeScroll() {
		return
	}
	top := h.top
	if !h.browsing {
		top = h.buffer.Base()
	}
	var target *displayTurn
	var targetKey appearanceKey
	best := int(^uint(0) >> 1)
	var archiveTurn *displayTurn
	for _, turn := range h.turns {
		if turn.alternate != nil && !turn.alternate.archived && !turn.alternate.failed {
			archiveTurn = turn
		}
		key := h.turnAppearanceKey(turn)
		if turn.fragment != nil || turn == h.active || turn.appearance == key || turn.failedLayout == key || h.cachedLayoutReady(turn, key) {
			continue
		}
		if len(turn.messages) == 0 && turn.size == 0 {
			turn.appearance = key
			continue
		}
		score := 0
		if turn.end < top {
			score = top - turn.end
		} else if turn.start > top+h.buffer.Height {
			score = turn.start - top - h.buffer.Height
		}
		if (h.scrollDirection <= 0 && turn.start > top+h.buffer.Height) || (h.scrollDirection > 0 && turn.end < top) {
			score += h.buffer.Base() + h.buffer.Height + 1
		}
		if score > h.prefetchMarginLocked() {
			continue
		}
		if score < best {
			target, targetKey, best = turn, key, score
		}
	}
	if archiveTurn != nil && (target == nil || best > 0) {
		alt := archiveTurn.alternate
		rows := alt.rows.SnapshotHistory()
		job := &turnLayoutJob{historyPageJob: historyPageJob{stop: make(chan struct{}), file: h.turnFile}, turn: archiveTurn, key: alt.key, width: rows.Width, alternate: alt}
		h.layoutJob = job
		go func() {
			err := rows.ArchiveHistory(job.stop)
			ui.TerminalMu.Lock()
			defer ui.TerminalMu.Unlock()
			h.finishLayoutJobLocked(job, rows, err)
		}()
		return
	}
	if target == nil {
		return
	}
	cfg, err := h.a.Configuration()
	if err != nil {
		h.historyErr = err
		return
	}
	job := &turnLayoutJob{historyPageJob: historyPageJob{stop: make(chan struct{}), file: h.turnFile}, turn: target, key: targetKey, width: h.buffer.Width}
	h.layoutJob = job
	rows := h.buffer.NewHistoryPage()
	messages := message.CloneAll(target.messages)
	overrides := maps.Clone(target.collapseOverrides)
	offset, size := target.offset, target.size
	theme := ui.GetConfiguredTheme(cfg)
	go func() {
		var err error
		if len(messages) == 0 && size > 0 {
			messages, err = h.readTurnMessagesFromFile(job.file, offset, size)
		}
		if err == nil {
			rec := newCollapsibleRecorder(rows, nil)
			hooks, collapse := historyRenderHooks(cfg, overrides, rec.onSection)
			render.PrintSessionHistory(historyPageWriter{rows, job.stop}, messages, theme, cfg, false, collapse, hooks)
			rows.FinishTurnLayout()
			job.collapsibles = rec.finish(rows.HistoryRowCount())
			err = rows.ArchiveHistory(job.stop)
		}
		ui.TerminalMu.Lock()
		defer ui.TerminalMu.Unlock()
		h.finishLayoutJobLocked(job, rows, err)
	}()
}

func (h *ChatHistory) finishLayoutJobLocked(job *turnLayoutJob, rows *scrollback.Scrollback, err error) {
	if h.closed.Load() || h.isNativeScroll() || h.layoutJob != job {
		_ = rows.Close()
		return
	}
	h.layoutJob = nil
	if job.cancelled {
		_ = rows.Close()
		h.needsPaint = true
		h.queuePaintLocked()
		h.scheduleLayoutsLocked()
		return
	}
	turn := job.turn
	redraw := false
	if err != nil {
		redraw = true
		_ = rows.Close()
		h.historyErr = fmt.Errorf("refresh history layout: %w", err)
		if job.alternate != nil {
			job.alternate.failed = true
		} else {
			turn.failedLayout = job.key
		}
	} else if job.alternate != nil {
		if turn.alternate == job.alternate {
			_ = turn.alternate.rows.Close()
			turn.alternate.rows = rows
			turn.alternate.archived = true
		} else {
			_ = rows.Close()
		}
	} else {
		index := -1
		for i, t := range h.turns {
			if t == turn {
				index = i
				break
			}
		}
		if index >= 0 && turn != h.active && job.key == h.turnAppearanceKey(turn) && job.width == h.buffer.Width && turn.appearance != job.key {
			live := turn.end > h.buffer.Base()
			h.restoreTurnLayoutLocked(index, rows, job.key, job.collapsibles, true)
			redraw = h.browsing || live
			if live && h.active == nil {
				h.syncHistoryWriterLocked()
			}
		} else {
			_ = rows.Close()
		}
	}
	if h.layoutScroll != 0 {
		before := h.top
		debt := h.layoutScroll
		h.layoutScroll = 0
		h.top = h.limitLayoutScrollLocked(h.top, min(h.buffer.Base(), max(0, h.top+debt)))
		h.browsing = h.top < h.buffer.Base()
		redraw = redraw || before != h.top
	}
	if redraw {
		h.needsPaint = true
		h.queuePaintLocked()
	}
	h.scheduleLayoutsLocked()
}

func historyRenderHooks(
	cfg *config.Config,
	overrides map[string]bool,
	onSection func(id string, collapsed bool, phase render.CollapsiblePhase),
) (render.HistoryRenderHooks, bool) {
	hooks := render.HistoryRenderHooks{
		CollapseOverrides:    overrides,
		OnCollapsibleSection: onSection,
	}
	collapse := false
	if cfg != nil {
		collapse = cfg.CollapseResults
		if !cfg.MarkdownRender {
			hooks.RenderMarkdown = markdown.RenderRawMarkdownContent
		}
	}
	return hooks, collapse
}

func (h *ChatHistory) swapTurnRowsLocked(
	index int,
	rows *scrollback.Scrollback,
	key appearanceKey,
	collapsibles []render.CollapsibleSpan,
	collapsiblesSynced bool,
	cacheAlt bool,
	shiftHistoryStart bool,
) (start, end, delta, padding int) {
	turn := h.turns[index]
	oldKey, oldCollapsibles := turn.appearance, turn.collapsibles
	oldCollapsiblesSynced := turn.collapsiblesSynced && !turn.liveStreamed
	start, end = turn.start, turn.end
	if cacheAlt && turn.alternate != nil && turn.alternate.rows != rows {
		_ = turn.alternate.rows.Close()
	}
	old, delta, padding := h.buffer.SwapHistoryRange(start, end, rows)
	_ = rows.Close()
	if cacheAlt {
		if oldKey != (appearanceKey{}) && !turn.liveStreamed {
			turn.alternate = &cachedTurnLayout{
				key:                oldKey,
				rows:               old,
				collapsibles:       oldCollapsibles,
				collapsiblesSynced: oldCollapsiblesSynced,
			}
		} else {
			_ = old.Close()
			turn.alternate = nil
		}
	} else {
		_ = old.Close()
	}
	turn.start, turn.end = start+padding, end+delta+padding
	turn.appearance, turn.failedLayout = key, appearanceKey{}
	turn.collapsibles = collapsibles
	turn.collapsiblesWidth = h.buffer.Width
	turn.collapsiblesSynced = collapsiblesSynced
	turn.liveStreamed = false
	if shiftHistoryStart {
		h.historyStart += padding
	}
	for _, earlier := range h.turns[:index] {
		earlier.start += padding
		earlier.end += padding
	}
	for _, later := range h.turns[index+1:] {
		later.start += delta + padding
		later.end += delta + padding
	}
	h.adjustSearchRowsLocked(start, end, turn.end, delta, padding)
	return start, end, delta, padding
}

func (h *ChatHistory) adjustTopAfterTurnSwapLocked(start, end, newEnd, delta, padding int) {
	if h.top >= end {
		h.top += delta + padding
	} else if h.top >= start {
		if h.browsing && h.scrollDirection < 0 && delta > 0 && h.top > start {
			// Entering from below must reveal the tail of the expanded block.
			h.top = newEnd - (end - h.top)
		} else {
			h.top = start + padding + min(h.top-start, max(0, newEnd-(start+padding)-h.buffer.Height))
		}
	} else {
		h.top += padding
	}
}

func (h *ChatHistory) restoreTurnLayoutLocked(index int, rows *scrollback.Scrollback, key appearanceKey, collapsibles []render.CollapsibleSpan, collapsiblesSynced bool) {
	copied := append([]render.CollapsibleSpan(nil), collapsibles...)
	start, end, delta, padding := h.swapTurnRowsLocked(index, rows, key, copied, collapsiblesSynced, true, true)
	h.adjustTopAfterTurnSwapLocked(start, end, h.turns[index].end, delta, padding)
	if !h.browsing {
		h.top = h.buffer.Base()
	}
}

func (h *ChatHistory) syncHistoryWriterLocked() {
	trailing := 0
	if h.writer != nil && h.writer.PendingLineFeedLocked() {
		trailing = max(1, h.writer.TrailingNewlinesLocked())
	}
	h.syncAfterReplayLocked(trailing)
}

// Keep scroll intent at a stale block until its background layout arrives.
// Cached blocks pass immediately, and navigation/typing remain responsive.
func (h *ChatHistory) limitLayoutScrollLocked(from, to int) int {
	h.syncGlobalCollapseChangeLocked()
	limited := to
	for _, turn := range h.turns {
		key := h.turnAppearanceKey(turn)
		if turn.fragment != nil || turn == h.active || (len(turn.messages) == 0 && turn.size == 0) || turn.appearance == key || turn.failedLayout == key || h.cachedLayoutReady(turn, key) {
			continue
		}
		if to < from {
			if from >= turn.end && to < turn.end {
				limited = max(limited, turn.end)
			} else if from >= turn.start && from < turn.end {
				limited = from
			}
		} else if to > from {
			if from+h.buffer.Height <= turn.start && to+h.buffer.Height > turn.start {
				limited = min(limited, max(from, turn.start-h.buffer.Height))
			} else if turn.end > from && turn.start < from+h.buffer.Height {
				limited = from
			}
		}
	}
	h.layoutScroll += to - limited
	return limited
}
