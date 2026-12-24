package repl

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/gni/loop/pkg/agent"
	"github.com/gni/loop/pkg/resources"
	"github.com/gni/loop/pkg/ui"
	"github.com/gni/loop/pkg/ui/slash"
)

// CompletePromptLine runs Tab completion for a prompt line at byte offset pos.
func CompletePromptLine(line string, pos int, a *agent.Agent) (string, int, bool) {
	return autoCompleteCallback(line, pos, '\t', a)
}

func autoCompleteCallback(line string, pos int, key rune, a *agent.Agent) (string, int, bool) {
	if key != '\t' || pos < 0 || pos > len(line) {
		return line, pos, false
	}

	prefixToPos := line[:pos]
	wordStartIdx := strings.LastIndexAny(prefixToPos, " \t\r\n") + 1
	wordToComplete := prefixToPos[wordStartIdx:]

	var matches []string
	if strings.HasPrefix(prefixToPos, "/") && !strings.ContainsAny(prefixToPos, "\r\n") {
		var extras []slash.Item
		if !strings.Contains(prefixToPos, " ") {
			extras = ui.ExtraSlashItems(a)
		}
		items, _ := ui.SlashCommands(a, prefixToPos, extras)
		lower := strings.ToLower(prefixToPos)
		for _, item := range items {
			// The menu also searches descriptions and substrings. Tab only
			// extends the text that was actually typed.
			if len(item.Name) >= wordStartIdx && strings.HasPrefix(strings.ToLower(item.Name), lower) {
				matches = append(matches, item.TabText()[wordStartIdx:])
			}
		}
		cmd, _, hasArgs := strings.Cut(lower, " ")
		if hasArgs {
			switch slash.Builtin(cmd) {
			case "/attach":
				path, at := strings.CutPrefix(wordToComplete, "@")
				prefix := ""
				if at {
					prefix = "@"
				}
				matches = append(matches, completeWorkspacePaths(a, path, prefix)...)
			case "/model":
				if len(matches) == 0 {
					return line, pos, false
				}
			}
		}
	}

	if len(matches) == 0 {
		if strings.HasPrefix(wordToComplete, "@") {
			matches = completeWorkspacePaths(a, wordToComplete[1:], "@")
		} else {
			matches = completeWorkspacePaths(a, wordToComplete, "")
		}
	}

	if len(matches) == 0 {
		return line, pos, false
	}

	if len(matches) == 1 {
		completed := matches[0]
		if strings.HasPrefix(wordToComplete, "@") && !strings.HasSuffix(completed, "/") {
			completed += " "
		}
		completedLine := line[:wordStartIdx] + completed + line[pos:]
		return completedLine, wordStartIdx + len(completed), true
	}

	commonPrefix := matches[0]
	for _, m := range matches[1:] {
		limit := min(len(commonPrefix), len(m))
		i := 0
		for i < limit && commonPrefix[i] == m[i] {
			i++
		}
		for i > 0 && i < len(commonPrefix) && !utf8.RuneStart(commonPrefix[i]) {
			i--
		}
		commonPrefix = commonPrefix[:i]
	}

	if len(commonPrefix) > len(wordToComplete) {
		completedLine := line[:wordStartIdx] + commonPrefix + line[pos:]
		return completedLine, wordStartIdx + len(commonPrefix), true
	}

	return line, pos, false
}

func completeWorkspacePaths(a *agent.Agent, rawPrefix, outputPrefix string) []string {
	workspaceRoot := "."
	if a != nil && a.GetWorkspaceRoot() != "" {
		workspaceRoot = a.GetWorkspaceRoot()
	}
	absRoot, err := filepath.Abs(workspaceRoot)
	if err != nil {
		return nil
	}
	cleanRoot := filepath.Clean(absRoot)
	evalRoot, err := filepath.EvalSymlinks(cleanRoot)
	if err != nil {
		evalRoot = cleanRoot
	}
	dirPart, filePart := filepath.Split(rawPrefix)
	searchDir := dirPart
	if searchDir == "" {
		searchDir = cleanRoot
	} else if !filepath.IsAbs(searchDir) {
		searchDir = filepath.Join(cleanRoot, searchDir)
	}
	absSearch, err := filepath.Abs(searchDir)
	if err != nil {
		return nil
	}
	cleanSearch := filepath.Clean(absSearch)
	if !resources.WithinRoot(cleanRoot, cleanSearch) && !resources.WithinRoot(evalRoot, cleanSearch) {
		return nil
	}
	evalSearch, err := resources.ResolveExistingAncestorSymlinks(cleanSearch, rawPrefix)
	if err != nil || !resources.WithinRoot(evalRoot, evalSearch) {
		return nil
	}
	configPath := ""
	if a != nil {
		configPath = a.ConfigPath
	}
	if err := resources.CheckProtectedRuntimePath(evalSearch, configPath); err != nil {
		return nil
	}
	entries, err := os.ReadDir(evalSearch)
	if err != nil {
		return nil
	}
	var matches []string
	for _, entry := range entries {
		name := entry.Name()
		if (name == ".git" || name == "node_modules") && !strings.HasPrefix(filePart, ".") && !strings.HasPrefix(filePart, "node_modules") {
			continue
		}
		if !strings.HasPrefix(name, filePart) {
			continue
		}
		candidate := filepath.Join(evalSearch, name)
		if resources.CheckProtectedRuntimePath(candidate, configPath) != nil {
			continue
		}
		fullName := outputPrefix + dirPart + name
		if entry.IsDir() {
			fullName += "/"
		}
		matches = append(matches, fullName)
	}
	slices.Sort(matches)
	return matches
}
