package search

import (
	"bufio"
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	filetool "github.com/gni/loop/pkg/agent/tool/file"
	"github.com/gni/loop/pkg/domain/ignore"
	"github.com/gni/loop/pkg/storage"
)

// RelSlashPath resolves targetPath relative to workspaceRoot and normalizes separators to forward slashes.
func RelSlashPath(workspaceRoot, targetPath string) string {
	rel, err := filepath.Rel(workspaceRoot, targetPath)
	if err != nil {
		rel = targetPath
	}
	return filepath.ToSlash(rel)
}

// ShouldSkipWalkEntry evaluates directory and file ignore policies during filepath.WalkDir.
func ShouldSkipWalkEntry(path string, d fs.DirEntry, workspaceRoot string, gitIgnorePatterns []string) (bool, error) {
	name := d.Name()
	if d.IsDir() {
		if filepath.Clean(path) == filepath.Clean(workspaceRoot) {
			return true, nil
		}
		if IsIgnoredDirName(name) || HasIgnoredComponentIn(path, workspaceRoot) || IsIgnoredByGitEntry(path, workspaceRoot, gitIgnorePatterns, true) {
			return true, filepath.SkipDir
		}
		return true, nil
	}
	if IsIgnoredFileName(name) || IsIgnoredByGitEntry(path, workspaceRoot, gitIgnorePatterns, false) {
		return true, nil
	}
	return false, nil
}

// IsIgnoredDirName checks if directory name belongs to common build, cache, or VCS
// directories. The name set lives in pkg/domain/ignore; the search policy also treats
// any hidden directory as ignored.
func IsIgnoredDirName(name string) bool {
	return ignore.IsDirName(name, true)
}

// HasIgnoredComponentIn checks ignored directory components within path, relative to
// root. Segments that belong to the workspace root itself are never treated as ignored,
// so a workspace living inside a hidden directory (e.g. a temp dir under .gotmp) is still
// searched.
func HasIgnoredComponentIn(path, root string) bool {
	return ignore.HasComponent(path, root, true)
}

// IsIgnoredFileName returns true if the file extension or basename indicates a binary, image, lock, or cache file.
func IsIgnoredFileName(name string) bool {
	low := strings.ToLower(name)
	ext := filepath.Ext(low)
	switch ext {
	case ".exe", ".dll", ".so", ".dylib", ".bin", ".iso", ".zip", ".tar", ".gz",
		".7z", ".png", ".jpg", ".jpeg", ".gif", ".ico", ".webp", ".pdf", ".lock",
		".pyc", ".pyo", ".wasm", ".sqlite", ".db", ".woff", ".woff2", ".ttf":
		return true
	}
	return low == ".ds_store" || low == "thumbs.db"
}

const maxGitIgnoreCacheEntries = 64

type cachedGitIgnore struct {
	stamp    storage.FileStamp
	patterns []string
	compiled *compiledGitIgnore
}

var (
	gitIgnoreCacheMu    sync.Mutex
	gitIgnoreCache      = make(map[string]cachedGitIgnore)
	gitIgnoreCacheOrder []string
)

func loadCachedGitIgnore(workspaceRoot string) cachedGitIgnore {
	cleanRoot := filepath.Clean(workspaceRoot)
	gitIgnorePath := filepath.Join(cleanRoot, ".gitignore")
	info, err := os.Stat(gitIgnorePath)
	if err != nil {
		gitIgnoreCacheMu.Lock()
		delete(gitIgnoreCache, cleanRoot)
		gitIgnoreCacheMu.Unlock()
		return cachedGitIgnore{compiled: compileGitIgnore(cleanRoot, nil)}
	}

	gitIgnoreCacheMu.Lock()
	if entry, ok := gitIgnoreCache[cleanRoot]; ok && entry.stamp.Matches(info) {
		gitIgnoreCacheMu.Unlock()
		return entry
	}
	gitIgnoreCacheMu.Unlock()

	data, err := storage.ReadFile(gitIgnorePath, 1<<20)
	if err != nil {
		return cachedGitIgnore{compiled: compileGitIgnore(cleanRoot, nil)}
	}

	var patterns []string
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		patterns = append(patterns, line)
	}
	entry := cachedGitIgnore{
		stamp:    storage.NewFileStamp(info),
		patterns: patterns,
		compiled: compileGitIgnore(cleanRoot, patterns),
	}

	gitIgnoreCacheMu.Lock()
	storage.PutBounded(gitIgnoreCache, &gitIgnoreCacheOrder, maxGitIgnoreCacheEntries, cleanRoot, entry)
	gitIgnoreCacheMu.Unlock()
	return entry
}

func loadCompiledGitIgnore(workspaceRoot string) *compiledGitIgnore {
	return loadCachedGitIgnore(workspaceRoot).compiled
}

// LoadGitIgnore reads and parses .gitignore from workspace root, cached by file stamp.
func LoadGitIgnore(workspaceRoot string) []string {
	return slices.Clone(loadCachedGitIgnore(workspaceRoot).patterns)
}

// expandBracePatterns expands {a,b,c} brace groups iteratively, capped to avoid
// combinatorial blowup on crafted patterns.
func expandBracePatterns(pattern string) []string {
	const maxBraceExpansions = 64
	current := []string{pattern}
	for {
		expandedAny := false
		var next []string
		for _, item := range current {
			openIdx := strings.IndexByte(item, '{')
			if openIdx < 0 {
				next = append(next, item)
				continue
			}
			closeIdx := strings.IndexByte(item[openIdx:], '}')
			if closeIdx < 0 {
				next = append(next, item)
				continue
			}
			closeIdx += openIdx
			prefix := item[:openIdx]
			suffix := item[closeIdx+1:]
			parts := strings.Split(item[openIdx+1:closeIdx], ",")
			if len(next)+len(parts) > maxBraceExpansions {
				next = append(next, item)
				continue
			}
			expandedAny = true
			for _, part := range parts {
				next = append(next, prefix+strings.TrimSpace(part)+suffix)
			}
		}
		current = next
		if !expandedAny || len(current) >= maxBraceExpansions {
			break
		}
	}
	return current
}

// Track reachable path positions iteratively. Repeated ** segments must not
// cause exponential backtracking on an otherwise ordinary nonmatching path.
func matchPathSegments(pattern, path []string) bool {
	current := make([]bool, len(path)+1)
	next := make([]bool, len(path)+1)
	current[0] = true
	for _, segment := range pattern {
		clear(next)
		if segment == "**" {
			next[0] = current[0]
			for index := 1; index <= len(path); index++ {
				next[index] = current[index] || next[index-1]
			}
		} else {
			for index, name := range path {
				if current[index] {
					matched, err := filepath.Match(segment, name)
					next[index+1] = err == nil && matched
				}
			}
		}
		current, next = next, current
	}
	return current[len(path)]
}

type compiledGlobCandidate struct {
	simple        string
	patSegs       []string
	anyPrefixSegs []string
}

type compiledGlob struct {
	candidates []compiledGlobCandidate
}

func compileGlob(pattern string) compiledGlob {
	normPat := strings.ToLower(strings.TrimSpace(filepath.ToSlash(pattern)))
	normPat = strings.TrimPrefix(normPat, "./")
	if normPat == "" {
		return compiledGlob{}
	}
	expanded := expandBracePatterns(normPat)
	out := compiledGlob{candidates: make([]compiledGlobCandidate, 0, len(expanded))}
	for _, candidate := range expanded {
		if candidate == "" {
			continue
		}
		if !strings.Contains(candidate, "/") {
			out.candidates = append(out.candidates, compiledGlobCandidate{simple: candidate})
			continue
		}
		patSegs := strings.Split(strings.TrimPrefix(candidate, "/"), "/")
		c := compiledGlobCandidate{patSegs: patSegs}
		if !strings.HasPrefix(candidate, "**/") && !strings.HasPrefix(candidate, "/") {
			c.anyPrefixSegs = append([]string{"**"}, patSegs...)
		}
		out.candidates = append(out.candidates, c)
	}
	return out
}

func (g compiledGlob) matchLower(lowerRel, lowerBase string, relSegs []string) bool {
	if len(g.candidates) == 0 {
		return false
	}
	for _, c := range g.candidates {
		if c.simple != "" {
			if matched, _ := filepath.Match(c.simple, lowerBase); matched {
				return true
			}
			if matched, _ := filepath.Match(c.simple, lowerRel); matched {
				return true
			}
			continue
		}
		if relSegs == nil {
			relSegs = strings.Split(lowerRel, "/")
		}
		if matchPathSegments(c.patSegs, relSegs) {
			return true
		}
		if len(c.anyPrefixSegs) > 0 && matchPathSegments(c.anyPrefixSegs, relSegs) {
			return true
		}
	}
	return false
}

func (g compiledGlob) Match(relPath, baseName string) bool {
	if len(g.candidates) == 0 {
		return false
	}
	lowerRel := strings.ToLower(strings.TrimPrefix(filepath.ToSlash(relPath), "./"))
	lowerBase := strings.ToLower(baseName)
	if lowerBase == "" && lowerRel != "" {
		lowerBase = filepath.Base(lowerRel)
	}
	return g.matchLower(lowerRel, lowerBase, nil)
}

// MatchGlob matches a case-insensitive glob pattern (supporting **, path segments, and {a,b} braces)
// against a workspace-relative slash path and file base name.
func MatchGlob(pattern, relPath, baseName string) bool {
	return compileGlob(pattern).Match(relPath, baseName)
}

type compiledGitIgnoreRule struct {
	negated     bool
	rooted      bool
	isDirOnly   bool
	simpleDir   string
	patSegs     []string
	anyPrefix   []string
	globMatcher compiledGlob
}

type compiledGitIgnore struct {
	workspaceRoot string
	cleanRoot     string
	rules         []compiledGitIgnoreRule
}

func compileGitIgnore(workspaceRoot string, patterns []string) *compiledGitIgnore {
	g := &compiledGitIgnore{
		workspaceRoot: workspaceRoot,
		cleanRoot:     filepath.Clean(workspaceRoot),
	}
	if len(patterns) == 0 {
		return g
	}
	rules := make([]compiledGitIgnoreRule, 0, len(patterns))
	for _, rawPat := range patterns {
		pat := strings.TrimSpace(rawPat)
		if pat == "" || strings.HasPrefix(pat, "#") {
			continue
		}
		negated := strings.HasPrefix(pat, "!")
		if negated {
			pat = strings.TrimSpace(pat[1:])
			if pat == "" {
				continue
			}
		}
		rooted := strings.HasPrefix(pat, "/")
		pat = strings.TrimPrefix(pat, "/")
		isDirOnly := strings.HasSuffix(pat, "/")
		cleanPat := strings.TrimSuffix(pat, "/")
		if cleanPat == "" {
			continue
		}
		rule := compiledGitIgnoreRule{
			negated:   negated,
			rooted:    rooted,
			isDirOnly: isDirOnly,
		}
		if isDirOnly {
			lowerPat := strings.ToLower(cleanPat)
			if rooted {
				rule.patSegs = strings.Split(lowerPat, "/")
			} else if !strings.Contains(lowerPat, "/") {
				rule.simpleDir = lowerPat
			} else {
				rule.patSegs = strings.Split(lowerPat, "/")
				rule.anyPrefix = append([]string{"**"}, rule.patSegs...)
			}
		} else if rooted {
			rule.patSegs = strings.Split(strings.ToLower(cleanPat), "/")
		} else {
			rule.globMatcher = compileGlob(cleanPat)
		}
		rules = append(rules, rule)
	}
	g.rules = rules
	return g
}

func (g *compiledGitIgnore) isIgnored(path string, isDir bool) bool {
	if g == nil || len(g.rules) == 0 {
		return false
	}
	rel, err := filepath.Rel(g.workspaceRoot, path)
	if err != nil {
		return false
	}
	rel = filepath.ToSlash(rel)
	if rel == "." || rel == "" {
		return false
	}
	lowerRel := strings.ToLower(strings.TrimPrefix(rel, "./"))
	lowerBase := filepath.Base(lowerRel)
	lowerRelSegs := strings.Split(lowerRel, "/")
	maxDirDepth := len(lowerRelSegs) - 1
	if isDir {
		maxDirDepth = len(lowerRelSegs)
	}

	ignored := false
	for _, rule := range g.rules {
		matched := false
		if rule.isDirOnly {
			if maxDirDepth > 0 {
				if rule.rooted {
					for depth := 1; depth <= maxDirDepth; depth++ {
						if matchPathSegments(rule.patSegs, lowerRelSegs[:depth]) {
							matched = true
							break
						}
					}
				} else if rule.simpleDir != "" {
					for depth := 0; depth < maxDirDepth; depth++ {
						if ok, _ := filepath.Match(rule.simpleDir, lowerRelSegs[depth]); ok {
							matched = true
							break
						}
					}
				} else {
					for depth := 1; depth <= maxDirDepth; depth++ {
						prefixSegs := lowerRelSegs[:depth]
						if matchPathSegments(rule.patSegs, prefixSegs) || matchPathSegments(rule.anyPrefix, prefixSegs) {
							matched = true
							break
						}
					}
				}
			}
		} else if rule.rooted {
			matched = matchPathSegments(rule.patSegs, lowerRelSegs)
		} else {
			matched = rule.globMatcher.matchLower(lowerRel, lowerBase, lowerRelSegs)
		}

		if matched {
			ignored = !rule.negated
		}
	}
	return ignored
}

// isNestedSkippedDir lists VCS and nested dependency directories that should
// still be pruned when explicitly inspecting a dependency or generated folder.
func isNestedSkippedDir(name string) bool {
	switch strings.ToLower(name) {
	case ".git", ".hg", ".svn", "node_modules", "__pycache__":
		return true
	}
	return false
}

// isExplicitIgnoredRoot reports whether the caller intentionally targeted a
// path inside an ignored or gitignored directory.
func (g *compiledGitIgnore) isExplicitIgnoredRoot(searchRoot string, isDir bool) bool {
	return HasIgnoredComponentIn(searchRoot, g.workspaceRoot) || g.isIgnored(searchRoot, isDir)
}

func (g *compiledGitIgnore) shouldHideEntry(searchRoot string, explicitIgnored bool, path string, isDir bool, name string) bool {
	if isDir {
		if explicitIgnored {
			return isNestedSkippedDir(name)
		}
		return IsIgnoredDirName(name) || HasIgnoredComponentIn(path, searchRoot) || g.isIgnored(path, true)
	}
	if IsIgnoredFileName(name) {
		return true
	}
	return !explicitIgnored && g.isIgnored(path, false)
}

func (g *compiledGitIgnore) shouldSkipWalkEntry(searchRoot string, explicitIgnored bool, path string, d fs.DirEntry) (bool, error) {
	name := d.Name()
	if d.IsDir() {
		cleanPath := filepath.Clean(path)
		if cleanPath == filepath.Clean(searchRoot) || cleanPath == g.cleanRoot {
			return true, nil
		}
		if g.shouldHideEntry(searchRoot, explicitIgnored, path, true, name) {
			return true, filepath.SkipDir
		}
		return true, nil
	}
	return g.shouldHideEntry(searchRoot, explicitIgnored, path, false, name), nil
}

// IsIgnoredByGit checks if path matches any gitignore patterns, respecting negation rules.
func IsIgnoredByGit(path string, workspaceRoot string, patterns []string) bool {
	return IsIgnoredByGitEntry(path, workspaceRoot, patterns, false)
}

// IsIgnoredByGitEntry checks gitignore rules with knowledge of whether path is a directory,
// so trailing-slash directory-only rules match directories (and their descendants) without
// falsely ignoring regular files of the same name.
func IsIgnoredByGitEntry(path string, workspaceRoot string, patterns []string, isDir bool) bool {
	return compileGitIgnore(workspaceRoot, patterns).isIgnored(path, isDir)
}

// IsBinary returns true if data contains null bytes.
func IsBinary(data []byte) bool {
	return filetool.IsBinary(data)
}

// SanitizeUTF8 replaces invalid UTF-8 sequences with spaces or replacement characters.
func SanitizeUTF8(data []byte) string {
	return filetool.SanitizeUTF8(data)
}
