package history

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gni/loop/pkg/agent"
	"github.com/gni/loop/pkg/config"
	"github.com/gni/loop/pkg/ui/render/scrollback"
	"github.com/gni/loop/pkg/ui/style"
)

func TestStickyQuestionUsesSingleEllipsis(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cfg := config.DefaultConfig()
	cfg.ContextFiles = false
	cfg.ShowStickyQuestion = true
	a := agent.NewAgentAt(cfg, filepath.Join(home, ".loop", "config.json"), nil, t.TempDir())
	t.Cleanup(a.CancelLifetime)

	buf := scrollback.NewScrollback(50, 10)
	_, _ = buf.Write([]byte("─── prompt ───\n▹ this is a very long user question that definitely needs truncation in the sticky overlay\nreply line 1\nreply line 2\n"))

	h := &ChatHistory{
		a:        a,
		buffer:   buf,
		browsing: true,
		top:      2,
	}
	rows := h.decorateStickyQuestionLocked([]string{"original row", "second row"})
	if len(rows) != 2 || rows[1] != "second row" {
		t.Fatalf("unexpected rows: %v", rows)
	}
	plain := style.StripAnsi(rows[0])
	if !strings.Contains(plain, "…") {
		t.Fatalf("expected truncated sticky question with ellipsis, got %q", plain)
	}
	if strings.Contains(plain, "……") {
		t.Fatalf("sticky question rendered double ellipsis: %q", plain)
	}
	if w := style.CellWidth(plain); w > buf.Width-1 {
		t.Fatalf("sticky question width %d exceeds available %d: %q", w, buf.Width-1, plain)
	}
}

func TestHoverUsesForegroundColorOnly(t *testing.T) {
	if prev, ok := os.LookupEnv("NO_COLOR"); ok {
		_ = os.Unsetenv("NO_COLOR")
		t.Cleanup(func() { _ = os.Setenv("NO_COLOR", prev) })
	}
	t.Setenv("COLORTERM", "truecolor")
	t.Setenv("TERM", "xterm-256color")
	style.ResetColorProfileForTest()
	t.Cleanup(style.ResetColorProfileForTest)

	home := t.TempDir()
	t.Setenv("HOME", home)
	cfg := config.DefaultConfig()
	cfg.ContextFiles = false
	a := agent.NewAgentAt(cfg, filepath.Join(home, ".loop", "config.json"), nil, t.TempDir())
	t.Cleanup(a.CancelLifetime)

	buf := scrollback.NewScrollback(50, 10)
	h := &ChatHistory{
		a:                        a,
		buffer:                   buf,
		hoverCollapsibleRowPlus1: 2, // docRow 1
	}
	orig := []string{"first row", "⋮  3 lines hidden"}
	got := h.decorateChatLocked(orig)
	if got[0] != orig[0] {
		t.Fatalf("non-hovered row changed: %q", got[0])
	}
	if got[1] == orig[1] {
		t.Fatalf("expected hovered collapsible row to change color, got unchanged %q", got[1])
	}
	if strings.Contains(got[1], "\x1b[48;") {
		t.Fatalf("hovered collapsible row must not add background fill, got %q", got[1])
	}
	if orig[1] != "⋮  3 lines hidden" {
		t.Fatalf("decorateChatLocked must not mutate input slice")
	}
}
