package repl

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/gni/loop/pkg/agent"
	"github.com/gni/loop/pkg/terminal"
	"github.com/gni/loop/pkg/ui"
	"github.com/gni/loop/pkg/ui/input"
	"github.com/gni/loop/pkg/ui/interactive"
	"github.com/gni/loop/pkg/ui/interceptor"
	"github.com/gni/loop/pkg/ui/render"
	"github.com/gni/loop/pkg/ui/render/markdown"
	"github.com/gni/loop/pkg/ui/render/scrollback"
	"github.com/gni/loop/pkg/ui/style"
)

func subagentStatusGlyph(status string, theme style.UITheme) (string, style.Style) {
	switch status {
	case "running":
		return "●", style.NewStyle().Foreground(theme.Primary).Bold(true)
	case "queued":
		return "○", style.NewStyle().Foreground(theme.TextMuted)
	case "completed":
		return "✓", style.NewStyle().Foreground(theme.Success)
	default:
		return "✗", style.NewStyle().Foreground(theme.Error)
	}
}

func formatSubagentDuration(rec agent.SubagentRunRecord) string {
	d := rec.Duration
	if d <= 0 && !rec.StartedAt.IsZero() {
		d = time.Since(rec.StartedAt)
	}
	return style.FormatElapsedDuration(d, false)
}

func formatCompactTok(tokens int, estimate bool) string {
	if tokens < 0 {
		tokens = 0
	}
	prefix := ""
	if estimate && tokens > 0 {
		prefix = "~"
	}
	switch {
	case tokens >= 1_000_000:
		return fmt.Sprintf("%s%.1fM", prefix, float64(tokens)/1_000_000.0)
	case tokens >= 1000:
		return fmt.Sprintf("%s%.1fk", prefix, float64(tokens)/1000.0)
	default:
		return fmt.Sprintf("%s%d", prefix, tokens)
	}
}

func formatSubagentTokensSummary(rec agent.SubagentRunRecord) string {
	used := rec.TokensUsed
	if used == 0 {
		used = rec.PromptTokens + rec.CompletionTokens
	}
	usedStr := formatCompactTok(used, rec.Estimated)
	if rec.MaxTokens > 0 {
		return usedStr + "/" + formatCompactTok(rec.MaxTokens, false) + " tok"
	}
	return usedStr + " tok"
}

func runSubagentsInspector(ctx context.Context, a *agent.Agent, in io.Reader, out io.Writer) error {
	if a == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return interactive.RunAltScreenSession(ctx, in, out, func(sr *interactive.SessionReader, signals chan os.Signal) error {
		_, _ = io.WriteString(out, terminal.HideCursor+terminal.EnableMouseMotionTracking)
		defer io.WriteString(out, "\x1b[?1003l"+terminal.ShowCursor)

		selected := 0
		detailID := ""
		scroll := 0
		followBottom := true
		collapse := a.LiveSettings().CollapseResults
		lastMaxScroll := 0
		listStart := 0
		listVisibleCount := 0
		hintRow := 1
		hintStartCol := 0
		hoverClose := false
		hoverListIdx := -1
		pointerActive := false
		setPointer := func(pointer bool) {
			if pointer == pointerActive {
				return
			}
			pointerActive = pointer
			if pointer {
				_, _ = io.WriteString(out, terminal.PointerShapePointer)
			} else {
				_, _ = io.WriteString(out, terminal.PointerShapeReset)
			}
		}
		defer func() {
			if pointerActive {
				_, _ = io.WriteString(out, terminal.PointerShapeReset)
			}
		}()
		var runs []agent.SubagentRunRecord

		type detailCacheKey struct {
			id             string
			termW          int
			collapse       bool
			theme          string
			syntaxTheme    string
			showThinking   bool
			markdownRender bool
			status         string
			step           int
			msgCount       int
			lastContentLen int
			lastReasonLen  int
			lastToolCalls  int
			outputLen      int
			errorLen       int
		}
		var (
			cachedDetailKey detailCacheKey
			cachedLines     []string
			cachedRec       agent.SubagentRunRecord
			cachedOK        bool
			prevRows        []string
			prevW, prevH    int
		)

		flushRows := func(rows []string, termW, termH int) {
			forceClear := termW != prevW || termH != prevH || len(prevRows) == 0
			var frame strings.Builder
			frame.WriteString(terminal.BeginSyncOutput)
			if forceClear {
				frame.WriteString("\x1b[H\x1b[2J")
			}
			for i := range termH {
				line := ""
				if i < len(rows) {
					line = rows[i]
				}
				if !forceClear && i < len(prevRows) && prevRows[i] == line {
					continue
				}
				fmt.Fprintf(&frame, "\x1b[%d;1H\x1b[2K%s\x1b[0m", i+1, line)
			}
			frame.WriteString(terminal.EndSyncOutput)
			_, _ = io.WriteString(out, frame.String())
			prevRows = make([]string, termH)
			copy(prevRows, rows)
			prevW, prevH = termW, termH
		}

		loadRuns := func() {
			runs = a.SubagentRuns()
			slices.Reverse(runs)
			if selected >= len(runs) {
				selected = max(0, len(runs)-1)
			}
		}

		hasActiveRuns := func() bool {
			for _, r := range runs {
				if r.Status == "running" || r.Status == "queued" {
					return true
				}
			}
			return false
		}

		drawList := func(activeTheme style.UITheme, termW, termH int) {
			titleStyle := style.NewStyle().Foreground(activeTheme.Primary).Bold(true)
			mutedStyle := style.NewStyle().Foreground(activeTheme.TextMuted)
			borderStyle := style.NewStyle().Foreground(activeTheme.Border)
			selStyle := style.NewStyle().Foreground(activeTheme.Primary).Bold(true)
			textStyle := style.NewStyle().Foreground(activeTheme.Text)

			activeCount := 0
			for _, r := range runs {
				if r.Status == "running" || r.Status == "queued" {
					activeCount++
				}
			}

			rows := make([]string, 0, termH)
			header := fmt.Sprintf("◈ subagents (%d", len(runs))
			if activeCount > 0 {
				header += fmt.Sprintf(" · %d active", activeCount)
			}
			header += ")"
			hint := "[Esc close]"
			gap := max(1, termW-style.CellWidth(header)-style.CellWidth(hint)-4)
			hintRow = 1
			hintStartCol = 2 + style.CellWidth(header) + gap + 1
			hintStyle := mutedStyle
			if hoverClose {
				hintStyle = style.HoverButtonStyle(activeTheme, activeTheme.Primary)
			}
			rows = append(rows, "  "+titleStyle.Render(header)+strings.Repeat(" ", gap)+hintStyle.Render(hint))
			rows = append(rows, borderStyle.Render(strings.Repeat("─", max(1, termW))))

			bodyH := max(1, termH-4)
			if len(runs) == 0 {
				listStart = 0
				listVisibleCount = 0
				rows = append(rows, "", "  "+mutedStyle.Render("No subagent runs in this session yet."))
			} else {
				start := 0
				if selected >= bodyH {
					start = selected - bodyH + 1
				}
				listStart = start
				end := min(len(runs), start+bodyH)
				listVisibleCount = end - start
				avail := max(10, termW-4)
				for i := start; i < end; i++ {
					rec := runs[i]
					glyph, glyphStyle := subagentStatusGlyph(rec.Status, activeTheme)
					stepStr := fmt.Sprintf("step %d", rec.Step)
					if rec.MaxSteps > 0 {
						stepStr = fmt.Sprintf("step %d/%d", rec.Step, rec.MaxSteps)
					}
					meta := fmt.Sprintf("%s · %s · %s · %s", rec.TaskKind, stepStr, formatSubagentTokensSummary(rec), formatSubagentDuration(rec))
					if rec.ToolCalls > 0 {
						toolInfo := fmt.Sprintf("%d tools", rec.ToolCalls)
						if rec.ToolErrors > 0 {
							toolInfo += fmt.Sprintf(" (%d err)", rec.ToolErrors)
						}
						meta += " · " + toolInfo
					}
					if rec.Model != "" {
						meta += " · " + rec.Model
					}
					prefix := "  "
					nameStyle := textStyle
					if i == selected {
						prefix = selStyle.Render("› ")
						nameStyle = selStyle
					} else if i == hoverListIdx {
						nameStyle = style.NewStyle().Foreground(activeTheme.Highlight).Bold(true)
					}
					head := fmt.Sprintf("%s %s", rec.ID, rec.Name)
					linePlain := style.TruncateCells(head+"  "+meta, max(1, avail-2))
					headPart := head
					metaPart := ""
					if rest, ok := strings.CutPrefix(linePlain, head); ok {
						metaPart = rest
					} else {
						headPart = linePlain
					}
					rows = append(rows, prefix+glyphStyle.Render(glyph)+" "+nameStyle.Render(headPart)+mutedStyle.Render(metaPart))
				}
			}

			for len(rows) < termH-1 {
				rows = append(rows, "")
			}
			footer := "  ↑↓/jk/wheel move · Enter/click view full chat · q/Esc close"
			rows = append(rows, mutedStyle.Render(style.TruncateCells(footer, max(1, termW-1))))
			flushRows(rows, termW, termH)
		}

		ensureDetailCache := func(activeTheme style.UITheme, termW int, fetch bool) (agent.SubagentRunRecord, []string, bool) {
			live := a.LiveSettings()
			if fetch || !cachedOK || cachedDetailKey.id != detailID {
				rec, ok := a.GetSubagentRun(detailID)
				if !ok {
					cachedOK = false
					cachedLines = nil
					return agent.SubagentRunRecord{}, nil, false
				}
				cachedRec = rec
				cachedOK = true
			}
			rec := cachedRec
			var lastContentLen, lastReasonLen, lastToolCalls int
			if n := len(rec.Transcript); n > 0 {
				last := rec.Transcript[n-1]
				lastContentLen = len(last.Content)
				lastReasonLen = len(last.ReasoningContent)
				lastToolCalls = len(last.ToolCalls)
			}
			key := detailCacheKey{
				id:             detailID,
				termW:          termW,
				collapse:       collapse,
				theme:          live.Theme,
				syntaxTheme:    live.SyntaxTheme,
				showThinking:   live.ShowThinking,
				markdownRender: live.MarkdownRender,
				status:         rec.Status,
				step:           rec.Step,
				msgCount:       len(rec.Transcript),
				lastContentLen: lastContentLen,
				lastReasonLen:  lastReasonLen,
				lastToolCalls:  lastToolCalls,
				outputLen:      len(rec.Output),
				errorLen:       len(rec.Error),
			}
			if key == cachedDetailKey && cachedLines != nil {
				return rec, cachedLines, true
			}
			mutedStyle := style.NewStyle().Foreground(activeTheme.TextMuted)
			var buf bytes.Buffer
			if len(rec.Transcript) > 0 {
				var hooks render.HistoryRenderHooks
				if live.MarkdownRender {
					hooks.RenderMarkdown = markdown.RenderMarkdownContent
					hooks.RenderReasoning = markdown.RenderReasoningMarkdownContent
				}
				render.PrintSessionHistory(&buf, rec.Transcript, activeTheme, nil, live.ShowThinking, collapse, hooks)
			} else {
				fmt.Fprintln(&buf, style.NewStyle().Foreground(activeTheme.Primary).Bold(true).Render("Prompt"))
				fmt.Fprintln(&buf, style.NewStyle().Foreground(activeTheme.Text).Render(style.SanitizeTerminalText(rec.Prompt)))
				fmt.Fprintln(&buf)
				if rec.Output != "" {
					safeOut := style.SanitizeTerminalText(rec.Output)
					if live.MarkdownRender {
						markdown.RenderMarkdownContent(&buf, safeOut, activeTheme)
					} else {
						fmt.Fprintln(&buf, style.NewStyle().Foreground(activeTheme.Text).Render(safeOut))
					}
				} else if rec.Error != "" {
					fmt.Fprintln(&buf, style.NewStyle().Foreground(activeTheme.Error).Render(style.SanitizeTerminalText(rec.Error)))
				} else {
					fmt.Fprintln(&buf, mutedStyle.Render("Waiting for subagent output…"))
				}
			}
			cachedLines = scrollback.ChatHistoryRows(buf.String(), max(1, termW))
			cachedDetailKey = key
			return rec, cachedLines, true
		}

		drawDetail := func(activeTheme style.UITheme, termW, termH int, fetch bool) {
			rec, allLines, ok := ensureDetailCache(activeTheme, termW, fetch)
			if !ok {
				detailID = ""
				drawList(activeTheme, termW, termH)
				return
			}
			titleStyle := style.NewStyle().Foreground(activeTheme.Primary).Bold(true)
			mutedStyle := style.NewStyle().Foreground(activeTheme.TextMuted)
			borderStyle := style.NewStyle().Foreground(activeTheme.Border)

			glyph, glyphStyle := subagentStatusGlyph(rec.Status, activeTheme)
			stepStr := fmt.Sprintf("step %d", rec.Step)
			if rec.MaxSteps > 0 {
				stepStr = fmt.Sprintf("step %d/%d", rec.Step, rec.MaxSteps)
			}
			title := fmt.Sprintf("%s %s · %s · %s · %s · %s", rec.ID, rec.Name, rec.TaskKind, stepStr, formatSubagentTokensSummary(rec), formatSubagentDuration(rec))
			if rec.Model != "" {
				title += " · " + rec.Model
			}
			hint := "[Esc back]"
			titleAvail := max(10, termW-style.CellWidth(hint)-6)
			truncTitle := style.TruncateCells(title, titleAvail)
			gap := max(1, termW-style.CellWidth(truncTitle)-style.CellWidth(hint)-5)
			hintRow = 1
			hintStartCol = 4 + style.CellWidth(truncTitle) + gap + 1
			hintStyle := mutedStyle
			if hoverClose {
				hintStyle = style.HoverButtonStyle(activeTheme, activeTheme.Primary)
			}

			viewH := max(1, termH-4)
			maxScroll := max(0, len(allLines)-viewH)
			lastMaxScroll = maxScroll
			if followBottom && (rec.Status == "running" || rec.Status == "queued") {
				scroll = maxScroll
			}
			scroll = max(0, min(scroll, maxScroll))
			end := min(len(allLines), scroll+viewH)

			rows := make([]string, 0, termH)
			rows = append(rows, "  "+glyphStyle.Render(glyph)+" "+titleStyle.Render(truncTitle)+strings.Repeat(" ", gap)+hintStyle.Render(hint))
			rows = append(rows, borderStyle.Render(strings.Repeat("─", max(1, termW))))
			rows = append(rows, allLines[scroll:end]...)
			for len(rows) < termH-2 {
				rows = append(rows, "")
			}
			foldLabel := "expand"
			if !collapse {
				foldLabel = "collapse"
			}
			rangeLabel := fmt.Sprintf("%d-%d/%d", scroll+1, end, len(allLines))
			if len(allLines) == 0 {
				rangeLabel = "0/0"
			}
			footer := fmt.Sprintf("  ↑↓/jk/wheel scroll (%s) · c/Ctrl+O %s · Esc back · q close", rangeLabel, foldLabel)
			rows = append(rows, borderStyle.Render(strings.Repeat("─", max(1, termW))))
			rows = append(rows, mutedStyle.Render(style.TruncateCells(footer, max(1, termW-1))))
			flushRows(rows, termW, termH)
		}

		draw := func(fetch bool) {
			live := a.LiveSettings()
			activeTheme := style.ResolveConfiguredTheme(live.Theme, live.SyntaxTheme)
			termW, termH := ui.GetTerminalSize()
			if termW <= 0 {
				termW = 100
			}
			if termH <= 0 {
				termH = 30
			}
			if fetch || len(runs) == 0 {
				loadRuns()
			}
			if detailID != "" {
				drawDetail(activeTheme, termW, termH, fetch)
				return
			}
			drawList(activeTheme, termW, termH)
		}

		draw(true)
		type inputEvent struct {
			key     string
			resized bool
		}
		evCh := make(chan inputEvent, 64)
		go func() {
			defer close(evCh)
			for {
				key, resized, err := sr.ReadKeyOrResize(signals)
				if err != nil {
					return
				}
				evCh <- inputEvent{key: string(key), resized: resized}
			}
		}()
		ticker := time.NewTicker(300 * time.Millisecond)
		defer ticker.Stop()

		handleEvent := func(ev inputEvent) (exit bool, dirty bool, fetch bool) {
			if ev.resized {
				terminal.RefreshDimensions()
				return false, true, false
			}
			key := ev.key
			if mev, isMouse := input.ParseMouse([]byte(key)); isMouse {
				if mev.IsMotion() {
					nextClose := mev.Y == hintRow && mev.X >= hintStartCol
					nextIdx := -1
					if detailID == "" && !nextClose && mev.Y >= 3 && mev.Y < 3+listVisibleCount {
						idx := listStart + (mev.Y - 3)
						if idx >= 0 && idx < len(runs) {
							nextIdx = idx
						}
					}
					setPointer(nextClose || nextIdx >= 0)
					if nextClose != hoverClose || nextIdx != hoverListIdx {
						hoverClose = nextClose
						hoverListIdx = nextIdx
						return false, true, false
					}
					return false, false, false
				}
				if mev.Release {
					return false, false, false
				}
				if wd := mev.WheelDelta(); wd < 0 {
					if detailID == "" {
						if selected > 0 {
							selected--
							return false, true, false
						}
					} else if scroll > 0 {
						scroll = max(0, scroll-3)
						followBottom = false
						return false, true, false
					}
					return false, false, false
				} else if wd > 0 {
					if detailID == "" {
						if selected < len(runs)-1 {
							selected++
							return false, true, false
						}
					} else if scroll < lastMaxScroll {
						scroll = min(lastMaxScroll, scroll+3)
						followBottom = scroll >= lastMaxScroll
						return false, true, false
					}
					return false, false, false
				}
				if mev.IsLeftClick() {
					if mev.Y == hintRow && mev.X >= hintStartCol {
						if detailID == "" {
							return true, false, false
						}
						detailID = ""
						hoverClose = false
						hoverListIdx = -1
						setPointer(false)
						return false, true, true
					}
					if detailID == "" && mev.Y >= 3 && mev.Y < 3+listVisibleCount {
						idx := listStart + (mev.Y - 3)
						if idx >= 0 && idx < len(runs) {
							selected = idx
							detailID = runs[idx].ID
							scroll = 0
							hoverClose = false
							hoverListIdx = -1
							setPointer(false)
							followBottom = runs[idx].Status == "running" || runs[idx].Status == "queued"
							return false, true, true
						}
					}
				}
				return false, false, false
			}
			if detailID == "" {
				switch key {
				case "\x1b", "q", "Q", "\x03", "\x04":
					return true, false, false
				case "\x1b[A", "\x1bOA", "k", "K":
					if selected > 0 {
						selected--
						return false, true, false
					}
				case "\x1b[B", "\x1bOB", "j", "J":
					if selected < len(runs)-1 {
						selected++
						return false, true, false
					}
				case "\r", "\n", "\x1b[C", "\x1bOC", "l", "L":
					if selected >= 0 && selected < len(runs) {
						detailID = runs[selected].ID
						scroll = 0
						followBottom = runs[selected].Status == "running" || runs[selected].Status == "queued"
						return false, true, true
					}
				}
				return false, false, false
			}
			switch key {
			case "q", "Q", "\x03", "\x04":
				return true, false, false
			case "\x1b", "\x1b[D", "\x1bOD", "\x7f", "\x08":
				detailID = ""
				return false, true, true
			case "c", "C", "\x0f":
				collapse = !collapse
				return false, true, false
			case "\x1b[A", "\x1bOA", "k", "K":
				if scroll > 0 {
					scroll--
					followBottom = false
					return false, true, false
				}
			case "\x1b[B", "\x1bOB", "j", "J":
				if scroll < lastMaxScroll {
					scroll++
					followBottom = scroll >= lastMaxScroll
					return false, true, false
				}
			case "\x1b[5~":
				next := max(0, scroll-10)
				if next != scroll {
					scroll = next
					followBottom = false
					return false, true, false
				}
			case "\x1b[6~":
				next := min(lastMaxScroll, scroll+10)
				if next != scroll {
					scroll = next
					followBottom = scroll >= lastMaxScroll
					return false, true, false
				}
			case "\x1b[H", "\x1bOH", "g":
				if scroll != 0 {
					scroll = 0
					followBottom = false
					return false, true, false
				}
			case "\x1b[F", "\x1bOF", "G":
				if scroll != lastMaxScroll {
					scroll = lastMaxScroll
					followBottom = true
					return false, true, false
				}
			}
			return false, false, false
		}

		for {
			select {
			case ev, ok := <-evCh:
				if !ok {
					return nil
				}
				exit, dirty, fetch := handleEvent(ev)
				if exit {
					return nil
				}
				// Coalesce burst scroll/arrow events into a single frame.
			drain:
				for {
					select {
					case next, ok := <-evCh:
						if !ok {
							return nil
						}
						e, d, f := handleEvent(next)
						if e {
							return nil
						}
						dirty = dirty || d
						fetch = fetch || f
					default:
						break drain
					}
				}
				if dirty {
					draw(fetch)
				}
			case <-ticker.C:
				if detailID != "" {
					if cachedOK && (cachedRec.Status == "running" || cachedRec.Status == "queued") {
						draw(true)
					}
				} else if hasActiveRuns() || a.CountSubagentRuns() != len(runs) {
					draw(true)
				}
			}
		}
	}, nil)
}

func subagentsInspectorContext(kiReader *interceptor.KeyInterceptorReader, a *agent.Agent) context.Context {
	if kiReader != nil && kiReader.InputContext != nil {
		return kiReader.InputContext
	}
	if a != nil && a.Lifetime != nil {
		return a.Lifetime
	}
	return context.Background()
}

func openSubagentsInspectorSync(kiReader *interceptor.KeyInterceptorReader) {
	if kiReader == nil || kiReader.Agent == nil {
		return
	}
	a := kiReader.Agent
	var runErr error
	func() {
		in, out, cleanup := interactive.GetInteractiveIO(kiReader)
		defer cleanup()
		ui.ShutdownStatusBar(os.Stderr)
		runErr = runSubagentsInspector(subagentsInspectorContext(kiReader, a), a, in, out)
		ui.InitStatusBar(os.Stderr)
	}()
	ui.RestoreAfterModal(os.Stderr, a, kiReader)
	if runErr != nil {
		runs := a.SubagentRuns()
		if len(runs) == 0 {
			fmt.Fprintln(os.Stderr, "no subagent runs in this session.")
		} else {
			for _, rec := range runs {
				fmt.Fprintf(os.Stderr, "  %s %s [%s · %s · step %d · %s]\n", rec.ID, rec.Name, rec.TaskKind, rec.Status, rec.Step, formatSubagentTokensSummary(rec))
			}
		}
		return
	}
	if history := ui.GetUI().GetChatHistory(); history != nil && !a.LiveSettings().NativeScroll {
		history.RepaintTurns()
	} else {
		ui.RedrawScreen(os.Stderr, a, kiReader)
	}
}

func openActiveTurnSubagentsInspector(kiReader *interceptor.KeyInterceptorReader, showNotice func(string)) {
	withActiveTurnModal(kiReader, showNotice, func(a *agent.Agent, _ style.UITheme, in io.Reader, out io.Writer) string {
		if err := runSubagentsInspector(subagentsInspectorContext(kiReader, a), a, in, out); err != nil {
			return fmt.Sprintf("subagents viewer failed: %v", err)
		}
		return ""
	})
}
