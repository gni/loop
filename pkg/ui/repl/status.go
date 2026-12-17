package repl

import (
	"os"

	"loop/pkg/agent"
	"loop/pkg/db"
	"loop/pkg/ui"
	"loop/pkg/ui/interceptor"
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
		latestTurnTokens = a.GetLatestAssistantCompletionTokens(messages)
		if dur := a.LastGenerationDuration(); dur > 0 && latestTurnTokens > 0 {
			tps = float64(latestTurnTokens) / dur.Seconds()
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
