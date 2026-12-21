package agent

import (
	"fmt"
	"strings"

	"github.com/gni/loop/pkg/agent/skills"
	"github.com/gni/loop/pkg/agent/tool"
	"github.com/gni/loop/pkg/resources"
	"slices"
)

const defaultSystemIdentity = "You are Loop, a coding agent in the user's workspace. Follow the user's objective and constraints."

type SystemPromptConfig struct {
	BaseInstruction string
	WorkspaceRoot   string
	SkillsDir       string
	GuidedMode      bool
	SkipObservation bool
	SequentialTools bool
	Skills          []tool.Skill
	LoadedSkills    []tool.Skill
	MemoryContext   string
	ProjectContext  string
	ActiveTasks     []TaskInfo
	SubagentSummary string
	UserGuidelines  string
	Tools           []ToolEntry
	Allowlist       []string
	ContextTokens   int
}

type ToolEntry struct {
	Name string
}

func splitInstruction(instruction string) (identity, guidelines string) {
	const marker = "Guidelines:"
	if before, after, ok := strings.Cut(instruction, marker); ok {
		identity = strings.TrimSpace(before)
		guidelines = strings.TrimSpace(after)
		return identity, guidelines
	}
	return strings.TrimSpace(instruction), ""
}

func BuildSystemPrompt(cfg SystemPromptConfig) string {
	workspaceRoot := tool.FirstNonEmpty(cfg.WorkspaceRoot, ".")
	skillsDir := tool.FirstNonEmpty(cfg.SkillsDir, "skills")

	baseInstruction, userGuidelines := splitInstruction(cfg.BaseInstruction)
	userGuidelines = tool.FirstNonEmpty(userGuidelines, cfg.UserGuidelines)
	baseInstruction = tool.FirstNonEmpty(baseInstruction, defaultSystemIdentity)

	tools := filterToolEntries(cfg.Tools, cfg.Allowlist)
	toolNames := make(map[string]bool, len(tools))
	for _, entry := range tools {
		toolNames[entry.Name] = true
	}

	var sb strings.Builder
	sb.WriteString(baseInstruction)
	fmt.Fprintf(&sb, "\nWorkspace: %s\n", workspaceRoot)

	var rules []string
	seen := make(map[string]bool)
	addRule := func(rule string) {
		rule = strings.TrimSpace(rule)
		if rule == "" {
			return
		}
		key := strings.ToLower(rule)
		if seen[key] {
			return
		}
		seen[key] = true
		rules = append(rules, rule)
	}

	if !cfg.SkipObservation {
		addRule("Read files before editing; make minimal, complete edits with no placeholders or TODOs.")
	} else {
		addRule("Make minimal, complete edits with no placeholders or TODOs.")
	}
	if toolNames["bash"] {
		addRule("Use native file tools instead of bash for file operations.")
	} else {
		addRule("Shell commands are unavailable; use native tools only.")
	}
	addRule("Ask before destructive actions, irreversible git ops, or outside-workspace edits. Never expose secrets.")
	addRule("Report only verified outcomes; never claim a check passed without tool output.")

	if cfg.GuidedMode {
		addRule("Guided mode: inspect files, register a todo plan before editing, and complete one step at a time.")
	}
	if cfg.SequentialTools && len(tools) > 0 {
		addRule("Tool calls execute sequentially.")
	}
	if toolNames["search_tools"] {
		addRule("Use search_tools to load optional tools on demand.")
	}
	if userGuidelines != "" {
		for line := range strings.SplitSeq(userGuidelines, "\n") {
			addRule(strings.TrimLeft(strings.TrimSpace(line), "-* "))
		}
	}

	if len(rules) > 0 {
		sb.WriteString("\nRules:\n")
		for _, r := range rules {
			sb.WriteString("- ")
			sb.WriteString(r)
			sb.WriteByte('\n')
		}
	}

	loadedNames := make(map[string]bool, len(cfg.LoadedSkills))
	if len(cfg.LoadedSkills) > 0 {
		sb.WriteString("\n<loaded_skills>\n")
		for _, skill := range cfg.LoadedSkills {
			key := strings.ToLower(skill.Name)
			if loadedNames[key] {
				continue
			}
			loadedNames[key] = true
			sb.WriteString(tool.FormatSkillInstructions(skill))
			sb.WriteString("\n\n")
		}
		sb.WriteString("</loaded_skills>\n")
	}

	if toolNames["load_skill"] && len(cfg.Skills) > 0 {
		var skillLines strings.Builder
		catalogBudget := 0
		if cfg.ContextTokens > 0 {
			catalogBudget = max(512, min(4096, cfg.ContextTokens/8))
		}
		catalog := make([]tool.Skill, 0, len(cfg.Skills))
		for _, skill := range cfg.Skills {
			if !skill.DisableModelInvocation && !loadedNames[strings.ToLower(skill.Name)] {
				catalog = append(catalog, skill)
			}
		}
		selected := skills.Relevant(catalog, "", catalogBudget)
		for _, s := range selected {
			fmt.Fprintf(&skillLines, "- %s: %s\n", s.Name, s.Description)
		}
		if skillLines.Len() > 0 {
			if len(selected) < len(catalog) {
				skillLines.WriteString("Use load_skill(query) for more skills.\n")
			}
			fmt.Fprintf(&sb, "\n<skills dir=%q>\n%s</skills>\n", skillsDir, skillLines.String())
		}
	}

	if cfg.MemoryContext != "" {
		fmt.Fprintf(&sb, "\n<memory>\n%s\n</memory>\n", strings.TrimSpace(cfg.MemoryContext))
	}
	if cfg.ProjectContext != "" {
		fmt.Fprintf(&sb, "\n<project>\n%s\n</project>\n", strings.TrimSpace(cfg.ProjectContext))
	}
	if len(cfg.ActiveTasks) > 0 {
		sb.WriteString("\n<background_tasks>\n")
		for _, task := range cfg.ActiveTasks {
			fmt.Fprintf(&sb, "- %s: `%s` (%s)\n", task.ID, task.Command, task.Status)
		}
		sb.WriteString("</background_tasks>\n")
	}
	if cfg.SubagentSummary != "" && toolNames["subagent"] {
		fmt.Fprintf(&sb, "\n<subagents>\n%s\n</subagents>\n", strings.TrimSpace(cfg.SubagentSummary))
	}

	return strings.TrimSpace(sb.String())
}

func (a *Agent) BaseSystemPromptConfig(allowlist []string, _ bool) SystemPromptConfig {
	if a == nil {
		return SystemPromptConfig{
			WorkspaceRoot: ".",
			SkillsDir:     "skills",
			Allowlist:     allowlist,
		}
	}

	skillsDir := "skills"
	instruction := ""
	contextFiles := true
	skipObservation := false
	sequentialTools := true
	var profileSkillNames []string
	a.LLMProviderMu.RLock()
	if a.Config != nil {
		skillsDir = tool.FirstNonEmpty(a.Config.SkillsDir, "skills")
		instruction = a.Config.SystemInstruction
		contextFiles = a.Config.ContextFiles
		skipObservation = !a.Config.FileObservationGuard
		sequentialTools = !a.Config.ParallelToolCalls
		if prof, ok := a.Config.ActiveAgentProfile(); ok {
			header := fmt.Sprintf("Active agent profile: %s (task kind: %s).", tool.FirstNonEmpty(prof.Name, a.Config.Subagents.ActiveProfile), tool.FirstNonEmpty(prof.TaskKind, "code"))
			if strings.TrimSpace(prof.SystemPrompt) != "" {
				header += "\n" + strings.TrimSpace(prof.SystemPrompt)
			}
			if strings.TrimSpace(instruction) != "" {
				instruction = strings.TrimSpace(instruction) + "\n\n" + header
			} else {
				instruction = header
			}
			profileSkillNames = slices.Clone(prof.Skills)
		}
	}
	a.LLMProviderMu.RUnlock()

	projectCtx := ""
	if contextFiles {
		projectCtx = resources.DetectProjectContext(a.WorkspaceRoot)
	}

	activeSkills := a.GetActiveSkills()
	loadedSkills := a.preloadedSkillList()
	if len(profileSkillNames) > 0 {
		for _, want := range profileSkillNames {
			for _, s := range activeSkills {
				if strings.EqualFold(s.Name, strings.TrimSpace(want)) {
					loadedSkills = append(loadedSkills, s)
					break
				}
			}
		}
	}

	return SystemPromptConfig{
		ContextTokens:   a.GetContextCeiling(),
		BaseInstruction: instruction,
		WorkspaceRoot:   tool.FirstNonEmpty(a.WorkspaceRoot, "."),
		SkillsDir:       skillsDir,
		GuidedMode:      a.IsGuidedMode(),
		SkipObservation: skipObservation,
		SequentialTools: sequentialTools,
		Skills:          activeSkills,
		LoadedSkills:    loadedSkills,
		MemoryContext:   a.LoadMemoryContext(),
		ProjectContext:  projectCtx,
		SubagentSummary: a.subagentPromptSummary(),
		Allowlist:       allowlist,
		Tools:           promptToolEntries(a.inferenceExecutors(a.Context(), allowlist)),
	}
}

func (a *Agent) GetSystemPrompt() string { return a.GetSystemPromptFor(nil) }

func (a *Agent) GetSystemPromptFor(allowlist []string) string {
	return BuildSystemPrompt(a.BaseSystemPromptConfig(allowlist, false))
}

func filterToolEntries(entries []ToolEntry, allowlist []string) []ToolEntry {
	if allowlist == nil {
		return entries
	}
	out := make([]ToolEntry, 0, len(entries))
	for _, entry := range entries {
		if tool.IsAllowedTool(entry.Name, allowlist) {
			out = append(out, entry)
		}
	}
	return out
}

func promptToolEntries(executors []tool.ToolExecutor) []ToolEntry {
	entries := make([]ToolEntry, 0, len(executors))
	for _, executor := range executors {
		entries = append(entries, ToolEntry{Name: executor.Name()})
	}
	return entries
}
