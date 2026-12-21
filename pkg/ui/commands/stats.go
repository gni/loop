package commands

import (
	"io"
	"slices"

	"github.com/gni/loop/pkg/agent"
	"github.com/gni/loop/pkg/db"
	"github.com/gni/loop/pkg/ui/render"
	"github.com/gni/loop/pkg/ui/style"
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
