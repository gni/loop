package agent

import (
	"strings"

	"github.com/gni/loop/pkg/domain/output"
	"github.com/gni/loop/pkg/ui/style"
)

// CompressionSummaryPreview limits the terminal output without changing the
// summary stored in session history or sent to the model.
func CompressionSummaryPreview(summary string) string {
	summary = style.SanitizeTerminalText(strings.TrimSpace(summary))
	const maxPreviewBytes = 4096
	if len(summary) <= maxPreviewBytes {
		return summary
	}
	return output.UTF8Prefix(summary, maxPreviewBytes) +
		"\n[Preview shortened. The complete summary remains in session history.]"
}
