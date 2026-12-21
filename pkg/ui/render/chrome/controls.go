package chrome

import (
	"bytes"
	"fmt"
	"io"
	"strings"

	"github.com/gni/loop/pkg/terminal"
	"github.com/gni/loop/pkg/ui/style"
)

// ConsoleControls describes one input frame. Hooks update cursor bookkeeping
// and compose the pinned footer without exposing global UI state.
type ConsoleControls struct {
	Width, Height    int
	Theme            style.UITheme
	PromptPrefix     string
	QueueLength      int
	QueueHovered     bool
	InputLine        string
	InputPosition    int
	MaxInputRows     int
	DrawPrompt       bool
	InApproval       bool
	NativeScroll     bool
	ManagedViewport  bool
	NativePrintLine  int
	OldPasteOffset   int
	Hint             string
	SetPasteOffset   func(int)
	SetCursor        func(row, column int)
	SetQueueHitbox   func(*Hitbox)
	SetPromptMetrics func(PromptLayoutMetrics)
	OnScroll         func(int)
	DrawFooter       func(io.Writer)
	PaintViewport    func(io.Writer)
}

func DrawConsoleControls(w io.Writer, options ConsoleControls) {
	if w == nil || options.Height <= 0 {
		return
	}
	termW, height := max(1, options.Width), options.Height
	promptStr, prefix := style.FormatPromptWithQueue(options.Theme, options.PromptPrefix, options.QueueLength)
	queueBadgeCells := 0
	if options.QueueLength > 0 {
		tag := fmt.Sprintf("[queue: %d]", options.QueueLength)
		queueBadgeCells = style.CellWidth(tag)
		if options.QueueHovered {
			promptStr = style.HoverButtonStyle(options.Theme, options.Theme.Highlight).Render(tag) + " " + options.Theme.PromptStyle().Render(options.PromptPrefix)
		}
	}
	prefixLen := style.CellWidth(prefix)
	promptColumns := max(1, termW-prefixLen-1)
	layout := LayoutPrompt(options.InputLine, options.InputPosition, promptColumns)
	maxRows := options.MaxInputRows
	if maxRows <= 0 {
		maxRows = 8
	}
	if height < 6 {
		maxRows = 1
	} else {
		// Keep the transcript and its activity gap visible on small terminals.
		maxRows = max(1, min(maxRows, height-10))
	}
	rows := min(len(layout.Rows), maxRows)
	offset := rows - 1
	oldOffset := max(0, options.OldPasteOffset)
	if height < 6 {
		offset = 0
		rows = 1
		oldOffset = 0
	}
	if options.InApproval {
		offset = oldOffset
		rows = offset + 1
	}
	if options.SetPasteOffset != nil {
		options.SetPasteOffset(offset)
	}
	delta := offset - oldOffset
	oldBottom := style.ConsoleScrollBottom(height, oldOffset)
	bottom := style.ConsoleScrollBottom(height, offset)

	var frame bytes.Buffer
	sync := !terminal.InSyncFrame(w)
	if sync {
		frame.WriteString(terminal.BeginSyncOutput)
	}

	if options.InApproval {
		// Preserve the active approval/overlay area and cursor instead of clearing it.
		frame.WriteString("\x1b7")
		if options.NativeScroll {
			frame.WriteString(terminal.ResetScrollRegion)
		} else {
			fmt.Fprintf(&frame, "\x1b[1;%dr", bottom)
		}
		if options.DrawFooter != nil && height >= 6 {
			options.DrawFooter(terminal.WrapSyncFrame(&frame))
		}
		frame.WriteString("\x1b8")
		if sync {
			frame.WriteString(terminal.EndSyncOutput)
		}
		_, _ = w.Write(frame.Bytes())
		return
	}

	if delta > 0 && oldBottom > delta {
		if options.NativeScroll {
			scrollNeeded := delta
			if options.NativePrintLine > 0 {
				scrollNeeded = min(delta, max(0, options.NativePrintLine-bottom))
			}
			if scrollNeeded > 0 {
				frame.WriteString(terminal.ResetScrollRegion)
				if height > oldBottom {
					fmt.Fprintf(&frame, "\x1b[%d;1H\x1b[J", oldBottom+1)
				}
				fmt.Fprintf(&frame, "\x1b[%d;1H%s", height, strings.Repeat("\r\n", scrollNeeded))
				if options.OnScroll != nil {
					options.OnScroll(-scrollNeeded)
				}
			}
		} else {
			if !options.ManagedViewport {
				fmt.Fprintf(&frame, "\x1b[1;%dr\x1b[%d;1H\x1b[%dS", oldBottom, oldBottom, delta)
			}
			if options.OnScroll != nil {
				options.OnScroll(-delta)
			}
		}
	}
	if height >= 6 {
		clearStart := max(1, height-4-style.ActivityGapLines-max(offset, oldOffset))
		clearEnd := min(height, height-2)
		for row := clearStart; row <= clearEnd; row++ {
			fmt.Fprintf(&frame, "\x1b[%d;1H\x1b[2K", row)
		}
	}
	if delta < 0 {
		if !options.NativeScroll {
			if !options.ManagedViewport {
				fmt.Fprintf(&frame, "\x1b[1;%dr\x1b[1;1H\x1b[%dT", bottom, -delta)
			}
			if options.OnScroll != nil {
				options.OnScroll(-delta)
			}
		}
	}
	if options.NativeScroll {
		frame.WriteString(terminal.ResetScrollRegion)
	} else {
		fmt.Fprintf(&frame, "\x1b[1;%dr", bottom)
	}
	if options.DrawFooter != nil && height >= 4 {
		options.DrawFooter(terminal.WrapSyncFrame(&frame))
	}
	if options.PaintViewport != nil {
		options.PaintViewport(terminal.WrapSyncFrame(&frame))
	}
	start := max(0, layout.CursorRow-rows+1)
	start = min(start, max(0, len(layout.Rows)-rows))
	top := max(1, height-2-offset)
	if options.SetQueueHitbox != nil {
		if queueBadgeCells > 0 && start == 0 && top >= 1 && top <= height {
			options.SetQueueHitbox(&Hitbox{
				Target:   HoverQueueBadge,
				Row:      top,
				StartCol: 1,
				EndCol:   min(termW, queueBadgeCells),
			})
		} else {
			options.SetQueueHitbox(nil)
		}
	}
	maxPromptRow := max(top, min(height, height-2))
	if options.SetPromptMetrics != nil {
		options.SetPromptMetrics(PromptLayoutMetrics{
			TopRow:        top,
			BottomRow:     maxPromptRow,
			StartRowIndex: start,
			PrefixCells:   prefixLen,
			Columns:       promptColumns,
			Width:         termW,
			Height:        height,
		})
	}
	indent := strings.Repeat(" ", min(prefixLen, max(0, termW-1)))
	for i := 0; i < rows; i++ {
		rowNum := top + i
		if rowNum < 1 || rowNum > height {
			continue
		}
		fmt.Fprintf(&frame, "\x1b[%d;1H\x1b[2K", rowNum)
		index := start + i
		if index >= len(layout.Rows) {
			continue
		}
		if index == 0 {
			frame.WriteString(promptStr)
		} else {
			frame.WriteString(indent)
		}
		line := layout.Rows[index].Text
		if line == "" && len(options.InputLine) == 0 && options.Hint != "" {
			line = style.NewStyle().Foreground(options.Theme.TextMuted).Italic(true).Render(style.TruncateCells(options.Hint, promptColumns))
		} else if line != "" {
			line = style.NewStyle().Foreground(options.Theme.Text).Render(line)
		}
		frame.WriteString(line)
	}
	cursorRow := min(maxPromptRow, max(top, top+layout.CursorRow-start))
	cursorRow = min(height, max(1, cursorRow))
	cursorCol := min(termW, max(1, 1+prefixLen+layout.CursorColumn))
	if options.SetCursor != nil {
		options.SetCursor(cursorRow, cursorCol)
	}
	fmt.Fprintf(&frame, "\x1b[%d;%dH", cursorRow, cursorCol)
	if sync {
		frame.WriteString(terminal.EndSyncOutput)
	}
	_, _ = w.Write(frame.Bytes())
}
