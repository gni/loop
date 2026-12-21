package agent

import (
	"fmt"
	"path/filepath"
	"strings"

	filetool "github.com/gni/loop/pkg/agent/tool/file"
	"github.com/gni/loop/pkg/resources"
)

func (a *Agent) emitOnceMemoryError(msg string) {
	if a == nil || msg == "" {
		return
	}
	a.stateMu.Lock()
	if a.emittedMemoryErrors == nil {
		a.emittedMemoryErrors = make(map[string]bool)
	}
	if a.emittedMemoryErrors[msg] {
		a.stateMu.Unlock()
		return
	}
	a.emittedMemoryErrors[msg] = true
	a.stateMu.Unlock()
	a.emit(Event{Type: "integration_error", Output: msg, IsError: true})
}

// Keep the same top-down memory excerpt across turns for prompt caching.
func memoryExcerpt(text string, budget int) string {
	if len(text) <= budget {
		return text
	}
	const notice = "\n[Memory excerpt. Read the file for full context.]"
	var out strings.Builder
	for block := range strings.SplitSeq(text, "\n\n") {
		remaining := budget - len(notice) - out.Len()
		if remaining <= 2 {
			break
		}
		if out.Len() > 0 {
			out.WriteString("\n\n")
			remaining -= 2
		}
		out.WriteString(filetool.UTF8SafePrefix(block, min(remaining, 2048)))
	}
	out.WriteString(notice)
	return out.String()
}

// approveInstructions always confirms LOOP.md / AGENTS.md with the user before
// loading them into the prompt. Approval is kept only in memory for the current
// session and exact file digest; changing a file or restarting re-confirms.
func (a *Agent) approveInstructions(files []resources.InstructionFile) bool {
	if len(files) == 0 {
		return false
	}
	digest := resources.InstructionsDigest(files)
	a.stateMu.Lock()
	if a.instructionDecisionSet && a.instructionDecisionDigest == digest {
		approved := a.instructionApproved
		a.stateMu.Unlock()
		return approved
	}
	a.stateMu.Unlock()

	approved := false
	if a.ConfirmInstructions != nil {
		approved = a.ConfirmInstructions(files)
	} else {
		a.LLMProviderMu.RLock()
		autoApprove := a.Config != nil && a.Config.AutoApprove
		a.LLMProviderMu.RUnlock()
		approved = autoApprove
	}

	a.stateMu.Lock()
	a.instructionDecisionDigest = digest
	a.instructionDecisionSet = true
	a.instructionApproved = approved
	a.stateMu.Unlock()
	return approved
}

func (a *Agent) LoadMemoryContext() string {
	if a == nil {
		return ""
	}
	a.LLMProviderMu.RLock()
	cfg := a.Config
	a.LLMProviderMu.RUnlock()
	if cfg != nil && !cfg.ContextFiles {
		return ""
	}
	var output strings.Builder
	policy := "auto"
	if cfg != nil && cfg.MemoryPolicy != "" {
		policy = strings.ToLower(strings.TrimSpace(cfg.MemoryPolicy))
	}
	readMemory := func(path string) bool {
		if policy == "off" {
			return false
		}
		content, exists, err := resources.ReadCachedTextFile(path, 256<<10)
		if !exists && err == nil {
			return false
		}
		if err != nil {
			a.emitOnceMemoryError(path + ": " + err.Error())
			return true
		}
		if text := strings.TrimSpace(content); text != "" {
			if policy == "auto" {
				text = memoryExcerpt(text, max(512, min(4096, a.GetContextCeiling()/8)))
			}
			fmt.Fprintf(&output, "\n\nProject memory (%s):\n%s", path, text)
		}
		return true
	}

	agentDir := resources.AgentDirectory(a.ConfigPath)
	roots := resources.Ancestors(a.WorkspaceRoot)

	// Collect LOOP.md + AGENTS.md (user-global and workspace), always confirming
	// with the user before injecting into agent context.
	instrDirs := make([]string, 0, 1+len(roots))
	instrDirs = append(instrDirs, agentDir)
	instrDirs = append(instrDirs, roots...)
	files, diagnostics := resources.DiscoverInstructions(instrDirs...)
	for _, diagnostic := range diagnostics {
		a.emitOnceMemoryError(diagnostic.Path + ": " + diagnostic.Message)
	}
	if len(files) > 0 && a.approveInstructions(files) {
		output.WriteString(resources.FormatInstructions(files))
	}

	// Optional MEMORY.md (workspace when explicitly trusted, else user-global).
	trusted := cfg != nil && cfg.ProjectResources
	loadedMemory := false
	if trusted {
		for i := len(roots) - 1; i >= 0; i-- {
			if readMemory(filepath.Join(roots[i], "MEMORY.md")) || readMemory(filepath.Join(roots[i], ".loop", "MEMORY.md")) {
				loadedMemory = true
				break
			}
		}
	}
	if !loadedMemory {
		readMemory(filepath.Join(agentDir, "MEMORY.md"))
	}

	return output.String()
}
