package ui

import (
	"bytes"
	"fmt"
	"io"
	"path/filepath"

	"loop/pkg/agent"
	"loop/pkg/config"
	"loop/pkg/terminal"
	"loop/pkg/ui/render"
	"loop/pkg/ui/style"
)

func GetPromptSymbol(_ *config.Config) string {
	return "▹ "
}

func DrawConsoleStaticControlsLocked(w io.Writer, a *agent.Agent, kiReader *keyInterceptorReader, drawPrompt bool) {
	state := getUI()
	inAlt := terminal.Default().InAltScreen()
	state.StateMu.Lock()
	inApproval := state.InApprovalPrompt
	inMenu := state.InInteractiveMenu || inAlt
	activeOp := state.ActiveCancelFunc != nil || (kiReader != nil && kiReader.ActiveTurn.Load())
	state.StateMu.Unlock()
	if inMenu {
		return
	}

	termW, height := GetTerminalSize()
	if height <= 3 {
		return
	}
	if termW <= 0 {
		termW = 80
	}
	if impl, ok := a.UI.(*AgentUIImpl); ok && impl.PPWriter != nil {
		impl.PPWriter.ResizeLocked(height)
	}
	id := a.ActiveSessionID()
	label, known := SessionDisplayLabel(a, id)
	state.StateMu.Lock()
	if state.SessionID != id || known {
		state.SessionID = id
		state.State.SessionLabel = label
	}
	state.State.Workspace = filepath.Base(a.WorkspaceRoot)
	state.StateMu.Unlock()

	live := a.LiveSettings()
	activeTheme := style.ResolveConfiguredTheme(live.Theme, live.SyntaxTheme)
	state.StateMu.Lock()
	state.State.ShowTokens = live.ShowTokens
	state.State.HideWorkspace = !live.ShowWorkspace
	state.State.HideSession = !live.ShowSession
	if canon := style.CanonicalThemeName(live.Theme); canon != "" {
		state.ActiveThemeName = canon
	}
	if live.Model != "" {
		state.State.Model = live.Model
	}
	state.StateMu.Unlock()

	maxInputRows := 8
	if a != nil {
		a.LLMProviderMu.RLock()
		if a.Config != nil {
			maxInputRows = a.Config.PromptRows()
		}
		a.LLMProviderMu.RUnlock()
	}

	promptPrefix := GetPromptSymbol(nil)
	if kiReader != nil && kiReader.MAM != nil {
		if name := kiReader.MAM.ActiveAgentName(); name != "" {
			promptPrefix = fmt.Sprintf("[%s]%s", name, promptPrefix)
		}
	}

	qLen := 0
	if kiReader != nil {
		qLen = kiReader.QueueLen()
	}

	inputLine := ""
	posOffset := 0
	if drawPrompt && kiReader != nil {
		if activeOp {
			inputLine, posOffset = kiReader.GetTypeAheadDraft()
		} else {
			inputLine, posOffset = kiReader.GetPromptDraft()
			if inputLine == "" && !kiReader.IsAtMainPrompt.Load() {
				inputLine, posOffset = kiReader.GetTypeAheadDraft()
			}
		}
		if pasted := kiReader.GetPastedText(); pasted != "" {
			inputLine += pasted
			posOffset = len([]rune(inputLine))
		}
	}

	state.StateMu.Lock()
	oldOffset := state.PasteLinesOffset
	queueHovered := state.HoverTarget == render.HoverQueueBadge && !live.NativeScroll
	hint := state.PromptHint
	state.StateMu.Unlock()

	history := state.GetChatHistory()
	managedViewport := !live.NativeScroll && history != nil
	nativePrintLine := 0
	if live.NativeScroll {
		if uiImpl, ok := a.UI.(*AgentUIImpl); ok && uiImpl.PPWriter != nil {
			nativePrintLine = uiImpl.PPWriter.PrintLineLocked()
		} else if pw, ok := agent.GetScreenWriter(a.CurrentWriter()).(*PromptPreservingWriter); ok {
			nativePrintLine = pw.PrintLineLocked()
		}
	}

	render.DrawConsoleControls(w, render.ConsoleControls{
		Width: termW, Height: height, Theme: activeTheme,
		PromptPrefix: promptPrefix, QueueLength: qLen, QueueHovered: queueHovered,
		InputLine: inputLine, InputPosition: posOffset, MaxInputRows: maxInputRows,
		SetCursor: func(row, col int) {
			if impl, ok := a.UI.(*AgentUIImpl); ok && impl.PPWriter != nil {
				impl.PPWriter.SetPromptPositionLocked(row, col)
			}
		},
		SetQueueHitbox: func(hb *render.Hitbox) {
			state.StateMu.Lock()
			if live.NativeScroll {
				state.QueueHitbox = nil
			} else {
				state.QueueHitbox = hb
			}
			state.StateMu.Unlock()
		},
		SetPromptMetrics: func(metrics render.PromptLayoutMetrics) {
			state.StateMu.Lock()
			state.PromptMetrics = metrics
			state.StateMu.Unlock()
		},
		DrawPrompt: drawPrompt, InApproval: inApproval, NativeScroll: live.NativeScroll,
		ManagedViewport: managedViewport, NativePrintLine: nativePrintLine,
		OldPasteOffset: oldOffset, Hint: hint,
		SetPasteOffset: func(offset int) {
			state.SetPasteLinesOffset(offset)
		},
		OnScroll: func(delta int) {
			if !live.NativeScroll {
				if history != nil {
					history.ResizeLocked(termW, height)
					return
				}
			}
			if uiImpl, ok := a.UI.(*AgentUIImpl); ok && uiImpl.PPWriter != nil {
				uiImpl.PPWriter.AdjustPrintLineLocked(delta)
			} else if pw, ok := agent.GetScreenWriter(a.CurrentWriter()).(*PromptPreservingWriter); ok {
				pw.AdjustPrintLineLocked(delta)
			}
		},
		DrawFooter: func(dest io.Writer) {
			DrawStatusBarLocked(dest, activeTheme)
			DrawStaticPromptSeparatorLocked(dest, live.ShowThinking, live.ReasoningEffort, activeTheme)
			RedrawCurrentStatsLineLocked(dest, activeTheme)
		},
		PaintViewport: func(dest io.Writer) {
			if history != nil {
				history.PaintIfNeededToLocked(dest)
			}
		},
	})
}

// ResetPromptAfterSubmit clears any expanded multi-line prompt rows and redraws
// the single-line prompt, stats line, prompt separator, and status bar atomically.
func ResetPromptAfterSubmit(w io.Writer, a *agent.Agent, ppWriter *PromptPreservingWriter, theme style.UITheme, promptPrefix string) int {
	TerminalMu.Lock()
	defer TerminalMu.Unlock()

	state := getUI()
	prevOffset := state.GetPasteLinesOffset()
	state.SetPasteLinesOffset(0)

	termW, height := GetTerminalSize()
	if height <= 0 {
		return 0
	}

	live := a.LiveSettings()
	history := state.GetChatHistory()
	var frame bytes.Buffer
	frame.WriteString(terminal.BeginSyncOutput)
	wrappedFrame := render.WrapSyncFrame(&frame)
	if prevOffset > 0 {
		for r := height - 4 - prevOffset; r <= height-2; r++ {
			if r >= 1 {
				fmt.Fprintf(&frame, "\x1b[%d;1H\x1b[2K", r)
			}
		}
		if !live.NativeScroll {
			if history != nil {
				history.ResizeLocked(termW, height)
			} else if ppWriter != nil {
				ppWriter.ResizeLocked(height)
				ppWriter.AdjustPrintLineLocked(prevOffset)
			}
			fmt.Fprintf(&frame, "\x1b[1;%dr", style.ConsoleScrollBottom(height, 0))
		} else {
			frame.WriteString(terminal.ResetScrollRegion)
		}
		RedrawCurrentStatsLineLocked(wrappedFrame, theme)
		DrawStaticPromptSeparatorLocked(wrappedFrame, live.ShowThinking, live.ReasoningEffort, theme)
		if !live.NativeScroll && history != nil {
			history.PaintIfNeededToLocked(wrappedFrame)
		}
	} else {
		fmt.Fprintf(&frame, "\x1b[%d;1H\x1b[2K", height-2)
		if !live.NativeScroll && history != nil {
			history.PaintIfNeededToLocked(wrappedFrame)
		}
	}

	state.StateMu.Lock()
	qLen := state.State.QueuedPromptsCount
	if qLen > 0 && !live.NativeScroll && height >= 3 {
		tag := fmt.Sprintf("[queue: %d]", qLen)
		state.QueueHitbox = &render.Hitbox{
			Target:   render.HoverQueueBadge,
			Row:      height - 2,
			StartCol: 1,
			EndCol:   min(termW, style.CellWidth(tag)),
		}
	} else {
		state.QueueHitbox = nil
	}
	state.StateMu.Unlock()
	promptStr, fullPrefix := style.FormatPromptWithQueue(theme, promptPrefix, qLen)
	prefixCells := style.CellWidth(fullPrefix)
	if height >= 4 {
		state.StateMu.Lock()
		state.PromptMetrics = render.PromptLayoutMetrics{
			TopRow:        height - 2,
			BottomRow:     height - 2,
			StartRowIndex: 0,
			PrefixCells:   prefixCells,
			Columns:       max(1, termW-prefixCells-1),
			Width:         termW,
			Height:        height,
		}
		state.StateMu.Unlock()
	}
	fmt.Fprintf(&frame, "\x1b[%d;1H\x1b[2K%s", height-2, promptStr)
	if ppWriter != nil {
		ppWriter.SetPromptPositionLocked(height-2, 1+prefixCells)
	}
	DrawStatusBarLocked(wrappedFrame, theme)
	if seq := state.ResetCursorBlinkSeqLocked(); seq != "" {
		frame.WriteString(seq)
	}
	frame.WriteString(terminal.EndSyncOutput)
	_, _ = w.Write(frame.Bytes())
	return height
}
