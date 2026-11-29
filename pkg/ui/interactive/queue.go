package interactive

import (
	"fmt"
	"image/color"
	"io"
	"os"
	"os/signal"
	"strings"

	"loop/pkg/terminal"
	"loop/pkg/ui/screen"
	"loop/pkg/ui/style"
)

// QueueItem is a read-only display snapshot of one queued prompt.
type QueueItem struct {
	ID   uint64
	Text string
}

type queueRowHit struct {
	termRow     int
	itemID      uint64
	index       int
	delStartCol int
	delEndCol   int
}

type queueButtonHit struct {
	termRow  int
	startCol int
	endCol   int
}

type queueHoverKind uint8

const (
	queueHoverNone queueHoverKind = iota
	queueHoverClose
	queueHoverClear
	queueHoverRow
	queueHoverDelete
)

type queueHoverState struct {
	kind  queueHoverKind
	index int
}

func queueHoverButtonStyle(theme style.UITheme, accent color.Color) style.Style {
	if accent == nil {
		accent = theme.Primary
	}
	if theme.Background != nil {
		return style.NewStyle().Foreground(theme.Background).Background(accent).Bold(true)
	}
	return style.NewStyle().Foreground(accent).Bold(true).Underline(true)
}

// RunQueueManager opens an interactive alt-screen modal showing all currently
// queued prompts with hover pointer feedback and clickable [×] delete,
// [clear all], and [close] controls, plus keyboard navigation and preview.
func RunQueueManager(
	theme style.UITheme,
	rlInput io.Reader,
	rlOutput io.Writer,
	getItems func() []QueueItem,
	onDelete func(id uint64) bool,
	onClear func() int,
) (int, error) {
	if getItems == nil {
		return 0, nil
	}
	deletedTotal := 0
	isTTY, err := WithAltScreenTerminal(rlInput, rlOutput, func() error {
		// Enable motion reporting (?1003h) so hovering clickable controls
		// switches the OS cursor to a pointing hand (OSC 22) and highlights buttons.
		_, _ = io.WriteString(rlOutput, terminal.EnableMouseMotionTracking)
		pointerActive := false
		setPointer := func(clickable bool) {
			if clickable == pointerActive {
				return
			}
			pointerActive = clickable
			if clickable {
				_, _ = io.WriteString(rlOutput, terminal.PointerShapePointer)
			} else {
				_, _ = io.WriteString(rlOutput, terminal.PointerShapeReset)
			}
		}
		defer func() {
			if pointerActive {
				_, _ = io.WriteString(rlOutput, terminal.PointerShapeReset)
			}
			_, _ = io.WriteString(rlOutput, "\x1b[?1003l")
		}()

		sigChan := make(chan os.Signal, 1)
		terminal.NotifyResize(sigChan)
		defer signal.Stop(sigChan)

		sr := NewSessionReader(rlInput)
		defer sr.Close()

		comp := screen.NewCompositor(0, 0)
		selected := 0
		scrollTop := 0
		hover := queueHoverState{}
		dirty := true

		var (
			items    []QueueItem
			clearHit queueButtonHit
			closeHit queueButtonHit
			rowHits  []queueRowHit
		)

		hitTestHover := func(x, y int) queueHoverState {
			if closeHit.termRow > 0 && y == closeHit.termRow && x >= closeHit.startCol && x <= closeHit.endCol {
				return queueHoverState{kind: queueHoverClose}
			}
			if clearHit.termRow > 0 && y == clearHit.termRow && x >= clearHit.startCol && x <= clearHit.endCol {
				return queueHoverState{kind: queueHoverClear}
			}
			for _, hit := range rowHits {
				if y != hit.termRow {
					continue
				}
				if x >= hit.delStartCol-1 && x <= hit.delEndCol+1 {
					return queueHoverState{kind: queueHoverDelete, index: hit.index}
				}
				if x >= 1 && x < hit.delStartCol-1 {
					return queueHoverState{kind: queueHoverRow, index: hit.index}
				}
				break
			}
			return queueHoverState{kind: queueHoverNone}
		}

		for {
			if dirty {
				items = getItems()
				if len(items) == 0 {
					selected = 0
					scrollTop = 0
					if hover.kind == queueHoverClear || hover.kind == queueHoverRow || hover.kind == queueHoverDelete {
						hover = queueHoverState{}
						setPointer(false)
					}
				} else if selected >= len(items) {
					selected = len(items) - 1
				} else if selected < 0 {
					selected = 0
				}

				width, height := style.GetTerminalSize()
				if width <= 0 {
					width = 80
				}
				if height <= 0 {
					height = 24
				}
				availW := max(1, width-1)

				titleStyle := style.NewStyle().Foreground(theme.Primary).Bold(true)
				highlightStyle := style.NewStyle().Foreground(theme.Highlight).Bold(true)
				mutedStyle := style.NewStyle().Foreground(theme.TextMuted)
				borderStyle := style.NewStyle().Foreground(theme.Border)
				textStyle := style.NewStyle().Foreground(theme.Text)
				delStyle := style.NewStyle().Foreground(theme.Error)
				delSelectedStyle := style.NewStyle().Foreground(theme.Error).Bold(true)
				delHoverStyle := queueHoverButtonStyle(theme, theme.Error)
				closeHoverStyle := queueHoverButtonStyle(theme, theme.Primary)

				rows := make([]string, 0, height)
				rows = append(rows, "")

				// Header row (terminal row 2): title on the left, clickable [clear all] and [close] on the right.
				headerLeftPlain := fmt.Sprintf("  Queued prompts (%d)", len(items))
				headerLeft := titleStyle.Render(headerLeftPlain)
				clearBtnPlain := "[clear all]"
				closeBtnPlain := "[close]"
				clearHit = queueButtonHit{}
				closeHit = queueButtonHit{}

				closeRendered := mutedStyle.Render(closeBtnPlain)
				if hover.kind == queueHoverClose {
					closeRendered = closeHoverStyle.Render(closeBtnPlain)
				}
				clearRendered := delStyle.Render(clearBtnPlain)
				if hover.kind == queueHoverClear {
					clearRendered = delHoverStyle.Render(clearBtnPlain)
				}

				rightPlain := closeBtnPlain
				rightStyled := closeRendered
				showClearBtn := len(items) > 0 && availW >= style.CellWidth(headerLeftPlain)+style.CellWidth(clearBtnPlain)+style.CellWidth(closeBtnPlain)+6
				if showClearBtn {
					rightPlain = clearBtnPlain + "  " + closeBtnPlain
					rightStyled = clearRendered + "  " + closeRendered
				}

				headerRow := headerLeft
				leftW := style.CellWidth(headerLeftPlain)
				rightW := style.CellWidth(rightPlain)
				if availW >= leftW+rightW+2 {
					gap := availW - leftW - rightW - 1
					headerRow = headerLeft + strings.Repeat(" ", gap) + rightStyled
					rightStart := leftW + gap + 1
					if showClearBtn {
						clearHit = queueButtonHit{
							termRow:  2,
							startCol: rightStart,
							endCol:   rightStart + style.CellWidth(clearBtnPlain) - 1,
						}
						closeStart := rightStart + style.CellWidth(clearBtnPlain) + 2
						closeHit = queueButtonHit{
							termRow:  2,
							startCol: closeStart,
							endCol:   closeStart + style.CellWidth(closeBtnPlain) - 1,
						}
					} else {
						closeHit = queueButtonHit{
							termRow:  2,
							startCol: rightStart,
							endCol:   rightStart + style.CellWidth(closeBtnPlain) - 1,
						}
					}
				}
				rows = append(rows, headerRow)

				dividerW := max(1, min(availW-2, 96))
				divider := "  " + borderStyle.Render(strings.Repeat("─", dividerW))
				rows = append(rows, divider)

				// Reserve space for optional preview pane + footer hint.
				showPreview := height >= 12 && len(items) > 0
				previewRowsBudget := 0
				if showPreview {
					previewRowsBudget = min(6, max(4, height/4))
				}
				maxListRows := max(1, height-5-previewRowsBudget)
				if selected < scrollTop {
					scrollTop = selected
				}
				if selected >= scrollTop+maxListRows {
					scrollTop = selected - maxListRows + 1
				}
				if maxStart := max(0, len(items)-maxListRows); scrollTop > maxStart {
					scrollTop = maxStart
				}

				rowHits = make([]queueRowHit, 0, min(len(items), maxListRows))
				if len(items) == 0 {
					rows = append(rows, "")
					rows = append(rows, mutedStyle.Italic(true).Render("    Queue is empty. Press Esc or click [close] to return."))
				} else {
					end := min(len(items), scrollTop+maxListRows)
					delBtnPlain := "[×]"
					delBtnW := style.CellWidth(delBtnPlain)
					rightEdge := max(20, min(availW-1, 100))

					for i := scrollTop; i < end; i++ {
						item := items[i]
						termRow := len(rows) + 1
						isSel := i == selected
						isRowHover := hover.kind == queueHoverRow && hover.index == i
						isDelHover := hover.kind == queueHoverDelete && hover.index == i

						prefixPlain := "    "
						prefixStyled := "    "
						if isSel {
							prefixPlain = "  › "
							prefixStyled = highlightStyle.Render("  › ")
						} else if isRowHover {
							prefixPlain = "  · "
							prefixStyled = mutedStyle.Render("  · ")
						}
						numPlain := fmt.Sprintf("%d. ", i+1)
						numStyled := mutedStyle.Render(numPlain)
						if isSel {
							numStyled = titleStyle.Render(numPlain)
						}

						singleLine := strings.Join(strings.Fields(style.SanitizeTerminalText(item.Text)), " ")
						if singleLine == "" {
							singleLine = "(empty)"
						}

						leadW := style.CellWidth(prefixPlain) + style.CellWidth(numPlain)
						textBudget := max(6, rightEdge-leadW-delBtnW-2)
						displayText := singleLine
						if style.CellWidth(displayText) > textBudget {
							if textBudget > 1 {
								displayText = style.TruncateCells(displayText, textBudget-1) + "…"
							} else {
								displayText = style.TruncateCells(displayText, textBudget)
							}
						}
						textW := style.CellWidth(displayText)
						gap := max(2, rightEdge-leadW-textW-delBtnW)

						styledText := textStyle.Render(displayText)
						if isSel {
							styledText = titleStyle.Render(displayText)
						} else if isRowHover {
							styledText = textStyle.Underline(true).Render(displayText)
						}

						styledDel := delStyle.Render(delBtnPlain)
						if isDelHover {
							styledDel = delHoverStyle.Render(delBtnPlain)
						} else if isSel {
							styledDel = delSelectedStyle.Render(delBtnPlain)
						}

						rows = append(rows, prefixStyled+numStyled+styledText+strings.Repeat(" ", gap)+styledDel)
						delStartCol := leadW + textW + gap + 1
						rowHits = append(rowHits, queueRowHit{
							termRow:     termRow,
							itemID:      item.ID,
							index:       i,
							delStartCol: delStartCol,
							delEndCol:   delStartCol + delBtnW - 1,
						})
					}
				}

				if showPreview {
					for len(rows) < 3+maxListRows {
						rows = append(rows, "")
					}
					rows = append(rows, divider)
					rows = append(rows, mutedStyle.Render(fmt.Sprintf("  preview (#%d):", selected+1)))
					previewLines := formatQueuePreviewLines(items[selected].Text, max(10, availW-4), previewRowsBudget-2)
					for _, pl := range previewLines {
						rows = append(rows, "  "+textStyle.Render(pl))
					}
				}

				for len(rows) < height-2 {
					rows = append(rows, "")
				}
				rows = append(rows, "")
				footerText := "  ↑/↓ select · click [×] or x/Del delete · c clear all · Esc close"
				if len(items) == 0 {
					footerText = "  Esc / Enter / click [close] to return"
				}
				rows = append(rows, mutedStyle.Render(style.TruncateCells(footerText, availW)))

				if err := FlushMenuScreen(comp, rlOutput, width, height, rows, screen.FlushOptions{}); err != nil {
					return err
				}
				dirty = false
			}

			key, resized, err := sr.ReadKeyOrResize(sigChan)
			if err != nil {
				return err
			}
			if resized {
				terminal.RefreshDimensions()
				dirty = true
				continue
			}

			if mx, my, ok := MouseMotion(key); ok {
				nextHover := hitTestHover(mx, my)
				setPointer(nextHover.kind != queueHoverNone)
				if nextHover != hover {
					hover = nextHover
					dirty = true
				}
				continue
			}

			if wheel := MouseWheelDelta(key); wheel != 0 {
				if len(items) > 0 {
					nextSel := min(len(items)-1, max(0, selected+wheel))
					if nextSel != selected {
						selected = nextSel
						dirty = true
					}
				}
				continue
			}

			if clickX, clickY, ok := MouseLeftClick(key); ok {
				if closeHit.termRow > 0 && clickY == closeHit.termRow && clickX >= closeHit.startCol && clickX <= closeHit.endCol {
					return nil
				}
				if clearHit.termRow > 0 && clickY == clearHit.termRow && clickX >= clearHit.startCol && clickX <= clearHit.endCol {
					if onClear != nil {
						deletedTotal += onClear()
					}
					dirty = true
					continue
				}
				for _, hit := range rowHits {
					if clickY != hit.termRow {
						continue
					}
					if clickX >= hit.delStartCol-1 && clickX <= hit.delEndCol+1 {
						if onDelete != nil && onDelete(hit.itemID) {
							deletedTotal++
						}
						dirty = true
					} else if selected != hit.index {
						selected = hit.index
						dirty = true
					}
					break
				}
				continue
			}

			// Ignore mouse release / unhandled SGR mouse sequences without redrawing.
			if _, _, _, _, isMouse := ParseMouseEvent(key); isMouse {
				continue
			}

			switch string(key) {
			case "\x1b", "\x03", "\x04", "q", "Q":
				return nil
			case "\r", "\n":
				if len(items) == 0 {
					return nil
				}
			case "\x1b[A", "\x1bOA", "k", "K":
				if len(items) > 0 && selected > 0 {
					selected--
					dirty = true
				}
			case "\x1b[B", "\x1bOB", "j", "J":
				if len(items) > 0 && selected < len(items)-1 {
					selected++
					dirty = true
				}
			case "x", "X", "d", "D", "\x7f", "\x08", "\x1b[3~":
				if len(items) > 0 && onDelete != nil && onDelete(items[selected].ID) {
					deletedTotal++
					dirty = true
				}
			case "c", "C":
				if len(items) > 0 && onClear != nil {
					deletedTotal += onClear()
					dirty = true
				}
			}
		}
	})
	if !isTTY {
		return 0, fmt.Errorf("queue menu requires an interactive terminal")
	}
	return deletedTotal, err
}

func formatQueuePreviewLines(text string, maxWidth, maxLines int) []string {
	if maxLines <= 0 {
		return nil
	}
	norm := strings.ReplaceAll(strings.ReplaceAll(style.SanitizeTerminalText(text), "\r\n", "\n"), "\r", "\n")
	rawLines := strings.Split(norm, "\n")
	out := make([]string, 0, maxLines)
	for idx, line := range rawLines {
		if len(out) >= maxLines {
			break
		}
		trimmed := line
		if style.CellWidth(trimmed) > maxWidth && maxWidth > 1 {
			trimmed = style.TruncateCells(trimmed, maxWidth-1) + "…"
		} else {
			trimmed = style.TruncateCells(trimmed, maxWidth)
		}
		if len(out) == maxLines-1 && idx < len(rawLines)-1 {
			if maxWidth > 1 {
				trimmed = style.TruncateCells(trimmed, maxWidth-1) + "…"
			}
		}
		out = append(out, trimmed)
	}
	return out
}
