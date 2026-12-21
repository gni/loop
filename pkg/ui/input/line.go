package input

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// LineEdit helpers operate on a UTF-8 string and byte cursor offset.
// Every function clamps pos into [0, len(text)] and preserves valid UTF-8 boundaries.

func clampPos(text string, pos int) int {
	return min(max(0, pos), len(text))
}

func decodeLastRuneSize(text string) int {
	r, size := utf8.DecodeLastRuneInString(text)
	if r == utf8.RuneError && size == 0 {
		return 1
	}
	return size
}

func decodeRuneSize(text string) int {
	r, size := utf8.DecodeRuneInString(text)
	if r == utf8.RuneError && size == 0 {
		return 1
	}
	return size
}

// LineHome returns the byte offset of the start of the line containing pos.
func LineHome(text string, pos int) int {
	pos = clampPos(text, pos)
	return strings.LastIndex(text[:pos], "\n") + 1
}

// LineEnd returns the byte offset of the end of the line containing pos.
func LineEnd(text string, pos int) int {
	pos = clampPos(text, pos)
	if rel := strings.IndexByte(text[pos:], '\n'); rel >= 0 {
		return pos + rel
	}
	return len(text)
}

// MoveLeft steps pos backward by one UTF-8 rune.
func MoveLeft(text string, pos int) int {
	pos = clampPos(text, pos)
	if pos == 0 {
		return 0
	}
	return pos - decodeLastRuneSize(text[:pos])
}

// MoveRight steps pos forward by one UTF-8 rune.
func MoveRight(text string, pos int) int {
	pos = clampPos(text, pos)
	if pos >= len(text) {
		return len(text)
	}
	return pos + decodeRuneSize(text[pos:])
}

// MoveWordLeft moves pos backward to the start of the previous word.
func MoveWordLeft(text string, pos int) int {
	pos = clampPos(text, pos)
	if pos == 0 {
		return 0
	}
	runes := []rune(text)
	index := utf8.RuneCountInString(text[:pos])
	for index > 0 && unicode.IsSpace(runes[index-1]) {
		index--
	}
	for index > 0 && !unicode.IsSpace(runes[index-1]) {
		index--
	}
	return len(string(runes[:index]))
}

// MoveWordRight moves pos forward past the next word and following whitespace.
func MoveWordRight(text string, pos int) int {
	pos = clampPos(text, pos)
	if pos >= len(text) {
		return len(text)
	}
	runes := []rune(text)
	index := utf8.RuneCountInString(text[:pos])
	for index < len(runes) && !unicode.IsSpace(runes[index]) {
		index++
	}
	for index < len(runes) && unicode.IsSpace(runes[index]) {
		index++
	}
	return len(string(runes[:index]))
}

// Backspace deletes the rune immediately before pos.
func Backspace(text string, pos int) (string, int) {
	pos = clampPos(text, pos)
	if pos == 0 {
		return text, 0
	}
	size := decodeLastRuneSize(text[:pos])
	return text[:pos-size] + text[pos:], pos - size
}

// DeleteForward deletes the rune at pos.
func DeleteForward(text string, pos int) (string, int) {
	pos = clampPos(text, pos)
	if pos >= len(text) {
		return text, pos
	}
	size := decodeRuneSize(text[pos:])
	return text[:pos] + text[pos+size:], pos
}

// DeleteWordBackward deletes the word immediately preceding pos.
func DeleteWordBackward(text string, pos int) (string, int) {
	pos = clampPos(text, pos)
	if pos == 0 {
		return text, 0
	}
	runes := []rune(text)
	index := utf8.RuneCountInString(text[:pos])
	start := index
	for start > 0 && unicode.IsSpace(runes[start-1]) && runes[start-1] != '\n' {
		start--
	}
	for start > 0 && !unicode.IsSpace(runes[start-1]) {
		start--
	}
	if start == index && start > 0 {
		start--
	}
	prefix := string(runes[:start])
	return prefix + string(runes[index:]), len(prefix)
}

// DeleteWordForward deletes the word starting at or after pos.
func DeleteWordForward(text string, pos int) (string, int) {
	pos = clampPos(text, pos)
	if pos >= len(text) {
		return text, pos
	}
	runes := []rune(text)
	index := utf8.RuneCountInString(text[:pos])
	end := index
	for end < len(runes) && unicode.IsSpace(runes[end]) && runes[end] != '\n' {
		end++
	}
	for end < len(runes) && !unicode.IsSpace(runes[end]) {
		end++
	}
	if end == index && end < len(runes) {
		end++
	}
	prefix := string(runes[:index])
	return prefix + string(runes[end:]), len(prefix)
}

// KillToEnd deletes from pos to the end of the current line (or the newline if at EOL).
func KillToEnd(text string, pos int) (string, int) {
	pos = clampPos(text, pos)
	if pos >= len(text) {
		return text, pos
	}
	if rel := strings.IndexByte(text[pos:], '\n'); rel > 0 {
		return text[:pos] + text[pos+rel:], pos
	} else if rel == 0 {
		return text[:pos] + text[pos+1:], pos
	}
	return text[:pos], pos
}

// KillToStart deletes from the start of the current line to pos (or the preceding newline).
func KillToStart(text string, pos int) (string, int) {
	pos = clampPos(text, pos)
	if pos == 0 {
		return text, 0
	}
	start := strings.LastIndex(text[:pos], "\n") + 1
	if start < pos {
		return text[:start] + text[pos:], start
	}
	return text[:pos-1] + text[pos:], pos - 1
}
