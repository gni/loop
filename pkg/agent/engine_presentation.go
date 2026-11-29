package agent

import (
	"bytes"
	"fmt"
	"io"
	"loop/pkg/domain/evidence"
	"loop/pkg/domain/task"
	"loop/pkg/ui/style"
)

type EngineRenderer interface {
	ToolHeader(w io.Writer, theme style.UITheme, toolName, args string)
	ToolOutput(w io.Writer, theme style.UITheme, output string, isError bool, toolName, args string, bodyStreamed bool)
}

type StatsEngineRenderer interface {
	ToolOutputWithStats(w io.Writer, theme style.UITheme, output string, isError bool, toolName, args string, bodyStreamed bool, lineChanges *evidence.LineChanges)
}

func renderToolOutput(render EngineRenderer, w io.Writer, theme style.UITheme, output string, isError bool, toolName, args string, bodyStreamed bool, lineChanges *evidence.LineChanges) {
	if statsRender, ok := render.(StatsEngineRenderer); ok {
		statsRender.ToolOutputWithStats(w, theme, output, isError, toolName, args, bodyStreamed, lineChanges)
		return
	}
	render.ToolOutput(w, theme, output, isError, toolName, args, bodyStreamed)
}

type mainRenderer struct{ a *Agent }

func (r *mainRenderer) ToolHeader(w io.Writer, theme style.UITheme, toolName, args string) {
	if r.a != nil && r.a.UI != nil {
		r.a.UI.RenderToolHeader(w, theme, toolName, args)
	} else {
		fmt.Fprintf(w, "tool call: %s %s\n", toolName, args)
	}
}

func (r *mainRenderer) ToolOutput(w io.Writer, theme style.UITheme, output string, isError bool, toolName, args string, bodyStreamed bool) {
	r.ToolOutputWithStats(w, theme, output, isError, toolName, args, bodyStreamed, nil)
}

func (r *mainRenderer) ToolOutputWithStats(w io.Writer, theme style.UITheme, output string, isError bool, toolName, args string, bodyStreamed bool, lineChanges *evidence.LineChanges) {
	if toolName == "task_state" && !isError && !task.ShowProgressNotice(output, args) {
		return
	}
	if r.a != nil && r.a.UI != nil {
		collapse := r.a.LiveSettings().CollapseResults
		var rendered bytes.Buffer
		if statsUI, ok := r.a.UI.(ToolOutputStatsPresenter); ok {
			statsUI.RenderToolOutputWithStats(&rendered, output, isError, collapse, theme, toolName, args, bodyStreamed, lineChanges)
		} else {
			r.a.UI.RenderToolOutput(&rendered, output, isError, collapse, theme, toolName, args, bodyStreamed)
		}
		if rendered.Len() == 0 {
			return
		}
		if counter, ok := w.(*NewlineCounterWriter); ok {
			counter.EnsureNewline()
		}
		_, _ = rendered.WriteTo(w)
	} else if !bodyStreamed {
		fmt.Fprintln(w, output)
	}
}

func NewMainRenderer(a *Agent) EngineRenderer { return &mainRenderer{a: a} }
