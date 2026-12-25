package style

import (
	"image/color"
	"math"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	noBorder = iota
	roundedBorder
)

func RoundedBorder() int {
	return roundedBorder
}

type colorProfile uint8

const (
	profileTrueColor colorProfile = iota
	profile256
	profileANSI16
	profileNone
)

var (
	colorProfileOnce   sync.Once
	cachedColorProfile colorProfile
)

// ResetColorProfileForTest resets cached terminal color-profile detection.
func ResetColorProfileForTest() {
	colorProfileOnce = sync.Once{}
	cachedColorProfile = profileNone
}

func detectColorProfile() colorProfile {
	colorProfileOnce.Do(func() {
		if _, ok := os.LookupEnv("NO_COLOR"); ok {
			cachedColorProfile = profileNone
			return
		}
		termEnv := strings.ToLower(strings.TrimSpace(os.Getenv("TERM")))
		if termEnv == "dumb" {
			cachedColorProfile = profileNone
			return
		}
		ct := strings.ToLower(strings.TrimSpace(os.Getenv("COLORTERM")))
		if ct == "truecolor" || ct == "24bit" {
			cachedColorProfile = profileTrueColor
			return
		}
		if strings.Contains(termEnv, "truecolor") || strings.Contains(termEnv, "direct") ||
			strings.Contains(termEnv, "kitty") || strings.Contains(termEnv, "ghostty") ||
			strings.Contains(termEnv, "wezterm") || strings.Contains(termEnv, "alacritty") {
			cachedColorProfile = profileTrueColor
			return
		}
		if strings.Contains(termEnv, "16color") || strings.Contains(termEnv, "8color") ||
			termEnv == "vt100" || termEnv == "ansi" || termEnv == "linux" {
			cachedColorProfile = profileANSI16
			return
		}
		if os.Getenv("WT_SESSION") != "" || os.Getenv("TERM_PROGRAM") != "" ||
			os.Getenv("KITTY_WINDOW_ID") != "" || os.Getenv("WEZTERM_EXECUTABLE") != "" ||
			os.Getenv("GHOSTTY_RESOURCES_DIR") != "" || os.Getenv("KONSOLE_VERSION") != "" ||
			os.Getenv("VTE_VERSION") != "" || os.Getenv("ALACRITTY_SOCKET") != "" ||
			os.Getenv("ITERM_SESSION_ID") != "" || os.Getenv("TMUX") != "" {
			// macOS Terminal.app sets TERM_PROGRAM=Apple_Terminal and only supports 256 colors.
			if strings.EqualFold(strings.TrimSpace(os.Getenv("TERM_PROGRAM")), "Apple_Terminal") &&
				os.Getenv("WT_SESSION") == "" && os.Getenv("KITTY_WINDOW_ID") == "" &&
				os.Getenv("WEZTERM_EXECUTABLE") == "" && os.Getenv("GHOSTTY_RESOURCES_DIR") == "" &&
				os.Getenv("KONSOLE_VERSION") == "" && os.Getenv("VTE_VERSION") == "" &&
				os.Getenv("ALACRITTY_SOCKET") == "" && os.Getenv("ITERM_SESSION_ID") == "" {
				cachedColorProfile = profile256
				return
			}
			cachedColorProfile = profileTrueColor
			return
		}
		if strings.Contains(termEnv, "256color") {
			cachedColorProfile = profile256
			return
		}
		if termEnv == "" {
			cachedColorProfile = profileNone
			return
		}
		cachedColorProfile = profileANSI16
	})
	return cachedColorProfile
}

// ChromaFormatterName returns the Chroma terminal formatter matching the active color profile.
// Returns "" when color output is disabled (NO_COLOR or TERM=dumb).
func ChromaFormatterName() string {
	switch detectColorProfile() {
	case profileNone:
		return ""
	case profileANSI16:
		return "terminal16"
	case profile256:
		return "terminal256"
	default:
		return "terminal16m"
	}
}

var ansi256CubeLevels = [6]int{0, 95, 135, 175, 215, 255}

func nearestCubeIndex(v int) int {
	bestIdx := 0
	bestDist := 1 << 30
	for i, level := range ansi256CubeLevels {
		d := v - level
		if d < 0 {
			d = -d
		}
		if d < bestDist {
			bestDist = d
			bestIdx = i
		}
	}
	return bestIdx
}

func rgbToANSI256(r, g, b uint8) int {
	ir, ig, ib := int(r), int(g), int(b)
	ri := nearestCubeIndex(ir)
	gi := nearestCubeIndex(ig)
	bi := nearestCubeIndex(ib)
	cr, cg, cb := ansi256CubeLevels[ri], ansi256CubeLevels[gi], ansi256CubeLevels[bi]
	cubeIdx := 16 + 36*ri + 6*gi + bi
	cubeDist := (ir-cr)*(ir-cr) + (ig-cg)*(ig-cg) + (ib-cb)*(ib-cb)

	// Compare against the 24-level xterm grayscale ramp [8, 18, ..., 238].
	avg := (ir + ig + ib + 1) / 3
	grayStep := (avg - 8 + 5) / 10
	grayStep = min(23, max(0, grayStep))
	gv := 8 + grayStep*10
	grayDist := (ir-gv)*(ir-gv) + (ig-gv)*(ig-gv) + (ib-gv)*(ib-gv)
	if grayDist < cubeDist {
		return 232 + grayStep
	}
	return cubeIdx
}

func rgbToANSI16(r, g, b uint8, isBG bool) int {
	bright := r > 170 || g > 170 || b > 170
	idx := 0
	if r >= 128 {
		idx |= 1
	}
	if g >= 128 {
		idx |= 2
	}
	if b >= 128 {
		idx |= 4
	}
	// Map dark neutral grays (such as theme.Border) to bright-black (90/100)
	// instead of pure black (30/40) so borders and empty gauges remain visible.
	if idx == 0 && (r >= 40 || g >= 40 || b >= 40) {
		bright = true
	}
	if isBG {
		if bright {
			return 100 + idx
		}
		return 40 + idx
	}
	if bright {
		return 90 + idx
	}
	return 30 + idx
}

func appendColorEscape(dst []byte, c *colorVal, isBG bool) []byte {
	if c == nil {
		return dst
	}
	switch detectColorProfile() {
	case profileNone:
		return dst
	case profileANSI16:
		dst = append(dst, "\x1b["...)
		dst = strconv.AppendInt(dst, int64(rgbToANSI16(c.R, c.G, c.B, isBG)), 10)
		return append(dst, 'm')
	case profile256:
		if isBG {
			dst = append(dst, "\x1b[48;5;"...)
		} else {
			dst = append(dst, "\x1b[38;5;"...)
		}
		dst = strconv.AppendInt(dst, int64(rgbToANSI256(c.R, c.G, c.B)), 10)
		return append(dst, 'm')
	default:
		if isBG {
			dst = append(dst, "\x1b[48;2;"...)
		} else {
			dst = append(dst, "\x1b[38;2;"...)
		}
		dst = strconv.AppendInt(dst, int64(c.R), 10)
		dst = append(dst, ';')
		dst = strconv.AppendInt(dst, int64(c.G), 10)
		dst = append(dst, ';')
		dst = strconv.AppendInt(dst, int64(c.B), 10)
		return append(dst, 'm')
	}
}

func formatColorEscape(c *colorVal, isBG bool) string {
	if c == nil {
		return ""
	}
	var buf [32]byte
	out := appendColorEscape(buf[:0], c, isBG)
	if len(out) == 0 {
		return ""
	}
	return string(out)
}

// RichBackgroundSequence returns an ANSI background escape for c on TrueColor
// and ANSI-256 terminals, or "" on ANSI-16 / NO_COLOR terminals where subtle
// surface tints would quantize poorly.
func RichBackgroundSequence(c color.Color) string {
	profile := detectColorProfile()
	if profile != profileTrueColor && profile != profile256 {
		return ""
	}
	return formatColorEscape(toColorVal(c), true)
}

// DimBackdropRow softens a chat viewport row rendered behind an open inline
// modal by removing bold emphasis and forcing SGR faint/dim across all spans.
func DimBackdropRow(line string) string {
	if line == "" || detectColorProfile() == profileNone {
		return line
	}
	var out strings.Builder
	out.Grow(len(line) + 16)
	var active, emitted SGRState
	syncStyle := func() {
		target := active
		target.Bold = false
		target.Dim = true
		if target == emitted {
			return
		}
		if !emitted.IsZero() {
			out.WriteString("\x1b[0m")
		}
		var buf [64]byte
		seq := target.AppendSequence(buf[:0])
		out.Write(seq)
		emitted = target
	}
	for i := 0; i < len(line); {
		if line[i] == '\x1b' {
			end := SkipAnsiEscape(line, i)
			seq := line[i:end]
			if strings.HasPrefix(seq, "\x1b[") && strings.HasSuffix(seq, "m") {
				active.Apply(seq)
			}
			i = end
			continue
		}
		syncStyle()
		next := strings.IndexByte(line[i:], '\x1b')
		if next < 0 {
			out.WriteString(line[i:])
			break
		}
		out.WriteString(line[i : i+next])
		i += next
	}
	if !emitted.IsZero() {
		out.WriteString("\x1b[0m")
	}
	return out.String()
}

// AppendRGBForeground appends the ANSI foreground escape sequence matching the
// active terminal color profile directly into dst without heap allocations.
// Reports false when color output is disabled (NO_COLOR or TERM=dumb).
func AppendRGBForeground(dst []byte, r, g, b uint8) ([]byte, bool) {
	switch detectColorProfile() {
	case profileNone:
		return dst, false
	case profileANSI16:
		dst = append(dst, "\x1b["...)
		dst = strconv.AppendInt(dst, int64(rgbToANSI16(r, g, b, false)), 10)
		dst = append(dst, 'm')
		return dst, true
	case profile256:
		dst = append(dst, "\x1b[38;5;"...)
		dst = strconv.AppendInt(dst, int64(rgbToANSI256(r, g, b)), 10)
		dst = append(dst, 'm')
		return dst, true
	default:
		dst = append(dst, "\x1b[38;2;"...)
		dst = strconv.AppendInt(dst, int64(r), 10)
		dst = append(dst, ';')
		dst = strconv.AppendInt(dst, int64(g), 10)
		dst = append(dst, ';')
		dst = strconv.AppendInt(dst, int64(b), 10)
		dst = append(dst, 'm')
		return dst, true
	}
}

type Style struct {
	fg            *colorVal
	bg            *colorVal
	bold          bool
	italic        bool
	underline     bool
	strike        bool
	borderType    int
	borderColor   *colorVal
	paddingLeft   int
	paddingRight  int
	paddingTop    int
	paddingBottom int
	marginLeft    int
	marginRight   int
	marginTop     int
	marginBottom  int
	maxWidth      int
}

func NewStyle() Style {
	return Style{}
}

// HoverButtonStyle returns the highlighted style for hovered clickable badges and buttons.
func HoverButtonStyle(theme UITheme, accent color.Color) Style {
	if accent == nil {
		accent = theme.Primary
	}
	if theme.Background != nil {
		return NewStyle().Foreground(theme.Background).Background(accent).Bold(true)
	}
	return NewStyle().Foreground(accent).Bold(true).Underline(true)
}

func ActivityDivider(theme UITheme) string {
	return NewStyle().Foreground(theme.Border).Render(strings.Repeat("· ", 19) + "·")
}

// ActivitySpinnerInterval paces the 4-cell continuous Braille silk-wave loader
// smoothly (~10.5 FPS, one exact subpixel shift per tick with zero stutter).
const ActivitySpinnerInterval = 95 * time.Millisecond

// ActivitySpinnerIdle returns the 4-cell calm flat horizon state of the loader
// so elapsed timers never shift horizontally when paused or complete.
func ActivitySpinnerIdle(theme UITheme) string {
	return NewStyle().Foreground(theme.Border).Render("⠤⠤⠤⠤")
}

// ActivitySpinnerFrame renders one frame of a fixed 4-cell (8x4 Braille)
// continuous traveling silk wave. Every frame advances by exactly one subpixel
// column with one dot per column (zero repeated frames, zero clumping, zero
// emojis) while per-cell TrueColor highlights the gliding wave crest.
func ActivitySpinnerFrame(theme UITheme, frameIndex int) string {
	if frameIndex < 0 {
		frameIndex = 0
	}

	// Symmetric 8-subpixel sine wave heights in Braille rows [0=top .. 3=bottom].
	// Adjacent columns differ by at most 1 dot vertically for silky visual flow.
	wave := [8]int{2, 1, 0, 0, 1, 2, 3, 3}
	bits := [4][2]rune{
		{0x01, 0x08},
		{0x02, 0x10},
		{0x04, 0x20},
		{0x40, 0x80},
	}

	// Calm ~4.6s breathing luminance envelope (48 ticks * 95ms).
	const breathSteps = 48
	breathPhase := (2.0 * math.Pi * float64(frameIndex%breathSteps)) / float64(breathSteps)
	breath := (1.0 - math.Cos(breathPhase)) * 0.5

	troughCol := toColorVal(theme.TextMuted)
	if troughCol == nil {
		troughCol = &colorVal{R: 110, G: 118, B: 132}
	}
	slopeCol := toColorVal(theme.Primary)
	if slopeCol == nil {
		slopeCol = &colorVal{R: 139, G: 184, B: 214}
	}
	crestCol := toColorVal(theme.Highlight)
	if crestCol == nil {
		crestCol = toColorVal(theme.Text)
	}
	if crestCol == nil {
		crestCol = &colorVal{R: 216, G: 195, B: 142}
	}

	lerp := func(a, b *colorVal, t float64) colorVal {
		if t < 0 {
			t = 0
		} else if t > 1 {
			t = 1
		}
		return colorVal{
			R: uint8(float64(a.R) + t*(float64(b.R)-float64(a.R)) + 0.5),
			G: uint8(float64(a.G) + t*(float64(b.G)-float64(a.G)) + 0.5),
			B: uint8(float64(a.B) + t*(float64(b.B)-float64(a.B)) + 0.5),
		}
	}

	shift := frameIndex % 8
	var out strings.Builder
	out.Grow(112)
	var ansiBuf [32]byte
	colored := false

	for cell := range 4 {
		i0 := (cell*2 - shift + 8) & 7
		i1 := (cell*2 + 1 - shift + 8) & 7
		y0 := wave[i0]
		y1 := wave[i1]
		mask := bits[y0][0] | bits[y1][1]

		// Crest height in [0=trough .. 1=peak] drives smooth per-cell glow.
		crest := 1.0 - float64(y0+y1)/6.0
		level := crest*0.86 + 0.14*breath

		var c colorVal
		if level < 0.62 {
			c = lerp(troughCol, slopeCol, level/0.62)
		} else {
			c = lerp(slopeCol, crestCol, (level-0.62)/0.38)
		}

		seq, ok := AppendRGBForeground(ansiBuf[:0], c.R, c.G, c.B)
		if ok {
			out.Write(seq)
			colored = true
		}
		out.WriteRune(0x2800 + mask)
	}
	if colored {
		out.WriteString("\x1b[0m")
	}
	return out.String()
}

func (s Style) MaxWidth(v int) Style {
	s.maxWidth = v
	return s
}

func toColorVal(c color.Color) *colorVal {
	if lc, ok := c.(colorVal); ok {
		return &lc
	}
	if c != nil {
		r, g, b, _ := c.RGBA()
		return &colorVal{R: uint8(r >> 8), G: uint8(g >> 8), B: uint8(b >> 8)}
	}
	return nil
}

func parseBoxSpacing(args []int) (top, right, bottom, left int) {
	switch len(args) {
	case 1:
		return args[0], args[0], args[0], args[0]
	case 2:
		return args[0], args[1], args[0], args[1]
	case 4:
		return args[0], args[1], args[2], args[3]
	default:
		return 0, 0, 0, 0
	}
}

func (s Style) Foreground(c color.Color) Style {
	s.fg = toColorVal(c)
	return s
}

func (s Style) Background(c color.Color) Style {
	s.bg = toColorVal(c)
	return s
}

func (s Style) Bold(v bool) Style {
	s.bold = v
	return s
}

func (s Style) Italic(v bool) Style {
	s.italic = v
	return s
}

func (s Style) Underline(v bool) Style {
	s.underline = v
	return s
}

func (s Style) Strikethrough(v bool) Style {
	s.strike = v
	return s
}

func (s Style) appendSequence(dst []byte) []byte {
	if s.bold {
		dst = append(dst, "\x1b[1m"...)
	}
	if s.italic {
		dst = append(dst, "\x1b[3m"...)
	}
	if s.underline {
		dst = append(dst, "\x1b[4m"...)
	}
	if s.strike {
		dst = append(dst, "\x1b[9m"...)
	}
	dst = appendColorEscape(dst, s.fg, false)
	dst = appendColorEscape(dst, s.bg, true)
	return dst
}

func (s Style) GetSequence() (string, string) {
	var buf [96]byte
	seq := s.appendSequence(buf[:0])
	if len(seq) == 0 {
		return "", ""
	}
	return string(seq), "\x1b[0m"
}

func (s Style) MarginLeft(v int) Style {
	s.marginLeft = v
	return s
}

func (s Style) Margin(args ...int) Style {
	s.marginTop, s.marginRight, s.marginBottom, s.marginLeft = parseBoxSpacing(args)
	return s
}

func (s Style) Padding(args ...int) Style {
	s.paddingTop, s.paddingRight, s.paddingBottom, s.paddingLeft = parseBoxSpacing(args)
	return s
}

func (s Style) Border(b any, _ ...bool) Style {
	if bt, ok := b.(int); ok {
		s.borderType = bt
	} else {
		s.borderType = roundedBorder
	}
	return s
}

func (s Style) BorderForeground(c color.Color) Style {
	s.borderColor = toColorVal(c)
	return s
}

func (s Style) Render(args ...string) string {
	var str string
	switch len(args) {
	case 0:
	case 1:
		str = args[0]
	default:
		str = strings.Join(args, " ")
	}

	// Fast path for plain inline styled text with no box geometry.
	if s.maxWidth <= 0 && s.borderType == noBorder &&
		s.paddingLeft == 0 && s.paddingRight == 0 && s.paddingTop == 0 && s.paddingBottom == 0 &&
		s.marginLeft == 0 && s.marginRight == 0 && s.marginTop == 0 && s.marginBottom == 0 &&
		strings.IndexByte(str, '\n') < 0 {
		var seqBuf [96]byte
		seq := s.appendSequence(seqBuf[:0])
		if len(seq) == 0 {
			return str
		}
		var out strings.Builder
		out.Grow(len(seq) + len(str) + 4)
		out.Write(seq)
		out.WriteString(str)
		out.WriteString("\x1b[0m")
		return out.String()
	}

	if s.maxWidth > 0 {
		contentMaxWidth := s.maxWidth
		if s.borderType != noBorder {
			contentMaxWidth -= 2
		}
		contentMaxWidth -= s.paddingLeft + s.paddingRight + s.marginLeft + s.marginRight
		if contentMaxWidth < 1 {
			contentMaxWidth = 1
		}

		var wrappedLines []string
		for line := range strings.SplitSeq(str, "\n") {
			wrappedLines = append(wrappedLines, wrapSingleAnsiLine(line, contentMaxWidth)...)
		}
		str = strings.Join(wrappedLines, "\n")
	}

	lines := strings.Split(str, "\n")
	ansiStart, ansiEnd := s.GetSequence()

	lineWidths := make([]int, len(lines))
	maxWidth := 0
	for i, line := range lines {
		w := CellWidth(line)
		lineWidths[i] = w
		if w > maxWidth {
			maxWidth = w
		}
	}

	paddedWidth := maxWidth + s.paddingLeft + s.paddingRight
	padL := strings.Repeat(" ", s.paddingLeft)
	formattedLines := make([]string, len(lines))
	for i, line := range lines {
		padRCount := s.paddingRight
		if s.bg != nil || s.borderType != noBorder {
			padRCount += maxWidth - lineWidths[i]
		}
		formattedLines[i] = padL + line + strings.Repeat(" ", padRCount)
	}

	var borderedLines []string
	if s.borderType != noBorder {
		borderStart := formatColorEscape(s.borderColor, false)
		borderEnd := ""
		if borderStart != "" {
			borderEnd = "\x1b[0m"
		}

		tl, tr, bl, br, h, v := "┌", "┐", "└", "┘", "─", "│"
		if s.borderType == roundedBorder {
			tl, tr, bl, br = "╭", "╮", "╰", "╯"
		}

		vBar := borderStart + v + borderEnd
		hBar := strings.Repeat(h, paddedWidth)
		padLine := vBar + strings.Repeat(" ", paddedWidth) + vBar

		borderedLines = make([]string, 0, len(formattedLines)+s.paddingTop+s.paddingBottom+2)
		borderedLines = append(borderedLines, borderStart+tl+hBar+tr+borderEnd)
		for i := 0; i < s.paddingTop; i++ {
			borderedLines = append(borderedLines, padLine)
		}
		for _, line := range formattedLines {
			// Guard against inner ANSI escapes bleeding into the right border glyph.
			lineEnd := ansiEnd
			if lineEnd == "" && strings.ContainsRune(line, '\x1b') {
				lineEnd = "\x1b[0m"
			}
			borderedLines = append(borderedLines, vBar+ansiStart+line+lineEnd+vBar)
		}
		for i := 0; i < s.paddingBottom; i++ {
			borderedLines = append(borderedLines, padLine)
		}
		borderedLines = append(borderedLines, borderStart+bl+hBar+br+borderEnd)
	} else {
		borderedLines = make([]string, len(formattedLines))
		for i, line := range formattedLines {
			borderedLines[i] = ansiStart + line + ansiEnd
		}
	}

	marginL := strings.Repeat(" ", s.marginLeft)
	marginR := strings.Repeat(" ", s.marginRight)
	marginLines := make([]string, 0, len(borderedLines)+s.marginTop+s.marginBottom)
	for i := 0; i < s.marginTop; i++ {
		marginLines = append(marginLines, "")
	}
	for _, line := range borderedLines {
		marginLines = append(marginLines, marginL+line+marginR)
	}
	for i := 0; i < s.marginBottom; i++ {
		marginLines = append(marginLines, "")
	}

	return strings.Join(marginLines, "\n")
}
