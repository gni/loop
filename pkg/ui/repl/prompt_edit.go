package repl

import (
	"unicode"
	"unicode/utf8"

	"github.com/gni/loop/pkg/agent"
	"github.com/gni/loop/pkg/ui"
	"github.com/gni/loop/pkg/ui/input"
	"github.com/gni/loop/pkg/ui/interceptor"
	"github.com/gni/loop/pkg/ui/render/chrome"
	"github.com/gni/loop/pkg/ui/style"
)

func handlePromptEditKey(line string, pos int, key rune, a *agent.Agent, history *ui.CustomHistory, reader *interceptor.KeyInterceptorReader) (string, int, bool) {
	pos = min(max(0, pos), len(line))
	switch key {
	case interceptor.PromptPasteKey:
		text := reader.TakePromptPaste()
		reader.ResetHistoryIndex()
		return line[:pos] + text + line[pos:], pos + len(text), true
	case interceptor.PromptReplaceLineKey:
		if text, ok := reader.TakePendingLineReplace(); ok {
			reader.ResetHistoryIndex()
			return text, len(text), true
		}
		return line, pos, true
	case interceptor.PromptSetCursorKey:
		if runePos, ok := reader.TakePendingCursorPos(); ok {
			runes := []rune(line)
			runePos = min(max(0, runePos), len(runes))
			return line, len(string(runes[:runePos])), true
		}
		return line, pos, true
	case interceptor.PromptNewlineKey:
		reader.ResetHistoryIndex()
		return line[:pos] + "\n" + line[pos:], pos + 1, true
	case interceptor.PromptHomeKey:
		return line, input.LineHome(line, pos), true
	case interceptor.PromptEndKey:
		return line, input.LineEnd(line, pos), true
	case interceptor.PromptLeftKey:
		return line, input.MoveLeft(line, pos), true
	case interceptor.PromptRightKey:
		return line, input.MoveRight(line, pos), true
	case interceptor.PromptBackspaceKey:
		if pos > 0 {
			reader.ResetHistoryIndex()
		}
		next, nextPos := input.Backspace(line, pos)
		return next, nextPos, true
	case interceptor.PromptDeleteKey:
		if pos < len(line) {
			reader.ResetHistoryIndex()
		}
		next, nextPos := input.DeleteForward(line, pos)
		return next, nextPos, true
	case interceptor.PromptDeleteWordKey:
		if pos > 0 {
			reader.ResetHistoryIndex()
		}
		next, nextPos := input.DeleteWordBackward(line, pos)
		return next, nextPos, true
	case interceptor.PromptDeleteWordForwardKey:
		if pos < len(line) {
			reader.ResetHistoryIndex()
		}
		next, nextPos := input.DeleteWordForward(line, pos)
		return next, nextPos, true
	case interceptor.PromptKillToEndKey:
		if pos < len(line) {
			reader.ResetHistoryIndex()
		}
		next, nextPos := input.KillToEnd(line, pos)
		return next, nextPos, true
	case interceptor.PromptKillToStartKey:
		if pos > 0 {
			reader.ResetHistoryIndex()
		}
		next, nextPos := input.KillToStart(line, pos)
		return next, nextPos, true
	case interceptor.PromptWordLeftKey:
		return line, input.MoveWordLeft(line, pos), true
	case interceptor.PromptWordRightKey:
		return line, input.MoveWordRight(line, pos), true
	case interceptor.PromptUpKey, interceptor.PromptDownKey, interceptor.PromptHistoryUpKey:
		direction := -1
		if key == interceptor.PromptDownKey {
			direction = 1
		}
		if key == interceptor.PromptUpKey || key == interceptor.PromptDownKey {
			if chatHistory := ui.GetUI().GetChatHistory(); chatHistory != nil && chatHistory.SlashMenuActive() {
				if chatHistory.StepSlashMenu(direction) {
					return line, pos, true
				}
			}
			width, _ := ui.GetTerminalSize()
			prefix := ui.GetPromptSymbol(nil)
			live := a.LiveSettings()
			activeTheme := style.ResolveConfiguredTheme(live.Theme, live.SyntaxTheme)
			_, fullPrefix := style.FormatPromptWithQueue(activeTheme, prefix, reader.QueueLen())
			columns := max(1, width-style.CellWidth(fullPrefix)-1)
			runePos := utf8.RuneCountInString(line[:pos])
			if next, ok := chrome.MovePromptVertical(line, runePos, columns, direction); ok {
				return line, len(string([]rune(line)[:next])), true
			}
			// Keep draft navigation in the editor. A recalled history entry
			// can advance to the newer entry with Down at its last row.
			if len(chrome.LayoutPrompt(line, runePos, columns).Rows) > 1 && !(direction > 0 && reader.GetHistoryIndex() >= 0) {
				return line, pos, true
			}
		}
		histLen := history.Len()
		reader.DraftMu.Lock()
		if direction < 0 {
			if reader.HistoryIndex+1 < histLen {
				if reader.HistoryIndex < 0 {
					reader.SavedTypeAhead = []byte(line)
				}
				reader.HistoryIndex++
				idx := reader.HistoryIndex
				reader.DraftMu.Unlock()
				line = history.GetFull(history.At(idx))
				pos = len(line)
			} else {
				reader.DraftMu.Unlock()
			}
		} else if reader.HistoryIndex >= 0 {
			reader.HistoryIndex--
			idx := reader.HistoryIndex
			saved := string(reader.SavedTypeAhead)
			reader.DraftMu.Unlock()
			if idx < 0 {
				line = saved
			} else {
				line = history.GetFull(history.At(idx))
			}
			pos = len(line)
		} else {
			reader.DraftMu.Unlock()
		}
		return line, pos, true
	}
	// Handle all printable input here so prompt draft state stays synchronized
	// without reading unexported x/term fields, including beyond 4096 runes.
	if unicode.IsPrint(key) && (key < interceptor.PromptNewlineKey || key >= interceptor.PromptSentinelKey) {
		text := string(key)
		reader.ResetHistoryIndex()
		return line[:pos] + text + line[pos:], pos + len(text), true
	}
	return line, pos, false
}
