package render

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"github.com/gni/loop/pkg/ui/style"
)

func TestToolFamilyColorsDistinct(t *testing.T) {
	if prev, ok := os.LookupEnv("NO_COLOR"); ok {
		_ = os.Unsetenv("NO_COLOR")
		t.Cleanup(func() { _ = os.Setenv("NO_COLOR", prev) })
	}
	t.Setenv("COLORTERM", "truecolor")
	t.Setenv("TERM", "xterm-256color")
	style.ResetColorProfileForTest()
	t.Cleanup(style.ResetColorProfileForTest)

	theme := style.GetTheme("dark")
	tools := []string{"read", "edit", "bash", "subagent", "todo", "stop_task"}
	seen := make(map[string]string, len(tools))
	for _, name := range tools {
		seq, _ := GetActionStyle(name, theme).GetSequence()
		if prev, dup := seen[seq]; dup {
			t.Fatalf("tools %q and %q share identical action style %q", prev, name, seq)
		}
		seen[seq] = name
	}

	var readBuf, editBuf bytes.Buffer
	RenderToolOutput(&readBuf, "line1\nline2\nline3", false, true, theme, "read", `{"path":"a.go"}`, false)
	RenderToolOutput(&editBuf, "line1\nline2\nline3", false, true, theme, "edit", `{"path":"a.go"}`, false)
	if readBuf.String() == editBuf.String() {
		t.Fatalf("expected collapsed read and edit notices to differ by family color, both got %q", readBuf.String())
	}
	if !strings.Contains(style.StripAnsi(readBuf.String()), "3 lines hidden") {
		t.Fatalf("expected collapsed count in read notice, got %q", readBuf.String())
	}
}

func TestToolHeaderDelimitersColoredWithoutBackground(t *testing.T) {
	if prev, ok := os.LookupEnv("NO_COLOR"); ok {
		_ = os.Unsetenv("NO_COLOR")
		t.Cleanup(func() { _ = os.Setenv("NO_COLOR", prev) })
	}
	t.Setenv("COLORTERM", "truecolor")
	t.Setenv("TERM", "xterm-256color")
	style.ResetColorProfileForTest()
	t.Cleanup(style.ResetColorProfileForTest)

	theme := style.GetTheme("dark")
	for _, name := range []string{"write", "read", "subagent"} {
		header := FormatToolTitleForWidth(RenderToolSymbol(name, ToolStatusSuccess, theme), name, "hello.c", theme, 80)
		if strings.Contains(header, "\x1b[48;") {
			t.Fatalf("expected no background tint in %s header, got %q", name, header)
		}
		plain := style.StripAnsi(header)
		if name == "subagent" {
			if !strings.HasPrefix(plain, "── ") || !strings.Contains(plain, "───") {
				t.Fatalf("expected colored hairline delimiter on subagent header, got %q", plain)
			}
		} else if strings.HasPrefix(plain, "── ") {
			t.Fatalf("expected plain header without leading rule for %s, got %q", name, plain)
		}
	}
}
