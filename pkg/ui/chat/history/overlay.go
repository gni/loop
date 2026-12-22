package history

import (
	"fmt"
	"strings"

	"github.com/gni/loop/pkg/ui/render"
	"github.com/gni/loop/pkg/ui/render/scrollback"
	"github.com/gni/loop/pkg/ui/style"
	"slices"
)

func (h *ChatHistory) decorateChatLocked(rows []string) []string {
	if h.browsing && len(rows) > 0 && h.a != nil && h.a.LiveSettings().ShowStickyQuestion {
		rows = h.decorateStickyQuestionLocked(rows)
	}
	if h.shouldRenderSlashMenuLocked() {
		rows = h.decorateSlashMenuLocked(rows)
	} else if h.shouldRenderQueueMenuLocked() {
		rows = h.decorateQueueMenuLocked(rows)
	} else if h.hoverCollapsibleRowPlus1 > 0 && h.buffer != nil && h.a != nil {
		docRow := h.hoverCollapsibleRowPlus1 - 1
		viewIdx := docRow - h.currentViewTopLocked()
		if viewIdx >= 0 && viewIdx < len(rows) {
			live := h.a.LiveSettings()
			theme := style.ResolveConfiguredTheme(live.Theme, live.SyntaxTheme)
			plain := style.StripAnsi(rows[viewIdx])
			hoverColor := theme.Highlight
			if trimmed := strings.TrimSpace(plain); strings.HasPrefix(trimmed, "$") || strings.HasPrefix(trimmed, "?") {
				hoverColor = theme.Primary
			}
			out := slices.Clone(rows)
			out[viewIdx] = style.NewStyle().Foreground(hoverColor).Render(plain)
			rows = out
		}
	}
	return rows
}

func (h *ChatHistory) activeQuestionIndexLocked(anchors []scrollback.QuestionAnchor) int {
	idx := -1
	for i, a := range anchors {
		if a.PromptRow < h.top {
			idx = i
		} else {
			break
		}
	}
	return idx
}

func (h *ChatHistory) stickyQuestionVisibleLocked() bool {
	if !h.browsing || h.buffer == nil || h.a == nil || !h.a.LiveSettings().ShowStickyQuestion {
		return false
	}
	return h.activeQuestionIndexLocked(h.buffer.QuestionAnchors()) >= 0
}

func (h *ChatHistory) decorateStickyQuestionLocked(rows []string) []string {
	if h.buffer == nil || len(rows) == 0 {
		return rows
	}
	anchors := h.buffer.QuestionAnchors()
	if len(anchors) == 0 {
		return rows
	}
	idx := h.activeQuestionIndexLocked(anchors)
	if idx < 0 || idx >= len(anchors) {
		return rows
	}

	live := h.a.LiveSettings()
	theme := style.ResolveConfiguredTheme(live.Theme, live.SyntaxTheme)
	available := max(1, h.buffer.Width-1)

	totalSuffix := ""
	if h.hasOlderLocked() {
		totalSuffix = "+"
	}
	badgeRaw := fmt.Sprintf(" [↑ %d/%d%s ↓]", idx+1, len(anchors), totalSuffix)
	badgeWidth := style.CellWidth(badgeRaw)

	borderStyle := style.NewStyle().Foreground(theme.Border)
	textStyle := style.NewStyle().Foreground(theme.TextMuted)

	cleanQ := strings.Join(strings.Fields(render.SanitizeTerminalText(anchors[idx].Text)), " ")
	if cleanQ == "" {
		cleanQ = "..."
	}

	prefixRaw := "─── ▹ "
	prefixWidth := style.CellWidth(prefixRaw)

	if available <= badgeWidth+prefixWidth+4 {
		out := slices.Clone(rows)
		out[0] = textStyle.Render(style.TruncateCells(prefixRaw+cleanQ, available))
		return out
	}

	maxQWidth := available - prefixWidth - badgeWidth - 3
	if style.CellWidth(cleanQ) > maxQWidth {
		cleanQ = style.TruncateCells(cleanQ, maxQWidth)
	}
	qWidth := style.CellWidth(cleanQ)
	dashCount := max(1, available-prefixWidth-qWidth-badgeWidth-1)

	stickyLine := borderStyle.Render("─── ") + textStyle.Render("▹ ") +
		textStyle.Render(cleanQ) +
		" " + borderStyle.Render(strings.Repeat("─", dashCount)) +
		textStyle.Render(badgeRaw)

	out := slices.Clone(rows)
	out[0] = stickyLine
	return out
}
