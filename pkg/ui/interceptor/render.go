package interceptor

import (
	"bytes"
	"io"

	"github.com/gni/loop/pkg/agent"
	"github.com/gni/loop/pkg/db"
	"github.com/gni/loop/pkg/domain/output"
)

type CRNLWriter struct {
	W io.Writer
}

func (cw CRNLWriter) Write(p []byte) (int, error) {
	var buf []byte
	for i := range p {
		if p[i] == '\n' && (i == 0 || p[i-1] != '\r') {
			buf = append(buf, '\r')
		}
		buf = append(buf, p[i])
	}
	if _, err := cw.W.Write(buf); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (cw CRNLWriter) Unwrap() io.Writer {
	return cw.W
}

// SafeShellOutputWriter shares the terminal-control filter with the Bash tool.
type SafeShellOutputWriter = output.SafeShellOutputWriter

func NewSafeShellOutputWriter(w io.Writer) *SafeShellOutputWriter {
	return output.NewSafeShellOutputWriter(w)
}

func ActiveToolAllowlist(reader *KeyInterceptorReader) []string {
	if reader == nil {
		return nil
	}
	return reader.GetAllowedTools()
}

func CalculateActiveTokenUsage(
	a *agent.Agent,
	messages []db.Message,
	allowedTools []string,
) (int, int, bool) {
	pTok, _, est := a.GetGlobalTokenUsage(messages, allowedTools)
	globalOut := a.GetSessionTotalCompletionTokens(messages)
	return pTok, globalOut, est
}

func StylePrompt(p []byte, prefix string, styledPrefix string) []byte {
	for _, lead := range []string{"", "\r", "\r\x1b[K", "\r\x1b[2K"} {
		full := []byte(lead + prefix)
		if bytes.HasPrefix(p, full) {
			return append([]byte(lead+styledPrefix), p[len(full):]...)
		}
	}
	return p
}

func (ki *KeyInterceptorReader) RedrawTypeAhead() {
	if ki.OnRedrawTypeAhead != nil {
		ki.OnRedrawTypeAhead()
	}
}
