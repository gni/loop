package chrome

import (
	"image/color"
	"strings"

	"github.com/gni/loop/pkg/ui/style"
)

// ModalSurfaceColors computes subtle, theme-aware modal background, active-row,
// and frame border colors so floating inline overlays stand out clearly from
// the underlying chat canvas without harsh contrast.
func ModalSurfaceColors(theme style.UITheme) (surface, selected, border color.Color) {
	bg := theme.Background
	if bg == nil {
		bg = style.Color("#121417")
	}
	br := theme.Border
	if br == nil {
		br = style.Color("#343A42")
	}
	primary := theme.Primary
	if primary == nil {
		primary = style.Color("#7AB0FF")
	}
	if style.IsLightColor(bg) {
		surface = style.BlendColor(bg, br, 0.18)
		selected = style.BlendColor(surface, primary, 0.14)
	} else {
		surface = style.BlendColor(bg, br, 0.42)
		selected = style.BlendColor(surface, primary, 0.16)
	}
	border = style.BlendColor(br, primary, 0.35)
	return surface, selected, border
}

// PaintModalRow applies a full-width background fill across an inline modal row
// on TrueColor/256-color terminals while preserving explicit inner button hover
// backgrounds and keeping every character at its exact 1-based column.
func PaintModalRow(line string, width int, bg color.Color) string {
	bgSeq := style.RichBackgroundSequence(bg)
	if bgSeq == "" {
		return line
	}
	pad := max(0, width-style.CellWidth(line))
	var out strings.Builder
	out.Grow(len(line) + pad + len(bgSeq)*4 + 8)
	out.WriteString(bgSeq)
	for i := 0; i < len(line); {
		if line[i] == '\x1b' {
			end := style.SkipAnsiEscape(line, i)
			seq := line[i:end]
			out.WriteString(seq)
			if seq == "\x1b[0m" || seq == "\x1b[m" || seq == "\x1b[49m" {
				out.WriteString(bgSeq)
			}
			i = end
			continue
		}
		next := strings.IndexByte(line[i:], '\x1b')
		if next < 0 {
			out.WriteString(line[i:])
			break
		}
		out.WriteString(line[i : i+next])
		i += next
	}
	if pad > 0 {
		out.WriteString(strings.Repeat(" ", pad))
	}
	out.WriteString("\x1b[0m")
	return out.String()
}
