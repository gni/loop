package interceptor

import (
	"bytes"
	"fmt"
	"maps"
	"os"
	"strings"
	"unicode/utf8"

	"loop/pkg/agent"
	"loop/pkg/terminal"
	"loop/pkg/ui/render"
	"loop/pkg/ui/style"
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

func (ki *KeyInterceptorReader) BackspaceTypeAhead() {
	if ki == nil {
		return
	}
	ki.DraftMu.Lock()
	if len(ki.TypeAheadBuffer) > 0 {
		r, size := utf8.DecodeLastRune(ki.TypeAheadBuffer)
		if r != utf8.RuneError || size > 0 {
			ki.TypeAheadBuffer = ki.TypeAheadBuffer[:len(ki.TypeAheadBuffer)-size]
		} else {
			ki.TypeAheadBuffer = ki.TypeAheadBuffer[:len(ki.TypeAheadBuffer)-1]
		}
		if len(ki.TypeAheadBuffer) == 0 {
			ki.TypeAheadPastes = nil
			ki.TypeAheadCodeBlocks = nil
		}
	}
	ki.DraftMu.Unlock()
}

func (ki *KeyInterceptorReader) NavigateHistory(direction int) {
	ki.DraftMu.Lock()
	hist := ki.Hist
	if hist == nil || hist.Len() == 0 {
		ki.DraftMu.Unlock()
		return
	}

	changed := false
	if direction > 0 {
		if ki.HistoryIndex == -1 {
			ki.SavedTypeAhead = append([]byte(nil), ki.TypeAheadBuffer...)
			ki.SavedTypeAheadPastes = append([]string(nil), ki.TypeAheadPastes...)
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
			ki.TypeAheadBuffer = append([]byte(nil), ki.SavedTypeAhead...)
			ki.TypeAheadPastes = append([]string(nil), ki.SavedTypeAheadPastes...)
			if len(ki.SavedTypeAheadCodeBlocks) > 0 {
				ki.TypeAheadCodeBlocks = make(map[string]string, len(ki.SavedTypeAheadCodeBlocks))
				maps.Copy(ki.TypeAheadCodeBlocks, ki.SavedTypeAheadCodeBlocks)
			} else {
				ki.TypeAheadCodeBlocks = nil
			}
			ki.SavedTypeAhead = nil
			ki.SavedTypeAheadPastes = nil
			ki.SavedTypeAheadCodeBlocks = nil
			changed = true
		}
	}

	if changed {
		if history, ok := hist.(interface{ GetFull(string) string }); ok {
			ki.TypeAheadBuffer = []byte(history.GetFull(string(ki.TypeAheadBuffer)))
		}
	}
	ki.DraftMu.Unlock()
	if changed {
		ki.RedrawTypeAhead()
	}
}

func (ki *KeyInterceptorReader) HandleCtrlO() {
	if ki.Agent == nil || ki.Agent.Config == nil {
		return
	}
	ki.Agent.TasksMu.Lock()
	targetTaskId := ki.Agent.StreamingTask
	ki.Agent.TasksMu.Unlock()
	if targetTaskId == "" {
		targetTaskId = ki.Agent.GetLastRunningTaskId()
	}
	if targetTaskId != "" {
		dest := ki.W
		if chatWriter := ki.Agent.GetChatWriter(); chatWriter != nil && chatWriter != os.Stderr {
			dest = chatWriter
		}
		ki.Agent.ToggleStreaming(targetTaskId, dest)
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
	if ki.Agent == nil || ki.Agent.Config == nil {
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
		next.SyntaxTheme = "auto"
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
		fmt.Fprint(ki.W, render.FormatPromptSeparatorWithAuto(live.ShowThinking, effort, live.ShowAutoBadge, live.AutoApprove, theme, width))
	}
}
