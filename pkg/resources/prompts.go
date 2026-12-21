package resources

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gni/loop/pkg/domain/document"
	domaintool "github.com/gni/loop/pkg/domain/tool"
	"github.com/gni/loop/pkg/storage"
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
		for _, tpl := range loadPromptTemplates(dir) {
			templates[tpl.Name] = tpl
		}
	}
	return templates
}

type cachedTemplateFile struct {
	modTime  time.Time
	size     int64
	template domaintool.PromptTemplate
}

type cachedTemplateDir struct {
	checkedAt time.Time
	files     map[string]cachedTemplateFile
	templates []domaintool.PromptTemplate
}

var (
	templateCacheMu sync.Mutex
	templateCache   = make(map[string]*cachedTemplateDir)
)

func loadPromptTemplates(dir string) []domaintool.PromptTemplate {
	if dir == "" {
		return nil
	}
	cleanDir := filepath.Clean(dir)
	now := time.Now()

	templateCacheMu.Lock()
	cached := templateCache[cleanDir]
	if cached != nil && now.Sub(cached.checkedAt) < 500*time.Millisecond {
		out := slices.Clone(cached.templates)
		templateCacheMu.Unlock()
		return out
	}
	templateCacheMu.Unlock()

	dirInfo, err := os.Stat(cleanDir)
	if err != nil || !dirInfo.IsDir() {
		templateCacheMu.Lock()
		delete(templateCache, cleanDir)
		templateCacheMu.Unlock()
		return nil
	}

	evalDir, err := filepath.EvalSymlinks(cleanDir)
	if err != nil {
		return nil
	}
	entries, err := os.ReadDir(cleanDir)
	if err != nil {
		return nil
	}

	templateCacheMu.Lock()
	var prevFiles map[string]cachedTemplateFile
	if existing := templateCache[cleanDir]; existing != nil {
		prevFiles = existing.files
	}
	templateCacheMu.Unlock()

	nextFiles := make(map[string]cachedTemplateFile, len(entries))
	var out []domaintool.PromptTemplate
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		path := filepath.Join(cleanDir, e.Name())
		resolved, evalErr := filepath.EvalSymlinks(path)
		if evalErr != nil {
			continue
		}
		rel, relErr := filepath.Rel(evalDir, resolved)
		if relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		info, infoErr := os.Stat(resolved)
		if infoErr != nil || !info.Mode().IsRegular() {
			continue
		}
		if prevFiles != nil {
			if prev, ok := prevFiles[e.Name()]; ok && prev.modTime.Equal(info.ModTime()) && prev.size == info.Size() {
				nextFiles[e.Name()] = prev
				out = append(out, prev.template)
				continue
			}
		}
		raw, err := storage.ReadFile(resolved, 512<<10)
		if err != nil {
			continue
		}
		name := strings.TrimSuffix(e.Name(), ".md")
		desc, body := parseTemplateFrontmatter(string(raw))
		tpl := domaintool.PromptTemplate{Name: name, Description: desc, Content: body, FilePath: path}
		nextFiles[e.Name()] = cachedTemplateFile{modTime: info.ModTime(), size: info.Size(), template: tpl}
		out = append(out, tpl)
	}

	templateCacheMu.Lock()
	templateCache[cleanDir] = &cachedTemplateDir{
		checkedAt: now,
		files:     nextFiles,
		templates: slices.Clone(out),
	}
	templateCacheMu.Unlock()
	return out
}

func parseTemplateFrontmatter(content string) (string, string) {
	metadata, body, err := document.Frontmatter(content)
	if err != nil {
		return "", content
	}
	return metadata["description"], body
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
