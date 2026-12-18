package style

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// SkipAnsiEscape returns the end byte index of the ANSI escape sequence starting
// at start in s. It handles CSI, OSC, DCS, SOS, PM, APC, 3-byte charset/intermediate
// sequences (such as "\x1b(B"), and standard 2-byte escapes.
func SkipAnsiEscape(s string, start int) int {
	if start >= len(s) || s[start] != '\x1b' {
		return start
	}
	i := start + 1
	if i >= len(s) {
		return i
	}

	switch s[i] {
	case '[':
		i++
		for i < len(s) {
			final := s[i] >= 0x40 && s[i] <= 0x7e
			i++
			if final {
				return i
			}
		}
	case ']', 'P', 'X', '^', '_':
		i++
		for i < len(s) {
			if s[i] == '\a' {
				return i + 1
			}
			if s[i] == '\x1b' && i+1 < len(s) && s[i+1] == '\\' {
				return i + 2
			}
			i++
		}
	default:
		// Consume intermediate bytes (0x20-0x2F, e.g. "\x1b(B", "\x1b#8") plus final byte.
		if s[i] >= 0x20 && s[i] <= 0x2f {
			for i < len(s) && s[i] >= 0x20 && s[i] <= 0x2f {
				i++
			}
			if i < len(s) {
				return i + 1
			}
			return i
		}
		_, size := utf8.DecodeRuneInString(s[i:])
		return i + size
	}
	return i
}

// StripAnsi removes ANSI escape codes from str.
func StripAnsi(str string) string {
	first := strings.IndexByte(str, '\x1b')
	if first < 0 {
		return str
	}
	var sb strings.Builder
	sb.Grow(len(str))
	sb.WriteString(str[:first])
	for i := SkipAnsiEscape(str, first); i < len(str); {
		rel := strings.IndexByte(str[i:], '\x1b')
		if rel < 0 {
			sb.WriteString(str[i:])
			break
		}
		if rel > 0 {
			sb.WriteString(str[i : i+rel])
		}
		i = SkipAnsiEscape(str, i+rel)
	}
	return sb.String()
}

// TruncateRunes safely truncates a string to maxRunes without slicing multi-byte UTF-8 runes.
func TruncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	if len(s) <= maxRunes {
		return s
	}
	keep := maxRunes
	if maxRunes > 3 {
		keep = maxRunes - 3
	}
	cutIdx := -1
	count := 0
	for i := range s {
		if count == keep {
			cutIdx = i
		}
		count++
		if count > maxRunes {
			if maxRunes <= 3 {
				return s[:cutIdx]
			}
			return s[:cutIdx] + "..."
		}
	}
	return s
}

// CellWidth computes the terminal column width of text without heap-allocating a stripped copy.
// ANSI escape sequences are skipped, and grapheme clusters (combining marks, emoji ZWJ, VS16)
// are measured accurately.
func CellWidth(text string) int {
	n := 0
	for i := 0; i < len(text); {
		if text[i] == '\x1b' {
			i = SkipAnsiEscape(text, i)
			continue
		}
		b := text[i]
		if b < utf8.RuneSelf {
			if b >= 0x20 && b != 0x7f {
				n++
			}
			i++
			continue
		}
		_, w, sz := NextGrapheme(text[i:])
		n += w
		i += sz
	}
	return n
}

// TruncateCells truncates text to at most limit terminal columns while preserving
// ANSI SGR escapes and never splitting grapheme clusters.
func TruncateCells(text string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if CellWidth(text) <= limit {
		return text
	}
	var out strings.Builder
	out.Grow(len(text))
	n := 0
	hasEscape := false
	for i := 0; i < len(text); {
		if text[i] == '\x1b' {
			end := SkipAnsiEscape(text, i)
			out.WriteString(text[i:end])
			hasEscape = true
			i = end
			continue
		}
		if b := text[i]; b >= 0x20 && b < 0x7f && (i+1 == len(text) || text[i+1] < utf8.RuneSelf) {
			if n+1 > limit-1 {
				break
			}
			out.WriteByte(b)
			n++
			i++
			continue
		}
		cluster, cells, sz := NextGrapheme(text[i:])
		if n+cells > limit-1 {
			break
		}
		out.WriteString(cluster)
		n += cells
		i += sz
	}
	out.WriteRune('…')
	if hasEscape {
		out.WriteString("\x1b[0m")
	}
	return out.String()
}

// WrapAnsiLine wraps a single ANSI-styled line to at most limit display columns,
// preserving trailing escapes, carrying active SGR state across line breaks,
// and never splitting grapheme clusters.
func WrapAnsiLine(line string, limit int) []string {
	return wrapSingleAnsiLine(line, limit)
}

// HardWrapAnsiLine splits a single ANSI-styled line at exact terminal display
// column boundaries (matching terminal auto-wrap 1:1) while preserving active
// SGR attributes across wrapped rows and never splitting grapheme clusters.
func HardWrapAnsiLine(line string, limit int) []string {
	if limit <= 0 {
		return []string{line}
	}
	var rows []string
	var cur strings.Builder
	var activeSGR SGRState
	col := 0

	flushRow := func() {
		if !activeSGR.IsZero() {
			cur.WriteString("\x1b[0m")
		}
		rows = append(rows, cur.String())
		cur.Reset()
		if !activeSGR.IsZero() {
			cur.WriteString(activeSGR.Sequence())
		}
		col = 0
	}

	for i := 0; i < len(line); {
		if line[i] == '\x1b' {
			end := SkipAnsiEscape(line, i)
			seq := line[i:end]
			cur.WriteString(seq)
			activeSGR.Apply(seq)
			i = end
			continue
		}
		if b := line[i]; b >= 0x20 && b < 0x7f && (i+1 == len(line) || line[i+1] < utf8.RuneSelf) {
			if col > 0 && col+1 > limit {
				flushRow()
			}
			cur.WriteByte(b)
			col++
			i++
			continue
		}
		cluster, cw, sz := NextGrapheme(line[i:])
		if cw > 0 && col > 0 && col+cw > limit {
			flushRow()
		}
		cur.WriteString(cluster)
		col += cw
		i += sz
	}

	if cur.Len() > 0 || len(rows) == 0 {
		if !activeSGR.IsZero() {
			cur.WriteString("\x1b[0m")
		}
		rows = append(rows, cur.String())
	}
	return rows
}

func wrapSingleAnsiLine(line string, limit int) []string {
	if limit <= 0 {
		return []string{line}
	}
	if line == "" {
		return []string{""}
	}

	var lines []string
	var curLine strings.Builder
	curLineVisible := 0
	var curLineSGR SGRState

	var curWord strings.Builder
	curWordVisible := 0
	var wordStartSGR SGRState
	var activeSGR SGRState
	hasWordSGR := false

	var spaces strings.Builder
	spacesVisible := 0
	var spacesEndSGR SGRState

	emitLine := func() {
		if !curLineSGR.IsZero() {
			curLine.WriteString("\x1b[0m")
		}
		lines = append(lines, curLine.String())
		curLine.Reset()
		curLineVisible = 0
		curLineSGR.Reset()
	}

	startNextLine := func(sgr SGRState) {
		if !sgr.IsZero() {
			curLine.WriteString(sgr.Sequence())
			curLineSGR = sgr
		}
	}

	syncLineSGR := func(target SGRState) {
		if target == curLineSGR {
			return
		}
		if !curLineSGR.IsZero() {
			curLine.WriteString("\x1b[0m")
		}
		if !target.IsZero() {
			curLine.WriteString(target.Sequence())
		}
		curLineSGR = target
	}

	writeSpacesWrapped := func(raw string) {
		for j := 0; j < len(raw); {
			if raw[j] == '\x1b' {
				escEnd := SkipAnsiEscape(raw, j)
				seq := raw[j:escEnd]
				curLine.WriteString(seq)
				if strings.HasPrefix(seq, "\x1b[") && strings.HasSuffix(seq, "m") {
					curLineSGR.Apply(seq)
				}
				j = escEnd
				continue
			}
			if curLineVisible >= limit {
				sgr := curLineSGR
				emitLine()
				startNextLine(sgr)
			}
			curLine.WriteByte(raw[j])
			curLineVisible++
			j++
		}
	}

	flushWord := func() {
		wordLen := curWordVisible
		spacesLen := spacesVisible

		if wordLen == 0 {
			if spacesLen > 0 {
				if curLineVisible+spacesLen <= limit {
					curLine.WriteString(spaces.String())
					curLineVisible += spacesLen
					curLineSGR = spacesEndSGR
				} else {
					if curLineVisible > 0 {
						sgr := curLineSGR
						emitLine()
						startNextLine(sgr)
					}
					writeSpacesWrapped(spaces.String())
					curLineSGR = spacesEndSGR
				}
				spaces.Reset()
				spacesVisible = 0
			}
			if curWord.Len() > 0 {
				curLine.WriteString(curWord.String())
				curLineSGR = activeSGR
				curWord.Reset()
				hasWordSGR = false
			}
			return
		}

		if curLineVisible == 0 {
			if spacesLen > 0 && spacesLen+wordLen <= limit {
				curLine.WriteString(spaces.String())
				curLineVisible += spacesLen
				curLineSGR = spacesEndSGR
			} else if spacesLen > 0 {
				target := activeSGR
				if hasWordSGR {
					target = wordStartSGR
				}
				syncLineSGR(target)
			}
			spaces.Reset()
			spacesVisible = 0
			curLine.WriteString(curWord.String())
			curLineVisible += wordLen
			curLineSGR = activeSGR
		} else if curLineVisible+spacesLen+wordLen <= limit {
			if spacesLen > 0 {
				curLine.WriteString(spaces.String())
				curLineVisible += spacesLen
				curLineSGR = spacesEndSGR
				spaces.Reset()
				spacesVisible = 0
			}
			curLine.WriteString(curWord.String())
			curLineVisible += wordLen
			curLineSGR = activeSGR
		} else {
			emitLine()
			spaces.Reset()
			spacesVisible = 0
			if hasWordSGR {
				startNextLine(wordStartSGR)
			} else {
				startNextLine(activeSGR)
			}
			curLine.WriteString(curWord.String())
			curLineVisible = wordLen
			curLineSGR = activeSGR
		}

		curWord.Reset()
		curWordVisible = 0
		hasWordSGR = false
	}

	for i := 0; i < len(line); {
		if line[i] == '\x1b' {
			escEnd := SkipAnsiEscape(line, i)
			seq := line[i:escEnd]
			if curWordVisible == 0 && spacesVisible > 0 {
				// Keep ANSI escapes in exact stream order relative to buffered spaces.
				spaces.WriteString(seq)
				if strings.HasPrefix(seq, "\x1b[") && strings.HasSuffix(seq, "m") {
					activeSGR.Apply(seq)
				}
				spacesEndSGR = activeSGR
			} else {
				if !hasWordSGR && curWordVisible == 0 {
					wordStartSGR = activeSGR
					hasWordSGR = true
				}
				curWord.WriteString(seq)
				if strings.HasPrefix(seq, "\x1b[") && strings.HasSuffix(seq, "m") {
					activeSGR.Apply(seq)
				}
			}
			i = escEnd
			continue
		}

		if line[i] == ' ' {
			if curWordVisible > 0 || curWord.Len() > 0 {
				flushWord()
			}
			spaces.WriteByte(' ')
			spacesVisible++
			spacesEndSGR = activeSGR
			i++
			continue
		}

		cluster, cw, sz := NextGrapheme(line[i:])
		if !hasWordSGR {
			wordStartSGR = activeSGR
			hasWordSGR = true
		}

		// Break oversized single tokens cleanly on grapheme boundaries.
		if curWordVisible > 0 && curWordVisible+cw > limit {
			flushWord()
			wordStartSGR = activeSGR
			hasWordSGR = true
		}

		curWord.WriteString(cluster)
		curWordVisible += cw
		i += sz
	}

	flushWord()
	if curLine.Len() > 0 || len(lines) == 0 {
		if !curLineSGR.IsZero() {
			curLine.WriteString("\x1b[0m")
		}
		lines = append(lines, curLine.String())
	}

	return lines
}

// WrapPlainText sanitizes ANSI escapes and control characters from text,
// preserves explicit line breaks, and word-wraps each paragraph within limit
// terminal display columns.
func WrapPlainText(text string, limit int) []string {
	if limit < 4 {
		limit = 4
	}
	normalized := strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	rawLines := strings.Split(strings.TrimRight(normalized, "\n"), "\n")
	var out []string
	for _, raw := range rawLines {
		clean := StripAnsi(strings.ToValidUTF8(raw, ""))
		var b strings.Builder
		b.Grow(len(clean))
		for _, r := range clean {
			switch {
			case r == '\t':
				b.WriteString("  ")
			case r == '\r' || unicode.IsControl(r):
				continue
			default:
				b.WriteRune(r)
			}
		}
		sanitized := b.String()
		if strings.TrimSpace(sanitized) == "" {
			if len(out) > 0 && out[len(out)-1] != "" {
				out = append(out, "")
			}
			continue
		}
		out = append(out, WrapAnsiLine(sanitized, limit)...)
	}
	if len(out) == 0 {
		return []string{""}
	}
	return out
}
