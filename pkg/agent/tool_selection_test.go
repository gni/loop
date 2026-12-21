package agent

import (
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gni/loop/pkg/agent/run"
	"github.com/gni/loop/pkg/agent/tool"
	"github.com/gni/loop/pkg/config"
)

func testAgent(t testing.TB) *Agent {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	cfg := config.DefaultConfig()
	cfg.ContextFiles = false
	a := NewAgentAt(cfg, filepath.Join(home, ".loop", "config.json"), nil, t.TempDir())
	t.Cleanup(a.CancelLifetime)
	return a
}

func toolNames(tools []tool.Tool) []string {
	names := make([]string, len(tools))
	for i, def := range tools {
		names[i] = def.Function.Name
	}
	return names
}

func TestCoreToolsAndDiscovery(t *testing.T) {
	a := testAgent(t)
	want := []string{"bash", "edit", "find_files", "grep", "list_directory", "read", "subagent", "write"}
	if got := toolNames(a.inferenceTools(t.Context(), nil)); !slices.Equal(got, want) {
		t.Fatalf("core tools = %v, want %v", got, want)
	}
	a.Config.Subagents.Enabled = false
	wantNoSub := []string{"bash", "edit", "find_files", "grep", "list_directory", "read", "write"}
	if got := toolNames(a.inferenceTools(t.Context(), nil)); !slices.Equal(got, wantNoSub) {
		t.Fatalf("core tools without subagents = %v, want %v", got, wantNoSub)
	}
	a.Config.Subagents.Enabled = true
	search, _ := a.Registry.Lookup("search_tools")
	if _, err := search.Execute(a, `{"query":"get_task_status"}`); err != nil {
		t.Fatal(err)
	}
	if got := toolNames(a.inferenceTools(t.Context(), nil)); !slices.Contains(got, "get_task_status") {
		t.Fatalf("discovered tool missing from next request: %v", got)
	}
	allowed := []string{"read", "search_tools", "todo"}
	if got := toolNames(a.inferenceTools(t.Context(), allowed)); !slices.Equal(got, allowed) {
		t.Fatalf("explicit tool selection = %v, want %v", got, allowed)
	}
	a.Config.ToolExposure = "full"
	got := toolNames(a.inferenceTools(t.Context(), nil))
	if !slices.Contains(got, "stop_task") || slices.Contains(got, "web_fetch") || slices.Contains(got, "search_symbols") {
		t.Fatalf("unexpected full catalog: %v", got)
	}
	a.Config.ToolExposure = "core"
	a.Registry.Disable("search_tools")
	got = toolNames(a.inferenceTools(t.Context(), nil))
	if !slices.Contains(got, "stop_task") || slices.Contains(got, "search_tools") {
		t.Fatalf("lost specialized tools without discovery: %v", got)
	}
}

func TestModeSpecificTools(t *testing.T) {
	a := testAgent(t)
	a.SetGuidedMode(true)
	a.SetActiveSkills([]tool.Skill{{Name: "review", Description: "Review changes"}})
	a.Inquirer = func(string, []tool.AskUserOption, string) (string, error) { return "CSV", nil }
	names := toolNames(a.inferenceTools(t.Context(), nil))
	for _, name := range []string{"ask_user", "load_skill", "todo"} {
		if !slices.Contains(names, name) {
			t.Errorf("%s missing from %v", name, names)
		}
	}
	prompt := a.GetSystemPrompt()
	if !strings.Contains(prompt, "review") || !strings.Contains(prompt, "todo") {
		t.Errorf("missing active skill or plan in prompt: %s", prompt)
	}
}

func TestHeadlessQuestionsRequireInput(t *testing.T) {
	a := testAgent(t)
	ask, _ := a.Registry.Lookup("ask_user")
	const choice = `{"question":"Which format?","options":["CSV","JSON"],"recommended":"JSON"}`
	const open = `{"question":"Which format?"}`
	for _, args := range []string{choice, open} {
		if answer, err := ask.Execute(a, args); err == nil || answer != "" {
			t.Errorf("got an answer without user input: %q, %v", answer, err)
		}
	}
	a.Config.AskUserMode = "auto_recommended"
	if answer, err := ask.Execute(a, choice); err != nil || !strings.Contains(answer, "Automatically selected \"JSON\"") {
		t.Errorf("automatic choice was not identified: %q, %v", answer, err)
	}
	if answer, err := ask.Execute(a, open); err == nil || answer != "" {
		t.Errorf("expected no answer without a recommendation: %q, %v", answer, err)
	}
}

func TestExtensionCommandsHonorSettings(t *testing.T) {
	a := testAgent(t)
	dir := filepath.Join(a.WorkspaceRoot, ".loop", "extensions")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "export"), []byte("#!/bin/sh\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if got := a.ExtensionCommands(); len(got) != 0 {
		t.Fatalf("local plugins disabled, got %v", got)
	}
	a.Config.LocalPlugins = true
	a.Config.ProjectResources = false
	if got := a.ExtensionCommands(); len(got) != 0 {
		t.Fatalf("untrusted workspace, got %v", got)
	}
	a.Config.ProjectResources = true
	if got := a.ExtensionCommands(); len(got) != 1 || got[0].Name != "/export" {
		t.Fatalf("missing trusted extension: %v", got)
	}
}

func TestUntrustedDirectoryCannotShadowConfiguredExtension(t *testing.T) {
	a := testAgent(t)
	external := t.TempDir()
	project := filepath.Join(a.WorkspaceRoot, ".loop", "extensions")
	for _, dir := range []string{project, external} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "check"), []byte("#!/bin/sh\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	a.Config.LocalPlugins = true
	a.Config.ProjectResources = false
	link := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(project, link); err != nil {
		t.Fatal(err)
	}
	a.Config.ExtensionDirectories = []string{project, link, external}
	if got := a.ExtensionCommands(); len(got) != 1 || got[0].Path != filepath.Join(external, "check") {
		t.Fatalf("configured extension hidden: %v", got)
	}
}

func TestBackgroundTaskExposesTaskControls(t *testing.T) {
	a := testAgent(t)
	if err := config.TrustWorkspace(a.ConfigPath, a.WorkspaceRoot, true); err != nil {
		t.Fatal(err)
	}
	if got := toolNames(a.inferenceTools(t.Context(), nil)); slices.Contains(got, "get_task_status") || slices.Contains(got, "stop_task") {
		t.Fatalf("task controls exposed before spawning task: %v", got)
	}
	id, err := a.SpawnTaskContext(t.Context(), "true", io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.KillTask(id) })

	got := toolNames(a.inferenceTools(t.Context(), nil))
	for _, want := range []string{"get_task_status", "stop_task"} {
		if !slices.Contains(got, want) {
			t.Fatalf("%s missing after background task spawn: %v", want, got)
		}
	}
}

func TestRunDiscoveredToolsVisibleInInference(t *testing.T) {
	a := testAgent(t)
	ctx := run.WithTask(t.Context(), "t1", "check status")
	run.NoteDiscoveredTool(ctx, "get_task_status")
	if got := toolNames(a.inferenceTools(ctx, nil)); !slices.Contains(got, "get_task_status") {
		t.Fatalf("run-discovered tool missing from inference catalog: %v", got)
	}
	if got := toolNames(a.inferenceTools(t.Context(), nil)); slices.Contains(got, "get_task_status") {
		t.Fatalf("run-scoped discovery leaked outside ctx: %v", got)
	}
	a.Registry.Disable("stop_task")
	a.exposeDiscoveredTools(ctx, "stop_task", "todo")
	got := toolNames(a.inferenceTools(t.Context(), nil))
	if slices.Contains(got, "stop_task") {
		t.Fatalf("disabled tool should not be exposed: %v", got)
	}
	if !slices.Contains(got, "todo") {
		t.Fatalf("exposeDiscoveredTools did not expose enabled tool: %v", got)
	}
}

func TestAskUserModeNormalization(t *testing.T) {
	a := testAgent(t)
	a.Config.AskUserMode = " AUTO_RECOMMENDED "
	if got := toolNames(a.inferenceTools(t.Context(), nil)); !slices.Contains(got, "ask_user") {
		t.Fatalf("ask_user missing for padded AUTO_RECOMMENDED: %v", got)
	}
	if ans, err := a.AskUser("Pick?", []tool.AskUserOption{{Label: "A"}, {Label: "B"}}, "B"); err != nil || !strings.Contains(ans, `"B"`) {
		t.Fatalf("AskUser failed for padded AUTO_RECOMMENDED: %q, %v", ans, err)
	}

	a.Inquirer = func(string, []tool.AskUserOption, string) (string, error) { return "A", nil }
	a.Config.AskUserMode = " DISABLED "
	if got := toolNames(a.inferenceTools(t.Context(), nil)); slices.Contains(got, "ask_user") {
		t.Fatalf("ask_user exposed for padded DISABLED: %v", got)
	}
	if _, err := a.AskUser("Pick?", nil, ""); err == nil {
		t.Fatal("AskUser succeeded when DISABLED")
	}
}

func TestAllowedResourceDirsMissingAndDangling(t *testing.T) {
	a := testAgent(t)
	a.Config.ProjectResources = false

	globalPrompts := filepath.Join(filepath.Dir(a.ConfigPath), "prompts")
	if got := a.PromptDirectories(); !slices.Contains(got, globalPrompts) {
		t.Fatalf("missing non-existent global prompt dir %q in %v", globalPrompts, got)
	}

	// Non-existent subdir under a symlink pointing into the untrusted workspace
	// and dangling symlinks must both be rejected.
	wsLink := filepath.Join(t.TempDir(), "ws-link")
	if err := os.Symlink(a.WorkspaceRoot, wsLink); err != nil {
		t.Fatal(err)
	}
	dangling := filepath.Join(t.TempDir(), "dangling")
	if err := os.Symlink(filepath.Join(a.WorkspaceRoot, "future"), dangling); err != nil {
		t.Fatal(err)
	}
	a.Config.PromptDirectories = []string{
		filepath.Join(wsLink, "prompts"),
		dangling,
		filepath.Join(dangling, "sub"),
	}
	for _, dir := range a.PromptDirectories() {
		if dir == filepath.Join(wsLink, "prompts") || dir == dangling || dir == filepath.Join(dangling, "sub") {
			t.Fatalf("untrusted or dangling resource dir allowed: %q", dir)
		}
	}

	// Even if WorkspaceRoot does not exist yet, user-global dirs remain allowed
	// while paths inside WorkspaceRoot stay blocked.
	a.WorkspaceRoot = filepath.Join(t.TempDir(), "not-created-yet")
	a.Config.PromptDirectories = []string{filepath.Join(a.WorkspaceRoot, ".loop", "prompts")}
	got := a.PromptDirectories()
	if !slices.Contains(got, globalPrompts) {
		t.Fatalf("global prompt dir dropped when workspace absent: %v", got)
	}
	if slices.Contains(got, filepath.Join(a.WorkspaceRoot, ".loop", "prompts")) {
		t.Fatalf("untrusted workspace dir allowed when workspace absent: %v", got)
	}
}
