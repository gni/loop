package agent

import (
	"bytes"
	"io"
	"strings"

	"loop/pkg/agent/skills"
	"loop/pkg/agent/tool"
	"loop/pkg/db"
)

type Skill = skills.Skill

func resolveSkillDir(dir string) string {
	return skills.ResolveDir(dir)
}

func LoadSkillsFromDirs(dirs ...string) ([]Skill, error) {
	return skills.LoadFromDirs(dirs...)
}

func LoadSkillsFromDirsWithWarnings(warnings io.Writer, dirs ...string) ([]Skill, error) {
	return skills.LoadFromDirsWithWarnings(warnings, dirs...)
}

// LoadSkillsFromDirsCaptured loads skills without writing raw warnings to
// os.Stderr (which would corrupt the terminal prompt row during an active TUI).
func LoadSkillsFromDirsCaptured(dirs ...string) ([]Skill, []string, error) {
	var buf bytes.Buffer
	loaded, err := skills.LoadFromDirsWithWarnings(&buf, dirs...)
	if err != nil {
		return nil, nil, err
	}
	var warnings []string
	for line := range strings.SplitSeq(buf.String(), "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			warnings = append(warnings, trimmed)
		}
	}
	return loaded, warnings, nil
}

func SkillSearchDirsForWorkspace(skillsDir, workspaceRoot string, trusted bool) []string {
	return skills.SearchDirsForWorkspace(skillsDir, workspaceRoot, trusted)
}

func relevantSkills(list []tool.Skill, query string, budget int) []tool.Skill {
	return skills.Relevant(list, query, budget)
}

func isSkillInstruction(msg db.Message) bool {
	return skills.IsInstruction(msg)
}

func skillContextMessages(messages []db.Message) []db.Message {
	return skills.ContextMessages(messages)
}

func pinnedSkillInstructions(source, kept []db.Message) []db.Message {
	return skills.PinnedInstructions(source, kept)
}
