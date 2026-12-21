package agent

import (
	"fmt"
	"strings"

	"github.com/gni/loop/pkg/domain/message"
)

const (
	maxStagedAttachments     = 32
	maxStagedAttachmentBytes = 20 << 20
)

// StagedAttachment holds a validated file or image queued via /attach for the next prompt.
type StagedAttachment struct {
	Path  string
	Size  int
	Block message.ContentBlock
}

// StageAttachment queues a file or image for the next user prompt, replacing any
// prior entry for the same canonical path while enforcing shared file and byte caps.
func (a *Agent) StageAttachment(att StagedAttachment) error {
	if a == nil {
		return fmt.Errorf("agent is unavailable")
	}
	a.stateMu.Lock()
	defer a.stateMu.Unlock()

	totalBytes := 0
	replaceIdx := -1
	for i, existing := range a.stagedAttachments {
		if existing.Path == att.Path {
			replaceIdx = i
			continue
		}
		totalBytes += existing.Size
	}
	if replaceIdx < 0 && len(a.stagedAttachments) >= maxStagedAttachments {
		return fmt.Errorf("cannot stage more than %d attachments", maxStagedAttachments)
	}
	if att.Size < 0 || totalBytes+att.Size > maxStagedAttachmentBytes {
		return fmt.Errorf("staged attachments exceed shared 20 MiB limit")
	}
	if replaceIdx >= 0 {
		a.stagedAttachments[replaceIdx] = att
		return nil
	}
	a.stagedAttachments = append(a.stagedAttachments, att)
	return nil
}

// StagedAttachments returns a snapshot of attachments queued for the next prompt.
func (a *Agent) StagedAttachments() []StagedAttachment {
	if a == nil {
		return nil
	}
	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	if len(a.stagedAttachments) == 0 {
		return nil
	}
	out := make([]StagedAttachment, len(a.stagedAttachments))
	copy(out, a.stagedAttachments)
	return out
}

// HasStagedAttachments reports whether any attachments are queued for the next turn.
func (a *Agent) HasStagedAttachments() bool {
	if a == nil {
		return false
	}
	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	return len(a.stagedAttachments) > 0
}

// ClearStagedAttachments removes all queued attachments and returns how many were cleared.
func (a *Agent) ClearStagedAttachments() int {
	if a == nil {
		return 0
	}
	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	count := len(a.stagedAttachments)
	a.stagedAttachments = nil
	return count
}

// TakeStagedAttachments returns and clears all staged attachments for prompt submission.
func (a *Agent) TakeStagedAttachments() []StagedAttachment {
	if a == nil {
		return nil
	}
	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	if len(a.stagedAttachments) == 0 {
		return nil
	}
	out := a.stagedAttachments
	a.stagedAttachments = nil
	return out
}

// FormatStagedAttachments renders staged text files as <file> blocks and collects image blocks.
func FormatStagedAttachments(attachments []StagedAttachment) (string, []message.ContentBlock) {
	var text strings.Builder
	var blocks []message.ContentBlock
	for _, att := range attachments {
		if att.Block.Type == "text" {
			fmt.Fprintf(&text, "\n\n<file path=%q>\n%s\n</file>", att.Path, att.Block.Text)
		} else {
			blocks = append(blocks, att.Block)
		}
	}
	return text.String(), blocks
}

// ProviderVisionSupport reports probed vision capability if known for the active provider.
func (a *Agent) ProviderVisionSupport() (supported bool, known bool) {
	if a == nil {
		return false, false
	}
	a.LLMProviderMu.RLock()
	provider := a.LLMProvider
	a.LLMProviderMu.RUnlock()
	if p, ok := provider.(interface{ ProbedVisionSupport() (bool, bool) }); ok {
		return p.ProbedVisionSupport()
	}
	return false, false
}
