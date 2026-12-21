package ui

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/gni/loop/pkg/agent"
	"github.com/gni/loop/pkg/db"
	"github.com/gni/loop/pkg/domain/message"
	"github.com/gni/loop/pkg/terminal"
	"github.com/gni/loop/pkg/ui/interceptor"
	"github.com/gni/loop/pkg/ui/render"
	"github.com/gni/loop/pkg/ui/style"
)

func RedrawScreen(w io.Writer, a *agent.Agent, kiReader *interceptor.KeyInterceptorReader) {
	RedrawScreenWithNotice(w, a, kiReader, "")
}

func RefreshConsoleAfterTurn(w io.Writer, a *agent.Agent, kiReader *interceptor.KeyInterceptorReader) {
	TerminalMu.Lock()
	defer TerminalMu.Unlock()
	if getUI().IsInModal() {
		return
	}
	DrawConsoleStaticControlsLocked(w, a, kiReader, true)
}

func RefreshConsoleAfterPromptCancellation(w io.Writer, a *agent.Agent, kiReader *interceptor.KeyInterceptorReader) {
	RefreshConsoleAfterTurn(w, a, kiReader)
}

var modalHadTTY = func() bool {
	for _, f := range []*os.File{os.Stdin, os.Stdout, os.Stderr} {
		if term.IsTerminal(int(f.Fd())) {
			return true
		}
	}
	tty, err := os.OpenFile("/dev/tty", os.O_RDONLY, 0)
	if err != nil {
		return false
	}
	defer tty.Close()
	return term.IsTerminal(int(tty.Fd()))
}

func RestoreAfterModal(w io.Writer, a *agent.Agent, kiReader *interceptor.KeyInterceptorReader) {
	if a == nil {
		return
	}
	a.LLMProviderMu.RLock()
	hasConfig := a.Config != nil
	a.LLMProviderMu.RUnlock()
	if !hasConfig || !modalHadTTY() {
		RedrawScreen(w, a, kiReader)
		return
	}

	terminal.RefreshDimensions()

	TerminalMu.Lock()
	defer TerminalMu.Unlock()

	uiImpl := getUI()
	uiImpl.StateMu.Lock()
	uiImpl.LastH = 0
	uiImpl.LastStatusBarText = ""
	uiImpl.StateMu.Unlock()

	dest := w
	if _, isPP := w.(*PromptPreservingWriter); isPP {
		dest = os.Stderr
	}
	DrawConsoleStaticControlsLocked(dest, a, kiReader, true)
}

// ShowTransientHint displays a short-lived muted hint at the prompt (keeping
// the chat transcript clean) when interactive, falling back to a styled line.
func ShowTransientHint(w io.Writer, a *agent.Agent, kiReader *interceptor.KeyInterceptorReader, theme style.UITheme, notice string) {
	if notice == "" {
		return
	}
	if kiReader != nil {
		GetUI().SetPromptHint(notice, 3*time.Second, func() {
			if kiReader.InputContext != nil && kiReader.InputContext.Err() != nil {
				return
			}
			if kiReader.IsAtMainPrompt.Load() {
				RefreshConsoleAfterPromptCancellation(os.Stderr, a, kiReader)
			}
		})
		return
	}
	fmt.Fprintln(w, style.NewStyle().Foreground(theme.TextMuted).Italic(true).Render(notice))
}

// NoticeStyle styles a screen-redraw notice using the error color for failure
// messages and the success color otherwise.
func NoticeStyle(theme style.UITheme, notice string) style.Style {
	lower := strings.ToLower(notice)
	if strings.Contains(lower, "could not save") || strings.Contains(lower, "failed") || strings.Contains(lower, "error") {
		return style.NewStyle().Foreground(theme.Error).Italic(true)
	}
	return style.NewStyle().Foreground(theme.Success).Italic(true)
}

func RedrawScreenWithNotice(w io.Writer, a *agent.Agent, kiReader *interceptor.KeyInterceptorReader, notice string) {
	if a == nil {
		return
	}
	TerminalMu.Lock()
	uiImpl := getUI()
	uiImpl.StateMu.Lock()
	inModal := uiImpl.InApprovalPrompt || uiImpl.InInteractiveMenu || terminal.Default().InAltScreen()
	history := uiImpl.ChatHistory
	uiImpl.StateMu.Unlock()
	if inModal {
		TerminalMu.Unlock()
		return
	}
	if history != nil && history.RedrawLocked() {
		history.SetNoticeLocked(notice)
		uiImpl.StateMu.Lock()
		uiImpl.LastStatusBarText = ""
		uiImpl.StateMu.Unlock()
		DrawConsoleStaticControlsLocked(agent.UnwrapWriter(w), a, kiReader, true)
		TerminalMu.Unlock()
		if notice != "" {
			live := a.LiveSettings()
			noticeStyle := NoticeStyle(style.ResolveConfiguredTheme(live.Theme, live.SyntaxTheme), notice)
			if hw := history.Writer(); hw != nil {
				hw.EnsureNewline()
				fmt.Fprintln(hw, noticeStyle.Render(notice))
			}
		}
		return
	}
	TerminalMu.Unlock()

	// Snapshot settings, messages, and any live stream replay into an in-memory
	// buffer BEFORE acquiring TerminalMu so replay (which takes sr.mu) can never
	// invert lock ordering with a foreground writer holding sr.mu -> TerminalMu.
	live := a.LiveSettings()
	SetCollapseStatus(live.CollapseResults)
	activeTheme := style.ResolveConfiguredTheme(live.Theme, live.SyntaxTheme)

	cfgSnapshot, cfgErr := a.Configuration()
	if cfgErr != nil {
		cfgSnapshot = nil
	}

	var buf bytes.Buffer
	cwBuf := interceptor.CRNLWriter{W: &buf}

	render.RenderMCPStartupErrors(cwBuf, a.MCPStartupErrors(), activeTheme)

	var activeMessages []db.Message
	if kiReader != nil && kiReader.Messages != nil {
		a.MessagesMu.RLock()
		activeMessages = message.CloneAll(*kiReader.Messages)
		a.MessagesMu.RUnlock()
	}
	a.CurrentStreamMu.Lock()
	historySnapshot := a.CurrentHistorySnapshot
	a.CurrentStreamMu.Unlock()
	if historySnapshot != nil {
		activeMessages = historySnapshot()
	}

	if notice != "" {
		noticeStyle := NoticeStyle(activeTheme, notice)
		fmt.Fprintln(cwBuf, noticeStyle.Render(notice))
		fmt.Fprintln(cwBuf)
	}
	if len(activeMessages) > 0 {
		var activeIDs map[string]bool
		var liveStatuses map[string]string
		if a != nil {
			var liveResults []db.Message
			liveResults, activeIDs, liveStatuses = a.LiveParallelState()
			if len(liveResults) > 0 {
				existing := make(map[string]bool, len(activeMessages))
				for _, m := range activeMessages {
					if m.Role == "tool" && m.ToolCallID != "" {
						existing[m.ToolCallID] = true
					}
				}
				for _, liveMsg := range liveResults {
					if !existing[liveMsg.ToolCallID] {
						activeMessages = append(activeMessages, liveMsg)
					}
				}
			}
		}
		PrintSessionHistoryWithActiveCalls(cwBuf, activeMessages, activeTheme, cfgSnapshot, activeIDs, liveStatuses)
	}

	a.CurrentStreamMu.Lock()
	replay := a.CurrentStreamReplay
	if replay == nil && a.CurrentStreamBuffer != nil && a.CurrentStreamBuffer.Len() > 0 {
		_, _ = cwBuf.Write(a.CurrentStreamBuffer.Bytes())
	}
	a.CurrentStreamMu.Unlock()
	if replay != nil {
		if len(activeMessages) > 0 && activeMessages[len(activeMessages)-1].Role == "user" {
			fmt.Fprintln(cwBuf, style.ActivityDivider(activeTheme))
		}
		replay(cwBuf, live.CollapseResults, activeTheme)
	} else {
		// The pinned controls already reserve the activity gap. Keep a
		// completed transcript on its last occupied row instead of adding
		// empty rows for history's line ending and a second redraw newline.
		buf.Truncate(len(bytes.TrimRight(buf.Bytes(), "\r\n")))
	}

	pTok, cTok, estimated := interceptor.CalculateActiveTokenUsage(a, activeMessages, interceptor.ActiveToolAllowlist(kiReader))
	latestTurnTokens := 0
	if !estimated {
		latestTurnTokens = a.GetLatestAssistantCompletionTokens(activeMessages)
	}
	statusLimit := a.GetStatusContextLimit(pTok)

	TerminalMu.Lock()
	defer TerminalMu.Unlock()

	uiImpl.StateMu.Lock()
	inModal = uiImpl.InApprovalPrompt || uiImpl.InInteractiveMenu || terminal.Default().InAltScreen()
	if inModal {
		uiImpl.StateMu.Unlock()
		return
	}
	uiImpl.LastH = 0
	pasteOffset := uiImpl.PasteLinesOffset
	generating := uiImpl.State.IsGenerating
	uiImpl.StateMu.Unlock()

	_, height := GetTerminalSize()
	scrollBottom := style.ConsoleScrollBottom(height, pasteOffset)
	var finalBuf bytes.Buffer
	cwFinal := interceptor.CRNLWriter{W: &finalBuf}
	if live.NativeScroll {
		fmt.Fprintf(cwFinal, "%s%s\x1b[r\x1b[2J\x1b[H", terminal.BeginSyncOutput, terminal.DisableMouseTracking)
		finalBuf.Write(buf.Bytes())
		endRow := 1
		if agentUI, ok := a.UI.(*AgentUIImpl); ok && agentUI.PPWriter != nil {
			endRow = agentUI.PPWriter.ResetAfterNativeReplayLocked(height, buf.Bytes())
		} else {
			probe := NewPromptPreservingWriter(io.Discard, height)
			endRow = probe.ResetAfterNativeReplayLocked(height, buf.Bytes())
		}
		if overflow := endRow - scrollBottom; overflow > 0 && height > 0 {
			finalBuf.WriteString(terminal.ResetAttributes)
			fmt.Fprintf(&finalBuf, "\x1b[%d;1H%s", height, strings.Repeat("\r\n", overflow))
		}
	} else {
		fmt.Fprintf(cwFinal, "%s\x1b[r\x1b[H\x1b[J\x1b[1;%dr\x1b[1;1H", terminal.BeginSyncOutput, scrollBottom)
		finalBuf.Write(buf.Bytes())
	}

	cost, costKnown := a.CalculateSessionCost(activeMessages)
	UpdateSessionCost(cost, costKnown)
	UpdateStatus(live.Model, pTok, cTok, latestTurnTokens, statusLimit, generating, 0, a.CountActiveTasks(), live.ShowTokens, estimated)
	DrawConsoleStaticControlsLocked(terminal.WrapSyncFrame(cwFinal), a, kiReader, true)
	if !live.NativeScroll {
		if agentUI, ok := a.UI.(*AgentUIImpl); ok && agentUI.PPWriter != nil {
			agentUI.PPWriter.ResetAfterReplayLocked(height, buf.Bytes())
		}
	}

	if counter, ok := a.CurrentWriter().(interface{ ResetAfterReplay([]byte) }); ok {
		counter.ResetAfterReplay(buf.Bytes())
	}

	dest := w
	if _, isPP := w.(*PromptPreservingWriter); isPP {
		dest = os.Stderr
	}
	finalBuf.WriteString(terminal.EndSyncOutput)
	_, _ = dest.Write(finalBuf.Bytes())
	if live.NativeScroll && history != nil {
		history.SyncNativeScreenLocked(buf.Bytes())
	}
}
