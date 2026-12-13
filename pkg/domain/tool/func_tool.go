package tool

import "strings"

// FuncTool adapts a typed handler into a ToolExecutor, centralizing context
// cancellation checks and JSON argument decoding.
type FuncTool[In any] struct {
	Def      Tool
	Fallback func(*In, string)
	Run      func(ctx AgentContext, in In) (string, error)
}

func (f FuncTool[In]) Name() string     { return f.Def.Function.Name }
func (f FuncTool[In]) Definition() Tool { return f.Def }

func (f FuncTool[In]) Execute(ctx AgentContext, arguments string) (string, error) {
	if ctx != nil {
		if err := ctx.Context().Err(); err != nil {
			return "", err
		}
	}
	var in In
	if trimmed := strings.TrimSpace(arguments); trimmed != "" && trimmed != "{}" {
		var fb func(string)
		if f.Fallback != nil {
			fb = func(s string) { f.Fallback(&in, s) }
		}
		if err := ParseToolArguments(arguments, &in, fb); err != nil {
			return "", err
		}
	}
	return f.Run(ctx, in)
}
