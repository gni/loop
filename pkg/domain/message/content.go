package message

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"strings"
)

const (
	ManualSlashCommandPrefix  = "[user manually executed slash command:"
	OmittedContextPlaceholder = "[earlier conversation context omitted]"
	OriginalTaskPrefix        = "[Original task; later user instructions take precedence]\n"
)

// IsManualSlashCommand reports whether the message records a user-run slash command.
func (m Message) IsManualSlashCommand() bool {
	return strings.HasPrefix(strings.TrimSpace(m.Content), ManualSlashCommandPrefix)
}

// TrimOriginalTaskPrefix removes the pinned original-task header if present.
func TrimOriginalTaskPrefix(content string) string {
	return strings.TrimPrefix(content, OriginalTaskPrefix)
}

type ContentBlock struct {
	Type       string `json:"type"`
	Text       string `json:"text,omitempty"`
	Data       string `json:"data,omitempty"`
	MimeType   string `json:"mime_type,omitempty"`
	URL        string `json:"url,omitempty"`
	Signature  string `json:"signature,omitempty"`
	ToolCallID string `json:"tool_call_id,omitempty"`
}

// AttachmentFromBytes uses the same content detection for explicit attachments
// and the file reader, without rereading or decoding an image a second time.
func AttachmentFromBytes(data []byte) (ContentBlock, error) {
	mime := http.DetectContentType(data)
	switch mime {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		return ContentBlock{Type: "image", Data: base64.StdEncoding.EncodeToString(data), MimeType: mime}, nil
	}
	if strings.Contains(string(data), "\x00") {
		return ContentBlock{}, fmt.Errorf("unsupported binary attachment type %s", mime)
	}
	return ContentBlock{Type: "text", Text: strings.ToValidUTF8(string(data), "�")}, nil
}

// HasRenderableBlocks reports whether the message holds text or image blocks
// suitable for chat-completions wire content arrays.
func (m Message) HasRenderableBlocks() bool {
	for _, block := range m.ContentBlocks {
		if block.Type == "text" || block.Type == "image" {
			return true
		}
	}
	return false
}

func (m Message) ChatContent() any {
	if !m.HasRenderableBlocks() {
		return m.Content
	}
	parts := make([]map[string]any, 0, len(m.ContentBlocks)+1)
	if m.Content != "" {
		parts = append(parts, map[string]any{"type": "text", "text": m.Content})
	}
	for _, block := range m.ContentBlocks {
		switch block.Type {
		case "text":
			parts = append(parts, map[string]any{"type": "text", "text": block.Text})
		case "image":
			url := block.URL
			if url == "" {
				url = "data:" + block.MimeType + ";base64," + block.Data
			}
			parts = append(parts, map[string]any{"type": "image_url", "image_url": map[string]string{"url": url}})
		}
	}
	return parts
}

// HasConversationContent excludes internal context and unsent/blank messages.
// Attachments and tool calls count even when there is no plain text.
func (m Message) HasConversationContent() bool {
	return m.Role != "" && !m.IsInternalContext() &&
		!m.IsManualSlashCommand() &&
		(strings.TrimSpace(m.Content) != "" || len(m.ContentBlocks) > 0 || len(m.ToolCalls) > 0)
}
