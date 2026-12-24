package interceptor

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/gni/loop/pkg/agent"
	"github.com/gni/loop/pkg/db"
	"github.com/gni/loop/pkg/domain/limits"
	"github.com/gni/loop/pkg/ui/style"
)

// PromptHistory matches ui.CustomHistory without coupling to golang.org/x/term.
type PromptHistory interface {
	Add(entry string)
	At(idx int) string
	Len() int
}

type KeyInterceptorReader struct {
	InputContext             context.Context
	R                        io.Reader
	Agent                    *agent.Agent
	Theme                    style.UITheme
	W                        io.Writer
	DraftMu                  sync.Mutex
	CurrentInputLine         string
	CurrentInputPos          int
	PendingLineReplace       string
	HasPendingLineReplace    bool
	PendingCursorPos         int
	HasPendingCursorPos      bool
	Messages                 *[]db.Message
	PasteRemaining           []byte
	InputRemaining           []byte // Unprocessed input after a completed paste frame.
	PasteStartPending        []byte
	PastedText               string
	CtrlCInterrupted         bool
	AllowedTools             []string
	InputChan                chan byte
	ApprovalChan             chan byte
	ApprovalReader           *ApprovalByteReader
	approvalMu               sync.Mutex
	approvalCancel           func()
	InjectChan               chan byte
	TypeAheadBuffer          []byte
	TypeAheadPos             int
	TypeAheadPastes          []string
	TypeAheadCodeBlocks      map[string]string
	HistoryIndex             int
	SavedTypeAhead           []byte
	SavedTypeAheadPos        int
	SavedTypeAheadPastes     []string
	SavedTypeAheadCodeBlocks map[string]string
	Hist                     PromptHistory
	InBracketedPaste         bool
	BracketedBuffer          []byte
	bracketedTruncated       bool
	bracketedTail            []byte
	IsAtMainPrompt           atomic.Bool
	PastedCodeBlocks         map[string]string
	PendingPastes            []string // Bulk edits consumed by the foreground prompt editor.
	PastedLiterals           []string // Clipboard text or previews in the current prompt.
	PromptQueue              []PromptInput
	PromptQueueMu            sync.Mutex
	nextQueueID              uint64
	PasteCounter             int

	OnClearPromptHint        func()
	OnRedrawScreen           func()
	OnDrawStaticControls     func(w io.Writer)
	OnRedrawPromptSeparator  func()
	OnRedrawStatusBar        func()
	OnRedrawTypeAhead        func()
	OnThemeChanged           func(name string, theme style.UITheme)
	OnClearCancelFunc        func()
	OnChatHistoryInput       func([]byte) []byte
	OnQueueChanged           func()
	OnOpenQueueModal         func()
	OnOpenSubagentsModal     func()
	OnOpenSubagentsModalSync func()
	OnUserInput              func()
	OnLockTerminal           func(func())

	ActiveTurn             atomic.Bool   // A foreground turn is still streaming.
	PendingCollapseToggles atomic.Uint64 // Apply active Ctrl+O presses on the foreground renderer.
	PendingThemeRefresh    atomic.Bool   // Repaint active turn after mid-turn theme switch.
	PendingSubagentsModal  atomic.Bool   // Open /subagents inspector from idle prompt without clearing draft.
}

// ConsumePendingThemeRefresh reports whether a theme switch arrived during an
// active turn and clears the pending flag atomically.
func (ki *KeyInterceptorReader) ConsumePendingThemeRefresh() bool {
	if ki == nil {
		return false
	}
	return ki.PendingThemeRefresh.Swap(false)
}

func (ki *KeyInterceptorReader) takeOnUserInput() func() {
	ki.DraftMu.Lock()
	cb := ki.OnUserInput
	ki.OnUserInput = nil
	ki.DraftMu.Unlock()
	return cb
}

// ConsumeCtrlCInterrupted atomically reads and clears CtrlCInterrupted.
func (ki *KeyInterceptorReader) ConsumeCtrlCInterrupted() bool {
	if ki == nil {
		return false
	}
	ki.DraftMu.Lock()
	interrupted := ki.CtrlCInterrupted
	ki.CtrlCInterrupted = false
	ki.DraftMu.Unlock()
	return interrupted
}

func (ki *KeyInterceptorReader) setCtrlCInterrupted(v bool) {
	ki.DraftMu.Lock()
	ki.CtrlCInterrupted = v
	ki.DraftMu.Unlock()
}

func (ki *KeyInterceptorReader) copyReadData(p, data []byte) int {
	n := copy(p, data)
	if n < len(data) {
		overflow := slices.Clone(data[n:])
		ki.DraftMu.Lock()
		ki.PasteRemaining = append(overflow, ki.PasteRemaining...)
		ki.DraftMu.Unlock()
	}
	return n
}

func (ki *KeyInterceptorReader) SetPromptDraft(line string, runePos int) {
	ki.DraftMu.Lock()
	ki.CurrentInputLine = line
	ki.CurrentInputPos = runePos
	ki.DraftMu.Unlock()
}

func (ki *KeyInterceptorReader) GetPromptDraft() (string, int) {
	ki.DraftMu.Lock()
	defer ki.DraftMu.Unlock()
	return ki.CurrentInputLine, ki.CurrentInputPos
}

func (ki *KeyInterceptorReader) HasPromptDraft() bool {
	ki.DraftMu.Lock()
	defer ki.DraftMu.Unlock()
	return ki.CurrentInputLine != ""
}

func (ki *KeyInterceptorReader) SetPendingLineReplace(text string) {
	if ki == nil {
		return
	}
	ki.DraftMu.Lock()
	ki.PendingLineReplace = text
	ki.HasPendingLineReplace = true
	ki.DraftMu.Unlock()
}

func (ki *KeyInterceptorReader) TakePendingLineReplace() (string, bool) {
	if ki == nil {
		return "", false
	}
	ki.DraftMu.Lock()
	defer ki.DraftMu.Unlock()
	if !ki.HasPendingLineReplace {
		return "", false
	}
	text := ki.PendingLineReplace
	ki.PendingLineReplace = ""
	ki.HasPendingLineReplace = false
	return text, true
}

func (ki *KeyInterceptorReader) SetPendingCursorPos(runePos int) {
	if ki == nil {
		return
	}
	ki.DraftMu.Lock()
	ki.PendingCursorPos = max(0, runePos)
	ki.HasPendingCursorPos = true
	ki.DraftMu.Unlock()
}

func (ki *KeyInterceptorReader) TakePendingCursorPos() (int, bool) {
	if ki == nil {
		return 0, false
	}
	ki.DraftMu.Lock()
	defer ki.DraftMu.Unlock()
	if !ki.HasPendingCursorPos {
		return 0, false
	}
	pos := ki.PendingCursorPos
	ki.PendingCursorPos = 0
	ki.HasPendingCursorPos = false
	return pos, true
}

func (ki *KeyInterceptorReader) GetPastedText() string {
	if ki == nil {
		return ""
	}
	ki.DraftMu.Lock()
	defer ki.DraftMu.Unlock()
	return ki.PastedText
}

func (ki *KeyInterceptorReader) SetPastedText(text string) {
	if ki == nil {
		return
	}
	ki.DraftMu.Lock()
	ki.PastedText = text
	ki.DraftMu.Unlock()
}

func (ki *KeyInterceptorReader) TakePastedText() string {
	if ki == nil {
		return ""
	}
	ki.DraftMu.Lock()
	defer ki.DraftMu.Unlock()
	text := ki.PastedText
	ki.PastedText = ""
	return text
}

func (ki *KeyInterceptorReader) GetTheme() style.UITheme {
	if ki == nil {
		return style.UITheme{}
	}
	ki.DraftMu.Lock()
	defer ki.DraftMu.Unlock()
	return ki.Theme
}

func (ki *KeyInterceptorReader) SetTheme(theme style.UITheme) {
	if ki == nil {
		return
	}
	ki.DraftMu.Lock()
	ki.Theme = theme
	ki.DraftMu.Unlock()
}

func (ki *KeyInterceptorReader) GetAllowedTools() []string {
	if ki == nil {
		return nil
	}
	ki.DraftMu.Lock()
	defer ki.DraftMu.Unlock()
	if ki.AllowedTools == nil {
		return nil
	}
	copied := make([]string, len(ki.AllowedTools))
	copy(copied, ki.AllowedTools)
	return copied
}

func (ki *KeyInterceptorReader) SetAllowedTools(tools []string) {
	if ki == nil {
		return
	}
	var copied []string
	if tools != nil {
		copied = make([]string, len(tools))
		copy(copied, tools)
	}
	ki.DraftMu.Lock()
	ki.AllowedTools = copied
	ki.DraftMu.Unlock()
}

func (ki *KeyInterceptorReader) ResetTypeAhead() {
	if ki == nil {
		return
	}
	ki.DraftMu.Lock()
	ki.resetTypeAheadLocked()
	ki.DraftMu.Unlock()
}

func (ki *KeyInterceptorReader) clampTypeAheadPosLocked() int {
	if ki.TypeAheadPos < 0 {
		ki.TypeAheadPos = 0
	}
	if ki.TypeAheadPos > len(ki.TypeAheadBuffer) {
		ki.TypeAheadPos = len(ki.TypeAheadBuffer)
	}
	return ki.TypeAheadPos
}

func (ki *KeyInterceptorReader) SetTypeAhead(text string) {
	if ki == nil {
		return
	}
	ki.DraftMu.Lock()
	ki.resetTypeAheadLocked()
	if text != "" {
		ki.TypeAheadBuffer = []byte(text)
		ki.TypeAheadPos = len(ki.TypeAheadBuffer)
	}
	ki.DraftMu.Unlock()
}

func (ki *KeyInterceptorReader) resetTypeAheadLocked() {
	ki.TypeAheadBuffer = nil
	ki.TypeAheadPos = 0
	ki.TypeAheadPastes = nil
	ki.TypeAheadCodeBlocks = nil
	ki.HistoryIndex = -1
	ki.SavedTypeAhead = nil
	ki.SavedTypeAheadPos = 0
	ki.SavedTypeAheadPastes = nil
	ki.SavedTypeAheadCodeBlocks = nil
}

func (ki *KeyInterceptorReader) GetTypeAheadDraft() (string, int) {
	if ki == nil {
		return "", 0
	}
	ki.DraftMu.Lock()
	pos := ki.clampTypeAheadPosLocked()
	text := string(ki.TypeAheadBuffer)
	runePos := utf8.RuneCount(ki.TypeAheadBuffer[:pos])
	ki.DraftMu.Unlock()
	return text, runePos
}

func (ki *KeyInterceptorReader) SetTypeAheadCursorRune(runePos int) bool {
	if ki == nil {
		return false
	}
	ki.DraftMu.Lock()
	defer ki.DraftMu.Unlock()
	runes := []rune(string(ki.TypeAheadBuffer))
	runePos = min(max(0, runePos), len(runes))
	nextPos := len(string(runes[:runePos]))
	if nextPos == ki.clampTypeAheadPosLocked() {
		return false
	}
	ki.TypeAheadPos = nextPos
	return true
}

func (ki *KeyInterceptorReader) TakeTypeAhead() ([]byte, []string) {
	buf, pastes, _ := ki.TakeTypeAheadWithBlocks()
	return buf, pastes
}

func (ki *KeyInterceptorReader) TakeTypeAheadWithBlocks() ([]byte, []string, map[string]string) {
	buf, pastes, blocks, _ := ki.TakeTypeAheadWithBlocksAndPos()
	return buf, pastes, blocks
}

func (ki *KeyInterceptorReader) TakeTypeAheadWithBlocksAndPos() ([]byte, []string, map[string]string, int) {
	if ki == nil {
		return nil, nil, nil, 0
	}
	ki.DraftMu.Lock()
	pos := ki.clampTypeAheadPosLocked()
	runePos := utf8.RuneCount(ki.TypeAheadBuffer[:pos])
	buf := slices.Clone(ki.TypeAheadBuffer)
	pastes := slices.Clone(ki.TypeAheadPastes)
	var blocks map[string]string
	if len(ki.TypeAheadCodeBlocks) > 0 {
		blocks = make(map[string]string, len(ki.TypeAheadCodeBlocks))
		maps.Copy(blocks, ki.TypeAheadCodeBlocks)
	}
	ki.resetTypeAheadLocked()
	ki.DraftMu.Unlock()
	return buf, pastes, blocks, runePos
}

func (ki *KeyInterceptorReader) MergePastedCodeBlocks(blocks map[string]string) {
	if ki == nil || len(blocks) == 0 {
		return
	}
	ki.DraftMu.Lock()
	if ki.PastedCodeBlocks == nil {
		ki.PastedCodeBlocks = make(map[string]string, len(blocks))
	}
	maps.Copy(ki.PastedCodeBlocks, blocks)
	ki.DraftMu.Unlock()
}

func (ki *KeyInterceptorReader) TakePastedCodeBlocks() map[string]string {
	if ki == nil {
		return nil
	}
	ki.DraftMu.Lock()
	blocks := ki.PastedCodeBlocks
	ki.PastedCodeBlocks = nil
	ki.DraftMu.Unlock()
	return blocks
}

func (ki *KeyInterceptorReader) AppendTypeAheadByte(b byte) {
	if ki == nil {
		return
	}
	ki.DraftMu.Lock()
	pos := ki.clampTypeAheadPosLocked()
	ki.TypeAheadBuffer = append(ki.TypeAheadBuffer, 0)
	copy(ki.TypeAheadBuffer[pos+1:], ki.TypeAheadBuffer[pos:])
	ki.TypeAheadBuffer[pos] = b
	ki.TypeAheadPos = pos + 1
	ki.HistoryIndex = -1
	ki.DraftMu.Unlock()
}

func (ki *KeyInterceptorReader) AppendTypeAheadPaste(text string) {
	if ki == nil {
		return
	}
	ki.DraftMu.Lock()
	display := ki.preparePastedTextLocked(text, &ki.TypeAheadCodeBlocks)
	pos := ki.clampTypeAheadPosLocked()
	if len(display) > 0 {
		next := make([]byte, 0, len(ki.TypeAheadBuffer)+len(display))
		next = append(next, ki.TypeAheadBuffer[:pos]...)
		next = append(next, display...)
		next = append(next, ki.TypeAheadBuffer[pos:]...)
		ki.TypeAheadBuffer = next
		ki.TypeAheadPos = pos + len(display)
	}
	ki.TypeAheadPastes = append(ki.TypeAheadPastes, display)
	ki.HistoryIndex = -1
	ki.DraftMu.Unlock()
}

func (ki *KeyInterceptorReader) ResetHistoryIndex() {
	if ki == nil {
		return
	}
	ki.DraftMu.Lock()
	ki.HistoryIndex = -1
	ki.DraftMu.Unlock()
}

func (ki *KeyInterceptorReader) GetHistoryIndex() int {
	if ki == nil {
		return -1
	}
	ki.DraftMu.Lock()
	defer ki.DraftMu.Unlock()
	return ki.HistoryIndex
}

func drainByteChannel(ch <-chan byte) {
	if ch == nil {
		return
	}
	for {
		select {
		case _, ok := <-ch:
			if !ok {
				return
			}
		default:
			return
		}
	}
}

func (ki *KeyInterceptorReader) ResetEditorState() {
	ki.DraftMu.Lock()
	ki.PendingLineReplace = ""
	ki.HasPendingLineReplace = false
	ki.PendingCursorPos = 0
	ki.HasPendingCursorPos = false
	ki.PendingPastes = nil
	ki.PastedLiterals = nil
	ki.PasteRemaining = nil
	ki.InputRemaining = nil
	ki.PasteStartPending = nil
	ki.BracketedBuffer = nil
	ki.bracketedTruncated = false
	ki.bracketedTail = nil
	ki.InBracketedPaste = false
	ki.DraftMu.Unlock()
}

func (ki *KeyInterceptorReader) Drain() {
	drainByteChannel(ki.InputChan)
	drainByteChannel(ki.InjectChan)
	ki.ResetEditorState()
}

func (ki *KeyInterceptorReader) resolveTargetWriter(fallback io.Writer) io.Writer {
	if ki.W != nil {
		return ki.W
	}
	if w, ok := ki.R.(io.Writer); ok {
		return w
	}
	return fallback
}

func (ki *KeyInterceptorReader) Write(p []byte) (int, error) {
	live := ki.Agent.LiveSettings()
	activeTheme := style.ResolveConfiguredTheme(live.Theme, live.SyntaxTheme)
	promptPrefix := "▹ "
	promptStr := style.NewStyle().Foreground(activeTheme.Primary).Bold(true).Render(promptPrefix)

	p = StylePrompt(p, promptPrefix, promptStr)

	if bytes.Contains(p, []byte("\x1b[2J")) {
		if ki.OnRedrawScreen != nil {
			ki.OnRedrawScreen()
		}
		cleaned := p
		for _, seq := range []string{"\x1b[H\x1b[2J", "\x1b[2J\x1b[H", "\x1b[2J", "\x1b[H", "\x1b[1;1H"} {
			cleaned = bytes.ReplaceAll(cleaned, []byte(seq), nil)
		}
		if len(cleaned) > 0 {
			if _, err := ki.writeToTerminal(cleaned); err != nil {
				return 0, err
			}
		}
		return len(p), nil
	}

	if bytes.Contains(p, []byte("\x1b[H")) || bytes.Contains(p, []byte("\x1b[1;1H")) {
		return len(p), nil
	}

	if ki.IsAtMainPrompt.Load() {
		if ki.OnDrawStaticControls != nil {
			ki.OnDrawStaticControls(ki.resolveTargetWriter(os.Stderr))
		}
		return len(p), nil
	}

	return ki.writeToTerminal(p)
}

func (ki *KeyInterceptorReader) writeToTerminal(p []byte) (int, error) {
	return ki.resolveTargetWriter(os.Stdout).Write(p)
}

func (ki *KeyInterceptorReader) GetInputContext() context.Context {
	return ki.InputContext
}

func (ki *KeyInterceptorReader) GetInputChan() chan byte {
	return ki.InputChan
}

func (ki *KeyInterceptorReader) readFromChannels(p []byte) (int, error) {
	var done <-chan struct{}
	if ki.InputContext != nil {
		done = ki.InputContext.Done()
	}
	var b byte
	select {
	case <-done:
		return 0, ki.InputContext.Err()
	case injected, ok := <-ki.InjectChan:
		if !ok {
			return 0, io.EOF
		}
		b = injected
	case input, ok := <-ki.InputChan:
		if !ok {
			return 0, io.EOF
		}
		b = input
	}

	if cb := ki.takeOnUserInput(); cb != nil {
		cb()
	}

	if b != 4 && ki.OnClearPromptHint != nil {
		ki.OnClearPromptHint()
	}

	p[0] = b
	n := 1

	for n < len(p) {
		select {
		case injected, ok := <-ki.InjectChan:
			if !ok {
				return n, nil
			}
			p[n] = injected
			n++
		default:
			goto readInputChannel
		}
	}
	return n, nil

readInputChannel:
	var escTimer *time.Timer
	defer func() {
		if escTimer != nil {
			escTimer.Stop()
		}
	}()

	for n < len(p) {
		if hasIncompleteEscape(p[:n]) {
			timeout := limits.EscapeDisambiguation()
			if escTimer == nil {
				escTimer = time.NewTimer(timeout)
			} else {
				if !escTimer.Stop() {
					select {
					case <-escTimer.C:
					default:
					}
				}
				escTimer.Reset(timeout)
			}
			select {
			case <-done:
				return n, nil
			case input, ok := <-ki.InputChan:
				if !ok {
					return n, nil
				}
				p[n] = input
				n++
			case <-escTimer.C:
				return n, nil
			}
		} else {
			select {
			case input, ok := <-ki.InputChan:
				if !ok {
					return n, nil
				}
				p[n] = input
				n++
			default:
				return n, nil
			}
		}
	}

	return n, nil
}

// hasIncompleteEscape reports whether data ends with a partial ANSI escape
// sequence that may still have bytes in flight. Complete sequences such as
// "\x1b[A", "\x1b[3~", or "\x1bOH" return false immediately with zero wait.
func hasIncompleteEscape(data []byte) bool {
	idx := bytes.LastIndexByte(data, '\x1b')
	if idx < 0 {
		return false
	}
	tail := data[idx:]
	if len(tail) == 1 {
		return true
	}
	switch tail[1] {
	case '[':
		if len(tail) == 2 {
			return true
		}
		if tail[2] == 'M' {
			return len(tail) < 6
		}
		if tail[2] == '[' {
			return len(tail) < 4
		}
		for i := 2; i < len(tail); i++ {
			if tail[i] >= 0x40 && tail[i] <= 0x7e {
				return false
			}
		}
		return len(tail) < 64
	case 'O':
		return len(tail) < 3
	case ']', 'P', 'X', '^', '_':
		for i := 2; i < len(tail); i++ {
			if tail[i] == '\a' {
				return false
			}
		}
		return len(tail) < 64
	default:
		if tail[1] >= 0x20 && tail[1] <= 0x2f {
			i := 1
			for i < len(tail) && tail[i] >= 0x20 && tail[i] <= 0x2f {
				i++
			}
			return i >= len(tail)
		}
		return false
	}
}

func (ki *KeyInterceptorReader) Read(p []byte) (int, error) {
readInput:
	if ki.InputContext != nil && ki.InputContext.Err() != nil {
		return 0, ki.InputContext.Err()
	}
	if len(ki.PasteRemaining) > 0 {
		n := copy(p, ki.PasteRemaining)
		ki.PasteRemaining = ki.PasteRemaining[n:]
		return n, nil
	}

	var n int
	var err error
	ki.DraftMu.Lock()
	hasRemaining := len(ki.InputRemaining) > 0
	if hasRemaining {
		n = copy(p, ki.InputRemaining)
		ki.InputRemaining = ki.InputRemaining[n:]
	}
	ki.DraftMu.Unlock()
	if hasRemaining {
		// Remaining bytes already came from an earlier read.
	} else if ki.InputChan == nil {
		if ki.R == nil {
			return 0, io.EOF
		}
		n, err = ki.R.Read(p)
		if n > 0 {
			if cb := ki.takeOnUserInput(); cb != nil {
				cb()
			}
		}
	} else {
		n, err = ki.readFromChannels(p)
	}
	if err != nil {
		return n, err
	}

	n, pasted := ki.handlePasteData(p, n)
	if pasted && n == 0 {
		goto readInput
	}
	if pasted {
		return n, nil
	}
	normalized := ki.normalizePromptEditKeys(p[:n])
	filtered := make([]byte, 0, len(normalized))
	for _, b := range normalized {
		switch b {
		case 3:
			if ki.Agent != nil {
				ki.Agent.TasksMu.Lock()
				if ki.Agent.StreamingTask != "" {
					streamingID := ki.Agent.StreamingTask
					ki.Agent.StreamingTask = ""
					ki.Agent.TasksMu.Unlock()
					dest := io.Writer(os.Stderr)
					if chatWriter := ki.Agent.GetChatWriter(); chatWriter != nil && chatWriter != os.Stderr {
						dest = chatWriter
					}
					fmt.Fprintf(dest, "\n[stopped streaming %s]\n", streamingID)
					if ki.IsAtMainPrompt.Load() {
						ki.setCtrlCInterrupted(true)
						filtered = append(filtered, '\n')
					}
					continue
				}
				ki.Agent.TasksMu.Unlock()
			}
			if ki.IsAtMainPrompt.Load() {
				ki.setCtrlCInterrupted(true)
				filtered = append(filtered, '\n')
			} else {
				filtered = append(filtered, b)
			}
		case 7:
			ki.HandleCtrlG()
		case 15:
			ki.HandleCtrlO()
		case 18:
			ki.HandleCtrlR()
		case 20:
			ki.HandleCtrlT()
		case 25:
			ki.HandleCtrlY()
		case 26:
			ki.ControlQueue("undo")
		default:
			filtered = append(filtered, b)
		}
	}

	return ki.copyReadData(p, filtered), nil
}
