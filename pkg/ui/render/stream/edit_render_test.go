package stream_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gni/loop/pkg/agent"
	"github.com/gni/loop/pkg/config"
	"github.com/gni/loop/pkg/db"
	"github.com/gni/loop/pkg/domain/evidence"
	"github.com/gni/loop/pkg/ui/render"
	"github.com/gni/loop/pkg/ui/render/stream"
	"github.com/gni/loop/pkg/ui/style"
)

type testEngineRenderer struct {
	collapse bool
}

func (r testEngineRenderer) ToolHeader(w io.Writer, theme style.UITheme, toolName, args string) {
	render.RenderToolHeader(w, theme, toolName, args)
}

func (r testEngineRenderer) ToolOutput(w io.Writer, theme style.UITheme, output string, isError bool, toolName, args string, bodyStreamed bool) {
	r.ToolOutputWithStats(w, theme, output, isError, toolName, args, bodyStreamed, nil)
}

func (r testEngineRenderer) ToolOutputWithStats(w io.Writer, theme style.UITheme, output string, isError bool, toolName, args string, bodyStreamed bool, lineChanges *evidence.LineChanges) {
	render.RenderToolOutputWithStats(w, output, isError, r.collapse, theme, toolName, args, bodyStreamed, true, lineChanges)
}

type memHistorySink struct {
	messages []db.Message
}

func (s *memHistorySink) Append(m db.Message) { s.messages = append(s.messages, m) }
func (s *memHistorySink) Messages() []db.Message {
	return append([]db.Message(nil), s.messages...)
}

type failingReplaceWriter struct {
	buf bytes.Buffer
}

func (w *failingReplaceWriter) Write(p []byte) (int, error)            { return w.buf.Write(p) }
func (w *failingReplaceWriter) ReplaceScrollLineBack(int, string) bool { return false }

func setupEditTestWorkspace(t *testing.T, collapse bool) (*agent.Agent, db.ToolCall, string) {
	t.Helper()
	dir := t.TempDir()
	docRel := filepath.Join("docs", "hostile-workload-security.md")
	docAbs := filepath.Join(dir, docRel)
	if err := os.MkdirAll(filepath.Dir(docAbs), 0755); err != nil {
		t.Fatal(err)
	}
	initial := strings.Join([]string{
		"# Security",
		"",
		"## Isolation",
		"Baseline policy.",
		"",
	}, "\n")
	if err := os.WriteFile(docAbs, []byte(initial), 0600); err != nil {
		t.Fatal(err)
	}

	cfg := config.DefaultConfig()
	cfg.AutoApprove = true
	cfg.CollapseResults = collapse
	cfg.NativeScroll = true
	a := agent.NewAgentAt(cfg, filepath.Join(dir, "config.json"), nil, dir)
	t.Cleanup(func() { a.Dispose(context.Background()) })

	readTool, ok := a.Registry.Lookup("read")
	if !ok {
		t.Fatal("read tool not registered")
	}
	readArgs, _ := json.Marshal(map[string]any{"path": filepath.ToSlash(docRel)})
	if _, err := readTool.Execute(a, string(readArgs)); err != nil {
		t.Fatalf("read before edit failed: %v", err)
	}

	addedBlock := strings.Join([]string{
		"Baseline policy.",
		"Added rule 1.",
		"Added rule 2.",
		"Added rule 3.",
		"Added rule 4.",
		"Added rule 5.",
		"Added rule 6.",
		"Added rule 7.",
	}, "\n")
	editArgsBytes, err := json.Marshal(map[string]any{
		"path": filepath.ToSlash(docRel),
		"updates": []map[string]string{{
			"oldText": "Baseline policy.",
			"newText": addedBlock,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	tc := db.ToolCall{
		ID:   "call-edit-1",
		Type: "function",
		Function: db.ToolFunction{
			Name:      "edit",
			Arguments: string(editArgsBytes),
		},
	}
	return a, tc, filepath.ToSlash(docRel)
}

func TestStandaloneEditFinalizationRendering(t *testing.T) {
	theme := style.GetTheme("tokyo-night")

	t.Run("collapsed_standalone_edit_shows_hidden_notice_and_summary", func(t *testing.T) {
		a, tc, path := setupEditTestWorkspace(t, true)
		var raw bytes.Buffer
		ncw := agent.NewNewlineCounterWriter(&raw)
		sr := stream.NewStreamRenderer(ncw, theme, false, true, stream.StreamOptions{})
		sr.SetLiveCollapse(true)

		sr.ShowLiveToolContent(0, "edit", path, "+ Added rule 1.\n")
		preview := agent.PreviewToolDiff(a, "edit", tc.Function.Arguments)
		if preview == "" {
			t.Fatal("expected non-empty preview diff")
		}
		sr.ShowLiveEditDiff(0, path, preview)
		sr.EndLiveToolContent()

		engine := agent.NewTurnEngine(a, agent.EnginePolicy{})
		sink := &memHistorySink{}
		halted, aborted := engine.ExecuteToolCallAt(context.Background(), 0, tc, []db.ToolCall{tc}, "", sink, sr, nil, ncw, theme, testEngineRenderer{collapse: true}, nil)
		if halted || aborted {
			t.Fatalf("unexpected halt=%v abort=%v", halted, aborted)
		}

		plain := style.StripAnsi(raw.String())
		if !strings.Contains(plain, "lines hidden") {
			t.Fatalf("collapsed standalone edit missing hidden-lines notice; got:\n%s", plain)
		}
		if !strings.Contains(plain, "⎿  (~0 +7 -0)") {
			t.Fatalf("collapsed standalone edit missing line-change summary; got:\n%s", plain)
		}
		if strings.Contains(plain, "queued edit") {
			t.Fatalf("collapsed standalone edit left stale queued placeholder; got:\n%s", plain)
		}
	})

	t.Run("expanded_standalone_edit_with_live_diff_shows_diff_and_summary_once", func(t *testing.T) {
		a, tc, path := setupEditTestWorkspace(t, false)
		var raw bytes.Buffer
		ncw := agent.NewNewlineCounterWriter(&raw)
		sr := stream.NewStreamRenderer(ncw, theme, false, true, stream.StreamOptions{})

		sr.ShowLiveToolContent(0, "edit", path, "+ Added rule 1.\n")
		preview := agent.PreviewToolDiff(a, "edit", tc.Function.Arguments)
		sr.ShowLiveEditDiff(0, path, preview)
		sr.EndLiveToolContent()

		engine := agent.NewTurnEngine(a, agent.EnginePolicy{})
		sink := &memHistorySink{}
		engine.ExecuteToolCallAt(context.Background(), 0, tc, []db.ToolCall{tc}, "", sink, sr, nil, ncw, theme, testEngineRenderer{collapse: false}, nil)

		plain := style.StripAnsi(raw.String())
		if got := strings.Count(plain, "Added rule 7."); got != 1 {
			t.Fatalf("expected Added rule 7. exactly once, got %d:\n%s", got, plain)
		}
		if !strings.Contains(plain, "⎿  (~0 +7 -0)") {
			t.Fatalf("expanded standalone edit missing summary line; got:\n%s", plain)
		}
	})

	t.Run("expanded_standalone_edit_after_replay_invalidate_keeps_summary", func(t *testing.T) {
		a, tc, path := setupEditTestWorkspace(t, false)
		var raw bytes.Buffer
		ncw := agent.NewNewlineCounterWriter(&raw)
		sr := stream.NewStreamRenderer(ncw, theme, false, true, stream.StreamOptions{})

		sr.ShowLiveToolContent(0, "edit", path, "+ Added rule 1.\n")
		preview := agent.PreviewToolDiff(a, "edit", tc.Function.Arguments)
		sr.ShowLiveEditDiff(0, path, preview)
		sr.EndLiveToolContent()

		// Simulate an active-turn replay followed by InvalidateTrackedRows,
		// which clears writeResultLines while keeping the diff on screen.
		raw.Reset()
		ncw = agent.NewNewlineCounterWriter(&raw)
		var replayOut bytes.Buffer
		sr.ReplayActiveTurn(&replayOut, false, theme)
		sr.InvalidateTrackedRows()

		engine := agent.NewTurnEngine(a, agent.EnginePolicy{})
		sink := &memHistorySink{}
		engine.ExecuteToolCallAt(context.Background(), 0, tc, []db.ToolCall{tc}, "", sink, sr, nil, ncw, theme, testEngineRenderer{collapse: false}, nil)

		plain := style.StripAnsi(replayOut.String() + raw.String())
		if got := strings.Count(plain, "Added rule 7."); got != 1 {
			t.Fatalf("expected Added rule 7. once after replay, got %d:\n%s", got, plain)
		}
		if !strings.Contains(plain, "⎿  (~0 +7 -0)") {
			t.Fatalf("summary line was swallowed after replay + invalidate; got:\n%s", plain)
		}
	})

	t.Run("external_repaint_without_replay_renders_full_edit_diff", func(t *testing.T) {
		a, tc, path := setupEditTestWorkspace(t, false)
		var raw bytes.Buffer
		ncw := agent.NewNewlineCounterWriter(&raw)
		sr := stream.NewStreamRenderer(ncw, theme, false, true, stream.StreamOptions{})

		sr.ShowLiveToolContent(0, "edit", path, "+ Added rule 1.\n")
		preview := agent.PreviewToolDiff(a, "edit", tc.Function.Arguments)
		sr.ShowLiveEditDiff(0, path, preview)
		sr.EndLiveToolContent()

		// Simulate a post-stream external history repaint where CurrentStreamReplay
		// is nil so ReplayActiveTurn did not run and the live diff was cleared.
		raw.Reset()
		ncw = agent.NewNewlineCounterWriter(&raw)
		sr.InvalidateTrackedRows()
		if sr.HasRenderedEditDiff(0) {
			t.Fatal("expected HasRenderedEditDiff(0) to be false after non-replay invalidation")
		}

		engine := agent.NewTurnEngine(a, agent.EnginePolicy{})
		sink := &memHistorySink{}
		engine.ExecuteToolCallAt(context.Background(), 0, tc, []db.ToolCall{tc}, "", sink, sr, nil, ncw, theme, testEngineRenderer{collapse: false}, nil)

		plain := style.StripAnsi(raw.String())
		if !strings.Contains(plain, "Added rule 7.") {
			t.Fatalf("full edit diff missing after external non-replay invalidation; got:\n%s", plain)
		}
		if !strings.Contains(plain, "⎿  (~0 +7 -0)") {
			t.Fatalf("edit summary missing after external non-replay invalidation; got:\n%s", plain)
		}
	})

	t.Run("replace_compact_failure_does_not_duplicate_diff", func(t *testing.T) {
		a, tc, path := setupEditTestWorkspace(t, false)
		fw := &failingReplaceWriter{}
		ncw := agent.NewNewlineCounterWriter(fw)
		sr := stream.NewStreamRenderer(ncw, theme, false, true, stream.StreamOptions{})

		// Live diff preview unavailable before execution.
		sr.ShowLiveToolContent(0, "edit", path, "+ Added rule 1.\n")
		sr.EndLiveToolContent()

		engine := agent.NewTurnEngine(a, agent.EnginePolicy{})
		sink := &memHistorySink{}
		engine.ExecuteToolCallAt(context.Background(), 0, tc, []db.ToolCall{tc}, "", sink, sr, nil, ncw, theme, testEngineRenderer{collapse: false}, nil)

		plain := style.StripAnsi(fw.buf.String())
		if got := strings.Count(plain, "Added rule 7."); got != 1 {
			t.Fatalf("expected Added rule 7. exactly once when ReplaceScrollLineBack fails, got %d:\n%s", got, plain)
		}
		if !strings.Contains(plain, "⎿  (~0 +7 -0)") {
			t.Fatalf("edit summary missing when ReplaceScrollLineBack fails; got:\n%s", plain)
		}
	})

	t.Run("non_repaintable_writer_emits_collapsed_and_expanded_output", func(t *testing.T) {
		for _, collapse := range []bool{false, true} {
			name := "expanded"
			if collapse {
				name = "collapsed"
			}
			t.Run(name, func(t *testing.T) {
				a, tc, path := setupEditTestWorkspace(t, collapse)
				var raw bytes.Buffer
				sr := stream.NewStreamRenderer(&raw, theme, false, true, stream.StreamOptions{})
				sr.SetLiveCollapse(collapse)

				sr.ShowLiveToolContent(0, "edit", path, "+ Added rule 1.\n")
				sr.EndLiveToolContent()

				engine := agent.NewTurnEngine(a, agent.EnginePolicy{})
				sink := &memHistorySink{}
				engine.ExecuteToolCallAt(context.Background(), 0, tc, []db.ToolCall{tc}, "", sink, sr, nil, &raw, theme, testEngineRenderer{collapse: collapse}, nil)

				plain := style.StripAnsi(raw.String())
				if collapse {
					if !strings.Contains(plain, "lines hidden") {
						t.Fatalf("collapsed non-repaintable edit missing hidden notice; got:\n%s", plain)
					}
				} else {
					if !strings.Contains(plain, "Added rule 7.") {
						t.Fatalf("expanded non-repaintable edit missing diff; got:\n%s", plain)
					}
				}
				if !strings.Contains(plain, "⎿  (~0 +7 -0)") {
					t.Fatalf("non-repaintable edit missing summary; got:\n%s", plain)
				}
			})
		}
	})
}
