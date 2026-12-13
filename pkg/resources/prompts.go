package resources

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	domaintool "loop/pkg/domain/tool"
)

type attachmentSourceKey struct{}

type attachmentSource struct{ prompt, source string }

type preExpandedPromptKey struct{}

// WithAttachmentSource separates explicit input syntax from clipboard text.
// Its scope is one prompt, not subsequent steering or followups.
func WithAttachmentSource(ctx context.Context, prompt, source string) context.Context {
	return context.WithValue(ctx, attachmentSourceKey{}, attachmentSource{prompt, source})
}

func AttachmentSource(ctx context.Context, prompt string) (string, bool) {
	if ctx == nil {
		return prompt, false
	}
	input, ok := ctx.Value(attachmentSourceKey{}).(attachmentSource)
	if !ok || input.prompt != prompt {
		return prompt, false
	}
	return input.source, true
}

// WithPreExpandedPrompt marks a prompt whose leading template command has already
// been expanded once by the interactive caller, preventing secondary injection.
func WithPreExpandedPrompt(ctx context.Context, prompt string) context.Context {
	return context.WithValue(ctx, preExpandedPromptKey{}, prompt)
}

func IsPreExpandedPrompt(ctx context.Context, prompt string) bool {
	val, ok := ctx.Value(preExpandedPromptKey{}).(string)
	return ok && val == prompt
}

func PromptDirectories(agentDir, workspace string, trusted bool, additional []string) []string {
	directories := []string{filepath.Join(agentDir, "prompts")}
	if trusted {
		directories = append(directories, filepath.Join(workspace, ".loop", "prompts"))
	}
	return append(directories, additional...)
}

// PromptTemplates resolves overrides in load order. Completion and expansion
// both use the metadata and body of the last matching template.
func PromptTemplates(directories []string) map[string]domaintool.PromptTemplate {
	templates := make(map[string]domaintool.PromptTemplate)
	for _, dir := range directories {
		for _, tpl := range domaintool.LoadPromptTemplates(dir) {
			templates[tpl.Name] = tpl
		}
	}
	return templates
}

func ExpandTemplate(name, args string, directories []string) (string, bool) {
	tpl, ok := PromptTemplates(directories)[name]
	if !ok {
		return "", false
	}
	return domaintool.SubstituteArgs(tpl.Content, domaintool.ParseCommandArgs(args)), true
}

func ExpandPrompt(input string, directories []string) (string, error) {
	if !strings.HasPrefix(input, "/") {
		return input, nil
	}
	name, args, _ := strings.Cut(input[1:], " ")
	if expanded, ok := ExpandTemplate(name, args, directories); ok {
		return expanded, nil
	}
	return input, nil
}

func AgentDirectory(configPath string) string {
	if configPath != "" {
		return filepath.Dir(configPath)
	}
	if dir := os.Getenv("LOOP_AGENT_DIR"); dir != "" {
		return dir
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".loop")
}
