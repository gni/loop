package interactive

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"golang.org/x/term"

	"loop/pkg/agent"
	domaintool "loop/pkg/domain/tool"
	"loop/pkg/terminal"
	"loop/pkg/ui/style"
)

type scrollBlockReplacer interface {
	ReplaceScrollBlockBack(count int, lines []string) bool
}

type cursorHider interface {
	SetCursorHidden(bool)
}

func getScrollBlockReplacer(w io.Writer) scrollBlockReplacer {
	type unwrapper interface {
		Unwrap() io.Writer
	}
	curr := w
	for curr != nil {
		if sbr, ok := curr.(scrollBlockReplacer); ok {
			return sbr
		}
		if u, ok := curr.(unwrapper); ok {
			next := u.Unwrap()
			if next == nil || next == curr {
				break
			}
			curr = next
		} else {
			break
		}
	}
	return nil
}

func getCursorHider(w io.Writer) cursorHider {
	type unwrapper interface {
		Unwrap() io.Writer
	}
	curr := w
	for curr != nil {
		if ch, ok := curr.(cursorHider); ok {
			return ch
		}
		if u, ok := curr.(unwrapper); ok {
			next := u.Unwrap()
			if next == nil || next == curr {
				break
			}
			curr = next
		} else {
			break
		}
	}
	return nil
}

func unwrapTerminalWriter(w io.Writer) io.Writer {
	type unwrapper interface {
		Unwrap() io.Writer
	}
	curr := w
	for curr != nil {
		if u, ok := curr.(unwrapper); ok {
			next := u.Unwrap()
			if next == nil || next == curr {
				break
			}
			curr = next
		} else {
			break
		}
	}
	return curr
}

func setModalCursorHidden(output io.Writer, hidden bool) {
	if ch := getCursorHider(output); ch != nil {
		ch.SetCursorHidden(hidden)
		return
	}
	dest := unwrapTerminalWriter(output)
	if dest == nil {
		return
	}
	if hidden {
		_, _ = io.WriteString(dest, terminal.HideCursor)
	} else {
		_, _ = io.WriteString(dest, terminal.ShowCursor)
	}
}

type approvalInputController interface {
	BeginApprovalInput() io.Reader
	EndApprovalInput()
}

type ChoiceMenuOption struct {
	Label       string
	Description string
	Badge       string
	Keys        string
	// FreeText marks an option that, when selected, lets the user type a
	// free-form answer instead of just picking the label.
	FreeText bool
	// Recommended highlights and tags this choice as recommended without
	// altering the canonical Label returned to callers.
	Recommended bool
}

type choiceCardStyle struct {
	Badge      string
	Title      string
	FooterHint string
}

func defaultChoiceCardStyle(options []ChoiceMenuOption) choiceCardStyle {
	badgeCount := 0
	for _, opt := range options {
		if opt.Badge != "" {
			badgeCount++
		}
	}
	hint := "↑↓ move · Enter confirm · Esc cancel"
	contiguousDigits := badgeCount > 0
	for i, opt := range options {
		if opt.Badge == "" || opt.Badge != fmt.Sprint(i+1) {
			contiguousDigits = false
			break
		}
	}
	if contiguousDigits {
		hint = fmt.Sprintf("↑↓ move · 1-%d pick · Enter confirm · Esc cancel", badgeCount)
	} else if badgeCount > 0 {
		var keys []string
		for _, opt := range options {
			if opt.Badge != "" {
				keys = append(keys, opt.Badge)
			}
		}
		hint = fmt.Sprintf("↑↓ move · %s · Enter confirm · Esc cancel", strings.Join(keys, "/"))
	}
	return choiceCardStyle{
		Badge:      "?",
		Title:      "Question",
		FooterHint: hint,
	}
}

// sanitizeCardLine strips ANSI escape sequences and control characters while
// expanding tabs so single-line headers and footers never break card borders.
func sanitizeCardLine(s string) string {
	s = style.StripAnsi(strings.ToValidUTF8(s, ""))
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\t':
			b.WriteString("  ")
		case r == '\r' || unicode.IsControl(r):
			continue
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func renderChoiceCardFrame(theme style.UITheme, width int, card choiceCardStyle) (useBox bool, boxW, innerW int, topBorder, midBorder, botBorder string, wrapRow func(string) string) {
	if width <= 0 {
		width = 80
	}
	if width < 28 {
		return false, width, max(8, width-4), "", "", "", func(s string) string { return "  " + s }
	}
	boxW = min(width-3, 92)
	innerW = boxW - 4
	borderStyle := style.NewStyle().Foreground(theme.Border)
	badgeStyle := style.NewStyle().Foreground(theme.Highlight).Bold(true)
	titleStyle := style.NewStyle().Foreground(theme.Primary).Bold(true)
	footerStyle := style.NewStyle().Foreground(theme.TextMuted)

	// Top border: ╭─ ? Question ──────╮
	badgeText := sanitizeCardLine(card.Badge)
	badgeReserve := 0
	if badgeText != "" {
		badgeReserve = style.CellWidth(badgeText) + 1
	}
	titleText := style.TruncateCells(sanitizeCardLine(card.Title), max(4, boxW-10-badgeReserve))
	headerContent := titleStyle.Render(titleText)
	headerCells := style.CellWidth(titleText)
	if badgeText != "" {
		headerContent = badgeStyle.Render(badgeText) + " " + headerContent
		headerCells += badgeReserve
	}
	topFill := max(1, boxW-5-headerCells)
	topBorder = "  " + borderStyle.Render("╭─ ") + headerContent + borderStyle.Render(" "+strings.Repeat("─", topFill)+"╮")
	midBorder = "  " + borderStyle.Render("├"+strings.Repeat("─", boxW-2)+"┤")

	// Bottom border: ╰─ ↑↓ move · 1-3 pick · Enter confirm · Esc cancel ──╯
	if hint := sanitizeCardLine(card.FooterHint); hint != "" && boxW >= 24 {
		hint = style.TruncateCells(hint, max(4, boxW-6))
		botFill := max(1, boxW-5-style.CellWidth(hint))
		botBorder = "  " + borderStyle.Render("╰─ ") + footerStyle.Render(hint) + borderStyle.Render(" "+strings.Repeat("─", botFill)+"╯")
	} else {
		botBorder = "  " + borderStyle.Render("╰"+strings.Repeat("─", boxW-2)+"╯")
	}

	vbar := borderStyle.Render("│")
	wrapRow = func(content string) string {
		cw := style.CellWidth(content)
		if cw > innerW {
			content = style.TruncateCells(content, innerW)
			cw = style.CellWidth(content)
		}
		pad := max(0, innerW-cw)
		return "  " + vbar + " " + content + strings.Repeat(" ", pad) + " " + vbar
	}
	return true, boxW, innerW, topBorder, midBorder, botBorder, wrapRow
}

type modalOutput struct {
	io.Writer
	err error
}

func (w *modalOutput) Write(data []byte) (int, error) {
	if w.err != nil {
		return 0, w.err
	}
	n, err := w.Writer.Write(data)
	if err == nil && n != len(data) {
		err = io.ErrShortWrite
	}
	w.err = err
	return n, err
}

func (w *modalOutput) Unwrap() io.Writer { return w.Writer }

var (
	activeReaderMu          sync.RWMutex
	activeReaderProvider    func() io.Reader
	onApprovalPromptChange  func(bool)
	onInteractiveMenuChange func(bool)
)

func SetActiveReaderProvider(provider func() io.Reader) {
	activeReaderMu.Lock()
	defer activeReaderMu.Unlock()
	activeReaderProvider = provider
}

func OnApprovalPromptChange(fn func(bool)) {
	activeReaderMu.Lock()
	defer activeReaderMu.Unlock()
	onApprovalPromptChange = fn
}

func SetInInteractiveMenu(in bool) {
	activeReaderMu.Lock()
	notify := onInteractiveMenuChange
	activeReaderMu.Unlock()
	if notify != nil {
		notify(in)
	}
}

func OnInteractiveMenuChange(fn func(bool)) {
	activeReaderMu.Lock()
	defer activeReaderMu.Unlock()
	onInteractiveMenuChange = fn
}

func runChoiceMenu(input io.Reader, output io.Writer, theme style.UITheme, prompt string, options []ChoiceMenuOption, selected int, card ...choiceCardStyle) (int, bool) {
	idx, dismissed, _ := runChoiceMenuEx(input, output, theme, prompt, options, selected, card...)
	return idx, dismissed
}

// runChoiceMenuEx is the extended choice menu. If a FreeText option is selected,
// the user is prompted to type an answer; the typed answer is returned in the
// third result and its index in the first.
func runChoiceMenuEx(input io.Reader, output io.Writer, theme style.UITheme, prompt string, options []ChoiceMenuOption, selected int, cardOpt ...choiceCardStyle) (int, bool, string) {
	if len(options) == 0 {
		return -1, true, ""
	}
	if selected < 0 || selected >= len(options) {
		selected = 0
	}
	if output == nil {
		output = os.Stdout
	}
	checkedOutput := &modalOutput{Writer: output}
	output = checkedOutput

	card := defaultChoiceCardStyle(options)
	if len(cardOpt) > 0 {
		if cardOpt[0].Badge != "" {
			card.Badge = cardOpt[0].Badge
		}
		if cardOpt[0].Title != "" {
			card.Title = cardOpt[0].Title
		}
		if cardOpt[0].FooterHint != "" {
			card.FooterHint = cardOpt[0].FooterHint
		}
	}

	promptStyle := style.NewStyle().Foreground(theme.Text).Bold(true)
	activeStyle := style.NewStyle().Foreground(theme.Primary).Bold(true)
	keyStyle := style.NewStyle().Foreground(theme.Secondary)
	keyActiveStyle := style.NewStyle().Foreground(theme.Primary).Bold(true)
	mutedStyle := style.NewStyle().Foreground(theme.TextMuted)
	badgeStyle := style.NewStyle().Foreground(theme.Highlight)

	width, _ := style.GetTerminalSize()
	useBox, _, innerW, topBorder, midBorder, botBorder, wrapRow := renderChoiceCardFrame(theme, width, card)

	renderOptionLines := func(index int) []string {
		opt := options[index]
		isSelected := index == selected

		recTag := "  ★ Recommended"
		if innerW < 40 {
			recTag = " ★"
		}
		recW := 0
		if opt.Recommended {
			recW = style.CellWidth(recTag)
		}

		var prefixStyled string
		var contIndent string
		prefixW := 3
		if opt.Badge != "" {
			badgeTxt := "[" + opt.Badge + "]"
			prefixW = 3 + style.CellWidth(badgeTxt) + 1
			if isSelected {
				prefixStyled = activeStyle.Render(" › ") + keyActiveStyle.Render(badgeTxt) + " "
			} else {
				prefixStyled = "   " + keyStyle.Render(badgeTxt) + " "
			}
			contIndent = strings.Repeat(" ", prefixW)
		} else {
			if isSelected {
				prefixStyled = activeStyle.Render(" › ")
			} else {
				prefixStyled = "   "
			}
			contIndent = "   "
		}

		labelMax := max(8, innerW-prefixW)
		labelWrapped := style.WrapPlainText(opt.Label, labelMax)
		var lines []string
		for li, part := range labelWrapped {
			prefix := contIndent
			if li == 0 {
				prefix = prefixStyled
			}
			var styledPart string
			switch {
			case isSelected:
				styledPart = activeStyle.Render(part)
			case opt.FreeText:
				styledPart = mutedStyle.Render(part)
			default:
				styledPart = style.NewStyle().Foreground(theme.Text).Render(part)
			}
			suffix := ""
			if opt.Recommended && li == len(labelWrapped)-1 {
				if style.CellWidth(part)+recW <= labelMax {
					if isSelected {
						suffix = badgeStyle.Bold(true).Render(recTag)
					} else {
						suffix = badgeStyle.Render(recTag)
					}
					lines = append(lines, wrapRow(prefix+styledPart+suffix))
				} else {
					lines = append(lines, wrapRow(prefix+styledPart))
					badgeLine := badgeStyle.Render(strings.TrimSpace(recTag))
					if isSelected {
						badgeLine = badgeStyle.Bold(true).Render(strings.TrimSpace(recTag))
					}
					lines = append(lines, wrapRow(contIndent+badgeLine))
				}
				continue
			}
			lines = append(lines, wrapRow(prefix+styledPart+suffix))
		}

		if desc := strings.TrimSpace(opt.Description); desc != "" {
			descLines := style.WrapPlainText(desc, max(8, innerW-prefixW))
			for _, dl := range descLines {
				lines = append(lines, wrapRow(contIndent+mutedStyle.Render(dl)))
			}
		}
		return lines
	}

	buildRepaintBlock := func() []string {
		var block []string
		for i := range options {
			block = append(block, renderOptionLines(i)...)
		}
		if useBox {
			block = append(block, botBorder)
		}
		return block
	}

	firstRender := true
	repaintCount := 0
	setModalCursorHidden(output, true)
	defer setModalCursorHidden(output, false)

	renderMenu := func() {
		block := buildRepaintBlock()
		if firstRender {
			var headerLines []string
			if useBox {
				headerLines = append(headerLines, topBorder)
			}
			for _, qLine := range style.WrapPlainText(strings.TrimSpace(prompt), innerW) {
				headerLines = append(headerLines, wrapRow(promptStyle.Render(qLine)))
			}
			if useBox {
				headerLines = append(headerLines, midBorder)
			}
			for _, line := range headerLines {
				fmt.Fprintf(output, "\r\x1b[K%s\r\n", line)
			}
			for _, line := range block {
				fmt.Fprintf(output, "\r\x1b[K%s\r\n", line)
			}
			repaintCount = len(block)
			firstRender = false
			return
		}

		if promptWriter := getScrollBlockReplacer(output); promptWriter != nil {
			if promptWriter.ReplaceScrollBlockBack(repaintCount, block) {
				repaintCount = len(block)
				return
			}
		}

		_ = terminal.WriteAtomic(output, func(buf *bytes.Buffer) {
			fmt.Fprintf(buf, "\x1b[%dA", repaintCount)
			for _, line := range block {
				fmt.Fprintf(buf, "\r\x1b[2K%s\r\n", line)
			}
		})
		repaintCount = len(block)
	}

	sr, closeReader := modalSessionReader(input)
	defer closeReader()
	renderMenu()
	if checkedOutput.err != nil {
		return selected, true, ""
	}
	return readChoiceSelection(sr, output, promptStyle, activeStyle, options, selected, func(index int) { selected = index; renderMenu() }, true)
}

func readChoiceSelection(sr *SessionReader, output io.Writer, promptStyle, activeStyle style.Style, options []ChoiceMenuOption, selected int, redraw func(int), allowEnter bool) (int, bool, string) {
	selectOption := func(index int) (int, bool, string) {
		if options[index].FreeText {
			answer, dismissed := readFreeTextAnswer(sr, output, promptStyle, activeStyle)
			return index, dismissed, answer
		}
		return index, false, ""
	}
	for {
		if checked, ok := output.(*modalOutput); ok && checked.err != nil {
			return selected, true, ""
		}
		key, _, err := sr.ReadKeyOrResize(nil)
		if err != nil {
			return selected, true, ""
		}
		switch string(key) {
		case "\x1b[A", "\x1bOA":
			selected = (selected - 1 + len(options)) % len(options)
			if redraw != nil {
				redraw(selected)
			}
			continue
		case "\x1b[B", "\x1bOB":
			selected = (selected + 1) % len(options)
			if redraw != nil {
				redraw(selected)
			}
			continue
		case "\r", "\n":
			if allowEnter {
				return selectOption(selected)
			}
			continue
		case "\x03", "\x04", "\x1b":
			return selected, true, ""
		}
		// Paste frames and terminal reports cannot authorize a choice.
		if len(key) == 0 || key[0] == 27 {
			continue
		}
		r, size := utf8.DecodeRune(key)
		if r == utf8.RuneError && size == 1 {
			continue
		}
		for index, option := range options {
			if strings.ContainsRune(option.Keys, r) {
				return selectOption(index)
			}
		}
	}
}

// EOF, cancellation and interrupted input dismiss the editor. Only Enter
// submits the answer, including when its preceding bytes came from a paste.
func readFreeTextAnswer(sr *SessionReader, output io.Writer, promptStyle, activeStyle style.Style) (string, bool) {
	if writer := getScrollBlockReplacer(output); writer != nil {
		if cursor, ok := writer.(interface{ SetRestoreCursorToPrompt(bool) }); ok {
			cursor.SetRestoreCursorToPrompt(false)
			defer cursor.SetRestoreCursorToPrompt(true)
		}
	}
	freeTextPrefix := func(termW int) (string, int) {
		const (
			full  = "  ✎ Your answer (Enter confirm · Esc cancel): "
			short = "  ✎ Answer: "
		)
		if termW >= style.CellWidth(full)+12 {
			return full, style.CellWidth(full)
		}
		if termW >= style.CellWidth(short)+6 {
			return short, style.CellWidth(short)
		}
		tiny := style.TruncateCells("> ", max(1, termW-2))
		return tiny, style.CellWidth(tiny)
	}
	initTermW, _ := style.GetTerminalSize()
	if initTermW <= 0 {
		initTermW = 80
	}
	initPrefix, _ := freeTextPrefix(initTermW)
	setModalCursorHidden(output, false)
	if _, err := fmt.Fprint(output, "\r\x1b[K", activeStyle.Render(initPrefix)); err != nil {
		return "", true
	}
	var runes []rune
	byteLen := 0
	cursor := 0
	viewStart := 0

	// renderLine returns the visible single-row slice keeping cursor (including
	// wide 2-cell runes) in view so long answers never wrap past one line.
	renderLine := func() (prefix, visible string, tailCells int) {
		termW, _ := style.GetTerminalSize()
		if termW <= 0 {
			termW = 80
		}
		prefix, prefixW := freeTextPrefix(termW)
		avail := max(1, termW-prefixW-1)
		if viewStart > cursor {
			viewStart = cursor
		}
		cursorNeed := 1
		if cursor < len(runes) {
			cursorNeed = max(1, style.CellWidth(inlineWhitespaceReplacer.Replace(string(runes[cursor:cursor+1]))))
		}
		// Walk backwards from cursor at most maxBefore cells so large pastes stay O(width).
		maxBefore := max(0, avail-cursorNeed)
		usedBefore := 0
		minStart := cursor
		for minStart > viewStart {
			ch := inlineWhitespaceReplacer.Replace(string(runes[minStart-1 : minStart]))
			cw := style.CellWidth(ch)
			if usedBefore+cw > maxBefore {
				break
			}
			usedBefore += cw
			minStart--
		}
		viewStart = minStart
		end := viewStart
		used := 0
		for end < len(runes) {
			ch := inlineWhitespaceReplacer.Replace(string(runes[end : end+1]))
			cw := style.CellWidth(ch)
			if end > viewStart && used+cw > avail {
				break
			}
			used += cw
			end++
		}
		vis := inlineWhitespaceReplacer.Replace(string(runes[viewStart:end]))
		if cursor < end {
			tail := inlineWhitespaceReplacer.Replace(string(runes[cursor:end]))
			tailCells = style.CellWidth(tail)
		}
		return prefix, vis, tailCells
	}

	redraw := func() bool {
		prefix, visible, tailCells := renderLine()
		var b strings.Builder
		b.WriteString("\r\x1b[K")
		b.WriteString(activeStyle.Render(prefix))
		b.WriteString(visible)
		if tailCells > 0 {
			fmt.Fprintf(&b, "\x1b[%dD", tailCells)
		}
		_, err := io.WriteString(output, b.String())
		return err == nil
	}
	for {
		key, _, err := sr.ReadKeyOrResize(nil)
		if err != nil {
			return "", true
		}
		if pastedStr, pasted := pastedKeyText(key); pasted {
			remaining := maxMenuInputBytes - byteLen
			if remaining <= 0 {
				continue
			}
			if len(pastedStr) > remaining {
				pastedStr = pastedStr[:remaining]
				for len(pastedStr) > 0 && !utf8.ValidString(pastedStr) {
					pastedStr = pastedStr[:len(pastedStr)-1]
				}
			}
			inserted := []rune(pastedStr)
			if len(inserted) == 0 {
				continue
			}
			runes = append(runes[:cursor], append(inserted, runes[cursor:]...)...)
			byteLen += len(pastedStr)
			cursor += len(inserted)
			if !redraw() {
				return "", true
			}
			continue
		}
		switch string(key) {
		case "\r", "\n":
			if _, err := fmt.Fprint(output, "\r\n"); err != nil {
				return "", true
			}
			return strings.TrimSpace(string(runes)), false
		case "\x03", "\x04", "\x1b":
			fmt.Fprint(output, "\r\n")
			return "", true
		case "\x1b[D", "\x1bOD": // Left
			if cursor > 0 {
				cursor--
				if !redraw() {
					return "", true
				}
			}
			continue
		case "\x1b[C", "\x1bOC": // Right
			if cursor < len(runes) {
				cursor++
				if !redraw() {
					return "", true
				}
			}
			continue
		case "\x1b[1;5D", "\x1b[5D", "\x1bb": // Ctrl+Left / Alt+B: previous word
			if cursor > 0 {
				for cursor > 0 && unicode.IsSpace(runes[cursor-1]) {
					cursor--
				}
				for cursor > 0 && !unicode.IsSpace(runes[cursor-1]) {
					cursor--
				}
				if !redraw() {
					return "", true
				}
			}
			continue
		case "\x1b[1;5C", "\x1b[5C", "\x1bf": // Ctrl+Right / Alt+F: next word
			if cursor < len(runes) {
				for cursor < len(runes) && !unicode.IsSpace(runes[cursor]) {
					cursor++
				}
				for cursor < len(runes) && unicode.IsSpace(runes[cursor]) {
					cursor++
				}
				if !redraw() {
					return "", true
				}
			}
			continue
		case "\x1b[H", "\x1bOH", "\x1b[1~", "\x1b[7~", "\x01": // Home / Ctrl+A
			if cursor != 0 {
				cursor = 0
				if !redraw() {
					return "", true
				}
			}
			continue
		case "\x1b[F", "\x1bOF", "\x1b[4~", "\x1b[8~", "\x05": // End / Ctrl+E
			if cursor != len(runes) {
				cursor = len(runes)
				if !redraw() {
					return "", true
				}
			}
			continue
		case "\x7f", "\x08": // Backspace
			if cursor > 0 {
				byteLen -= utf8.RuneLen(runes[cursor-1])
				runes = append(runes[:cursor-1], runes[cursor:]...)
				cursor--
				if !redraw() {
					return "", true
				}
			}
			continue
		case "\x1b[3~", "\x1b[3;2~": // Delete
			if cursor < len(runes) {
				byteLen -= utf8.RuneLen(runes[cursor])
				runes = append(runes[:cursor], runes[cursor+1:]...)
				if !redraw() {
					return "", true
				}
			}
			continue
		case "\x15": // Ctrl+U: delete to start of line
			if cursor > 0 {
				for _, r := range runes[:cursor] {
					byteLen -= utf8.RuneLen(r)
				}
				runes = runes[cursor:]
				cursor = 0
				if !redraw() {
					return "", true
				}
			}
			continue
		case "\x0b": // Ctrl+K: delete to end of line
			if cursor < len(runes) {
				for _, r := range runes[cursor:] {
					byteLen -= utf8.RuneLen(r)
				}
				runes = runes[:cursor]
				if !redraw() {
					return "", true
				}
			}
			continue
		case "\x17", "\x1b\x7f": // Ctrl+W / Alt+Backspace: delete previous word
			if cursor > 0 {
				orig := cursor
				for cursor > 0 && unicode.IsSpace(runes[cursor-1]) {
					cursor--
				}
				for cursor > 0 && !unicode.IsSpace(runes[cursor-1]) {
					cursor--
				}
				for _, r := range runes[cursor:orig] {
					byteLen -= utf8.RuneLen(r)
				}
				runes = append(runes[:cursor], runes[orig:]...)
				if !redraw() {
					return "", true
				}
			}
			continue
		}
		if len(key) == 0 || key[0] == 27 {
			continue
		}
		r, size := utf8.DecodeRune(key)
		if unicode.IsControl(r) || (r == utf8.RuneError && size == 1) {
			continue
		}
		rLen := utf8.RuneLen(r)
		if rLen < 0 || byteLen+rLen > maxMenuInputBytes {
			continue
		}
		runes = append(runes[:cursor], append([]rune{r}, runes[cursor:]...)...)
		byteLen += rLen
		cursor++
		if !redraw() {
			return "", true
		}
	}
}

func runModalChoice(w io.Writer, theme style.UITheme, prompt string, options []ChoiceMenuOption, selected int, card ...choiceCardStyle) (int, bool) {
	idx, dismissed, _ := runModalChoiceEx(w, theme, prompt, options, selected, card...)
	return idx, dismissed
}

func runModalChoiceEx(w io.Writer, theme style.UITheme, prompt string, options []ChoiceMenuOption, selected int, card ...choiceCardStyle) (int, bool, string) {
	var input io.Reader = os.Stdin
	var output io.Writer = os.Stdout
	fd := int(os.Stdin.Fd())

	if w != nil {
		output = w
		if tty, ok := w.(*os.File); ok && tty != nil {
			input = tty
			output = tty
			fd = int(tty.Fd())
		}
	}

	activeReaderMu.Lock()
	var activeReader io.Reader
	if activeReaderProvider != nil {
		activeReader = activeReaderProvider()
	}
	hasActiveReader := !IsNilReader(activeReader)
	if hasActiveReader {
		input = activeReader
		if w != nil {
			output = w
		}
	}
	notify := onApprovalPromptChange
	activeReaderMu.Unlock()

	var inputController approvalInputController
	if hasActiveReader {
		if controller, ok := activeReader.(approvalInputController); ok {
			inputController = controller
			if approvalInput := controller.BeginApprovalInput(); approvalInput != nil {
				input = approvalInput
			}
		}
	}

	if notify != nil {
		notify(true)
	}

	defer func() {
		activeReaderMu.Lock()
		notifyEnd := onApprovalPromptChange
		activeReaderMu.Unlock()
		if notifyEnd != nil {
			notifyEnd(false)
		}
		if inputController != nil {
			inputController.EndApprovalInput()
		}
	}()

	if !hasActiveReader && input == os.Stdin {
		if tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0); err == nil {
			defer tty.Close()
			input = tty
			output = tty
			fd = int(tty.Fd())
		}
	}

	isTerm := term.IsTerminal(fd)
	var oldState *term.State
	// The active reader routes keystrokes; it does not own terminal mode.
	// Slash commands run after ReadLine restores canonical input and echo.
	// Capture and restore the current mode for both routed and direct input.
	if isTerm {
		var err error
		oldState, err = term.MakeRaw(fd)
		if err == nil {
			defer term.Restore(fd, oldState)
		}
	}

	sr, closeReader := modalSessionReader(input)
	defer closeReader()
	checkedOutput := &modalOutput{Writer: output}
	output = checkedOutput
	if isTerm {
		pasteDest := unwrapTerminalWriter(output)
		if pasteDest == nil {
			pasteDest = output
		}
		restorePaste := terminal.Default().BeginBracketedPaste(pasteDest)
		defer restorePaste()
	}

	// A free-text-only question is already an editor, not a choice menu.
	// Render the full question card cleanly, then open the editor right beneath.
	if len(options) == 1 && options[0].FreeText {
		promptStyle := style.NewStyle().Foreground(theme.Text).Bold(true)
		activeStyle := style.NewStyle().Foreground(theme.Primary).Bold(true)
		width, _ := style.GetTerminalSize()
		freeCard := choiceCardStyle{
			Badge:      "?",
			Title:      "Question",
			FooterHint: "Enter confirm · Esc cancel",
		}
		if len(card) > 0 {
			if card[0].Badge != "" {
				freeCard.Badge = card[0].Badge
			}
			if card[0].Title != "" {
				freeCard.Title = card[0].Title
			}
			if card[0].FooterHint != "" {
				freeCard.FooterHint = card[0].FooterHint
			}
		}
		useBox, _, innerW, topBorder, _, botBorder, wrapRow := renderChoiceCardFrame(theme, width, freeCard)
		if useBox {
			fmt.Fprintf(output, "\r\x1b[K%s\r\n", topBorder)
		}
		for _, qLine := range style.WrapPlainText(strings.TrimSpace(prompt), innerW) {
			fmt.Fprintf(output, "\r\x1b[K%s\r\n", wrapRow(promptStyle.Render(qLine)))
		}
		if useBox {
			fmt.Fprintf(output, "\r\x1b[K%s\r\n", botBorder)
		}
		answer, dismissed := readFreeTextAnswer(sr, output, promptStyle, activeStyle)
		return 0, dismissed, answer
	}

	// Fallback only if NOT a terminal AND no active reader
	if !isTerm && !hasActiveReader {
		promptStyle := style.NewStyle().Foreground(theme.Text).Bold(true)
		shortcutLabels := make([]string, 0, len(options))
		for _, option := range options {
			key := ""
			if option.Keys != "" {
				key = string([]rune(option.Keys)[0])
			}
			label := MenuDisplayText(option.Label)
			if option.Recommended {
				label += " (Recommended)"
			}
			if key != "" {
				label = key + "=" + label
			}
			shortcutLabels = append(shortcutLabels, label)
		}
		fmt.Fprint(output, promptStyle.Render(fmt.Sprintf("%s [%s]: ", MenuDisplayText(prompt), strings.Join(shortcutLabels, "/"))))
		return readChoiceSelection(sr, output, promptStyle, style.NewStyle().Foreground(theme.Primary).Bold(true), options, selected, nil, false)
	}

	return runChoiceMenuEx(sr, output, theme, prompt, options, selected, card...)
}

func AskForApproval(w io.Writer, theme style.UITheme, allowSession bool) (bool, bool) {
	switch AskForScopedApproval(w, theme, "", allowSession) {
	case agent.ApprovalOnce:
		return true, false
	case agent.ApprovalScopeRule, agent.ApprovalSessionAll:
		return true, true
	default:
		return false, false
	}
}

func AskForScopedApproval(w io.Writer, theme style.UITheme, scopeLabel string, allowSession bool) agent.ApprovalScope {
	options := []ChoiceMenuOption{
		{Label: "yes, proceed", Badge: "y", Keys: "yY1", Recommended: true},
		{Label: "no, cancel", Badge: "n", Keys: "nN2"},
	}
	scopeIdx := -1
	sessionIdx := -1
	if allowSession {
		if label := strings.TrimSpace(scopeLabel); label != "" {
			scopeIdx = len(options)
			options = append(options, ChoiceMenuOption{
				Label: fmt.Sprintf("always allow %s in this session", label),
				Badge: "s",
				Keys:  "sS3",
			})
			sessionIdx = len(options)
			options = append(options, ChoiceMenuOption{
				Label: "always allow all tools in this session",
				Badge: "a",
				Keys:  "aA4",
			})
		} else {
			sessionIdx = len(options)
			options = append(options, ChoiceMenuOption{
				Label: "always allow all tools in this session",
				Badge: "a",
				Keys:  "aA3",
			})
		}
	}
	selected, dismissed := runModalChoice(w, theme, "Approve tool execution?", options, 0, choiceCardStyle{
		Badge: "!",
		Title: "Approval",
	})
	if dismissed {
		return agent.ApprovalDenied
	}
	switch selected {
	case 0:
		return agent.ApprovalOnce
	case scopeIdx:
		return agent.ApprovalScopeRule
	case sessionIdx:
		return agent.ApprovalSessionAll
	default:
		return agent.ApprovalDenied
	}
}

// Single-key shortcuts stop at nine; later choices remain reachable by arrows.
func choiceShortcut(index int) string {
	if index >= 0 && index < 9 {
		return fmt.Sprint(index + 1)
	}
	return ""
}

func AskUserQuestion(w io.Writer, theme style.UITheme, question string, options []string, recommended string) (string, error) {
	richOptions := make([]domaintool.AskUserOption, 0, len(options))
	for _, opt := range options {
		richOptions = append(richOptions, domaintool.AskUserOption{Label: opt})
	}
	return AskUserOptionsQuestion(w, theme, question, richOptions, recommended)
}

func AskUserOptionsQuestion(w io.Writer, theme style.UITheme, question string, options []domaintool.AskUserOption, recommended string) (string, error) {
	const freeTextLabel = "Other: write custom answer…"
	menuOptions := make([]ChoiceMenuOption, 0, len(options)+1)
	seen := make(map[string]bool, len(options))
	defaultIdx := 0
	recommended, _ = domaintool.StripRecommendedTag(recommended)
	recommendedLower := strings.ToLower(recommended)
	preferFreeText := recommendedLower == "other" || strings.HasPrefix(recommendedLower, "other:") || strings.HasPrefix(recommendedLower, "other (")
	matchedIdx := -1
	taggedIdx := -1

	for _, option := range options {
		label, hadTag := domaintool.StripRecommendedTag(option.Label)
		hadTag = hadTag || option.Recommended
		key := strings.ToLower(label)
		if label == "" || seen[key] {
			continue
		}
		seen[key] = true

		// A model may supply its own "Other" option. The UI owns that choice
		// so it always opens the free-text editor instead of returning a label.
		if key == "other" || strings.HasPrefix(key, "other:") || strings.HasPrefix(key, "other (") {
			if hadTag && recommended == "" {
				preferFreeText = true
			}
			continue
		}
		if recommended != "" && strings.EqualFold(label, recommended) {
			matchedIdx = len(menuOptions)
		}
		if hadTag && taggedIdx < 0 {
			taggedIdx = len(menuOptions)
		}
		shortcut := choiceShortcut(len(menuOptions))
		menuOptions = append(menuOptions, ChoiceMenuOption{
			Label:       label,
			Description: strings.TrimSpace(option.Description),
			Badge:       shortcut,
			Keys:        shortcut,
		})
	}

	if matchedIdx < 0 && recommended != "" && !preferFreeText {
		prefixMatches := 0
		prefixIdx := -1
		for i, opt := range menuOptions {
			optLower := strings.ToLower(opt.Label)
			if strings.HasPrefix(optLower, recommendedLower+":") || strings.HasPrefix(optLower, recommendedLower+" - ") {
				prefixMatches++
				prefixIdx = i
			}
		}
		if prefixMatches == 1 {
			matchedIdx = prefixIdx
		}
	}

	otherShortcut := choiceShortcut(len(menuOptions))
	otherOption := ChoiceMenuOption{
		Label:    freeTextLabel,
		Badge:    otherShortcut,
		Keys:     otherShortcut,
		FreeText: true,
	}
	switch {
	case matchedIdx >= 0:
		defaultIdx = matchedIdx
		menuOptions[matchedIdx].Recommended = true
	case preferFreeText:
		defaultIdx = len(menuOptions)
		otherOption.Recommended = true
	case taggedIdx >= 0:
		defaultIdx = taggedIdx
		menuOptions[taggedIdx].Recommended = true
	}
	menuOptions = append(menuOptions, otherOption)

	prompt := strings.TrimSpace(question)
	if prompt == "" {
		prompt = "Please select an option:"
	}

	selected, dismissed, freeText := runModalChoiceEx(w, theme, prompt, menuOptions, defaultIdx, choiceCardStyle{
		Badge: "?",
		Title: "Question",
	})
	if dismissed {
		return "operation cancelled by user", nil
	}
	if selected >= 0 && selected < len(menuOptions) {
		if menuOptions[selected].FreeText {
			if freeText == "" {
				return "other: wrote nothing", nil
			}
			return freeText, nil
		}
		return menuOptions[selected].Label, nil
	}
	return "operation cancelled by user", nil
}
