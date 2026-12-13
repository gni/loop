package ui

import (
	"loop/pkg/agent"
	"loop/pkg/db"
	"loop/pkg/ui/interceptor"
)

type keyInterceptorReader = interceptor.KeyInterceptorReader
type crnlWriter = interceptor.CRNLWriter

func calculateActiveTokenUsage(a *agent.Agent, messages []db.Message, allowedTools []string) (int, int, bool) {
	return interceptor.CalculateActiveTokenUsage(a, messages, allowedTools)
}

func activeToolAllowlist(reader *keyInterceptorReader) []string {
	return interceptor.ActiveToolAllowlist(reader)
}
