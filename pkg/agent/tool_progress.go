package agent

import (
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gni/loop/pkg/agent/tool"
	"github.com/gni/loop/pkg/db"
	"github.com/gni/loop/pkg/ui/style"
)

// toolProgressWriter keeps live shell output and a redraw in the same critical
// section. The foreground renderer can replay an unfinished line without losing
// bytes arriving from the child process during the screen rebuild.
type toolProgressWriter struct {
	mu               sync.Mutex
	a                *Agent
	writer           io.Writer
	content          toolProgressBuffer
	streamedToScreen atomic.Bool
}

func (w *toolProgressWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.a != nil && w.a.LiveSettings().CollapseResults {
		w.content.append(p)
		return len(p), nil
	}
	n, err := w.writer.Write(p)
	if n > 0 {
		w.streamedToScreen.Store(true)
	}
	w.content.append(p[:n])
	return n, err
}

// executeToolWithProgress keeps redraw requests on the presentation goroutine
// while a tool is working. Hooks, history and result rendering remain serialized
// by the caller, and the executor still runs exactly once.
func (e *TurnEngine) executeToolWithProgress(executor tool.ToolExecutor, tc db.ToolCall, sr StreamRenderer, onLiveRepaint func()) (tool.ToolResult, error, bool) {
	a := e.agent
	ctx := executionContext(e, a)
	if a.OnStreamProgress == nil || e.policy.AgentName != "" {
		rich, err := executeToolCallPrepared(ctx, executor, tc)
		return rich, err, false
	}

	live := &toolProgressWriter{a: a, writer: a.CurrentWriter()}
	defer live.content.close()
	if tc.Function.Name == "bash" {
		if presenter, ok := sr.(interface {
			NewShellOutputWriter(io.Writer, string) io.Writer
		}); ok {
			live.writer = presenter.NewShellOutputWriter(live.writer, tc.Function.Arguments)
		}
	}
	a.stateMu.Lock()
	previousWriter := a.liveToolWriter
	a.liveToolWriter = live
	a.stateMu.Unlock()
	a.CurrentStreamMu.Lock()
	previousReplay := a.CurrentStreamReplay
	// Foreground redraws hold live.mu. Each snapshot also owns its reader so
	// asynchronous or already queued replays cannot race with writes or cleanup.
	a.CurrentStreamReplay = func(w io.Writer, collapsed bool, currentTheme style.UITheme) {
		if previousReplay != nil {
			previousReplay(w, collapsed, currentTheme)
		}
		live.streamedToScreen.Store(!collapsed)
		snapshot := live.content.snapshot()
		defer snapshot.Close()
		if snapshot.size == 0 {
			return
		}
		if snapshot.err != nil {
			fmt.Fprintln(w, "[Live output cache unavailable; retaining replay in memory.]")
		}
		if presenter, ok := sr.(interface {
			RenderShellOutputNotice(io.Writer, int, style.UITheme)
		}); collapsed && tc.Function.Name == "bash" && ok {
			presenter.RenderShellOutputNotice(w, snapshot.lines, currentTheme)
		} else if collapsed && a.UI != nil {
			data, err := io.ReadAll(io.LimitReader(snapshot.Reader, toolProgressCollapsedCap+1))
			truncated := len(data) > toolProgressCollapsedCap
			if truncated {
				data = data[:toolProgressCollapsedCap]
			}
			if err != nil {
				fmt.Fprintf(w, "[Live output replay failed: %v]\n", err)
			}
			if truncated {
				fmt.Fprintln(w, "[Live output replay truncated]")
			}
			a.UI.RenderToolOutput(w, string(data), false, true, currentTheme, tc.Function.Name, tc.Function.Arguments, false)
		} else if presenter, ok := sr.(interface {
			NewShellOutputWriter(io.Writer, string) io.Writer
		}); ok && tc.Function.Name == "bash" {
			if _, err := io.Copy(presenter.NewShellOutputWriter(w, tc.Function.Arguments), snapshot.Reader); err != nil {
				fmt.Fprintf(w, "[Live output replay failed: %v]\n", err)
			}
		} else {
			if _, err := io.Copy(w, snapshot.Reader); err != nil {
				fmt.Fprintf(w, "[Live output replay failed: %v]\n", err)
			}
		}
	}
	a.CurrentStreamMu.Unlock()
	defer func() {
		a.CurrentStreamMu.Lock()
		a.CurrentStreamReplay = previousReplay
		a.CurrentStreamMu.Unlock()
		a.stateMu.Lock()
		a.liveToolWriter = previousWriter
		a.stateMu.Unlock()
	}()

	type result struct {
		rich tool.ToolResult
		err  error
	}
	done := make(chan result, 1)
	go func() {
		rich, err := executeToolCallPrepared(ctx, executor, tc)
		done <- result{rich, err}
	}()
	refresh := time.NewTicker(33 * time.Millisecond)
	defer refresh.Stop()
	repainted := false
	for {
		select {
		case result := <-done:
			a.SetLiveBodyStreamed(live.streamedToScreen.Load())
			return result.rich, result.err, repainted
		case <-refresh.C:
			live.mu.Lock()
			if a.refreshStreamPresentation(sr) {
				repainted = true
			}
			live.mu.Unlock()
			if a.ConsumeLiveStatusDirty() && onLiveRepaint != nil {
				onLiveRepaint()
				repainted = true
			}
		}
	}
}
