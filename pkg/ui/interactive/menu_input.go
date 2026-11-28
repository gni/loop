package interactive

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode"
	"unicode/utf8"

	"loop/pkg/terminal"
	"loop/pkg/ui/screen"
	"loop/pkg/ui/style"
)

const (
	maskedSecretPrefixRunes = 4
	maskedSecretMaxDots     = 8
	maskedSecretMaxBullets  = 12
)

func isEnvReference(value string) bool {
	trimmed := strings.TrimSpace(value)
	return strings.HasPrefix(trimmed, "$") || strings.HasPrefix(trimmed, "env:")
}

// MaskAPIKey formats an API key for display: empty keys show "(not set)", env
// references stay readable, short keys stay fully hidden, and longer keys show
// only the first four characters followed by a fixed compact bullet mask.
func MaskAPIKey(key string) string {
	trimmed := strings.TrimSpace(key)
	if trimmed == "" {
		return "(not set)"
	}
	if isEnvReference(trimmed) {
		return MenuDisplayText(trimmed)
	}
	runes := []rune(MenuDisplayText(trimmed))
	if len(runes) <= maskedSecretPrefixRunes*2 {
		return strings.Repeat("•", maskedSecretMaxDots)
	}
	return string(runes[:maskedSecretPrefixRunes]) + strings.Repeat("•", maskedSecretMaxDots)
}

// MaskAPIKeyInput masks an API key while editing: env references stay editable
// verbatim, short keys stay hidden, and longer keys show only the first four
// characters plus at most eight bullets so long tokens never stretch across the screen.
func MaskAPIKeyInput(raw string) string {
	if raw == "" {
		return ""
	}
	if isEnvReference(raw) {
		return MenuDisplayText(raw)
	}
	runes := []rune(MenuDisplayText(raw))
	if len(runes) <= maskedSecretPrefixRunes*2 {
		return strings.Repeat("•", len(runes))
	}
	dots := min(len(runes)-maskedSecretPrefixRunes, maskedSecretMaxDots)
	return string(runes[:maskedSecretPrefixRunes]) + strings.Repeat("•", dots)
}

func maskSecretBullets(raw string) string {
	n := utf8.RuneCountInString(raw)
	if n == 0 {
		return ""
	}
	return strings.Repeat("•", min(n, maskedSecretMaxBullets))
}

// Input failures leave the menu; operation failures remain visible in it.
type MenuInputError struct{ Cause error }

func (e *MenuInputError) Error() string { return e.Cause.Error() }
func (e *MenuInputError) Unwrap() error { return e.Cause }

func MenuAction(action func() error) func() error {
	return func() error {
		err := action()
		if errors.Is(err, ErrSelectionCancelled) {
			return nil
		}
		return err
	}
}

// Redraw the form on resize and keep cancellation distinct from input failures.
func ReadMenuField(sr *SessionReader, signals chan os.Signal, w io.Writer, theme style.UITheme, title, description, label, initial string, validate func(string) error) (string, error) {
	return readMenuInput(sr, signals, w, theme, title, description, label, initial, nil, validate)
}

func ReadMenuSecretField(sr *SessionReader, signals chan os.Signal, w io.Writer, theme style.UITheme, title, description, label, initial string, validate func(string) error) (string, error) {
	return readMenuInput(sr, signals, w, theme, title, description, label, initial, maskSecretBullets, validate)
}

func ReadMenuMaskedField(sr *SessionReader, signals chan os.Signal, w io.Writer, theme style.UITheme, title, description, label, initial string, mask func(string) string, validate func(string) error) (string, error) {
	if mask == nil {
		mask = maskSecretBullets
	}
	return readMenuInput(sr, signals, w, theme, title, description, label, initial, mask, validate)
}

func isMaskedValue(mask func(string) string, raw string) bool {
	return mask != nil && raw != "" && mask(raw) != MenuDisplayText(raw)
}

func hasEditableRune(chunk []byte) bool {
	for len(chunk) > 0 {
		r, size := utf8.DecodeRune(chunk)
		chunk = chunk[size:]
		if r == utf8.RuneError && size == 1 {
			continue
		}
		if !unicode.IsControl(r) {
			return true
		}
	}
	return false
}

func readMenuInput(sr *SessionReader, signals chan os.Signal, w io.Writer, theme style.UITheme, title, description, label, initial string, mask func(string) string, validate func(string) error) (string, error) {
	var input strings.Builder
	input.WriteString(initial)
	replaceOnEdit := isMaskedValue(mask, initial)
	warning := ""
	comp := screen.NewCompositor(80, 24)
	for {
		termW, termH := terminal.GetDimensions()
		if termW <= 0 {
			termW = 80
		}
		if termH <= 0 {
			termH = 24
		}
		width := max(1, termW-2)
		titleStyle := style.NewStyle().Foreground(theme.Primary).Bold(true)
		muted := style.NewStyle().Foreground(theme.TextMuted)
		raw := input.String()
		plain := MenuDisplayText(raw)
		value := plain
		displayLabel := label
		footer := "Enter continue · Esc cancel"
		compactFooter := "Enter apply · Esc back"
		if mask != nil {
			value = mask(raw)
			if replaceOnEdit {
				footer = "Enter keep · Backspace clear · Esc cancel"
				compactFooter = "Enter keep · Backspace clear · Esc back"
			} else {
				footer = "Enter continue · Ctrl+U clear · Esc cancel"
				compactFooter = "Enter apply · Ctrl+U clear · Esc back"
			}
			if count := utf8.RuneCountInString(raw); count > 0 && value != plain {
				unit := "chars"
				if count == 1 {
					unit = "char"
				}
				displayLabel = fmt.Sprintf("%s (%d %s)", label, count, unit)
			}
		}
		// Long instructions remain editable without wrapping over the form controls.
		visible := []rune(value)
		start, cells := len(visible), 0
		for start > 0 {
			next := style.RuneWidth(visible[start-1])
			if cells+next > max(1, width-2) {
				break
			}
			cells += next
			start--
		}
		visible = visible[start:]
		inputLine := "> " + string(visible)
		rows := []string{
			titleStyle.Render(title),
			muted.Render(description),
			"",
			titleStyle.Render(displayLabel),
			inputLine,
			"",
			style.NewStyle().Foreground(theme.Error).Render(warning),
			"",
			muted.Render(footer),
		}
		cursorRow := 5
		showCursor := true
		if termH < 10 {
			rows = []string{
				titleStyle.Render(title),
				inputLine,
				style.NewStyle().Foreground(theme.Error).Render(warning),
				muted.Render(compactFooter),
			}
			cursorRow = 2
		}
		if width < 16 || termH < 6 {
			rows = []string{muted.Render("Resize; Esc back")}
			cursorRow = 0
			showCursor = false
		}
		cursorCol := 0
		if showCursor {
			cursorCol = min(termW, style.CellWidth(inputLine)+1)
		}
		opts := screen.FlushOptions{
			CursorRow:  cursorRow,
			CursorCol:  cursorCol,
			ShowCursor: showCursor,
		}
		if err := FlushMenuScreen(comp, w, termW, termH, rows, opts); err != nil {
			return "", &MenuInputError{Cause: err}
		}
		key, resized, err := sr.ReadKeyOrResize(signals)
		if err != nil {
			return "", &MenuInputError{Cause: err}
		}
		if resized {
			terminal.RefreshDimensions()
			continue
		}
		if _, pasted := pastedKeyText(key); pasted {
			if replaceOnEdit {
				input.Reset()
				replaceOnEdit = false
			}
			if _, err := appendPastedInput(key, &input, io.Discard); err != nil {
				return "", &MenuInputError{Cause: err}
			}
			replaceOnEdit = isMaskedValue(mask, input.String())
			warning = ""
			continue
		}
		switch string(key) {
		case "\x1b", "\x03", "\x04":
			return "", ErrSelectionCancelled
		case "\x15":
			input.Reset()
			replaceOnEdit = false
			warning = ""
			continue
		}
		if width < 16 || termH < 6 {
			continue
		}
		switch string(key) {
		case "\x7f", "\x08", "\x1b[3~":
			if replaceOnEdit {
				input.Reset()
				replaceOnEdit = false
				warning = ""
				continue
			}
		}
		if len(key) > 0 && key[0] == 27 {
			continue
		}
		if !utf8.Valid(key) {
			continue
		}
		if replaceOnEdit && hasEditableRune(key) {
			input.Reset()
			replaceOnEdit = false
		}
		done, err := consumeLineBytes(key, &input, io.Discard)
		if err != nil {
			return "", ErrSelectionCancelled
		}
		warning = ""
		if !done {
			continue
		}
		value = strings.TrimSpace(input.String())
		if validate != nil {
			if err := validate(value); err != nil {
				warning = err.Error()
				continue
			}
		}
		return value, nil
	}
}
