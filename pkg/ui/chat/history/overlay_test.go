package history

import (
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
