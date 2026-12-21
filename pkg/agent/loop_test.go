package agent

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/gni/loop/pkg/db"
	"github.com/gni/loop/pkg/ui/style"
)

type singleReplyProvider struct{}

func (singleReplyProvider) CheckThinkingSupport(context.Context) bool { return false }
func (singleReplyProvider) StreamChatCompletions(context.Context, []db.Message, []Tool, chan<- StreamChunk) (*db.Message, error) {
	return &db.Message{Role: "assistant", Content: "Done."}, nil
}

func TestAgentEndFailureUsesOperationContext(t *testing.T) {
	for _, want := range []RunStatus{RunFailed, RunCancelled} {
		t.Run(string(want), func(t *testing.T) {
			a := testAgent(t)
			a.LLMProvider = singleReplyProvider{}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			a.EventSink = func(event Event) error {
				if event.Type == "agent_end" {
					if want == RunCancelled {
						cancel()
					}
					return context.DeadlineExceeded
				}
				return nil
			}
			var history []db.Message
			result, err := a.RunAgentLoop(ctx, io.Discard, &history, "Say done", nil, style.GetTheme("plain"), true, "")
			if !errors.Is(err, context.DeadlineExceeded) || result.Status != want || result.Text != "Done." {
				t.Fatalf("got status %q, text %q, error %v", result.Status, result.Text, err)
			}
		})
	}
}

func TestToolStreamProgressTracksChunkToolAndIgnoresFinishAndReplay(t *testing.T) {
	sr := &FallbackStreamRenderer{w: io.Discard}
	seq := newToolStreamSequencer(sr, true)
	seq.DeferFollowingCalls()
	seq.PreviewOnly()
	seq.SetLiveContentCallback(func(int, string, string, string) {})

	var reported []string
	seq.SetProgressCallback(func(index int, name, _ string, _ int) {
		fields := strings.Fields(name)
		if len(fields) == 0 {
			return
		}
		reported = append(reported, fields[0])
	})

	// Stream grep (call 0) then bash (call 1).
	seq.Feed(StreamChunk{Type: "tool_name", Content: "grep", ToolCallIndex: 0})
	seq.Feed(StreamChunk{Type: "tool_call", Content: `{"pattern":"foo"}`, ToolCallIndex: 0})
	seq.Feed(StreamChunk{Type: "tool_name", Content: "bash", ToolCallIndex: 1})
	seq.Feed(StreamChunk{Type: "tool_call", Content: `{"command":"echo hi"}`, ToolCallIndex: 1})

	wantStream := []string{"grep", "grep", "bash", "bash"}
	if !slices.Equal(reported, wantStream) {
		t.Fatalf("streaming progress sequence = %v, want %v (must not revert to grep on bash chunks)", reported, wantStream)
	}

	// Finish and execution-time Replay must never re-emit stale streaming progress.
	seq.Finish()
	seq.Replay(1)
	if !slices.Equal(reported, wantStream) {
		t.Fatalf("Finish/Replay emitted stale progress: got %v, want %v", reported, wantStream)
	}
}

func TestFormatRunningToolsLabel(t *testing.T) {
	planFor := func(name string) callPlan {
		return callPlan{call: db.ToolCall{Function: db.ToolFunction{Name: name}}}
	}
	cases := []struct {
		name      string
		plans     []callPlan
		completed []bool
		want      string
	}{
		{
			name:  "single_bash",
			plans: []callPlan{planFor("bash")},
			want:  "running bash",
		},
		{
			name:  "parallel_grep_and_bash_both_active",
			plans: []callPlan{planFor("grep"), planFor("bash")},
			want:  "running grep, bash",
		},
		{
			name:      "parallel_grep_done_only_bash_left",
			plans:     []callPlan{planFor("grep"), planFor("bash")},
			completed: []bool{true, false},
			want:      "running bash",
		},
		{
			name:  "multiple_same_tool",
			plans: []callPlan{planFor("read"), planFor("read"), planFor("read")},
			want:  "running read (3)",
		},
		{
			name:  "many_distinct_tools",
			plans: []callPlan{planFor("read"), planFor("grep"), planFor("bash"), planFor("find_files")},
			want:  "running read, grep +2",
		},
		{
			name: "skips_unexecuted_plans",
			plans: []callPlan{
				{call: db.ToolCall{Function: db.ToolFunction{Name: "grep"}}, skipped: true},
				planFor("bash"),
			},
			want: "running bash",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := formatRunningToolsLabel(tc.plans, tc.completed); got != tc.want {
				t.Fatalf("formatRunningToolsLabel() = %q, want %q", got, tc.want)
			}
		})
	}
}

type recordingEngineLoader struct {
	mu      sync.Mutex
	labels  []string
	cleared int
}

func (l *recordingEngineLoader) Pause()     {}
func (l *recordingEngineLoader) Resume()    {}
func (l *recordingEngineLoader) Feed()      {}
func (l *recordingEngineLoader) PauseDots() {}
func (l *recordingEngineLoader) ShowDots() {
	l.mu.Lock()
	l.cleared++
	l.mu.Unlock()
}
func (l *recordingEngineLoader) SetStatusLabel(label string) {
	l.mu.Lock()
	l.labels = append(l.labels, label)
	l.mu.Unlock()
}

func TestExecuteToolCallsUpdatesLoaderStatusLabelForBash(t *testing.T) {
	a := testAgent(t)
	a.Config.AutoApprove = true
	engine := NewTurnEngine(a, EnginePolicy{Config: a.Config, AllowApproval: false})
	var history []db.Message
	sink := NewAgentSink(a, &history, "")
	loader := &recordingEngineLoader{}

	msg := &db.Message{
		Role: "assistant",
		ToolCalls: []db.ToolCall{{
			ID:       "call-bash-1",
			Type:     "function",
			Function: db.ToolFunction{Name: "bash", Arguments: `{"command":"echo ok"}`},
		}},
	}
	halted, aborted := engine.ExecuteToolCalls(
		t.Context(),
		msg,
		sink,
		&FallbackStreamRenderer{w: io.Discard},
		loader,
		io.Discard,
		style.GetTheme("plain"),
		NewMainRenderer(a),
		nil,
	)
	if halted || aborted {
		t.Fatalf("ExecuteToolCalls halted=%v aborted=%v", halted, aborted)
	}
	if !slices.Contains(loader.labels, "running bash") {
		t.Fatalf("expected loader to display %q during bash execution, got labels %v", "running bash", loader.labels)
	}
	if loader.cleared == 0 {
		t.Fatal("expected loader label to be cleared via ShowDots after tool execution")
	}
}
