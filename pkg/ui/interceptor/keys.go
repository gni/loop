package interceptor

import (
	"bytes"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/gni/loop/pkg/agent"
	"github.com/gni/loop/pkg/terminal"
	"github.com/gni/loop/pkg/ui/input"
	"github.com/gni/loop/pkg/ui/render/chrome"
	"github.com/gni/loop/pkg/ui/style"
)

var promptNavigationKeyReplacer = strings.NewReplacer(
	"\x1b[1;5D", "\x1b[1;3D",
	"\x1b[1;5C", "\x1b[1;3C",
	"\x1b[5D", "\x1b[1;3D",
	"\x1b[5C", "\x1b[1;3C",
	"\x1bO1;5D", "\x1b[1;3D",
	"\x1bO1;5C", "\x1b[1;3C",
)

func NormalizePromptNavigationKeys(input []byte) []byte {
	if !bytes.ContainsRune(input, '\x1b') {
		return input
	}
	return []byte(promptNavigationKeyReplacer.Replace(string(input)))
}

func (ki *KeyInterceptorReader) applyTypeAheadEdit(edit func(string, int) (string, int)) bool {
	if ki == nil {
		return false
	}
	ki.DraftMu.Lock()
	defer ki.DraftMu.Unlock()
	pos := ki.clampTypeAheadPosLocked()
	orig := string(ki.TypeAheadBuffer)
	next, nextPos := edit(orig, pos)
	if next == orig && nextPos == pos {
		return false
	}
	ki.TypeAheadBuffer = []byte(next)
	ki.TypeAheadPos = nextPos
	ki.HistoryIndex = -1
	if len(ki.TypeAheadBuffer) == 0 {
		ki.TypeAheadPastes = nil
		ki.TypeAheadCodeBlocks = nil
	}
	return true
}

func (ki *KeyInterceptorReader) moveTypeAheadCursor(move func(string, int) int) bool {
	if ki == nil {
		return false
	}
	ki.DraftMu.Lock()
	defer ki.DraftMu.Unlock()
	pos := ki.clampTypeAheadPosLocked()
	target := move(string(ki.TypeAheadBuffer), pos)
	if target == pos {
		return false
	}
	ki.TypeAheadPos = target
	return true
}

func (ki *KeyInterceptorReader) BackspaceTypeAhead() {
	_ = ki.applyTypeAheadEdit(input.Backspace)
}

func (ki *KeyInterceptorReader) DeleteTypeAhead() bool {
	return ki.applyTypeAheadEdit(input.DeleteForward)
}

func (ki *KeyInterceptorReader) MoveTypeAheadLeft() bool {
	return ki.moveTypeAheadCursor(input.MoveLeft)
}

func (ki *KeyInterceptorReader) MoveTypeAheadRight() bool {
	return ki.moveTypeAheadCursor(input.MoveRight)
}

func (ki *KeyInterceptorReader) MoveTypeAheadHome() bool {
	return ki.moveTypeAheadCursor(input.LineHome)
}

func (ki *KeyInterceptorReader) MoveTypeAheadEnd() bool {
	return ki.moveTypeAheadCursor(input.LineEnd)
}

func (ki *KeyInterceptorReader) MoveTypeAheadWordLeft() bool {
	return ki.moveTypeAheadCursor(input.MoveWordLeft)
}

func (ki *KeyInterceptorReader) MoveTypeAheadWordRight() bool {
	return ki.moveTypeAheadCursor(input.MoveWordRight)
}

// MoveTypeAheadVertical navigates up (direction < 0) or down (direction > 0)
// within wrapped rows of a multiline type-ahead draft. stayInDraft is true when
// Up/Down should stay in the multiline draft rather than recalling history.
func (ki *KeyInterceptorReader) MoveTypeAheadVertical(direction int) (moved bool, stayInDraft bool) {
	if ki == nil || direction == 0 {
		return false, false
	}
	width, _ := terminal.GetDimensions()
	if width <= 0 {
		width = 80
	}
	prefix := "▹ "
	_, fullPrefix := style.FormatPromptWithQueue(style.UITheme{}, prefix, ki.QueueLen())
	columns := max(1, width-style.CellWidth(fullPrefix)-1)

	ki.DraftMu.Lock()
	defer ki.DraftMu.Unlock()
	pos := ki.clampTypeAheadPosLocked()
	text := string(ki.TypeAheadBuffer)
	runePos := utf8.RuneCount(ki.TypeAheadBuffer[:pos])
	if next, ok := chrome.MovePromptVertical(text, runePos, columns, direction); ok {
		ki.TypeAheadPos = len(string([]rune(text)[:next]))
		return true, true
	}
	if len(chrome.LayoutPrompt(text, runePos, columns).Rows) > 1 && !(direction > 0 && ki.HistoryIndex >= 0) {
		return false, true
	}
	return false, false
}

func (ki *KeyInterceptorReader) DeleteTypeAheadWordBackward() bool {
	return ki.applyTypeAheadEdit(input.DeleteWordBackward)
}

func (ki *KeyInterceptorReader) DeleteTypeAheadWordForward() bool {
	return ki.applyTypeAheadEdit(input.DeleteWordForward)
}

func (ki *KeyInterceptorReader) KillTypeAheadToEnd() bool {
	return ki.applyTypeAheadEdit(input.KillToEnd)
}

func (ki *KeyInterceptorReader) KillTypeAheadToStart() bool {
	return ki.applyTypeAheadEdit(input.KillToStart)
}

func (ki *KeyInterceptorReader) NavigateHistory(direction int) {
	ki.DraftMu.Lock()
	hist := ki.Hist
	if hist == nil || hist.Len() == 0 {
		ki.DraftMu.Unlock()
		return
	}

	changed := false
	restoredSaved := false
	if direction > 0 {
		if ki.HistoryIndex == -1 {
			ki.SavedTypeAhead = slices.Clone(ki.TypeAheadBuffer)
			ki.SavedTypeAheadPos = ki.clampTypeAheadPosLocked()
			ki.SavedTypeAheadPastes = slices.Clone(ki.TypeAheadPastes)
			if len(ki.TypeAheadCodeBlocks) > 0 {
				ki.SavedTypeAheadCodeBlocks = make(map[string]string, len(ki.TypeAheadCodeBlocks))
				maps.Copy(ki.SavedTypeAheadCodeBlocks, ki.TypeAheadCodeBlocks)
			} else {
				ki.SavedTypeAheadCodeBlocks = nil
			}
			ki.HistoryIndex = 0
			ki.TypeAheadBuffer = []byte(hist.At(ki.HistoryIndex))
			ki.TypeAheadPastes = nil
			ki.TypeAheadCodeBlocks = nil
			changed = true
		} else if ki.HistoryIndex+1 < hist.Len() {
			ki.HistoryIndex++
			ki.TypeAheadBuffer = []byte(hist.At(ki.HistoryIndex))
			ki.TypeAheadPastes = nil
			ki.TypeAheadCodeBlocks = nil
			changed = true
		}
	} else if direction < 0 {
		if ki.HistoryIndex > 0 {
			ki.HistoryIndex--
			ki.TypeAheadBuffer = []byte(hist.At(ki.HistoryIndex))
			ki.TypeAheadPastes = nil
			ki.TypeAheadCodeBlocks = nil
			changed = true
		} else if ki.HistoryIndex == 0 {
			ki.HistoryIndex = -1
			ki.TypeAheadBuffer = slices.Clone(ki.SavedTypeAhead)
			ki.TypeAheadPos = ki.SavedTypeAheadPos
			ki.TypeAheadPastes = slices.Clone(ki.SavedTypeAheadPastes)
			if len(ki.SavedTypeAheadCodeBlocks) > 0 {
				ki.TypeAheadCodeBlocks = make(map[string]string, len(ki.SavedTypeAheadCodeBlocks))
				maps.Copy(ki.TypeAheadCodeBlocks, ki.SavedTypeAheadCodeBlocks)
			} else {
				ki.TypeAheadCodeBlocks = nil
			}
			ki.SavedTypeAhead = nil
			ki.SavedTypeAheadPos = 0
			ki.SavedTypeAheadPastes = nil
			ki.SavedTypeAheadCodeBlocks = nil
			changed = true
			restoredSaved = true
		}
	}

	if changed {
		if !restoredSaved {
			if history, ok := hist.(interface{ GetFull(string) string }); ok {
				ki.TypeAheadBuffer = []byte(history.GetFull(string(ki.TypeAheadBuffer)))
			}
			ki.TypeAheadPos = len(ki.TypeAheadBuffer)
		} else {
			ki.clampTypeAheadPosLocked()
		}
	}
	ki.DraftMu.Unlock()
	if changed {
		ki.RedrawTypeAhead()
	}
}

func (ki *KeyInterceptorReader) hasAgentConfig() bool {
	if ki == nil || ki.Agent == nil {
		return false
	}
	ki.Agent.LLMProviderMu.RLock()
	has := ki.Agent.Config != nil
	ki.Agent.LLMProviderMu.RUnlock()
	return has
}

func (ki *KeyInterceptorReader) HandleCtrlO() {
	if !ki.hasAgentConfig() {
		return
	}

	// Config is also read by the stream renderer. Apply active changes on that
	// same foreground path, preserving the parity of rapid repeated toggles.
	if ki.ActiveTurn.Load() {
		ki.PendingCollapseToggles.Add(1)
		return
	}
	ki.toggleCollapse()

	if ki.OnRedrawScreen != nil {
		ki.OnRedrawScreen()
	}
}

func (ki *KeyInterceptorReader) saveAgentConfigSnapshot() {
	if !ki.hasAgentConfig() {
		return
	}
	err := ki.Agent.SaveConfig()
	if err != nil {
		output := ki.W
		if output == nil {
			output = os.Stderr
		}
		fmt.Fprintf(output, "\nview updated in memory, but settings could not be saved: %v\n", err)
	}
}

func (ki *KeyInterceptorReader) toggleCollapse() {
	var collapsed bool
	if !ki.updateLiveSettings(func(next *agent.LiveSettings) {
		next.CollapseResults = !next.CollapseResults
		collapsed = next.CollapseResults
	}) {
		return
	}
	if ki.Agent.UI != nil {
		ki.Agent.UI.SetCollapseStatus(collapsed)
	}
}

// ApplyPendingCollapse runs on the foreground stream consumer or REPL.
func (ki *KeyInterceptorReader) ApplyPendingCollapse() bool {
	presses := ki.PendingCollapseToggles.Swap(0)
	if presses%2 == 0 {
		return false
	}
	ki.toggleCollapse()
	return true
}

func (ki *KeyInterceptorReader) HandleCtrlT() {
	if !ki.updateLiveSettings(func(next *agent.LiveSettings) { next.ShowThinking = !next.ShowThinking }) {
		return
	}
	ki.redrawPromptSeparatorOrFallback()
}

func (ki *KeyInterceptorReader) HandleCtrlG() {
	if !ki.updateLiveSettings(func(next *agent.LiveSettings) { next.GuidedMode = !next.GuidedMode }) {
		return
	}
	ki.redrawPromptSeparatorOrFallback()
}

func (ki *KeyInterceptorReader) HandleCtrlR() {
	if !ki.updateLiveSettings(func(next *agent.LiveSettings) {
		switch strings.ToLower(strings.TrimSpace(next.ReasoningEffort)) {
		case "low":
			next.ReasoningEffort = "medium"
		case "medium":
			next.ReasoningEffort = "high"
		case "high":
			next.ReasoningEffort = "max"
		case "max":
			next.ReasoningEffort = "off"
		default:
			next.ReasoningEffort = "low"
		}
	}) {
		return
	}
	ki.redrawPromptSeparatorOrFallback()
}

// CycleTheme advances the active UI theme forward (step > 0) or backward (step < 0),
// persists the updated config, and notifies the REPL chrome to repaint.
func (ki *KeyInterceptorReader) CycleTheme(step int) (string, style.UITheme, bool) {
	if ki == nil || ki.Agent == nil {
		return "", style.UITheme{}, false
	}
	var nextName string
	if !ki.updateLiveSettings(func(next *agent.LiveSettings) {
		nextName = style.NextThemeName(next.Theme, step)
		next.Theme = nextName
		if !style.IsSyntaxDisabled(next.SyntaxTheme) {
			next.SyntaxTheme = "auto"
		}
	}) {
		return "", style.UITheme{}, false
	}
	live := ki.Agent.LiveSettings()
	resolved := style.ResolveConfiguredTheme(live.Theme, live.SyntaxTheme)
	ki.SetTheme(resolved)
	if ki.OnThemeChanged != nil {
		ki.OnThemeChanged(nextName, resolved)
	} else {
		ki.redrawPromptSeparatorOrFallback()
	}
	return nextName, resolved, true
}

// HandleCtrlY cycles to the next built-in UI theme.
func (ki *KeyInterceptorReader) HandleCtrlY() {
	_, _, _ = ki.CycleTheme(1)
}

func (ki *KeyInterceptorReader) updateLiveSettings(change func(*agent.LiveSettings)) bool {
	if ki.Agent == nil {
		return false
	}
	if err := ki.Agent.UpdateLiveSettings(change); err != nil {
		if ki.W != nil {
			fmt.Fprintf(ki.W, "settings update failed: %v\n", err)
		}
		return false
	}
	ki.saveAgentConfigSnapshot()
	return true
}

func (ki *KeyInterceptorReader) redrawPromptSeparatorOrFallback() {
	if ki.OnRedrawPromptSeparator != nil {
		ki.OnRedrawPromptSeparator()
	} else if ki.OnRedrawScreen != nil {
		ki.OnRedrawScreen()
	} else if ki.W != nil {
		live := ki.Agent.LiveSettings()
		theme := style.ResolveConfiguredTheme(live.Theme, live.SyntaxTheme)
		width, _ := terminal.GetDimensions()
		effort := live.ReasoningEffort
		if !live.ShowReasoningBadge {
			effort = "hidden"
		}
		fmt.Fprint(ki.W, chrome.FormatPromptSeparatorWithAuto(live.ShowThinking, effort, live.ShowAutoBadge, live.AutoApprove, theme, width))
	}
}
