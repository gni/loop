package repl

import (
	"os"

	"github.com/gni/loop/pkg/agent"
	"github.com/gni/loop/pkg/db"
	"github.com/gni/loop/pkg/ui"
	"github.com/gni/loop/pkg/ui/interceptor"
)

func refreshREPLStatus(
	a *agent.Agent,
	messages []db.Message,
	allowedTools []string,
	kiReader *interceptor.KeyInterceptorReader,
	isCancellation bool,
) {
	activeTasks := a.CountActiveTasks()
	pTok, cTok, estimated := interceptor.CalculateActiveTokenUsage(a, messages, allowedTools)
	latestTurnTokens := 0
	var tps float64
	if !isCancellation {
		lastOut := a.GetLatestAssistantCompletionTokens(messages)
		if !estimated {
			latestTurnTokens = lastOut
		}
		if dur := a.LastGenerationDuration(); dur > 0 && lastOut > 0 {
			tps = float64(lastOut) / dur.Seconds()
		}
	}
	statusLimit := a.GetStatusContextLimit(pTok)
	live := a.LiveSettings()
	cost, costKnown := a.CalculateSessionCost(messages)
	ui.UpdateSessionCost(cost, costKnown)
	ui.UpdateStatus(live.Model, pTok, cTok, latestTurnTokens, statusLimit, false, tps, activeTasks, live.ShowTokens, estimated)
	if isCancellation {
		ui.RefreshConsoleAfterPromptCancellation(os.Stderr, a, kiReader)
	} else {
		ui.RefreshConsoleAfterTurn(os.Stderr, a, kiReader)
	}
}
