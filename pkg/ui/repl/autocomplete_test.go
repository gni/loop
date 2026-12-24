package repl

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gni/loop/pkg/agent"
	"github.com/gni/loop/pkg/config"
	"github.com/gni/loop/pkg/domain/model"
	"github.com/gni/loop/pkg/resources"
	"github.com/gni/loop/pkg/ui"
	"github.com/gni/loop/pkg/ui/commands"
	"github.com/gni/loop/pkg/ui/interceptor"
	"github.com/gni/loop/pkg/ui/render"
	"github.com/gni/loop/pkg/ui/slash"
	"github.com/gni/loop/pkg/ui/style"
)

func completionAgent(t *testing.T) *agent.Agent {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	cfg := config.DefaultConfig()
	cfg.ContextFiles = false
	a := agent.NewAgentAt(cfg, filepath.Join(home, ".loop", "config.json"), nil, t.TempDir())
	t.Cleanup(a.CancelLifetime)
	return a
}

func TestCommandAndArgumentCompletion(t *testing.T) {
	a := completionAgent(t)
	a.Config.ActiveProvider = "local"
	a.Config.Providers = map[string]config.ProviderConfig{"local": {Models: []model.Model{{ID: "Coder/Small"}}}}
	a.Config.MCPServers = map[string]config.MCPServerConfig{"workspace": {}}
	a.Tasks["job42"] = &agent.Task{ID: "job42", Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}}
	if err := os.WriteFile(filepath.Join(a.WorkspaceRoot, "notes.md"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	for input, want := range map[string]string{
		"/qui":                  "/quit",
		"/guide sta":            "/guide status",
		"/loop ec":              "/loop eco ",
		"/p sel":                "/p select ",
		"/p select lo":          "/p select local",
		"/model set coder":      "/model set Coder/Small",
		"/model find not":       "/model find not",
		"/config set native_sc": "/config set native_scroll ",
		"/set native_sc":        "/set native_scroll ",
		"/tool enable sea":      "/tool enable search_tools",
		"/mcps enable wo":       "/mcps enable workspace",
		"/tasks stream j":       "/tasks stream job42",
		"/task_view j":          "/task_view job42",
		"/ps j":                 "/ps job42",
		"/debug payloads of":    "/debug payloads off",
		"/attach not":           "/attach notes.md",
		"see @not":              "see @notes.md ",
	} {
		got, pos, ok := CompletePromptLine(input, len(input), a)
		if got != want || pos != len(want) || ok != (input != want) {
			t.Errorf("Tab after %q = (%q, %d, %t), want %q", input, got, pos, ok, want)
		}
	}
}

func TestInteractiveCommandPriority(t *testing.T) {
	a := completionAgent(t)
	global := filepath.Join(filepath.Dir(a.ConfigPath), "prompts")
	project := filepath.Join(a.WorkspaceRoot, ".loop", "prompts")
	extensions := filepath.Join(a.WorkspaceRoot, ".loop", "extensions")
	write := func(dir, file, content string) {
		t.Helper()
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, file), []byte(content), 0700); err != nil {
			t.Fatal(err)
		}
	}
	write(global, "review.md", "global $1")
	write(project, "review.md", "---\ndescription: Check this project\n---\nproject $1")
	write(project, "quit.md", "shadow alias")
	write(project, "config.md", "shadow built-in")
	for _, name := range []string{"review", "quit", "help", "export"} {
		write(extensions, name, "#!/bin/sh\n")
	}
	a.Config.ProjectResources = false
	a.Config.PromptDirectories = []string{project}
	if got, _ := resources.ExpandPrompt("/review main", a.PromptDirectories()); got != "global main" {
		t.Fatalf("untrusted template expanded: %q", got)
	}
	a.Config.ProjectResources = true
	a.Config.PromptDirectories = nil
	if got, ok := commands.ExpandPromptTemplate(a, "/review", `"two files"`); !ok || got != "project two files" {
		t.Fatalf("trusted template expanded to %q, %t", got, ok)
	}
	if got := ui.ListAgentExtensions(a); len(got) != 0 {
		t.Fatalf("executables enabled while local plugins disabled: %v", got)
	}
	a.Config.LocalPlugins = true
	for _, name := range []string{"/config", "/quit"} {
		if _, ok := commands.ExpandPromptTemplate(a, name, ""); ok {
			t.Errorf("template took precedence over %s", name)
		}
	}
	if got := ui.ListAgentExtensions(a); len(got) != 1 || got[0].Name != "/export" {
		t.Fatalf("visible extensions = %v", got)
	}
	items := ui.ExtraSlashItems(a)
	if len(items) != 2 || items[0].Name != "/export" || items[1].Name != "/review" || items[1].Description != "Check this project" {
		t.Fatalf("wrong add-ons or metadata: %v", items)
	}
	if got, _, _ := CompletePromptLine("/expo", 5, a); got != "/export" {
		t.Errorf("extension completion = %q", got)
	}
}

func TestCommandHelpAndPaste(t *testing.T) {
	var out bytes.Buffer
	theme := style.GetTheme("plain")
	render.RenderHelp(&out, theme)
	help := style.StripAnsi(out.String())
	for _, builtin := range slash.Builtins() {
		if !strings.Contains(help, "  "+builtin.Name+" ") || !commands.IsBuiltinSlashCommand(builtin.Name) {
			t.Errorf("missing help or paste recognition for %s", builtin.Name)
		}
	}
	for _, input := range []string{"/export log.md", "/review files", "/tmp/file", "/quit\n/config", "/task/notes"} {
		if commands.IsBuiltinSlashCommand(input) {
			t.Errorf("paste should be literal: %q", input)
		}
	}
	for _, input := range []string{" /config native_scroll true ", "/queue clear", "/taskstatus id", "/quit"} {
		if !commands.IsBuiltinSlashCommand(input) {
			t.Errorf("missing pasted command %q", input)
		}
	}
	if handled, quit := commands.HandleSlashCommand(nil, "/quit", nil, nil, &theme, &out, nil, nil, nil); !handled || !quit {
		t.Error("quit alias did not exit")
	}
}

func TestActiveCommands(t *testing.T) {
	reader := &interceptor.KeyInterceptorReader{Agent: completionAgent(t)}
	for _, input := range []string{"/cancel", "/stop", "/stop job42", "/queues", "/kill", "/taskstop", "/guide plan", "/themes list"} {
		aborted := false
		var notice string
		handled := handleActiveTurnSlashCommand(reader, strings.Fields(input), nil, func(_ func(), clear bool) { aborted = clear }, func(msg string) { notice = msg })
		wantAbort := input == "/cancel" || input == "/stop"
		if aborted != wantAbort || handled != (wantAbort || input == "/queues") || (input == "/queues" && !strings.Contains(notice, "empty")) {
			t.Errorf("%s: handled=%t, aborted=%t, notice=%q", input, handled, aborted, notice)
		}
	}

	// Live reasoning effort update via /thinking applies immediately without queueing.
	var thinkNotice string
	if !handleActiveTurnSlashCommand(reader, []string{"/thinking", "high"}, nil, func(_ func(), _ bool) {}, func(msg string) { thinkNotice = msg }) {
		t.Fatal("expected /thinking high to be handled immediately during active turn")
	}
	if live := reader.Agent.LiveSettings(); live.ReasoningEffort != "high" || !live.ShowThinking || !strings.Contains(thinkNotice, "high") {
		t.Fatalf("after /thinking high: effort=%q showThinking=%v notice=%q", live.ReasoningEffort, live.ShowThinking, thinkNotice)
	}

	// Live currency update must apply immediately without queueing.
	var curNotice string
	if !handleActiveTurnSlashCommand(reader, []string{"/price", "currency", "eur"}, nil, func(_ func(), _ bool) {}, func(msg string) { curNotice = msg }) {
		t.Fatal("expected /price currency eur to be handled immediately during active turn")
	}
	if got := reader.Agent.LiveSettings().Currency; got != "€" || !strings.Contains(curNotice, "€") {
		t.Fatalf("after /price currency eur: currency=%q notice=%q", got, curNotice)
	}

	// Bare modal commands must open immediately instead of queueing.
	// Holding the active modal slot verifies dispatch without spawning TTY menus.
	if !ui.GetUI().TryBeginActiveModal() {
		t.Fatal("expected TryBeginActiveModal to succeed")
	}
	defer ui.GetUI().EndActiveModal()
	for _, input := range []string{"/price", "/pricing", "/model price", "/agent", "/provider", "/stats", "/tokens", "/usage", "/cost"} {
		var notice string
		if !handleActiveTurnSlashCommand(reader, strings.Fields(input), nil, func(_ func(), _ bool) {}, func(msg string) { notice = msg }) {
			t.Errorf("expected %s to open modal instead of queueing during active turn", input)
		}
		if !strings.Contains(notice, "already open") {
			t.Errorf("expected %s to hit active modal guard, got notice=%q", input, notice)
		}
	}
}

type pasteTestMenu struct{ open bool }

func (m *pasteTestMenu) SlashMenuActive() bool                            { return m.open }
func (m *pasteTestMenu) SyncSlashMenu(string)                             { m.open = true }
func (m *pasteTestMenu) CloseSlashMenu()                                  { m.open = false }
func (m *pasteTestMenu) SlashMenuTabComplete() (string, bool)             { return "/quit", true }
func (m *pasteTestMenu) AcceptSlashMenuEnter(string) (string, bool, bool) { return "/quit", true, true }

func TestPasteCannotSelectSuggestedCommand(t *testing.T) {
	for _, input := range []string{"/qui", "/guide status", "/export log.md", "/quit\n/config"} {
		reader := &interceptor.KeyInterceptorReader{}
		menu := &pasteTestMenu{open: true}
		editor := NewPromptEditor(nil, nil, reader, menu)
		editor.pending = append(reader.QueuePromptPaste(input), '\r')
		line, err := editor.ReadLine()
		if err != nil || line != input {
			t.Errorf("pasting %q submitted %q, err=%v", input, line, err)
		}
	}
}

func TestSessionHistoryRecallsAndReexecutesSlashCommands(t *testing.T) {
	for _, keep := range []string{"/config", "/agent", "/agent mode parallel", "explain main.go"} {
		if !shouldRecordSessionHistory(keep) {
			t.Errorf("expected %q to be recorded in current session history", keep)
		}
	}
	for _, skip := range []string{"", "   ", "/", "/exit", "/quit", "/clear", "/cancel", "/stop", "/system_event done"} {
		if shouldRecordSessionHistory(skip) {
			t.Errorf("expected %q to be excluded from session history", skip)
		}
	}

	hist := ui.NewCustomHistory()
	hist.Add("fix auth bug")
	hist.Add("/config")

	a := completionAgent(t)
	reader := &interceptor.KeyInterceptorReader{Hist: hist, HistoryIndex: -1}
	menu := &pasteTestMenu{open: true}
	editor := NewPromptEditor(a, hist, reader, menu)

	// Up arrow recalls /config without opening the slash menu; Enter executes it verbatim.
	editor.pending = append([]byte(string(interceptor.PromptUpKey)), '\r')
	line, err := editor.ReadLine()
	if err != nil || line != "/config" {
		t.Fatalf("Up+Enter recalled %q, err=%v; want /config", line, err)
	}
	if menu.open {
		t.Fatalf("expected slash menu to stay closed when recalling /config from history")
	}

	// Two Up arrows step cleanly past /config to the earlier prompt.
	reader.ResetHistoryIndex()
	editor.pending = append([]byte(string(interceptor.PromptUpKey)+string(interceptor.PromptUpKey)), '\r')
	line, err = editor.ReadLine()
	if err != nil || line != "fix auth bug" {
		t.Fatalf("Up+Up+Enter recalled %q, err=%v; want %q", line, err, "fix auth bug")
	}
}
