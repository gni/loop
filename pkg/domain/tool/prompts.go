package tool

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"loop/pkg/domain/document"
	"loop/pkg/storage"
)

// CompressionPrompt guides conversation compaction without external prompt files.
const CompressionPrompt = `Compact this coding-agent transcript into a concise continuity summary under 3,500 chars with exact sections:
1. Goals & constraints: user requests, rules, exclusions.
2. Changes & decisions: design choices and applied edits with exact file paths and symbols.
3. Verified evidence: commands run and outcomes; mark anything unconfirmed as unverified.
4. Active state: completed vs pending work, active todo IDs, running background task IDs.
5. Next steps: smallest concrete actions to continue without repeating finished work.

Keep paths, errors, APIs, and IDs exact. Omit raw tool dumps, secrets, and long code blocks. Never claim unverified success. No preamble.

Transcript:
%s`

type PromptTemplate struct {
	Name        string
	Description string
	Content     string
	FilePath    string
}

var argPattern = regexp.MustCompile(`\$\{(\d+|ARGUMENTS|@):-([^}]*)\}|\$\{@:(\d+)(?::(\d+))?\}|\$(ARGUMENTS|@|\d+)`)

func SubstituteArgs(content string, args []string) string {
	all := strings.Join(args, " ")
	return argPattern.ReplaceAllStringFunc(content, func(m string) string {
		parts := argPattern.FindStringSubmatch(m)
		if parts[1] != "" {
			var v string
			if parts[1] == "@" || parts[1] == "ARGUMENTS" {
				v = all
			} else if n, _ := strconv.Atoi(parts[1]); n > 0 && n <= len(args) {
				v = args[n-1]
			}
			if v == "" {
				return parts[2]
			}
			return v
		}
		if parts[3] != "" {
			start := 0
			if n, _ := strconv.Atoi(parts[3]); n > 0 {
				start = n - 1
			}
			if start >= len(args) {
				return ""
			}
			slice := args[start:]
			if parts[4] != "" {
				if l, _ := strconv.Atoi(parts[4]); l >= 0 && l < len(slice) {
					slice = slice[:l]
				}
			}
			return strings.Join(slice, " ")
		}
		switch parts[5] {
		case "@", "ARGUMENTS":
			return all
		default:
			if n, _ := strconv.Atoi(parts[5]); n > 0 && n <= len(args) {
				return args[n-1]
			}
			return ""
		}
	})
}

type cachedTemplateFile struct {
	modTime  time.Time
	size     int64
	template PromptTemplate
}

type cachedTemplateDir struct {
	dirModTime time.Time
	checkedAt  time.Time
	files      map[string]cachedTemplateFile
	templates  []PromptTemplate
}

var (
	templateCacheMu sync.Mutex
	templateCache   = make(map[string]*cachedTemplateDir)
)

func LoadPromptTemplates(dir string) []PromptTemplate {
	if dir == "" {
		return nil
	}
	cleanDir := filepath.Clean(dir)
	now := time.Now()

	templateCacheMu.Lock()
	cached := templateCache[cleanDir]
	if cached != nil && now.Sub(cached.checkedAt) < 500*time.Millisecond {
		out := append([]PromptTemplate(nil), cached.templates...)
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
	var out []PromptTemplate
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
		tpl := PromptTemplate{Name: name, Description: desc, Content: body, FilePath: path}
		nextFiles[e.Name()] = cachedTemplateFile{modTime: info.ModTime(), size: info.Size(), template: tpl}
		out = append(out, tpl)
	}

	templateCacheMu.Lock()
	templateCache[cleanDir] = &cachedTemplateDir{
		dirModTime: dirInfo.ModTime(),
		checkedAt:  now,
		files:      nextFiles,
		templates:  append([]PromptTemplate(nil), out...),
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
