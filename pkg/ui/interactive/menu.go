package interactive

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/term"

	"loop/pkg/config"
	"loop/pkg/terminal"
	"loop/pkg/ui/screen"
	"loop/pkg/ui/style"
)

// Check short writes as well as explicit terminal errors before waiting on input.
func writeMenuFrame(w io.Writer, frame string) error {
	n, err := io.WriteString(w, frame)
	if err == nil && n != len(frame) {
		return io.ErrShortWrite
	}
	return err
}

func ResolveTerminalFD(rlInput io.Reader, rlOutput io.Writer) int {
	if f, ok := rlInput.(*os.File); ok && f != nil {
		return int(f.Fd())
	}
	if f, ok := rlOutput.(*os.File); ok && f != nil {
		return int(f.Fd())
	}
	return int(os.Stdin.Fd())
}

func FlushMenuScreen(comp *screen.Compositor, w io.Writer, width, height int, rows []string, opts screen.FlushOptions) error {
	width = max(1, width)
	height = max(1, height)
	if comp.Width() != width || comp.Height() != height {
		comp.Resize(width, height)
	}
	comp.Clear()
	limit := min(len(rows), height)
	for y := range limit {
		comp.SetRowANSI(y, rows[y])
	}
	return comp.Flush(w, opts)
}

type SettingItem struct {
	SearchOnly  bool
	Category    string
	ID          string
	Name        string
	Value       func() string
	EditValue   func() string
	Secret      bool
	SecretMask  func(string) string
	Description string
	Options     []string
	IsBool      bool
	OnToggle    func()
	OnAction    func() error
	OnEdit      func(newVal string) error
}

// StepOption advances (delta > 0) or rewinds (delta < 0) an option or boolean item.
func (item *SettingItem) StepOption(delta int) error {
	if item == nil {
		return nil
	}
	if item.IsBool {
		return item.toggle()
	}
	if len(item.Options) > 0 && item.OnEdit != nil {
		cur := ""
		if item.Value != nil {
			cur = item.Value()
		}
		idx := -1
		for i, opt := range item.Options {
			if strings.EqualFold(opt, cur) {
				idx = i
				break
			}
		}
		if idx < 0 {
			if delta < 0 {
				idx = len(item.Options) - 1
			} else {
				idx = 0
			}
		} else {
			n := len(item.Options)
			idx = ((idx+delta)%n + n) % n
		}
		return item.OnEdit(item.Options[idx])
	}
	if item.OnToggle != nil {
		item.OnToggle()
		return nil
	}
	return nil
}

// CanStep reports whether the item supports inline left/right or Space stepping.
func (item *SettingItem) CanStep() bool {
	if item == nil {
		return false
	}
	return item.IsBool || len(item.Options) > 0 || item.OnToggle != nil
}

func (item *SettingItem) activate(sr *SessionReader, sigChan chan os.Signal, rlOutput io.Writer, theme style.UITheme) (changed bool, notice string, err error) {
	if item == nil {
		return false, "", nil
	}
	if item.IsBool {
		if err := item.toggle(); err != nil {
			return false, "", err
		}
		return true, fmt.Sprintf("%s -> %s", item.Name, item.Value()), nil
	}
	if item.OnAction != nil {
		if err := item.OnAction(); err != nil {
			return false, "", err
		}
		return true, item.Name, nil
	}
	if len(item.Options) > 0 && item.OnEdit != nil {
		cur := ""
		if item.Value != nil {
			cur = item.Value()
		}
		initIdx := 0
		for i, opt := range item.Options {
			if strings.EqualFold(opt, cur) {
				initIdx = i
				break
			}
		}
		title := "Select " + strings.TrimSpace(item.Name)
		idx, selErr := RunInteractiveSelectWithDefault(sr, sigChan, rlOutput, title, item.Options, initIdx, theme)
		if selErr != nil {
			if errors.Is(selErr, ErrSelectionCancelled) {
				return false, "", nil
			}
			return false, "", selErr
		}
		if idx >= 0 && idx < len(item.Options) {
			chosen := item.Options[idx]
			if editErr := item.OnEdit(chosen); editErr != nil {
				return false, "", editErr
			}
			return true, fmt.Sprintf("%s -> %s", item.Name, chosen), nil
		}
		return false, "", nil
	}
	if item.OnToggle != nil {
		item.OnToggle()
		return true, fmt.Sprintf("%s -> %s", item.Name, item.Value()), nil
	}
	if item.OnEdit != nil {
		initial := item.Value()
		if item.EditValue != nil {
			initial = item.EditValue()
		}
		fieldTitle := "Edit " + strings.TrimSpace(item.Name)
		var editErr error
		if item.SecretMask != nil {
			_, editErr = ReadMenuMaskedField(sr, sigChan, rlOutput, theme, fieldTitle, item.Description, "Value", initial, item.SecretMask, item.OnEdit)
		} else if item.Secret {
			_, editErr = ReadMenuSecretField(sr, sigChan, rlOutput, theme, fieldTitle, item.Description, "Value", initial, item.OnEdit)
		} else {
			_, editErr = ReadMenuField(sr, sigChan, rlOutput, theme, fieldTitle, item.Description, "Value", initial, item.OnEdit)
		}
		if editErr != nil {
			if errors.Is(editErr, ErrSelectionCancelled) {
				return false, "", nil
			}
			return false, "", editErr
		}
		return true, fmt.Sprintf("%s -> %s", item.Name, item.Value()), nil
	}
	return false, "", nil
}

// FormatSettingValueControl renders a clear visual control for a setting value
// (colored on/off toggle pill, option chevrons, action arrow, or bracketed value).
func FormatSettingValueControl(item *SettingItem, selected bool, maxCells int, theme style.UITheme) string {
	if item == nil {
		return ""
	}
	valStr := ""
	if item.Value != nil {
		valStr = item.Value()
	}
	cleanVal := style.StripAnsi(valStr)
	hasAnsiVal := cleanVal != valStr

	if item.IsBool {
		on, err := config.ParseBoolValue(cleanVal)
		if err == nil {
			pill := "○ off"
			pillStyle := style.NewStyle().Foreground(theme.TextMuted)
			if on {
				pill = "● on"
				pillStyle = style.NewStyle().Foreground(theme.Success).Bold(true)
			}
			if selected {
				br := style.NewStyle().Foreground(theme.Primary)
				return br.Render("[") + pillStyle.Render(pill) + br.Render("]")
			}
			return pillStyle.Render(pill)
		}
	}

	if maxCells > 0 && !hasAnsiVal && style.CellWidth(valStr) > maxCells {
		valStr = style.TruncateCells(valStr, maxCells)
	}

	if item.OnAction != nil && len(item.Options) == 0 {
		arrow := style.NewStyle().Foreground(theme.Primary).Render("▸")
		if valStr == "" {
			if selected {
				return arrow + " " + style.NewStyle().Foreground(theme.Primary).Bold(true).Render("run")
			}
			return arrow
		}
		valStyled := valStr
		if !hasAnsiVal {
			if selected {
				valStyled = style.NewStyle().Foreground(theme.Text).Bold(true).Render(valStr)
			} else {
				valStyled = style.NewStyle().Foreground(theme.TextMuted).Render(valStr)
			}
		}
		return valStyled + " " + arrow
	}

	if len(item.Options) > 0 && selected {
		ch := style.NewStyle().Foreground(theme.Primary)
		valStyled := valStr
		if !hasAnsiVal {
			valStyled = style.NewStyle().Foreground(theme.Text).Bold(true).Render(valStr)
		}
		return ch.Render("◂ ") + valStyled + ch.Render(" ▸")
	}

	if selected {
		valStyled := valStr
		if !hasAnsiVal {
			valStyled = style.NewStyle().Foreground(theme.Text).Bold(true).Render(valStr)
		}
		bracket := style.NewStyle().Foreground(theme.Primary)
		if valStr == "" {
			return ""
		}
		return bracket.Render("[") + valStyled + bracket.Render("]")
	}

	if hasAnsiVal {
		return valStr
	}
	return style.NewStyle().Foreground(theme.TextMuted).Render(valStr)
}

// Boolean settings go through OnEdit so file, command and menu rules agree.
func (item *SettingItem) toggle() error {
	if item.OnAction != nil {
		return item.OnAction()
	}
	if item.IsBool && item.OnEdit != nil {
		value, err := config.ParseBoolValue(item.Value())
		if err != nil {
			return err
		}
		return item.OnEdit(strconv.FormatBool(!value))
	}
	if item.OnToggle != nil {
		item.OnToggle()
	}
	return nil
}

func WithAltScreenTerminal(rlInput io.Reader, rlOutput io.Writer, fn func() error) (bool, error) {
	fd := ResolveTerminalFD(rlInput, rlOutput)
	if !term.IsTerminal(fd) {
		return false, nil
	}

	oldState, err := term.MakeRaw(fd)
	if err != nil {
		return true, err
	}
	defer term.Restore(fd, oldState)

	SetInInteractiveMenu(true)
	defer SetInInteractiveMenu(false)

	terminal.Default().EnterAltScreen(rlOutput)
	defer terminal.Default().ExitAltScreen(rlOutput)
	// Enable button/wheel-only mouse reporting so terminals send single SGR wheel
	// ticks instead of Alternate Scroll Mode (3 arrow keys per notch).
	_, _ = io.WriteString(rlOutput, terminal.EnableMouseTracking)
	defer func() { _, _ = io.WriteString(rlOutput, terminal.DisableMouseTracking) }()
	restorePaste := terminal.Default().BeginBracketedPaste(rlOutput)
	defer restorePaste()

	terminal.RefreshDimensions()
	return true, fn()
}

// RunAltScreenSession provides a unified terminal lifecycle for interactive pickers
// and modals: raw mode, alt-screen, bracketed paste, resize signals, context cancellation,
// and non-TTY fallback.
func RunAltScreenSession(
	ctx context.Context,
	rlInput io.Reader,
	rlOutput io.Writer,
	onTTY func(sr *SessionReader, signals chan os.Signal) error,
	onFallback func(sr *SessionReader) error,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	SetInInteractiveMenu(true)
	defer SetInInteractiveMenu(false)

	fd := ResolveTerminalFD(rlInput, rlOutput)
	isTTY := term.IsTerminal(fd)
	if isTTY {
		oldState, err := term.MakeRaw(fd)
		if err != nil {
			return fmt.Errorf("prepare interactive terminal: %w", err)
		}
		defer term.Restore(fd, oldState)
	}

	sr := NewSessionReader(rlInput)
	defer sr.Close()
	sr.SetContext(ctx)

	if isTTY {
		terminal.Default().EnterAltScreen(rlOutput)
		defer terminal.Default().ExitAltScreen(rlOutput)
		_, _ = io.WriteString(rlOutput, terminal.EnableMouseTracking)
		defer func() { _, _ = io.WriteString(rlOutput, terminal.DisableMouseTracking) }()
		restorePaste := terminal.Default().BeginBracketedPaste(rlOutput)
		defer restorePaste()
		terminal.RefreshDimensions()
		signals := make(chan os.Signal, 1)
		terminal.NotifyResize(signals)
		defer signal.Stop(signals)
		if onTTY == nil {
			return nil
		}
		return onTTY(sr, signals)
	}
	if onFallback == nil {
		return fmt.Errorf("interactive terminal required")
	}
	return onFallback(sr)
}

func GetInteractiveIO(kiReader io.Reader) (io.Reader, io.Writer, func()) {
	var input io.Reader = kiReader
	var inputCloser io.Closer
	if IsNilReader(input) {
		input = os.Stdin
		if tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0); err == nil {
			input = tty
			inputCloser = tty
		}
	}

	var output io.Writer = os.Stdout
	var outputCloser io.Closer
	if tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0); err == nil {
		output = tty
		outputCloser = tty
	}

	cleanup := func() {
		if inputCloser != nil {
			_ = inputCloser.Close()
		}
		if outputCloser != nil && outputCloser != inputCloser {
			_ = outputCloser.Close()
		}
	}

	return input, output, cleanup
}

func FormatMenuCell(item *SettingItem, selected bool, colWidth int, theme style.UITheme) string {
	nameStr := item.Name
	valStr := item.Value()
	cleanVal := style.StripAnsi(valStr)
	hasAnsiVal := cleanVal != valStr

	keyColWidth := 24
	if colWidth > 0 {
		keyColWidth = min(max(colWidth-16, 14), 26)
	}

	if style.CellWidth(nameStr) > keyColWidth-1 {
		nameStr = style.TruncateCells(nameStr, keyColWidth-1)
	}

	if colWidth > 0 && !hasAnsiVal {
		maxValCells := max(colWidth-keyColWidth-8, 6)
		if style.CellWidth(valStr) > maxValCells {
			valStr = style.TruncateCells(valStr, maxValCells)
		}
	}

	nameWidth := style.CellWidth(nameStr)
	leader := ""
	if nameWidth < keyColWidth {
		leader = strings.Repeat("·", keyColWidth-nameWidth)
	}
	leaderStyled := style.NewStyle().Foreground(theme.Border).Render(leader)
	valFormatted := FormatSettingValueControl(item, selected, max(colWidth-keyColWidth-8, 6), theme)

	if selected {
		marker := style.NewStyle().Foreground(theme.Primary).Bold(true).Render("›")
		nameStyled := style.NewStyle().Foreground(theme.Primary).Bold(true).Render(nameStr)
		if valFormatted == "" {
			return fmt.Sprintf("%s %s", marker, nameStyled)
		}
		return fmt.Sprintf("%s %s %s %s", marker, nameStyled, leaderStyled, valFormatted)
	}

	nameStyled := style.NewStyle().Foreground(theme.Text).Render(nameStr)
	if valFormatted == "" {
		return fmt.Sprintf("  %s", nameStyled)
	}
	return fmt.Sprintf("  %s %s %s", nameStyled, leaderStyled, valFormatted)
}

func PadAnsiCell(cell string, width int) string {
	vis := style.CellWidth(cell)
	if vis >= width {
		return cell
	}
	return cell + strings.Repeat(" ", width-vis)
}

func RunSettingsMenuLoop(rlInput io.Reader, rlOutput io.Writer, theme style.UITheme, title string, itemsProvider func() []*SettingItem, extraRender func(buf *strings.Builder)) error {
	searchQuery := ""
	selectedIdx := 0

	sr, closeSR := modalSessionReader(rlInput)
	defer closeSR()

	sigChan := make(chan os.Signal, 1)
	terminal.NotifyResize(sigChan)
	defer signal.Stop(sigChan)

	comp := screen.NewCompositor(80, 24)

	for {
		items := itemsProvider()
		query := strings.ToLower(searchQuery)
		var filtered []*SettingItem
		for _, item := range items {
			if searchQuery == "" && item.SearchOnly {
				continue
			}
			valStr := item.Value()
			match := query == "" ||
				strings.Contains(strings.ToLower(item.ID), query) ||
				strings.Contains(strings.ToLower(item.Name), query) ||
				strings.Contains(strings.ToLower(valStr), query) ||
				strings.Contains(strings.ToLower(item.Description), query)
			if match {
				filtered = append(filtered, item)
			}
		}

		if selectedIdx >= len(filtered) {
			selectedIdx = len(filtered) - 1
		}
		if selectedIdx < 0 {
			selectedIdx = 0
		}

		termW, termH := terminal.GetDimensions()
		if termW <= 0 {
			termW = 80
		}
		if termH <= 0 {
			termH = 24
		}

		menuRows, layout := renderSettingsMenuRows(title, searchQuery, filtered, selectedIdx, termW, termH, theme, extraRender)
		if err := FlushMenuScreen(comp, rlOutput, termW, termH, menuRows, screen.FlushOptions{}); err != nil {
			return err
		}
		useTwoCols, rows := layout.twoColumns, layout.rows

		keyData, resized, readErr := sr.ReadKeyOrResize(sigChan)
		if readErr != nil {
			return readErr
		}
		if resized {
			terminal.RefreshDimensions()
			continue
		}
		if AppendPastedQuery(keyData, &searchQuery, maxMenuInputBytes) {
			selectedIdx = 0
			continue
		}
		if len(keyData) == 0 {
			continue
		}
		if wheel := MouseWheelDelta(keyData); wheel != 0 {
			if len(filtered) > 0 {
				selectedIdx = min(len(filtered)-1, max(0, selectedIdx+wheel))
			}
			continue
		}
		if clickX, clickY, ok := MouseLeftClick(keyData); ok {
			for _, hit := range layout.hits {
				if clickY == hit.termRow && clickX >= hit.startCol && clickX <= hit.endCol {
					wasSelected := selectedIdx == hit.index
					selectedIdx = hit.index
					if wasSelected || (hit.valStartCol > 0 && clickX >= hit.valStartCol) {
						item := filtered[selectedIdx]
						if _, _, err := item.activate(sr, sigChan, rlOutput, theme); err != nil {
							return err
						}
						comp.Invalidate()
					}
					break
				}
			}
			continue
		}
		if _, _, _, _, isMouse := ParseMouseEvent(keyData); isMouse {
			continue
		}

		key := string(keyData)
		if (termW < 18 || termH < 6) && key != "\x1b" && key != "\x03" && key != "\x04" {
			continue
		}

		switch key {
		case "\x1b[5~":
			selectedIdx = max(0, selectedIdx-layout.pageSize)
			continue
		case "\x1b[6~":
			selectedIdx = min(max(0, len(filtered)-1), selectedIdx+layout.pageSize)
			continue
		case "\x1b[H", "\x1bOH", "\x1b[1~", "\x1b[7~":
			selectedIdx = 0
			continue
		case "\x1b[F", "\x1bOF", "\x1b[4~", "\x1b[8~":
			selectedIdx = max(0, len(filtered)-1)
			continue
		case "\x1b[A", "\x1bOA":
			if len(filtered) > 0 {
				selectedIdx = (selectedIdx - 1 + len(filtered)) % len(filtered)
			}
			continue
		case "\x1b[B", "\x1bOB":
			if len(filtered) > 0 {
				selectedIdx = (selectedIdx + 1) % len(filtered)
			}
			continue
		case "\x1b[C", "\x1bOC":
			if len(filtered) > 0 {
				if !useTwoCols && filtered[selectedIdx].CanStep() {
					if err := filtered[selectedIdx].StepOption(1); err != nil {
						return err
					}
					comp.Invalidate()
				} else if useTwoCols && selectedIdx < rows {
					selectedIdx = min(selectedIdx+rows, len(filtered)-1)
				}
			}
			continue
		case "\x1b[D", "\x1bOD":
			if len(filtered) > 0 {
				if !useTwoCols && filtered[selectedIdx].CanStep() {
					if err := filtered[selectedIdx].StepOption(-1); err != nil {
						return err
					}
					comp.Invalidate()
				} else if useTwoCols && selectedIdx >= rows {
					selectedIdx -= rows
				}
			}
			continue
		case "\x13": // Ctrl+S: save and exit
			return nil
		case "\x03", "\x04":
			return ErrSelectionCancelled
		case " ":
			if searchQuery == "" && len(filtered) > 0 && selectedIdx >= 0 && selectedIdx < len(filtered) {
				item := filtered[selectedIdx]
				if item.CanStep() {
					if err := item.StepOption(1); err != nil {
						return err
					}
					comp.Invalidate()
					continue
				}
			}
		case "\r", "\n":
			if len(filtered) > 0 && selectedIdx >= 0 && selectedIdx < len(filtered) {
				item := filtered[selectedIdx]
				if _, _, err := item.activate(sr, sigChan, rlOutput, theme); err != nil {
					return err
				}
				comp.Invalidate()
			}
			continue
		case "\x1b":
			if searchQuery != "" {
				searchQuery = ""
				continue
			}
			return nil
		case "\x7f", "\x08":
			if len(searchQuery) > 0 {
				_, size := utf8.DecodeLastRuneInString(searchQuery)
				searchQuery = searchQuery[:len(searchQuery)-size]
			}
			continue
		}

		if keyData[0] != 27 {
			for i := 0; i < len(keyData); {
				r, size := utf8.DecodeRune(keyData[i:])
				if r == utf8.RuneError && size == 1 {
					i++
					continue
				}
				if r >= 32 && r != 127 && !unicode.IsControl(r) && len(searchQuery)+size <= maxMenuInputBytes {
					searchQuery += string(r)
				}
				i += size
			}
		}
	}
}

var ErrSelectionCancelled = errors.New("selection cancelled")

// ConfigSnapshot returns a canonical JSON snapshot of cfg for detecting whether
// an interactive modal actually modified any setting before saving or cancelling.
func ConfigSnapshot(cfg *config.Config) ([]byte, error) {
	if cfg == nil {
		return nil, nil
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		return nil, fmt.Errorf("snapshot config: %w", err)
	}
	return data, nil
}

// ConfigModified reports whether cfg differs from a prior ConfigSnapshot.
func ConfigModified(before []byte, cfg *config.Config) (bool, error) {
	if cfg == nil {
		return false, nil
	}
	if len(before) == 0 {
		return false, fmt.Errorf("missing config snapshot")
	}
	after, err := json.Marshal(cfg)
	if err != nil {
		return false, fmt.Errorf("snapshot modified config: %w", err)
	}
	return !bytes.Equal(before, after), nil
}

// FinalizeConfigModal resolves modal exit state: returns (false, nil) when no
// setting changed (even on Ctrl+C), (false, err) on errors or discarded edits,
// and (true, nil) when changes should be applied and saved.
func FinalizeConfigModal(before []byte, cloned *config.Config, runErr error) (bool, error) {
	if cloned == nil {
		if runErr != nil && !errors.Is(runErr, ErrSelectionCancelled) {
			return false, runErr
		}
		return false, nil
	}
	modified, modErr := ConfigModified(before, cloned)
	if runErr != nil {
		if errors.Is(runErr, ErrSelectionCancelled) {
			if modErr != nil {
				return false, modErr
			}
			if !modified {
				return false, nil
			}
		}
		return false, runErr
	}
	if modErr != nil {
		return false, modErr
	}
	return modified, nil
}

func RunInteractiveSelect(sr *SessionReader, signals chan os.Signal, output io.Writer, title string, items []string, theme style.UITheme) (int, error) {
	return RunInteractiveSelectWithDefault(sr, signals, output, title, items, 0, theme)
}

func RunInteractiveSelectWithDefault(sr *SessionReader, signals chan os.Signal, output io.Writer, title string, items []string, initialIndex int, theme style.UITheme) (int, error) {
	if len(items) == 0 {
		return -1, fmt.Errorf("no items to select")
	}
	selected := max(0, min(initialIndex, len(items)-1))
	query := ""
	comp := screen.NewCompositor(80, 24)
	for {
		var indexes []int
		for i, item := range items {
			if query == "" || strings.Contains(strings.ToLower(style.StripAnsi(item)), strings.ToLower(query)) {
				indexes = append(indexes, i)
			}
		}
		selected = max(0, min(selected, len(indexes)-1))
		width, height := terminal.GetDimensions()
		if width <= 0 {
			width = 80
		}
		if height <= 0 {
			height = 24
		}
		if width < 12 || height < 7 {
			rows := []string{style.TruncateCells("Resize terminal; Esc exits", max(1, width))}
			if err := FlushMenuScreen(comp, output, width, height, rows, screen.FlushOptions{}); err != nil {
				return -1, err
			}
			key, resized, err := sr.ReadKeyOrResize(signals)
			if err != nil {
				return -1, err
			}
			if resized {
				terminal.RefreshDimensions()
				continue
			}
			switch string(key) {
			case "\x1b", "\x03", "\x04":
				return -1, ErrSelectionCancelled
			}
			continue
		}
		availW := max(1, width-1)
		borderStyle := style.NewStyle().Foreground(theme.Border)
		mutedStyle := style.NewStyle().Foreground(theme.TextMuted)
		titleStyle := style.NewStyle().Foreground(theme.Primary).Bold(true)
		showDetail := height >= 12
		chromeRows := 5 // header + search + top rule + spacer/rule + footer
		if showDetail {
			chromeRows = 8 // header + search + top rule + bottom rule + 2 detail rows + footer
		}
		visible := max(1, height-chromeRows)
		start := max(0, selected-visible+1)
		end := min(len(indexes), start+visible)

		counter := fmt.Sprintf("0/%d", len(items))
		if len(indexes) > 0 {
			counter = fmt.Sprintf("%d/%d", selected+1, len(indexes))
			if query != "" {
				counter = fmt.Sprintf("%d/%d matches", selected+1, len(indexes))
			}
		}
		titleMax := max(1, availW-style.CellWidth(counter)-2)
		heading := style.TruncateCells(title, titleMax)
		headerGap := strings.Repeat(" ", max(1, availW-style.CellWidth(heading)-style.CellWidth(counter)))
		headerRow := titleStyle.Render(heading) + headerGap + mutedStyle.Render(counter)

		var searchRow string
		if query == "" {
			searchRow = mutedStyle.Render(style.TruncateCells("  / type to filter", availW))
		} else {
			searchRow = mutedStyle.Render("  / ") + style.NewStyle().Foreground(theme.Text).Render(style.TruncateCells(MenuDisplayText(query), max(1, availW-4)))
		}
		divider := borderStyle.Render(strings.Repeat("─", availW))

		rows := make([]string, 0, height)
		rows = append(rows, headerRow, searchRow, divider)
		if len(indexes) == 0 {
			rows = append(rows, mutedStyle.Render("  No matching items"))
		}
		for row := start; row < end; row++ {
			clean := strings.Join(strings.Fields(style.StripAnsi(items[indexes[row]])), " ")
			maxCells := max(1, availW-4)
			if style.CellWidth(clean) > maxCells && maxCells > 1 {
				clean = style.TruncateCells(clean, maxCells-1) + "…"
			} else {
				clean = style.TruncateCells(clean, maxCells)
			}
			if row == selected {
				rows = append(rows, titleStyle.Render("  › "+clean))
			} else {
				rows = append(rows, "    "+style.NewStyle().Foreground(theme.Text).Render(clean))
			}
		}
		if showDetail {
			for len(rows) < 3+visible {
				rows = append(rows, "")
			}
			rows = append(rows, divider)
			detail1, detail2 := "", ""
			if len(indexes) > 0 {
				full := strings.Join(strings.Fields(style.StripAnsi(items[indexes[selected]])), " ")
				wrapped := style.WrapAnsiLine(full, max(1, availW-2))
				if len(wrapped) > 0 {
					detail1 = "  " + wrapped[0]
				}
				if len(wrapped) > 1 {
					second := wrapped[1]
					if len(wrapped) > 2 && availW > 4 {
						second = style.TruncateCells(second, max(1, availW-3)) + "…"
					}
					detail2 = "  " + second
				}
			}
			rows = append(rows, mutedStyle.Render(style.TruncateCells(detail1, availW)), mutedStyle.Render(style.TruncateCells(detail2, availW)))
		} else {
			rows = append(rows, "")
		}
		rows = append(rows, mutedStyle.Render(style.TruncateCells("  ↑↓ move · Enter/click select · Type filter · Esc back", availW)))
		if err := FlushMenuScreen(comp, output, width, height, rows, screen.FlushOptions{}); err != nil {
			return -1, err
		}
		key, resized, err := sr.ReadKeyOrResize(signals)
		if err != nil {
			return -1, err
		}
		if resized {
			terminal.RefreshDimensions()
			continue
		}
		if AppendPastedQuery(key, &query, maxMenuInputBytes) {
			selected = 0
			continue
		}
		if wheel := MouseWheelDelta(key); wheel != 0 {
			if len(indexes) > 0 {
				selected = min(len(indexes)-1, max(0, selected+wheel))
			}
			continue
		}
		if _, clickY, ok := MouseLeftClick(key); ok {
			// Option rows start on 1-based row 4 (after header, search, divider).
			if len(indexes) > 0 && clickY >= 4 && clickY < 4+(end-start) {
				clicked := start + (clickY - 4)
				if clicked == selected {
					return indexes[selected], nil
				}
				selected = clicked
			}
			continue
		}
		if _, _, _, _, isMouse := ParseMouseEvent(key); isMouse {
			continue
		}
		switch string(key) {
		case "\x1b", "\x03", "\x04":
			if query != "" && string(key) == "\x1b" {
				query = ""
				selected = 0
				continue
			}
			return -1, ErrSelectionCancelled
		case "\r", "\n":
			if len(indexes) > 0 {
				return indexes[selected], nil
			}
		case "\x1b[A", "\x1bOA":
			if len(indexes) > 0 {
				selected = (selected - 1 + len(indexes)) % len(indexes)
			}
		case "\x1b[B", "\x1bOB":
			if len(indexes) > 0 {
				selected = (selected + 1) % len(indexes)
			}
		case "\x1b[5~":
			selected = max(0, selected-visible)
		case "\x1b[6~":
			selected = min(max(0, len(indexes)-1), selected+visible)
		case "\x1b[H", "\x1bOH", "\x1b[1~", "\x1b[7~":
			selected = 0
		case "\x1b[F", "\x1bOF", "\x1b[4~", "\x1b[8~":
			selected = max(0, len(indexes)-1)
		case "\x7f", "\x08":
			if len(query) > 0 {
				_, size := utf8.DecodeLastRuneInString(query)
				query = query[:len(query)-size]
			}
			selected = 0
		default:
			if len(key) > 0 && key[0] != 27 {
				for _, r := range string(key) {
					if r >= 32 && r != 127 && !unicode.IsControl(r) {
						size := utf8.RuneLen(r)
						if size > 0 && len(query)+size <= maxMenuInputBytes {
							query += string(r)
						}
					}
				}
				selected = 0
			}
		}
	}
}
