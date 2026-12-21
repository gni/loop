package history

import (
	"errors"
	"io"
	"os"

	"github.com/gni/loop/pkg/config"
	"github.com/gni/loop/pkg/ui"
	"github.com/gni/loop/pkg/ui/render"
	"github.com/gni/loop/pkg/ui/render/scrollback"
	"github.com/gni/loop/pkg/ui/style"
)

type historyPageJob struct {
	stop        chan struct{}
	file        *os.File
	pendingTurn *displayTurn
}

type preparedHistoryPage struct {
	rows        *scrollback.Scrollback
	appearance  appearanceKey
	turns       []*displayTurn
	more        bool
	err         error
	pending     *scrollback.Scrollback
	pendingTurn *displayTurn
}

type historyPageWriter struct {
	rows *scrollback.Scrollback
	stop <-chan struct{}
}

func (w historyPageWriter) MarkdownWidth() int { return w.rows.Width }

func (w historyPageWriter) Write(data []byte) (int, error) {
	written := 0
	for len(data) > 0 {
		select {
		case <-w.stop:
			return written, io.ErrClosedPipe
		default:
		}
		size := min(4096, len(data))
		n, err := w.rows.Write(data[:size])
		written += n
		if err != nil {
			return written, err
		}
		if n != size {
			return written, io.ErrShortWrite
		}
		data = data[size:]
	}
	return written, nil
}

func (h *ChatHistory) hasOlderLocked() bool {
	return h.source != nil || h.pageJob != nil || h.readyPage != nil || (h.pendingOlderRows != nil && h.pendingOlderRows.HistoryRowCount() > 0)
}

func (h *ChatHistory) prefetchMarginLocked() int {
	pageSize := h.getPageSize()
	return max(h.buffer.Height*6, pageSize/2)
}

// One page is prepared ahead of navigation. The worker owns the source until
// completion; reset/close cancels it without waiting on disk or formatting.
func (h *ChatHistory) prefetchOlderLocked() {
	if h.closed.Load() || h.captureOnly || (!h.hasOlderLocked()) || h.pageJob != nil || h.readyPage != nil {
		return
	}
	cfg, err := h.a.Configuration()
	if err != nil {
		h.historyErr = err
		return
	}
	if h.initialLoading || h.initialFilling {
		// First paint needs a screenful, not a full background prefetch page.
		cfg.HistoryPageSize = min(h.getPageSize(), max(1, h.buffer.Height))
	}
	job := &historyPageJob{stop: make(chan struct{}), file: h.turnFile, pendingTurn: h.pendingOlderTurn}
	h.pageJob = job
	source := h.source
	page := h.buffer.NewHistoryPage()
	pending := h.pendingOlderRows
	h.pendingOlderRows = nil
	h.pendingOlderTurn = nil
	theme, appearance := ui.GetConfiguredTheme(cfg), h.appearanceKey()
	initial := h.initialLoading || h.initialFilling
	go func() {
		prepared := h.prepareOlderPage(job, source, page, pending, cfg, theme, appearance, initial)
		ui.TerminalMu.Lock()
		defer ui.TerminalMu.Unlock()
		h.finishPreparedPageLocked(job, source, prepared)
	}()
}

func (h *ChatHistory) prepareOlderPage(job *historyPageJob, source displayHistorySource, page *scrollback.Scrollback, pending *scrollback.Scrollback, cfg *config.Config, theme style.UITheme, appearance appearanceKey, firstPage ...bool) *preparedHistoryPage {
	initial := len(firstPage) > 0 && firstPage[0]
	// Prepared rows replace the empty page; its seed is not transcript content.
	seed := page.PopTailRows(1)
	if seed != nil {
		_ = seed.Close()
	}
	p := &preparedHistoryPage{rows: page, more: true, appearance: appearance, pendingTurn: job.pendingTurn}
	hooks, collapse := historyRenderHooks(cfg, nil, nil)
	targetPageSize := scrollback.HistoryPageSize
	if cfg != nil && cfg.HistoryPageSize > 0 {
		targetPageSize = cfg.HistoryPageSize
	}
	for page.HistoryRowCount() < targetPageSize {
		select {
		case <-job.stop:
			p.err = io.ErrClosedPipe
		default:
		}
		if p.err != nil {
			break
		}

		if pending != nil && pending.HistoryRowCount() > 0 {
			needed := targetPageSize - page.HistoryRowCount()
			avail := pending.HistoryRowCount()
			if avail <= needed {
				count := page.InsertPrepared(0, pending)
				_ = pending.Close()
				pending = nil
				for _, turn := range p.turns {
					turn.start += count
					turn.end += count
				}
				turn := &displayTurn{start: 0, end: count, appearance: appearance, fragment: p.pendingTurn}
				turn.fragmentHead = true
				p.turns = append([]*displayTurn{turn}, p.turns...)
				p.pendingTurn = nil
			} else {
				tail := pending.PopTailRows(needed)
				count := page.InsertPrepared(0, tail)
				_ = tail.Close()
				for _, turn := range p.turns {
					turn.start += count
					turn.end += count
				}
				turn := &displayTurn{start: 0, end: count, appearance: appearance, fragment: p.pendingTurn}
				p.turns = append([]*displayTurn{turn}, p.turns...)
				break
			}
			continue
		}

		if source == nil {
			p.more = false
			break
		}
		messages, err := source.Previous()
		if errors.Is(err, io.EOF) {
			p.more = false
			break
		}
		if err != nil {
			p.err = err
			break
		}
		select {
		case <-job.stop:
			p.err = io.ErrClosedPipe
		default:
		}
		if p.err != nil {
			break
		}
		chunk := page.NewHistoryPage()
		rec := newCollapsibleRecorder(chunk, nil)
		chunkHooks := hooks
		chunkHooks.OnCollapsibleSection = rec.onSection
		render.PrintSessionHistory(historyPageWriter{chunk, job.stop}, messages, theme, cfg, false, collapse, chunkHooks)
		select {
		case <-job.stop:
			p.err = io.ErrClosedPipe
		default:
		}
		if p.err != nil {
			_ = chunk.Close()
			break
		}
		if initial {
			chunk.FinishTurnLayout()
		} else {
			chunk.FinishHistoryPage()
		}
		if err := chunk.Err(); err != nil {
			p.err = err
			_ = chunk.Close()
			break
		}
		if chunk.EmptyHistoryPage() {
			_ = chunk.Close()
			continue
		}
		chunkSpans := rec.finish(chunk.HistoryRowCount())

		needed := targetPageSize - page.HistoryRowCount()
		chunkRows := chunk.HistoryRowCount()
		if chunkRows <= needed {
			count := page.InsertPrepared(0, chunk)
			_ = chunk.Close()
			for _, turn := range p.turns {
				turn.start += count
				turn.end += count
			}
			turn := &displayTurn{
				start:              0,
				end:                count,
				messages:           messages,
				appearance:         appearance,
				collapsibles:       chunkSpans,
				collapsiblesWidth:  page.Width,
				collapsiblesSynced: true,
			}
			if err := h.archiveTurnTo(turn, job.file); err != nil {
				p.err = err
			}
			p.turns = append([]*displayTurn{turn}, p.turns...)
		} else {
			tail := chunk.PopTailRows(needed)
			count := page.InsertPrepared(0, tail)
			_ = tail.Close()
			for _, turn := range p.turns {
				turn.start += count
				turn.end += count
			}
			root := &displayTurn{
				messages:           messages,
				appearance:         appearance,
				collapsibles:       chunkSpans,
				collapsiblesWidth:  page.Width,
				collapsiblesSynced: true,
			}
			if err := h.archiveTurnTo(root, job.file); err != nil {
				p.err = err
			}
			turn := &displayTurn{start: 0, end: count, fragment: root, fragmentTail: true, appearance: appearance}
			p.pendingTurn = root
			p.turns = append([]*displayTurn{turn}, p.turns...)
			pending = chunk
			break
		}

		if initial {
			break
		}
		if remaining, ok := source.(interface{ HasMore() bool }); ok && !remaining.HasMore() {
			p.more = false
			break
		}
		if p.err != nil {
			break
		}
	}
	if initial {
		page.FinishTurnLayout()
	}
	p.pending = pending
	select {
	case <-job.stop:
		p.err = io.ErrClosedPipe
	default:
	}
	if p.err != nil {
		p.more = false
		p.pendingTurn = nil
		if pending != nil {
			_ = pending.Close()
			p.pending = nil
		}
	}
	if !p.more && (p.pending == nil || p.pending.HistoryRowCount() == 0) {
		if source != nil {
			if err := source.Close(); p.err == nil {
				p.err = err
			}
		}
	} else if p.pending != nil && p.pending.HistoryRowCount() > 0 {
		p.more = true
	}
	return p
}

func (h *ChatHistory) applyOlderPageLocked() int {
	p := h.readyPage
	if p == nil {
		return 0
	}
	if p.err == nil && p.appearance != h.appearanceKey() {
		h.refreshStalePageLocked()
		return 0
	}
	h.readyPage = nil
	defer p.rows.Close()
	if p.rows.Width != h.buffer.Width {
		var anchors []*int
		for _, turn := range p.turns {
			anchors = append(anchors, &turn.start, &turn.end)
		}
		p.rows.Resize(h.buffer.Width, 1, 1, 1, 0, anchors...)
	}
	at := h.historyStart
	added := h.buffer.InsertPrepared(at, p.rows)
	for _, turn := range h.turns {
		turn.start += added
		turn.end += added
	}
	for _, turn := range p.turns {
		turn.start += at
		turn.end += at
	}
	h.turns = append(p.turns, h.turns...)
	h.mergeHistoryFragmentsLocked()
	h.top += added
	if h.searchRow >= at {
		h.searchRow += added
	}
	if h.searchScan != nil && h.searchScan.next >= at {
		h.searchScan.next += added
	}
	if h.pendingHome {
		h.top = 0
		if h.hasOlderLocked() {
			h.top = h.historyStart
		}
		h.pendingHome = false
	} else if h.pendingUp > 0 {
		minimum := 0
		if h.hasOlderLocked() {
			minimum = h.historyStart
		}
		requested := h.top - h.pendingUp
		h.top = max(minimum, requested)
		h.pendingUp = 0
		if h.hasOlderLocked() {
			h.pendingUp = max(0, minimum-requested)
		}
	}
	// Keep the next page ready, but never drain the full session in advance.
	h.prefetchOlderLocked()
	return added
}

// Adjacent pieces regain their semantic turn only once all its rows are here.
// Reformatting a partial turn would duplicate rows still waiting in the next page.
func (h *ChatHistory) mergeHistoryFragmentsLocked() {
	merged := h.turns[:0]
	for _, turn := range h.turns {
		if len(merged) > 0 && turn.fragment != nil {
			previous := merged[len(merged)-1]
			if previous.fragment == turn.fragment && previous.end == turn.start {
				previous.end = turn.end
				previous.fragmentHead = previous.fragmentHead || turn.fragmentHead
				previous.fragmentTail = previous.fragmentTail || turn.fragmentTail
				continue
			}
		}
		merged = append(merged, turn)
	}
	clear(h.turns[len(merged):])
	h.turns = merged
	for _, turn := range h.turns {
		root := turn.fragment
		if root != nil && turn.fragmentHead && turn.fragmentTail {
			turn.messages, turn.offset, turn.size = root.messages, root.offset, root.size
			turn.appearance = root.appearance
			turn.collapsibles = root.collapsibles
			turn.collapsiblesWidth = root.collapsiblesWidth
			turn.collapsiblesSynced = root.collapsiblesSynced
			turn.fragment = nil
		}
	}
}
