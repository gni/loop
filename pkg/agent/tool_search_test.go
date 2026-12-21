package agent

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/gni/loop/pkg/agent/tool"
	"github.com/gni/loop/pkg/ui/style"
)

func registerSearchTool(a *Agent, name, description string) {
	a.Registry.Register(&mcpToolExecutor{server: "docs", def: tool.NewFunctionTool(name, description, nil)})
	a.Registry.Hide(name)
}

func searchNames(t *testing.T, a *Agent, args string) []string {
	t.Helper()
	search, _ := a.Registry.Lookup("search_tools")
	output, err := search.Execute(a, args)
	if err != nil {
		t.Fatal(err)
	}
	var result struct{ Tools []string }
	if err := json.Unmarshal([]byte(output), &result); err != nil {
		t.Fatalf("expected compact results, got %.120q: %v", output, err)
	}
	return result.Tools
}

func TestToolSearchRanking(t *testing.T) {
	a := testAgent(t)
	registerSearchTool(a, "report", "Display results")
	registerSearchTool(a, "build_report", "Summarize")
	registerSearchTool(a, "build", "Create a report")
	registerSearchTool(a, "analyze", "Analyze build and report")
	registerSearchTool(a, "archive_build", "Archive")
	registerSearchTool(a, "disabled_report", "Build")
	a.Registry.Disable("disabled_report")
	got := searchNames(t, a, `{"server":"docs","query":" REPORT "}`)
	if !slices.Equal(got, []string{"report"}) || !a.Registry.IsHidden("build_report") {
		t.Fatalf("exact search exposed unrelated tools: %v", got)
	}
	a.ForceSystemPromptUpdate = false
	searchNames(t, a, `{"server":"docs","query":"report"}`)
	if a.ForceSystemPromptUpdate {
		t.Error("repeating the same discovery should leave the prompt unchanged")
	}
	got = searchNames(t, a, `{"server":"docs","query":"report","limit":2}`)
	if !slices.Equal(got, []string{"report", "build_report"}) {
		t.Fatalf("explicit limit with exact match returned %v", got)
	}
	got = searchNames(t, a, `{"server":"docs","query":"report report build"}`)
	want := []string{"build_report", "build", "analyze", "archive_build", "report"}
	if !slices.Equal(got, want) {
		t.Fatalf("ranking = %v, want %v", got, want)
	}
}

func TestToolSearchLimitsAndConfigSnapshot(t *testing.T) {
	a := testAgent(t)
	for i := range 24 {
		registerSearchTool(a, fmt.Sprintf("docs_%02d", i), "reference")
	}
	a.ForceSystemPromptUpdate = false
	if got := searchNames(t, a, `{"query":"no-such-tool"}`); len(got) != 0 || a.ForceSystemPromptUpdate {
		t.Error("empty search should leave the prompt unchanged")
	}
	ctx, _, err := a.SnapshotRun(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	a.SetTurnState(nil, ctx, style.UITheme{})
	defer a.ClearTurnState()
	got := searchNames(t, a, `{"query":"reference","server":"docs"}`)
	if len(got) != 5 || got[0] != "docs_00" || !a.Registry.IsHidden("docs_05") || !a.ForceSystemPromptUpdate {
		t.Fatalf("unexpected default results: %v", got)
	}
	if got := searchNames(t, a, `{"query":"reference","server":"docs","limit":42}`); len(got) != 20 {
		t.Fatalf("expected at most 20 results, got %d", len(got))
	}
}

func TestToolSearchIndependentOfMCP(t *testing.T) {
	a := testAgent(t)
	a.EnableTools("load_mcp")
	if a.Registry.IsDisabled("search_tools") {
		t.Fatal("enabling an MCP tool disabled general tool discovery")
	}
	a = testAgent(t)
	a.DisableTools("search_tools")
	a.EnableTools("load_mcp")
	if !a.Registry.IsDisabled("search_tools") {
		t.Fatal("enabling an MCP tool overrode the user's disabled tool list")
	}
}

func TestToolSearchRespectsAllowedTools(t *testing.T) {
	a := testAgent(t)
	registerSearchTool(a, "restricted", "Private lookup")
	registerSearchTool(a, "allowed", "Permitted lookup")
	a.ToolSelection = []string{"search_tools", "allowed"}
	got := searchNames(t, a, `{"query":"lookup"}`)
	if !slices.Equal(got, []string{"allowed"}) || !a.Registry.IsHidden("restricted") {
		t.Fatalf("unexpected results: %v", got)
	}
}
