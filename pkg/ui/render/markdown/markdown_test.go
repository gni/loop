package markdown

import (
	"slices"
	"strings"
	"testing"

	"github.com/gni/loop/pkg/ui/style"
)

func TestShellTextInHistoryAndStream(t *testing.T) {
	theme := style.ResolveConfiguredTheme("studio", "auto")
	const input = "$HOME and $PWD\n$$\n$1 + $2\n$$\n`echo $PATH`\n"
	var history, stream strings.Builder
	RenderMarkdownContent(&history, input, theme)
	live := NewLiveMarkdownRenderer(&stream, theme)
	for _, ch := range input {
		live.Write(string(ch))
	}
	live.Flush()
	for _, output := range []string{history.String(), stream.String()} {
		if got := strings.TrimSpace(style.StripAnsi(output)); got != strings.TrimSpace(strings.ReplaceAll(input, "`", "")) {
			t.Errorf("unexpected shell text: %q", got)
		}
	}
}

func TestTablePreservesCodeAndEscapedPipes(t *testing.T) {
	got, ok := markdownTableCells("| `$1 | $2` | left \\| right |")
	if !ok || !slices.Equal(got, []string{"`$1 | $2`", "left | right"}) {
		t.Fatalf("unexpected cells: %q", got)
	}
}
