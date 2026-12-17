package commands

import (
	"io"

	"loop/pkg/agent"
	"loop/pkg/db"
	"loop/pkg/ui/render"
	"loop/pkg/ui/style"
)

func handleStatsCommand(a *agent.Agent, messages *[]db.Message, theme *style.UITheme, w io.Writer) {
	var msgs []db.Message
	if messages != nil {
		msgs = *messages
	}
	render.RenderStats(w, a, msgs, *theme)
}
