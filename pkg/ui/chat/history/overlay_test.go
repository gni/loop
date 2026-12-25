package history

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gni/loop/pkg/agent"
	"github.com/gni/loop/pkg/config"
	"github.com/gni/loop/pkg/ui/render/chrome"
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

func TestSlashModalSurfaceAndDimmedBackdrop(t *testing.T) {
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

	buf := scrollback.NewScrollback(60, 10)
	h := &ChatHistory{
		a:             a,
		buffer:        buf,
		slashMenuOpen: true,
		slashItems: []chrome.SlashCommandItem{
			{Name: "/help", Description: "show help"},
			{Name: "/config", Description: "open settings"},
		},
		slashSelected: 0,
	}
	orig := []string{"chat 1", "chat 2", "chat 3", "chat 4", "chat 5", "chat 6", "chat 7", "chat 8"}
	got := h.decorateChatLocked(orig)
	// Modal renders 1 header + 2 items + 1 bottom border = 4 rows at indices 4..7.
	if h.slashMenuHeaderRow != 5 || h.slashMenuStartRow != 6 || h.slashMenuEndRow != 7 {
		t.Fatalf("unexpected slash menu row bounds: header=%d start=%d end=%d", h.slashMenuHeaderRow, h.slashMenuStartRow, h.slashMenuEndRow)
	}
	// Backdrop rows above the modal must be dimmed (\x1b[2m).
	for i := 0; i < 4; i++ {
		if !strings.Contains(got[i], "\x1b[2m") {
			t.Fatalf("expected dimmed backdrop on row %d, got %q", i, got[i])
		}
	}
	// Modal rows must carry elevated background surface (\x1b[48;2;) and closing border.
	for i := 4; i < len(got); i++ {
		if !strings.Contains(got[i], "\x1b[48;2;") {
			t.Fatalf("expected modal background fill on row %d, got %q", i, got[i])
		}
	}
	if !strings.Contains(style.StripAnsi(got[len(got)-1]), "┴") {
		t.Fatalf("expected bottom modal delimiter row, got %q", style.StripAnsi(got[len(got)-1]))
	}
}
