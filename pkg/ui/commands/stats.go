package commands

import (
	"io"
	"slices"

	"loop/pkg/agent"
	"loop/pkg/db"
	"loop/pkg/ui/render"
	"loop/pkg/ui/style"
)

func handleStatsCommand(a *agent.Agent, messages *[]db.Message, theme *style.UITheme, w io.Writer) {
	var msgs []db.Message
	if messages != nil {
		if a != nil {
			a.MessagesMu.RLock()
		}
		msgs = slices.Clone(*messages)
		if a != nil {
			a.MessagesMu.RUnlock()
		}
	}
	render.RefreshStatsSessions()
	render.RenderStats(w, a, msgs, *theme)
}
