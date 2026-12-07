package repl

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"loop/pkg/agent"
	"loop/pkg/config"
	"loop/pkg/domain/tool"
	"loop/pkg/ui"
	"loop/pkg/ui/commands"
	"loop/pkg/ui/style"
)

var baseAutocompleteCandidates = []string{
	"/attach ", "/attach list", "/attach clear",
	"/find ", "/find next", "/find prev", "/find clear", "/latest", "/changes", "/changes diff", "/doctor", "/doctor offline",
	"/nostop", "/nostop setup", "/nostop eco ", "/nostop balanced ", "/nostop continuous ", "/nostop off", "/nostop status", "/loop",
	"/guided", "/guided on", "/guided off", "/guided status", "/guided plan", "/guided approve",
	"/plan", "/rollback", "/undo",
	"/config ", "/config general", "/config appearance", "/config behavior", "/config context", "/config tools", "/config security", "/config crypt", "/config limits", "/config show", "/config show limits", "/config show crypt", "/config set ",
	"/theme", "/theme create ", "/theme edit ", "/theme delete ", "/theme reload", "/theme path", "/theme next", "/theme prev", "/theme list",
	"/clear", "/skills", "/skills load ",
	"/resume", "/new", "/sessions",
	"/session ", "/session list", "/session new", "/session load", "/session branch ", "/session clear",
	"/help", "/commands", "/exit", "/quit", "/mcp",
	"/debug", "/debug last", "/debug last meta", "/debug last messages", "/debug last tools", "/debug last response", "/debug last raw", "/debug list", "/debug show ", "/debug save ", "/debug on", "/debug off", "/debug payloads on", "/debug payloads off",
	"/crypt", "/crypt status", "/crypt auth", "/crypt seal", "/crypt lock", "/crypt totp qr", "/crypt totp verify ", "/crypt encrypt ", "/crypt decrypt ", "/crypt sign ", "/crypt verify ",
	"/task ", "/task list", "/task view ", "/task stream ", "/task kill ", "/task remove ", "/task clear",
	"/stop_task ", "/get_task_status ", "/task_list", "/task_clear",
	"/kill ", "/stop", "/stop ", "/status", "/status ", "/taskstop ", "/tasks", "/ps",
	"/toggle", "/collapse", "/expand",
	"/provider ", "/provider list", "/provider add ", "/provider select ", "/provider model ", "/provider timeout ", "/provider remove ", "/p ",
	"/model ", "/model find", "/model list", "/model clear", "/model set ",
	"/templates", "/plugins", "/extensions", "/reload",
	"/agent ", "/agent list", "/agent join ", "/agent spawn ",
	"/agents ", "/agents list", "/agents join ", "/agents spawn ",
	"/stats", "/tokens", "/usage", "/compress",
	"/context", "/context auto", "/context off", "/ctx",
	"/tools", "/tools list", "/tools disable ", "/tools enable ", "/tools toggle ", "/tools reset", "/tools menu", "/tool",
}

var configAutocompleteKeys = config.EditableSettingKeys()

func matchPrefixWithSpace(candidates []string, filter string, spaceSet map[string]bool) []string {
	var out []string
	for _, c := range candidates {
		if strings.HasPrefix(c, filter) {
			if spaceSet[c] {
				out = append(out, c+" ")
			} else {
				out = append(out, c)
			}
		}
	}
	return out
}

func firstMatchingPrefix(s string, prefixes ...string) (string, bool) {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return p, true
		}
	}
	return "", false
}

// CompletePromptLine runs Tab completion for a prompt line at byte offset pos.
func CompletePromptLine(line string, pos int, a *agent.Agent) (string, int, bool) {
	return autoCompleteCallback(line, pos, '\t', a)
}

func autoCompleteCallback(line string, pos int, key rune, a *agent.Agent) (string, int, bool) {
	if key != '\t' {
		return line, pos, false
	}

	prefixToPos := line[:pos]
	wordStartIdx := strings.LastIndexAny(prefixToPos, " \t\r\n") + 1
	wordToComplete := prefixToPos[wordStartIdx:]

	var matches []string
	if strings.HasPrefix(wordToComplete, "/") {
		seen := make(map[string]bool)
		addCandidate := func(cand string) {
			if strings.HasPrefix(cand, prefixToPos) && !seen[cand] {
				seen[cand] = true
				matches = append(matches, cand)
			}
		}
		for _, c := range baseAutocompleteCandidates {
			addCandidate(c)
		}
		for _, dir := range commands.PromptTemplateDirs(a) {
			for _, t := range tool.LoadPromptTemplates(dir) {
				addCandidate("/" + t.Name)
			}
		}
		for _, ext := range ui.ListAgentExtensions(a) {
			addCandidate(ext.Name)
		}
	}

	if len(matches) == 0 {
		switch {
		case strings.HasPrefix(prefixToPos, "/attach "):
			filterPrefix := strings.TrimPrefix(prefixToPos, "/attach ")
			if filterPrefix == wordToComplete && !strings.Contains(wordToComplete, "/") && !strings.HasPrefix(wordToComplete, "@") {
				matches = matchPrefixWithSpace([]string{"list", "clear"}, wordToComplete, nil)
			}
			pathPrefix := strings.TrimPrefix(wordToComplete, "@")
			atPrefix := ""
			if strings.HasPrefix(wordToComplete, "@") {
				atPrefix = "@"
			}
			matches = append(matches, completeWorkspacePaths(a, pathPrefix, atPrefix)...)
		case strings.HasPrefix(prefixToPos, "/nostop ") || strings.HasPrefix(prefixToPos, "/loop "):
			cmdPrefix, _ := firstMatchingPrefix(prefixToPos, "/nostop ", "/loop ")
			matches = matchPrefixWithSpace([]string{"eco", "balanced", "continuous", "off", "status", "setup"}, strings.TrimPrefix(prefixToPos, cmdPrefix), map[string]bool{"eco": true, "balanced": true, "continuous": true})
		case strings.HasPrefix(prefixToPos, "/guided "):
			matches = matchPrefixWithSpace([]string{"on", "off", "status", "plan", "approve"}, strings.TrimPrefix(prefixToPos, "/guided "), nil)

		case strings.HasPrefix(prefixToPos, "/config "):
			isSet := strings.HasPrefix(prefixToPos, "/config set ")
			isShow := strings.HasPrefix(prefixToPos, "/config show ")
			filterPrefix := strings.TrimPrefix(prefixToPos, "/config ")
			categoryNames := []string{"general", "appearance", "behavior", "context", "tools", "security", "crypt", "limits"}
			if isShow {
				matches = matchPrefixWithSpace(categoryNames, strings.TrimPrefix(prefixToPos, "/config show "), nil)
				break
			}
			var candidates []string
			noSpace := map[string]bool{"show": true, "set": true}
			if isSet {
				filterPrefix = strings.TrimPrefix(prefixToPos, "/config set ")
			} else {
				candidates = append(candidates, "show", "set")
				for _, cat := range categoryNames {
					candidates = append(candidates, cat)
					noSpace[cat] = true
				}
			}
			candidates = append(candidates, configAutocompleteKeys...)
			for _, c := range candidates {
				if strings.HasPrefix(c, filterPrefix) {
					if !noSpace[c] {
						matches = append(matches, c+" ")
					} else {
						matches = append(matches, c)
					}
				}
			}

		case strings.HasPrefix(prefixToPos, "/model "):
			filterPrefix := strings.TrimPrefix(prefixToPos, "/model ")
			modelIDs := availableModelCandidates(a)
			if subCmd, hasSub := firstMatchingPrefix(filterPrefix, "set ", "list ", "ls "); hasSub {
				modelPrefix := strings.TrimPrefix(filterPrefix, subCmd)
				matches = matchModelCandidates(modelIDs, modelPrefix)
			} else if _, isFind := firstMatchingPrefix(filterPrefix, "find ", "discover "); isFind {
				// Free-form filter argument for /model find [filter]; do not fall back to workspace paths.
				return line, pos, false
			} else {
				matches = matchPrefixWithSpace(
					[]string{"find", "list", "clear", "set"},
					filterPrefix,
					map[string]bool{"set": true},
				)
				matches = append(matches, matchModelCandidates(modelIDs, filterPrefix)...)
			}
			if len(matches) == 0 {
				return line, pos, false
			}

		case strings.HasPrefix(prefixToPos, "/session "):
			matches = matchPrefixWithSpace(
				[]string{"list", "new", "load", "branch", "clear"},
				strings.TrimPrefix(prefixToPos, "/session "),
				map[string]bool{"branch": true, "load": true},
			)

		case strings.HasPrefix(prefixToPos, "/skills load ") && a != nil:
			filterPrefix := strings.TrimPrefix(prefixToPos, "/skills load ")
			for _, s := range a.GetActiveSkills() {
				if strings.HasPrefix(s.Name, filterPrefix) {
					matches = append(matches, s.Name)
				}
			}

		case strings.HasPrefix(prefixToPos, "/skills "):
			matches = matchPrefixWithSpace([]string{"list", "load", "reload"}, strings.TrimPrefix(prefixToPos, "/skills "), map[string]bool{"load": true})

		case strings.HasPrefix(prefixToPos, "/theme ") || strings.HasPrefix(prefixToPos, "/themes "):
			cmdPrefix, _ := firstMatchingPrefix(prefixToPos, "/theme ", "/themes ")
			filterPrefix := strings.TrimPrefix(prefixToPos, cmdPrefix)
			if subCmd, hasSub := firstMatchingPrefix(filterPrefix, "edit ", "delete ", "rm ", "remove "); hasSub {
				themePrefix := strings.TrimPrefix(filterPrefix, subCmd)
				for _, name := range style.GetThemeNames() {
					if (subCmd == "delete " || subCmd == "rm " || subCmd == "remove ") && !style.IsCustomTheme(name) {
						continue
					}
					if strings.HasPrefix(name, themePrefix) {
						matches = append(matches, name)
					}
				}
			} else {
				candidates := append([]string{"create", "edit", "delete", "reload", "path", "next", "prev", "list"}, style.GetThemeNames()...)
				matches = matchPrefixWithSpace(candidates, filterPrefix, map[string]bool{"create": true, "edit": true, "delete": true})
			}

		default:
			if cmdPrefix, ok := firstMatchingPrefix(prefixToPos, "/provider ", "/providers ", "/p "); ok {
				filterPrefix := strings.TrimPrefix(prefixToPos, cmdPrefix)
				providerKeys := []string{"default"}
				if a != nil && a.Config != nil {
					for k := range a.Config.Providers {
						providerKeys = append(providerKeys, k)
					}
				}
				if subCmd, hasSub := firstMatchingPrefix(filterPrefix, "select ", "use ", "remove ", "delete "); hasSub {
					provPrefix := strings.TrimPrefix(filterPrefix, subCmd)
					for _, pk := range providerKeys {
						if strings.HasPrefix(pk, provPrefix) {
							matches = append(matches, pk)
						}
					}
				} else {
					for _, pk := range providerKeys {
						if strings.HasPrefix(pk, filterPrefix) {
							matches = append(matches, pk)
						}
					}
					matches = append(matches, matchPrefixWithSpace(
						[]string{"list", "add", "select", "use", "model", "timeout", "remove", "delete"},
						filterPrefix,
						map[string]bool{"add": true, "select": true, "use": true, "model": true, "timeout": true, "remove": true, "delete": true},
					)...)
				}
			} else if cmdPrefix, ok := firstMatchingPrefix(prefixToPos, "/tools ", "/tool "); ok {
				filterPrefix := strings.TrimPrefix(prefixToPos, cmdPrefix)
				if subCmd, hasSub := firstMatchingPrefix(filterPrefix, "disable ", "enable ", "toggle "); hasSub {
					toolPrefix := strings.TrimPrefix(filterPrefix, subCmd)
					if subCmd == "enable " && strings.HasPrefix("all", toolPrefix) {
						matches = append(matches, "all")
					}
					if a != nil && a.Registry != nil {
						var toolNames []string
						for name := range a.Registry.GetAllExecutors() {
							toolNames = append(toolNames, name)
						}
						sort.Strings(toolNames)
						for _, name := range toolNames {
							if strings.HasPrefix(name, toolPrefix) {
								matches = append(matches, name)
							}
						}
					}
				} else {
					matches = matchPrefixWithSpace(
						[]string{"list", "disable", "enable", "toggle", "reset", "menu"},
						filterPrefix,
						map[string]bool{"disable": true, "enable": true, "toggle": true},
					)
				}
			} else if cmdPrefix, ok := firstMatchingPrefix(prefixToPos, "/task ", "/stop ", "/kill ", "/status ", "/taskstop ", "/task_kill ", "/task_status ", "/stop_task ", "/get_task_status "); ok {
				filterPrefix := strings.TrimPrefix(prefixToPos, cmdPrefix)
				appendTaskIDs := func(prefix, idFilter string) {
					if a == nil {
						return
					}
					for _, t := range a.ListTasks() {
						if strings.HasPrefix(t.ID, idFilter) {
							matches = append(matches, prefix+t.ID)
						}
					}
				}
				if cmdPrefix == "/task " {
					if sub, hasSub := firstMatchingPrefix(filterPrefix, "view ", "stream ", "kill ", "remove "); hasSub {
						appendTaskIDs("", strings.TrimPrefix(filterPrefix, sub))
					}
					if len(matches) == 0 {
						matches = matchPrefixWithSpace(
							[]string{"list", "view", "stream", "kill", "remove", "clear"},
							filterPrefix,
							map[string]bool{"view": true, "stream": true, "kill": true, "remove": true},
						)
						appendTaskIDs("", filterPrefix)
					}
				} else {
					appendTaskIDs("", filterPrefix)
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
	dirPart, filePart := filepath.Split(rawPrefix)
	searchDir := dirPart
	if searchDir == "" {
		searchDir = workspaceRoot
	} else if !filepath.IsAbs(searchDir) {
		searchDir = filepath.Join(workspaceRoot, searchDir)
	}
	entries, err := os.ReadDir(searchDir)
	if err != nil {
		return nil
	}
	var matches []string
	for _, entry := range entries {
		name := entry.Name()
		if (name == ".git" || name == "node_modules") && !strings.HasPrefix(filePart, ".") && !strings.HasPrefix(filePart, "node_modules") {
			continue
		}
		if strings.HasPrefix(name, filePart) {
			fullName := outputPrefix + dirPart + name
			if entry.IsDir() {
				fullName += "/"
			}
			matches = append(matches, fullName)
		}
	}
	sort.Strings(matches)
	return matches
}

func availableModelCandidates(a *agent.Agent) []string {
	if a == nil {
		return nil
	}
	seen := make(map[string]bool)
	var out []string
	add := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		out = append(out, id)
	}
	// Strictly opt-in: SessionModelIDs returns nil unless /model find was run.
	for _, id := range a.SessionModelIDs() {
		add(id)
	}
	a.LLMProviderMu.RLock()
	if a.Config != nil && a.Config.Providers != nil {
		if profile, ok := a.Config.Providers[a.Config.ActiveProvider]; ok {
			for _, m := range profile.Models {
				add(m.ID)
			}
		}
	}
	a.LLMProviderMu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i]) < strings.ToLower(out[j])
	})
	return out
}

func matchModelCandidates(candidates []string, prefix string) []string {
	lowerPrefix := strings.ToLower(prefix)
	var out []string
	for _, id := range candidates {
		if strings.HasPrefix(strings.ToLower(id), lowerPrefix) {
			out = append(out, id)
		}
	}
	return out
}
