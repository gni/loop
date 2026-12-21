package tool

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/gni/loop/pkg/agent/tool/file"
	domaintool "github.com/gni/loop/pkg/domain/tool"
)

type loadSkillArgs struct {
	Name      string `json:"name"`
	Skill     string `json:"skill"`
	SkillName string `json:"skill_name"`
	Query     string `json:"query"`
}

func NewLoadSkillTool() ToolExecutor {
	return domaintool.FuncTool[loadSkillArgs]{
		Def: NewFunctionTool(
			"load_skill",
			"Load skill instructions by name, or search available skill metadata by query.",
			map[string]SchemaProp{
				"name":  StringProp("Skill name to load."),
				"query": StringProp("Search available skill names/descriptions instead of loading."),
			},
		),
		Fallback: func(a *loadSkillArgs, s string) { a.Name = s },
		Run:      runLoadSkill,
	}
}

func ParseSkillName(arguments string) (string, error) {
	var args loadSkillArgs
	if err := ParseToolArguments(arguments, &args, func(s string) { args.Name = s }); err != nil {
		return "", fmt.Errorf("parse load_skill arguments: %w", err)
	}
	name := strings.TrimSpace(FirstNonEmpty(args.Name, args.Skill, args.SkillName))
	if name == "" {
		return "", fmt.Errorf("missing required argument: skill name")
	}
	return name, nil
}

// FormatSkillInstructions is shared by model loads, manual loads and delegation.
func FormatSkillInstructions(s Skill) string {
	location := ""
	if s.Path != "" {
		location = fmt.Sprintf("\nSkill file: %s\nSkill directory: %s\nResolve supporting files relative to this directory.", s.Path, filepath.Dir(s.Path))
	}
	return fmt.Sprintf("SKILL INSTRUCTIONS FOR '%s':%s\n\n%s", s.Name, location, s.Content)
}

// ReloadSkillsChecked preserves errors when the context supports checked reloads.
// Legacy tool contexts can continue implementing the smaller AgentContext API.
func ReloadSkillsChecked(ctx AgentContext) ([]Skill, error) {
	if loader, ok := ctx.(interface{ ReloadSkillsChecked() ([]Skill, error) }); ok {
		return loader.ReloadSkillsChecked()
	}
	return ctx.ReloadSkills(), nil
}

func runLoadSkill(ctx AgentContext, args loadSkillArgs) (string, error) {
	name := strings.TrimSpace(FirstNonEmpty(args.Name, args.Skill, args.SkillName))
	if strings.TrimSpace(args.Query) != "" && name == "" {
		return searchSkills(ctx, args.Query)
	}
	if name == "" {
		return "", fmt.Errorf("missing required argument: skill name")
	}
	load := func(s Skill) (string, error) {
		if s.DisableModelInvocation {
			return "", fmt.Errorf("skill %q requires manual loading with /skills load %s", s.Name, s.Name)
		}
		return FormatSkillInstructions(s), nil
	}

	for _, s := range ctx.GetActiveSkills() {
		if strings.EqualFold(s.Name, name) {
			return load(s)
		}
	}

	skills, err := ReloadSkillsChecked(ctx)
	if err != nil {
		return "", fmt.Errorf("reload skills: %w", err)
	}
	for _, s := range skills {
		if strings.EqualFold(s.Name, name) {
			return load(s)
		}
	}

	return "", fmt.Errorf("skill '%s' not found", name)
}

func searchSkills(ctx AgentContext, query string) (string, error) {
	if err := ctx.Context().Err(); err != nil {
		return "", err
	}
	query = strings.ToLower(strings.TrimSpace(query))
	if len(query) > 256 {
		return "", fmt.Errorf("skill query must contain at most 256 bytes")
	}
	var lines []string
	skills := ctx.GetActiveSkills()
	if len(skills) == 0 {
		var err error
		skills, err = ReloadSkillsChecked(ctx)
		if err != nil {
			return "", fmt.Errorf("reload skills: %w", err)
		}
	}
	for _, skill := range skills {
		if skill.DisableModelInvocation {
			continue
		}
		if !strings.Contains(strings.ToLower(skill.Name+" "+skill.Description), query) {
			continue
		}
		lines = append(lines, skill.Name+": "+file.UTF8SafePrefix(skill.Description, 160))
		if len(lines) == 5 {
			break
		}
	}
	if len(lines) == 0 {
		return "No matching available skills. Use /skills to inspect configured skills.", nil
	}
	return strings.Join(lines, "\n") + "\nUp to five matches. Narrow the query or load an exact name for instructions.", nil
}
