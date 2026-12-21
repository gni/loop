package interactive

import (
	"strings"
	"unicode"

	"github.com/gni/loop/pkg/ui/style"
)

// Keep untrusted names and instructions on the rows reserved for the panel.
func MenuDisplayText(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf) {
			return ' '
		}
		return r
	}, style.StripAnsi(text))
}

// Pasting into a searchable list filters it without running menu shortcuts.
func AppendPastedQuery(key []byte, query *string, limit int) bool {
	text, pasted := pastedKeyText(key)
	if !pasted {
		return false
	}
	text = strings.TrimSpace(MenuDisplayText(text))
	if len(text) <= limit-len(*query) {
		*query += text
	}
	return true
}
