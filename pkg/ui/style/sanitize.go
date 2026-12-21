package style

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// SanitizeStreamText removes ANSI escapes, control characters, and bidi
// overrides while preserving trailing newlines for incremental streaming chunks.
func SanitizeStreamText(input string) string {
	input = strings.ToValidUTF8(input, "")

	var output strings.Builder
	output.Grow(len(input))

	for i := 0; i < len(input); {
		switch input[i] {
		case '\r':
			if i+1 < len(input) && input[i+1] == '\n' {
				i++
			}
			output.WriteByte('\n')
			i++
		case '\n':
			output.WriteByte('\n')
			i++
		case '\t':
			output.WriteString("    ")
			i++
		case '\x1b':
			i = SkipAnsiEscape(input, i)
		default:
			r, size := utf8.DecodeRuneInString(input[i:])
			i += size
			if unicode.IsControl(r) || unicode.In(r, unicode.Cf) {
				continue
			}
			output.WriteRune(r)
		}
	}

	return output.String()
}

// SanitizeTerminalText removes cursor-moving and other control sequences from
// untrusted text before it enters the terminal renderer.
func SanitizeTerminalText(input string) string {
	return strings.TrimRight(SanitizeStreamText(input), "\n")
}

// SanitizeSingleLine strips ANSI sequences and control characters and collapses
// all whitespace and line breaks into single spaces for one-row UI labels.
func SanitizeSingleLine(input string) string {
	return strings.Join(strings.Fields(SanitizeTerminalText(input)), " ")
}

// SanitizeSingleLineANSI removes newlines, control characters, and non-SGR
// escape sequences while preserving valid ANSI SGR color styling so single-row
// terminal chrome can never move the cursor onto adjacent rows.
func SanitizeSingleLineANSI(input string) string {
	input = strings.ToValidUTF8(input, "")
	var out strings.Builder
	out.Grow(len(input))

	hasVisible := false
	pendingSpace := false
	for i := 0; i < len(input); {
		if input[i] == '\x1b' {
			end := SkipAnsiEscape(input, i)
			seq := input[i:end]
			if isSGRSequence(seq) {
				out.WriteString(seq)
			}
			i = end
			continue
		}
		switch input[i] {
		case '\r', '\n', '\t', '\v', '\f', ' ':
			if hasVisible {
				pendingSpace = true
			}
			i++
		default:
			r, size := utf8.DecodeRuneInString(input[i:])
			i += size
			if unicode.IsControl(r) || unicode.In(r, unicode.Cf) {
				continue
			}
			if pendingSpace {
				out.WriteByte(' ')
				pendingSpace = false
			}
			out.WriteRune(r)
			hasVisible = true
		}
	}
	return out.String()
}

func isSGRSequence(seq string) bool {
	if len(seq) < 3 || seq[0] != '\x1b' || seq[1] != '[' || seq[len(seq)-1] != 'm' {
		return false
	}
	for i := 2; i < len(seq)-1; i++ {
		c := seq[i]
		if (c < '0' || c > '9') && c != ';' && c != ':' {
			return false
		}
	}
	return true
}

// PadRightCells appends spaces to text until its visible terminal cell width reaches width.
func PadRightCells(text string, width int) string {
	pad := width - CellWidth(text)
	if pad <= 0 {
		return text
	}
	return text + strings.Repeat(" ", pad)
}
