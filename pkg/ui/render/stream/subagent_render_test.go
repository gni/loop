package stream_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/gni/loop/pkg/agent"
	"github.com/gni/loop/pkg/db"
	"github.com/gni/loop/pkg/ui/render"
	"github.com/gni/loop/pkg/ui/render/stream"
	"github.com/gni/loop/pkg/ui/style"
)

func TestSubagentStreamsLiveBothCollapsedAndExpanded(t *testing.T) {
	theme := style.GetTheme("plain")

	for _, collapsed := range []bool{true, false} {
		name := "expanded"
		if collapsed {
			name = "collapsed"
		}
		t.Run(name, func(t *testing.T) {
			var buf bytes.Buffer
			sr := stream.NewStreamRenderer(&buf, theme, true, true, stream.StreamOptions{})
			sr.SetLiveCollapse(collapsed)

			seq := agent.NewToolStreamSequencer(sr, true)
			seq.PreviewOnly()
			seq.SetLiveContentCallback(func(index int, toolName, path, delta string) {
				sr.ShowLiveToolContent(index, toolName, path, delta)
			})
			seq.SetOnReady(func(int, string, string) {
				sr.EndLiveToolContent()
			})

			seq.Feed(agent.StreamChunk{Type: "tool_name", Content: "subagent", ToolCallIndex: 0})
			seq.Feed(agent.StreamChunk{Type: "tool_call", Content: `{"name":"researcher","task":"Audit auth middleware`, ToolCallIndex: 0})

			midStream := style.StripAnsi(buf.String())
			if !strings.Contains(midStream, "subagent researcher") {
				t.Fatalf("expected subagent name in live header (%s), got:\n%s", name, midStream)
			}
			if !strings.Contains(midStream, "↳ drafting task: Audit auth middleware") {
				t.Fatalf("expected live streaming task row for subagent (%s), got:\n%s", name, midStream)
			}

			seq.Feed(agent.StreamChunk{Type: "tool_call", Content: ` for race conditions."}`, ToolCallIndex: 0})
			seq.Finish()

			readyPlain := style.StripAnsi(buf.String())
			if !strings.Contains(readyPlain, "↳ queued subagent #1") {
				t.Fatalf("expected post-stream row to show queued subagent (%s), got:\n%s", name, readyPlain)
			}
			// Final result rendering must remain intact for subagent runs.
			if sr.DidStreamToolBody(0) {
				t.Fatalf("expected DidStreamToolBody(0)=false so subagent output renders normally (%s)", name)
			}

			sr.CompleteToolCall(0, "subagent", `{"name":"researcher","task":"Audit auth middleware for race conditions."}`, false)
			donePlain := style.StripAnsi(buf.String())
			if !strings.Contains(donePlain, "↳ completed") {
				t.Fatalf("expected completed subagent row to show completed (%s), got:\n%s", name, donePlain)
			}
		})
	}
}

func TestMultipleSubagentCreationsStreamConsecutively(t *testing.T) {
	theme := style.GetTheme("plain")
	var buf bytes.Buffer
	sr := stream.NewStreamRenderer(&buf, theme, true, true, stream.StreamOptions{})
	sr.SetLiveCollapse(true)

	seq := agent.NewToolStreamSequencer(sr, true)
	seq.PreviewOnly()
	seq.DeferFollowingCalls()
	seq.SetLiveContentCallback(func(index int, toolName, path, delta string) {
		sr.ShowLiveToolContent(index, toolName, path, delta)
	})
	seq.SetOnReady(func(int, string, string) {
		sr.EndLiveToolContent()
	})

	seq.Feed(agent.StreamChunk{Type: "tool_name", Content: "subagent", ToolCallIndex: 0})
	seq.Feed(agent.StreamChunk{Type: "tool_call", Content: `{"name":"alpha","task":"Check DB"}`, ToolCallIndex: 0})
	seq.Feed(agent.StreamChunk{Type: "tool_name", Content: "subagent", ToolCallIndex: 1})
	seq.Feed(agent.StreamChunk{Type: "tool_call", Content: `{"name":"beta","task":"Check API"}`, ToolCallIndex: 1})

	plain := style.StripAnsi(buf.String())
	if !strings.Contains(plain, "subagent alpha") || !strings.Contains(plain, "subagent beta") {
		t.Fatalf("expected both consecutive subagent creations to stream live, got:\n%s", plain)
	}
}

type fixedWidthWriter struct {
	bytes.Buffer
	width int
}

func (w *fixedWidthWriter) MarkdownWidth() int { return w.width }

func assertUniformCardWidth(t *testing.T, plain string, wantWidth int) {
	t.Helper()
	var cardLines []string
	for line := range strings.SplitSeq(strings.TrimRight(plain, "\n"), "\n") {
		if strings.HasPrefix(line, "  ╭") || strings.HasPrefix(line, "  │") || strings.HasPrefix(line, "  ├") || strings.HasPrefix(line, "  ╰") {
			cardLines = append(cardLines, line)
		}
	}
	if len(cardLines) < 3 {
		t.Fatalf("expected at least 3 card lines, got %d:\n%s", len(cardLines), plain)
	}
	for i, line := range cardLines {
		if got := style.CellWidth(line); got != wantWidth {
			t.Fatalf("line %d width = %d, want %d:\n%q\nfull output:\n%s", i, got, wantWidth, line, plain)
		}
	}
}

func TestActiveSubagentLiveTailRespectsCollapse(t *testing.T) {
	theme := style.GetTheme("plain")
	msgs := []db.Message{
		{
			Role: "assistant",
			ToolCalls: []db.ToolCall{{
				ID:       "call-sub-1",
				Function: db.ToolFunction{Name: "subagent", Arguments: `{"name":"auditor","task":"Review auth"}`},
			}},
		},
	}
	hooks := render.HistoryRenderHooks{
		ActiveToolCallIDs: map[string]bool{"call-sub-1": true},
		LiveToolStatuses: map[string]string{
			"call-sub-1": "↳ step 2/15 · read · ~4.2k/64.0k tok · 12s\n→ read auth.go\n⋯ Checking token expiry...\nFound missing expiry validation.",
		},
	}

	collapsedBuf := fixedWidthWriter{width: 80}
	render.PrintSessionHistory(&collapsedBuf, msgs, theme, nil, true, true, hooks)
	collapsedPlain := style.StripAnsi(collapsedBuf.String())
	if !strings.Contains(collapsedPlain, "◈ subagent auditor") || !strings.Contains(collapsedPlain, "step 2/15") {
		t.Fatalf("collapsed view missing quiet inline subagent header:\n%s", collapsedPlain)
	}
	if !strings.Contains(collapsedPlain, "\n◈ subagent auditor") {
		t.Fatalf("collapsed subagent row should align flush-left with completed header:\n%q", collapsedPlain)
	}
	if !strings.Contains(collapsedPlain, "[/subagents]") {
		t.Fatalf("collapsed view missing /subagents modal hint:\n%s", collapsedPlain)
	}
	if strings.Contains(collapsedPlain, "╭─") || strings.Contains(collapsedPlain, "Checking token expiry") || strings.Contains(collapsedPlain, "→ read auth.go") || strings.Contains(collapsedPlain, "Found missing expiry validation.") {
		t.Fatalf("collapsed view must hide box chrome and streamed tail:\n%s", collapsedPlain)
	}

	expandedBuf := fixedWidthWriter{width: 80}
	render.PrintSessionHistory(&expandedBuf, msgs, theme, nil, true, false, hooks)
	expandedPlain := style.StripAnsi(expandedBuf.String())
	for _, want := range []string{
		"◈ subagent auditor",
		"step 2/15",
		"→ read auth.go",
		"⋯ Checking token expiry...",
		"Found missing expiry validation.",
	} {
		if !strings.Contains(expandedPlain, want) {
			t.Fatalf("expanded view missing %q:\n%s", want, expandedPlain)
		}
	}
	if strings.Contains(expandedPlain, "│ ") {
		t.Fatalf("expanded view must omit printable rail prefix for clean copy-paste:\n%s", expandedPlain)
	}
	if strings.Contains(expandedPlain, "╭─") || strings.Contains(expandedPlain, "╰") {
		t.Fatalf("expanded view should not render heavy box chrome:\n%s", expandedPlain)
	}

	narrowBuf := fixedWidthWriter{width: 22}
	render.PrintSessionHistory(&narrowBuf, msgs, theme, nil, true, false, hooks)
	narrowPlain := style.StripAnsi(narrowBuf.String())
	if !strings.Contains(narrowPlain, "◈ subagent") || !strings.Contains(narrowPlain, "→ read auth.go") {
		t.Fatalf("narrow view missing compact subagent content:\n%s", narrowPlain)
	}
	if strings.Contains(narrowPlain, "╭─") || strings.Contains(narrowPlain, "╰") {
		t.Fatalf("narrow view should not render box borders:\n%s", narrowPlain)
	}

	queuedHooks := render.HistoryRenderHooks{
		ActiveToolCallIDs: map[string]bool{"call-sub-1": true},
		LiveToolStatuses: map[string]string{
			"call-sub-1": "↳ queued (waiting for slot)",
		},
	}
	queuedBuf := fixedWidthWriter{width: 80}
	render.PrintSessionHistory(&queuedBuf, msgs, theme, nil, true, false, queuedHooks)
	queuedPlain := style.StripAnsi(queuedBuf.String())
	if !strings.Contains(queuedPlain, "◇ subagent auditor") || !strings.Contains(queuedPlain, "queued") || strings.Contains(queuedPlain, "│ ") {
		t.Fatalf("queued view should show quiet queued row with no body rail:\n%s", queuedPlain)
	}
}

func TestSubagentFinalResultRendersMarkdown(t *testing.T) {
	theme := style.GetTheme("dark")
	output := "[sub-28 · worker · code · completed · 2 steps · 9 tools · ~7.1k/120.0k tok · 28s]\n# Summary\n\n**Purpose:** shared auth.\n- `get_current_user`"

	var buf bytes.Buffer
	render.RenderToolOutput(&buf, output, false, false, theme, "subagent", `{"name":"worker"}`, false)
	rendered := buf.String()
	plain := style.StripAnsi(rendered)

	if !strings.Contains(plain, "sub-28 · worker · code · completed") {
		t.Fatalf("expected styled summary header, got:\n%s", plain)
	}
	if strings.Contains(plain, "**Purpose:**") {
		t.Fatalf("expected bold markdown marker to be rendered, got raw:\n%s", plain)
	}
	if strings.Contains(plain, "# Summary") {
		t.Fatalf("expected heading marker to be rendered, got raw:\n%s", plain)
	}
	if !strings.Contains(plain, "Purpose:") || !strings.Contains(plain, "get_current_user") {
		t.Fatalf("expected rendered text content, got:\n%s", plain)
	}
	if strings.Contains(plain, "│ ") {
		t.Fatalf("expected no printable rail prefix for clean copy-paste, got:\n%s", plain)
	}
	if !strings.HasSuffix(rendered, "\n") {
		t.Fatalf("expected trailing newline after subagent markdown report, got:\n%q", rendered)
	}
	if strings.Contains(plain, "end subagent") {
		t.Fatalf("expected no bottom 'end subagent' rule, got:\n%s", plain)
	}
}
