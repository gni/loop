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
	Label string
	Keys  string
	// FreeText marks an option that, when selected, lets the user type a
	// free-form answer instead of just picking the label.
	FreeText bool
	// Recommended highlights and tags this choice as recommended without
	// altering the canonical Label returned to callers.
	Recommended bool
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

func SetInApprovalPrompt(in bool) {
	activeReaderMu.Lock()
	notify := onApprovalPromptChange
	activeReaderMu.Unlock()
	if notify != nil {
		notify(in)
	}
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

func runChoiceMenu(input io.Reader, output io.Writer, theme style.UITheme, prompt string, options []ChoiceMenuOption, selected int) (int, bool) {
	idx, dismissed, _ := runChoiceMenuEx(input, output, theme, prompt, options, selected)
	return idx, dismissed
}

// runChoiceMenuEx is the extended choice menu. If a FreeText option is selected,
// the user is prompted to type an answer; the typed answer is returned in the
// third result and its index in the first.
func runChoiceMenuEx(input io.Reader, output io.Writer, theme style.UITheme, prompt string, options []ChoiceMenuOption, selected int) (int, bool, string) {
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

	promptStyle := style.NewStyle().Foreground(theme.Text).Bold(true)
	activeStyle := style.NewStyle().Foreground(theme.Primary).Bold(true)
	badgeStyle := style.NewStyle().Foreground(theme.Highlight)
	firstRender := true
	setModalCursorHidden(output, true)
	defer setModalCursorHidden(output, false)

	renderOption := func(index int) string {
		const recTag = " (Recommended)"
		width, _ := style.GetTerminalSize()
		opt := options[index]
		label := MenuDisplayText(opt.Label)
		recWidth := 0
		if opt.Recommended {
			recWidth = style.CellWidth(recTag)
		}
		if width > 5 {
			avail := width - 5
			if opt.Recommended && avail > recWidth+4 {
				label = style.TruncateCells(label, avail-recWidth)
			} else {
				if opt.Recommended {
					label += recTag
					recWidth = 0
				}
				label = style.TruncateCells(label, avail)
			}
		}
		suffix := ""
		if opt.Recommended && recWidth > 0 {
			if index == selected {
				suffix = badgeStyle.Bold(true).Render(recTag)
			} else {
				suffix = badgeStyle.Render(recTag)
			}
		}
		if index == selected {
			return fmt.Sprintf("  > %s%s", activeStyle.Render(label), suffix)
		}
		return fmt.Sprintf("    %s%s", label, suffix)
	}

	renderMenu := func() {
		if firstRender {
			prompt = MenuDisplayText(prompt)
			width, _ := style.GetTerminalSize()
			if width > 2 {
				prompt = style.TruncateCells(prompt, width-2)
			}
			fmt.Fprintf(output, "\r\x1b[K%s\r\n", promptStyle.Render(prompt))
			for i := range options {
				fmt.Fprint(output, "\r\x1b[K")
				fmt.Fprintf(output, "%s\r\n", renderOption(i))
			}
			firstRender = false
			return
		}

		if promptWriter := getScrollBlockReplacer(output); promptWriter != nil {
			lines := make([]string, len(options))
			for i := range options {
				lines[i] = renderOption(i)
			}
			if promptWriter.ReplaceScrollBlockBack(len(options), lines) {
				return
			}
		}

		_ = terminal.WriteAtomic(output, func(buf *bytes.Buffer) {
			fmt.Fprintf(buf, "\x1b[%dA", len(options))
			for i := range options {
				fmt.Fprintf(buf, "\r\x1b[2K%s\r\n", renderOption(i))
			}
		})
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
	const prefix = "  type your answer (Enter to confirm): "
	setModalCursorHidden(output, false)
	if _, err := fmt.Fprint(output, "\r\x1b[K", promptStyle.Render(prefix)); err != nil {
		return "", true
	}
	var answer strings.Builder
	redraw := func() bool {
		visible := strings.NewReplacer("\n", " ", "\t", " ").Replace(answer.String())
		_, err := fmt.Fprint(output, "\r\x1b[K", activeStyle.Render(prefix), visible)
		return err == nil
	}
	for {
		key, _, err := sr.ReadKeyOrResize(nil)
		if err != nil {
			return "", true
		}
		if pasted, err := appendPastedInput(key, &answer, io.Discard); pasted {
			if err != nil || !redraw() {
				return "", true
			}
			continue
		}
		switch string(key) {
		case "\r", "\n":
			if _, err := fmt.Fprint(output, "\r\n"); err != nil {
				return "", true
			}
			return strings.TrimSpace(answer.String()), false
		case "\x03", "\x04", "\x1b":
			fmt.Fprint(output, "\r\n")
			return "", true
		case "\x7f", "\x08":
			PopRuneFromBuilder(&answer, io.Discard)
			if !redraw() {
				return "", true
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
		if len(key) > maxMenuInputBytes-answer.Len() {
			return "", true
		}
		answer.Write(key)
		if _, err := output.Write(key); err != nil {
			return "", true
		}
	}
}

func runModalChoice(w io.Writer, theme style.UITheme, prompt string, options []ChoiceMenuOption, selected int) (int, bool) {
	idx, dismissed, _ := runModalChoiceEx(w, theme, prompt, options, selected)
	return idx, dismissed
}

func runModalChoiceEx(w io.Writer, theme style.UITheme, prompt string, options []ChoiceMenuOption, selected int) (int, bool, string) {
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
	// Open it immediately so users can type without selecting "Other" first.
	if len(options) == 1 && options[0].FreeText {
		promptStyle := style.NewStyle().Foreground(theme.Text).Bold(true)
		activeStyle := style.NewStyle().Foreground(theme.Primary).Bold(true)
		fmt.Fprintln(output, promptStyle.Render(MenuDisplayText(prompt)))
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

	return runChoiceMenuEx(sr, output, theme, prompt, options, selected)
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
		{Label: "yes, proceed", Keys: "yY1", Recommended: true},
		{Label: "no, cancel", Keys: "nN2"},
	}
	scopeIdx := -1
	sessionIdx := -1
	if allowSession {
		if label := strings.TrimSpace(scopeLabel); label != "" {
			scopeIdx = len(options)
			options = append(options, ChoiceMenuOption{
				Label: fmt.Sprintf("always allow %s in this session", label),
				Keys:  "sS3",
			})
			sessionIdx = len(options)
			options = append(options, ChoiceMenuOption{
				Label: "always allow all tools in this session",
				Keys:  "aA4",
			})
		} else {
			sessionIdx = len(options)
			options = append(options, ChoiceMenuOption{
				Label: "always allow all tools in this session",
				Keys:  "aA3",
			})
		}
	}
	selected, dismissed := runModalChoice(w, theme, " approve tool execution?", options, 0)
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
	const freeTextLabel = "Other: write what you want"
	menuOptions := make([]ChoiceMenuOption, 0, len(options)+1)
	seen := make(map[string]bool, len(options))
	defaultIdx := 0
	recommended, _ = domaintool.StripRecommendedTag(recommended)
	recommendedLower := strings.ToLower(recommended)
	preferFreeText := recommendedLower == "other" || strings.HasPrefix(recommendedLower, "other:") || strings.HasPrefix(recommendedLower, "other (")
	matchedIdx := -1
	taggedIdx := -1

	for _, option := range options {
		label, hadTag := domaintool.StripRecommendedTag(option)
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
		menuOptions = append(menuOptions, ChoiceMenuOption{
			Label: label,
			Keys:  choiceShortcut(len(menuOptions)),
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

	otherOption := ChoiceMenuOption{
		Label:    freeTextLabel,
		Keys:     choiceShortcut(len(menuOptions)),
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

	selected, dismissed, freeText := runModalChoiceEx(w, theme, " "+prompt, menuOptions, defaultIdx)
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

func AskForSubagentCancellation(w io.Writer, theme style.UITheme, agentName string) agent.SubagentCancellationDecision {
	return AskForSubagentCancellationWithReader(w, nil, theme, agentName)
}

func AskForSubagentCancellationWithReader(w io.Writer, input io.Reader, theme style.UITheme, agentName string) agent.SubagentCancellationDecision {
	options := []ChoiceMenuOption{
		{Label: fmt.Sprintf("skip current agent (%s)", agentName), Keys: "kK"},
		{Label: "stop completely", Keys: "xX"},
	}
	var selected int
	var dismissed bool
	if IsNilReader(input) {
		selected, dismissed = runModalChoice(w, theme, " cancel active subagent?", options, 1)
	} else {
		selected, dismissed = runSubagentChoiceWithReader(w, input, theme, " cancel active subagent?", options, 1)
	}
	if dismissed {
		return agent.SubagentCancellationContinue
	}
	if selected == 0 {
		return agent.SubagentCancellationSkipCurrent
	}
	return agent.SubagentCancellationStopAll
}

func runSubagentChoiceWithReader(w io.Writer, input io.Reader, theme style.UITheme, prompt string, options []ChoiceMenuOption, selected int) (int, bool) {
	fd := int(os.Stdin.Fd())
	if f, ok := input.(*os.File); ok && f != nil {
		fd = int(f.Fd())
	}
	if term.IsTerminal(fd) {
		if oldState, err := term.MakeRaw(fd); err == nil {
			defer term.Restore(fd, oldState)
		}
	}

	var inputController approvalInputController
	if controller, ok := input.(approvalInputController); ok {
		inputController = controller
		if approvalInput := controller.BeginApprovalInput(); approvalInput != nil {
			input = approvalInput
		}
	}

	SetInApprovalPrompt(true)
	defer func() {
		SetInApprovalPrompt(false)
		if inputController != nil {
			inputController.EndApprovalInput()
		}
	}()

	return runChoiceMenu(input, w, theme, prompt, options, selected)
}
