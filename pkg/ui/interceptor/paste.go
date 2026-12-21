package interceptor

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/gni/loop/pkg/ui/input"
	"slices"
)

const pasteDrainTimeout = 50 * time.Millisecond

var (
	bracketedPasteStart = []byte(input.BracketedPasteStart)
	bracketedPasteEnd   = []byte(input.BracketedPasteEnd)
)

func drainPasteBytes(ctx context.Context, ch <-chan byte, buf []byte, stop func([]byte) bool) []byte {
	if ch == nil {
		return buf
	}
	var done <-chan struct{}
	if ctx != nil {
		done = ctx.Done()
	}
	timer := time.NewTimer(pasteDrainTimeout)
	defer timer.Stop()

	for stop == nil || !stop(buf) {
		select {
		case <-done:
			return buf
		case b, ok := <-ch:
			if !ok {
				return buf
			}
			if len(buf) < input.MaxPasteBytes {
				buf = append(buf, b)
			}
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(pasteDrainTimeout)
		case <-timer.C:
			return buf
		}
	}
	return buf
}

func (ki *KeyInterceptorReader) handlePasteData(p []byte, n int) (int, bool) {
	data := p[:n]
	ki.DraftMu.Lock()
	if len(ki.PasteStartPending) > 0 {
		data = append(ki.PasteStartPending, data...)
		ki.PasteStartPending = nil
	}
	var prefix []byte
	if !ki.InBracketedPaste {
		if start := bytes.Index(data, bracketedPasteStart); start >= 0 {
			prefix = slices.Clone(data[:start])
			data = data[start+len(bracketedPasteStart):]
			ki.InBracketedPaste = true
			ki.bracketedTruncated = false
			ki.bracketedTail = nil
		} else {
			// A read can stop in the middle of the opening marker too.
			for size := min(len(data), len(bracketedPasteStart)-1); size > 0; size-- {
				if size <= 2 && len(data) < len(p) {
					// Standalone Escape ("\x1b") and Alt+[ ("\x1b[") have already been
					// disambiguated by the keyboard reader. Keep them usable instead of
					// trapping them in PasteStartPending.
					continue
				}
				if bytes.Equal(data[len(data)-size:], bracketedPasteStart[:size]) {
					ki.PasteStartPending = slices.Clone(data[len(data)-size:])
					data = data[:len(data)-size]
					break
				}
			}
			trimmed := bytes.TrimRight(data, "\r\n")
			if len(trimmed) > 0 && bytes.ContainsAny(trimmed, "\r\n") {
				seed := slices.Clone(data)
				ki.DraftMu.Unlock()
				pasted := drainPasteBytes(ki.InputContext, ki.InputChan, seed, nil)
				return ki.copyReadData(p, ki.pastedInput(pasted)), true
			}
			if len(data) == 0 && len(ki.PasteStartPending) > 0 {
				ki.DraftMu.Unlock()
				return 0, true
			}
			normalized := NormalizePromptNavigationKeys(data)
			copied := copy(p, normalized)
			if copied < len(normalized) {
				overflow := slices.Clone(normalized[copied:])
				ki.InputRemaining = append(overflow, ki.InputRemaining...)
			}
			ki.DraftMu.Unlock()
			return copied, false
		}
	}

	var payload, remaining []byte
	foundEnd := false
	if !ki.bracketedTruncated {
		searchFrom := max(0, len(ki.BracketedBuffer)-len(bracketedPasteEnd)+1)
		ki.BracketedBuffer = append(ki.BracketedBuffer, data...)
		if end := bytes.Index(ki.BracketedBuffer[searchFrom:], bracketedPasteEnd); end >= 0 {
			end += searchFrom
			payload = slices.Clone(ki.BracketedBuffer[:end])
			remaining = slices.Clone(ki.BracketedBuffer[end+len(bracketedPasteEnd):])
			foundEnd = true
		} else if len(ki.BracketedBuffer) > input.MaxPasteBytes {
			tailLen := min(len(ki.BracketedBuffer), len(bracketedPasteEnd)-1)
			ki.bracketedTail = slices.Clone(ki.BracketedBuffer[len(ki.BracketedBuffer)-tailLen:])
			ki.BracketedBuffer = ki.BracketedBuffer[:input.MaxPasteBytes]
			ki.bracketedTruncated = true
		}
	} else {
		combined := make([]byte, 0, len(ki.bracketedTail)+len(data))
		combined = append(combined, ki.bracketedTail...)
		combined = append(combined, data...)
		if _, after, ok := bytes.Cut(combined, bracketedPasteEnd); ok {
			payload = slices.Clone(ki.BracketedBuffer)
			remaining = slices.Clone(after)
			foundEnd = true
		} else {
			tailLen := min(len(combined), len(bracketedPasteEnd)-1)
			ki.bracketedTail = append(ki.bracketedTail[:0], combined[len(combined)-tailLen:]...)
		}
	}
	if !foundEnd {
		ki.DraftMu.Unlock()
		// Keep incomplete markers and UTF-8 sequences until the frame is complete.
		return ki.copyReadData(p, ki.normalizePromptEditKeys(NormalizePromptNavigationKeys(prefix))), true
	}

	if len(remaining) > 0 {
		ki.InputRemaining = append(remaining, ki.InputRemaining...)
	}
	ki.BracketedBuffer = nil
	ki.bracketedTruncated = false
	ki.bracketedTail = nil
	ki.InBracketedPaste = false
	ki.DraftMu.Unlock()

	pasteBytes := ki.pastedInput(payload)
	out := append(ki.normalizePromptEditKeys(NormalizePromptNavigationKeys(prefix)), pasteBytes...)
	return ki.copyReadData(p, out), true
}

func NormalizePastedText(data []byte) string {
	return input.NormalizePastedText(data)
}

func (ki *KeyInterceptorReader) pastedInput(data []byte) []byte {
	text := NormalizePastedText(data)
	if !ki.IsAtMainPrompt.Load() {
		// Settings fields consume literal text rather than prompt edit keys.
		return []byte(text)
	}
	text = ki.preparePastedText(text)
	ki.DraftMu.Lock()
	ki.PastedLiterals = append(ki.PastedLiterals, text)
	ki.DraftMu.Unlock()
	return ki.QueuePromptPaste(text)
}

// PastedInputSource excludes clipboard contents from command/attachment syntax
// while retaining explicit file references typed around an unchanged paste.
func PastedInputSource(line string, pastes []string) (string, bool) {
	if len(pastes) == 0 {
		return line, false
	}
	source := line
	seen := make(map[string]bool)
	for _, text := range pastes {
		if text == "" || seen[text] {
			continue
		}
		seen[text] = true
		if !strings.Contains(source, text) {
			// Edits can invalidate a paste's original boundaries. Keep the
			// input literal rather than interpreting examples as file paths.
			return "", true
		}
		source = strings.ReplaceAll(source, text, "[paste]")
	}
	return source, true
}

// QueuePromptPaste inserts one edit rather than replaying every pasted character
// through x/term's limited single-line input path. Only the editor goroutine
// queues and consumes these edits.
func (ki *KeyInterceptorReader) QueuePromptPaste(text string) []byte {
	ki.PendingPastes = append(ki.PendingPastes, text)
	return []byte(string(PromptPasteKey))
}

func (ki *KeyInterceptorReader) TakePromptPaste() string {
	if len(ki.PendingPastes) == 0 {
		return ""
	}
	text := ki.PendingPastes[0]
	ki.PendingPastes[0] = ""
	ki.PendingPastes = ki.PendingPastes[1:]
	return text
}

func (ki *KeyInterceptorReader) preparePastedText(pasteStr string) string {
	ki.DraftMu.Lock()
	defer ki.DraftMu.Unlock()
	return ki.preparePastedTextLocked(pasteStr, &ki.PastedCodeBlocks)
}

func (ki *KeyInterceptorReader) preparePastedTextLocked(pasteStr string, blocks *map[string]string) string {
	lineCount := strings.Count(pasteStr, "\n")
	if len(pasteStr) > 0 && !strings.HasSuffix(pasteStr, "\n") {
		lineCount++
	}

	maxPasteLines := 80
	maxPasteChars := 8000
	if ki.Agent != nil {
		ki.Agent.LLMProviderMu.RLock()
		if ki.Agent.Config != nil {
			if ki.Agent.Config.MaxPasteLines > 0 {
				maxPasteLines = ki.Agent.Config.MaxPasteLines
			}
			if ki.Agent.Config.MaxPasteChars > 0 {
				maxPasteChars = ki.Agent.Config.MaxPasteChars
			}
		}
		ki.Agent.LLMProviderMu.RUnlock()
	}

	if lineCount > maxPasteLines || len(pasteStr) > maxPasteChars {
		if *blocks == nil {
			*blocks = make(map[string]string)
		}
		ki.PasteCounter++
		unit, count := "chars", len(pasteStr)
		if lineCount > 1 {
			unit, count = "lines", lineCount
		}
		tagStr := fmt.Sprintf("[Pasted %d %s]", count, unit)
		if _, exists := (*blocks)[tagStr]; exists {
			tagStr = fmt.Sprintf("[Pasted %d %s #%d]", count, unit, ki.PasteCounter)
		}
		(*blocks)[tagStr] = pasteStr
		return tagStr
	}
	return pasteStr
}
