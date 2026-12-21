package stream_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/gni/loop/pkg/agent"
	"github.com/gni/loop/pkg/ui/render"
	"github.com/gni/loop/pkg/ui/render/stream"
	"github.com/gni/loop/pkg/ui/style"
)

func TestAskUserStreamsLiveEvenWhenCollapsedAndInteractive(t *testing.T) {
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
			sr.SetInteractiveQuestions(true)

			seq := agent.NewToolStreamSequencer(sr, true)
			seq.PreviewOnly()
			seq.SetLiveContentCallback(func(index int, toolName, path, delta string) {
				sr.ShowLiveToolContent(index, toolName, path, delta)
			})
			seq.SetOnReady(func(int, string, string) {
				sr.EndLiveToolContent()
			})

			seq.Feed(agent.StreamChunk{Type: "tool_name", Content: "ask_user", ToolCallIndex: 0})
			seq.Feed(agent.StreamChunk{Type: "tool_call", Content: `{"question":"Which cache backend`, ToolCallIndex: 0})

			midStream := style.StripAnsi(buf.String())
			if !strings.HasPrefix(midStream, "? Question: Which cache backend") {
				t.Fatalf("expected live streaming flush-left '? Question:' line mid-stream for ask_user (%s), got:\n%s", name, midStream)
			}
			if strings.Contains(midStream, "ask_user") || strings.Contains(midStream, "↳") {
				t.Fatalf("unexpected tool header or arrow prefix in mid-stream ask_user (%s):\n%s", name, midStream)
			}

			seq.Feed(agent.StreamChunk{Type: "tool_call", Content: ` should we enable?","options":["Redis","In-memory"]}`, ToolCallIndex: 0})
			seq.Finish()

			readyPlain := style.StripAnsi(buf.String())
			if strings.TrimSpace(readyPlain) != "? Question" {
				t.Fatalf("expected Finish() to keep flush-left '? Question' header (%s), got:\n%q", name, readyPlain)
			}

			sr.CompleteToolCall(0, "ask_user", `{"question":"Which cache backend should we enable?","options":["Redis","In-memory"]}`, false)
			if !sr.DidStreamToolBody(0) {
				t.Fatalf("expected DidStreamToolBody(0)=true for completed interactive ask_user (%s)", name)
			}
			donePlain := style.StripAnsi(buf.String())
			if strings.TrimSpace(donePlain) != "? Question" {
				t.Fatalf("expected completed interactive ask_user to keep '? Question' with no answered label (%s), got:\n%q", name, donePlain)
			}
		})
	}
}

func TestRenderAskUserOutputShowsCompleteQuestionAndAnswer(t *testing.T) {
	theme := style.GetTheme("plain")
	args := `{"question":"Which deployment mode do you prefer?\nLine two explains production vs dev tradeoffs.","options":[{"label":"Docker Compose","description":"Full stack container setup"},{"label":"Single binary","description":"Run directly on host"}],"recommended":"Docker Compose"}`

	// Collapsed history view: must STILL show complete multi-line question AND chosen answer (never hidden).
	var collapsedBuf bytes.Buffer
	render.RenderToolOutputWithStats(&collapsedBuf, "Docker Compose", false, true, theme, "ask_user", args, false, false, nil)
	collapsedPlain := style.StripAnsi(collapsedBuf.String())
	for _, want := range []string{
		"Which deployment mode do you prefer?",
		"Line two explains production vs dev tradeoffs.",
		"2 options",
		"✓ Docker Compose",
	} {
		if !strings.Contains(collapsedPlain, want) {
			t.Fatalf("collapsed ask_user output missing %q:\n%s", want, collapsedPlain)
		}
	}
	if strings.Contains(collapsedPlain, "1 line hidden") {
		t.Fatalf("collapsed ask_user must never hide the answer:\n%s", collapsedPlain)
	}

	// Expanded history view: shows complete question, all options with descriptions/recommended star, and answer.
	var expandedBuf bytes.Buffer
	render.RenderToolOutputWithStats(&expandedBuf, "Docker Compose", false, false, theme, "ask_user", args, false, false, nil)
	expandedPlain := style.StripAnsi(expandedBuf.String())
	for _, want := range []string{
		"Which deployment mode do you prefer?",
		"Line two explains production vs dev tradeoffs.",
		"✓ Docker Compose ★",
		"Full stack container setup",
		"○ Single binary",
		"Run directly on host",
		"⎿  ✓ Docker Compose",
	} {
		if !strings.Contains(expandedPlain, want) {
			t.Fatalf("expanded ask_user output missing %q:\n%s", want, expandedPlain)
		}
	}

	// Live post-card answer (bodyWasStreamed=true): prints compact answer without duplicating the question card.
	var liveBuf bytes.Buffer
	render.RenderToolOutputWithStats(&liveBuf, "Docker Compose", false, true, theme, "ask_user", args, true, false, nil)
	livePlain := style.StripAnsi(liveBuf.String())
	if !strings.Contains(livePlain, "⎿  ✓ Docker Compose") {
		t.Fatalf("live ask_user answer missing selection:\n%s", livePlain)
	}
	if strings.Contains(livePlain, "Which deployment mode") {
		t.Fatalf("live ask_user answer should not duplicate question right below the interactive card:\n%s", livePlain)
	}
}

func TestAskUserNonInteractiveFailedAndAliased(t *testing.T) {
	theme := style.GetTheme("plain")

	t.Run("non_interactive_skips_prompt_labels", func(t *testing.T) {
		var buf bytes.Buffer
		sr := stream.NewStreamRenderer(&buf, theme, true, true, stream.StreamOptions{})
		sr.SetInteractiveQuestions(false)

		seq := agent.NewToolStreamSequencer(sr, true)
		seq.PreviewOnly()
		seq.Feed(agent.StreamChunk{Type: "tool_name", Content: "ask_user", ToolCallIndex: 0})
		seq.Feed(agent.StreamChunk{Type: "tool_call", Content: `{"question":"Proceed?"}`, ToolCallIndex: 0})
		seq.Finish()
		sr.CompleteToolCall(0, "ask_user", `{"question":"Proceed?"}`, false)

		plain := style.StripAnsi(buf.String())
		if strings.Contains(plain, "↳ asking user…") || strings.Contains(plain, "↳ answered") {
			t.Fatalf("non-interactive ask_user must not emit asking/answered labels:\n%s", plain)
		}
		if sr.DidStreamToolBody(0) {
			t.Fatalf("expected DidStreamToolBody(0)=false when non-interactive")
		}
	})

	t.Run("failed_ask_user_not_marked_streamed", func(t *testing.T) {
		var buf bytes.Buffer
		sr := stream.NewStreamRenderer(&buf, theme, true, true, stream.StreamOptions{})
		sr.SetInteractiveQuestions(true)

		seq := agent.NewToolStreamSequencer(sr, true)
		seq.PreviewOnly()
		seq.Feed(agent.StreamChunk{Type: "tool_name", Content: "ask_user", ToolCallIndex: 0})
		seq.Feed(agent.StreamChunk{Type: "tool_call", Content: `{"question":"Proceed?"}`, ToolCallIndex: 0})
		seq.Finish()
		sr.CompleteToolCall(0, "ask_user", `{"question":"Proceed?"}`, true)

		if sr.DidStreamToolBody(0) {
			t.Fatalf("expected DidStreamToolBody(0)=false when ask_user fails")
		}
	})

	t.Run("aliased_ask_name_normalized", func(t *testing.T) {
		var buf bytes.Buffer
		sr := stream.NewStreamRenderer(&buf, theme, true, true, stream.StreamOptions{})
		sr.SetInteractiveQuestions(true)

		seq := agent.NewToolStreamSequencer(sr, true)
		seq.PreviewOnly()
		seq.SetLiveContentCallback(func(index int, toolName, path, delta string) {
			sr.ShowLiveToolContent(index, toolName, path, delta)
		})
		seq.SetOnReady(func(int, string, string) {
			sr.EndLiveToolContent()
		})
		seq.Feed(agent.StreamChunk{Type: "tool_name", Content: "ask", ToolCallIndex: 0})
		seq.Feed(agent.StreamChunk{Type: "tool_call", Content: `{"question":"Pick one"}`, ToolCallIndex: 0})
		seq.Finish()

		readyPlain := style.StripAnsi(buf.String())
		if strings.Contains(readyPlain, "ask_user") || strings.Contains(readyPlain, "asking user") {
			t.Fatalf("expected aliased 'ask' tool to omit ask_user/asking labels:\n%s", readyPlain)
		}

		sr.CompleteToolCall(0, "ask", `{"question":"Pick one"}`, false)
		donePlain := style.StripAnsi(buf.String())
		if strings.Contains(donePlain, "ask_user") || strings.Contains(donePlain, "answered") {
			t.Fatalf("expected aliased 'ask' tool to omit ask_user/answered labels:\n%s", donePlain)
		}
		if !sr.DidStreamToolBody(0) {
			t.Fatalf("expected DidStreamToolBody(0)=true for aliased 'ask'")
		}
	})
}
