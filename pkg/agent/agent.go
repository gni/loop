package agent

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gni/loop/pkg/agent/skills"
	"github.com/gni/loop/pkg/agent/tool"
	"github.com/gni/loop/pkg/agent/tool/bash"
	filetool "github.com/gni/loop/pkg/agent/tool/file"
	"github.com/gni/loop/pkg/agent/tool/search"
	"github.com/gni/loop/pkg/agent/tool/todo"
	"github.com/gni/loop/pkg/auth"
	"github.com/gni/loop/pkg/config"
	"github.com/gni/loop/pkg/db"
	"github.com/gni/loop/pkg/domain/message"
	"github.com/gni/loop/pkg/domain/observation"
	"github.com/gni/loop/pkg/domain/session"
	"github.com/gni/loop/pkg/resources"
)

type Agent struct {
	// Embedded focused subsystems keep Agent modular without breaking callers.
	providerState
	mcpState
	backgroundTasks
	sessionHooks
	persistenceState
	streamPresentationState
	turnRuntimeState
	coordinationState
	sessionModelsState
	subagentState

	Lifetime       context.Context
	CancelLifetime context.CancelFunc
	MessagesMu     sync.RWMutex
	Ephemeral      bool
	ToolSelection  []string
	Timing         *TimingRecorder
	Credentials    *auth.Store
	InputBlocks    []message.ContentBlock
	Store          session.Store

	UI            AgentUI
	Config        *config.Config
	ConfigControl ConfigurationController
	ConfigPath    string
	ActiveSkills  []tool.Skill

	Registry         *tool.ToolRegistry
	WorkspaceRoot    string
	DebugLogger      *DebugLogger
	FileObservations *observation.FileObservationTracker
	TurnBackups      *TurnBackupStore
	Guided           *GuidedController
}

func NewAgentAt(cfg *config.Config, configPath string, httpClient *http.Client, workspace string) *Agent {
	if cfg != nil {
		cfg.NormalizeSafety()
	}
	cwd, err := filepath.Abs(workspace)
	if err != nil {
		cwd = "."
	}
	absWorkspace, err := filepath.Abs(cwd)
	if err != nil {
		absWorkspace = cwd
	}

	debugPath := ""
	debugPayloads := false
	guidedEnabled := false
	if cfg != nil {
		debugPath = cfg.DebugLogFile
		debugPayloads = cfg.DebugLogPayloads
		guidedEnabled = cfg.GuidedMode
	}

	lifetime, cancelLifetime := context.WithCancel(context.Background())
	a := &Agent{
		Lifetime:        lifetime,
		CancelLifetime:  cancelLifetime,
		Config:          cfg,
		providerState:   providerState{HTTPClient: httpClient},
		mcpState:        mcpState{MCPClients: make(map[string]*mcpClient), MCPStartErrors: make(map[string]error), mcpPending: make(map[string]config.MCPServerConfig)},
		backgroundTasks: backgroundTasks{Tasks: make(map[string]*Task), NextTaskID: 1},
		coordinationState: coordinationState{
			SystemEvents: make(chan string, 100),
		},
		Timing:           NewTimingRecorder(),
		Credentials:      auth.NewStore(filepath.Join(resources.AgentDirectory(configPath), "auth.json")),
		ConfigPath:       configPath,
		Registry:         tool.NewToolRegistry(),
		WorkspaceRoot:    absWorkspace,
		DebugLogger:      NewDebugLoggerWithOptions(debugPath, debugPayloads),
		FileObservations: observation.NewFileObservationTracker(),
		TurnBackups:      NewTurnBackupStore(),
		Guided:           NewGuidedController(guidedEnabled),
	}
	a.LLMProvider = &OpenAICompatibleProvider{
		Config:            cfg,
		HTTPClient:        httpClient,
		ChunkDropObserver: a.recordDroppedChunk,
		ResolveCredential: a.resolveCredential,
		OnWireRequest:     a.BeginWireExchange,
		OnWireResponse:    a.FinishWireExchange,
		SessionModels:     a.SessionModelsFor,
	}

	a.FileObservations.SetDisabled(cfg != nil && !cfg.FileObservationGuard)

	a.Registry.UnknownToolHook = a.ResolveUnknownTool
	a.Registry.Register(tool.NewLoadMCPTool())
	a.Registry.Register(a.newToolSearch())
	a.Registry.Register(bash.NewBashTool())
	a.Registry.Register(filetool.NewReadTool())
	a.Registry.Register(filetool.NewWriteTool())
	a.Registry.Register(filetool.NewEditTool())
	a.Registry.Register(search.NewGrepTool())
	a.Registry.Register(search.NewListTool())
	a.Registry.Register(search.NewFindTool())
	a.Registry.Register(tool.NewLoadSkillTool())
	a.Registry.Register(tool.NewTaskStatusTool())
	a.Registry.Register(tool.NewTaskKillTool())
	a.Registry.Register(todo.NewTodoTool())
	a.Registry.Register(tool.NewAskUserTool())
	a.Registry.Register(a.newSubagentTool())
	a.Registry.Register(a.newInspectSubagentTool())

	if a.Config != nil && a.Config.LocalPlugins {
		for _, dir := range a.pluginDirsForConfig(a.Config) {
			if err := tool.RegisterPluginsContext(a.Context(), a.Registry, dir); err != nil {
				fmt.Fprintf(os.Stderr, "cannot load plugins: %v\n", err)
			}
		}
	}

	a.syncToolAvailability()
	return a
}

func (a *Agent) markSystemPromptDirty() {
	if a == nil {
		return
	}
	a.stateMu.Lock()
	a.ForceSystemPromptUpdate = true
	a.stateMu.Unlock()
}

func (a *Agent) SyncSessionSystemPrompt(messages *[]db.Message, sessionID string) {
	if a == nil || messages == nil {
		return
	}
	a.stateMu.Lock()
	forceUpdate := a.ForceSystemPromptUpdate
	a.ForceSystemPromptUpdate = false
	a.stateMu.Unlock()

	a.MessagesMu.RLock()
	needsPrompt := len(*messages) == 0 || ((*messages)[0].Role == "system" && (forceUpdate || (*messages)[0].Content == ""))
	a.MessagesMu.RUnlock()
	if !needsPrompt {
		return
	}

	currentSysPrompt := a.GetSystemPrompt()

	a.MessagesMu.Lock()
	if len(*messages) == 0 {
		*messages = []db.Message{{Role: "system", Content: currentSysPrompt}}
		sysMsg := (*messages)[0]
		a.MessagesMu.Unlock()
		if sessionID != "" && a.HasMessages(sessionID) {
			if err := a.AppendEntry(sessionID, session.Record{Type: "prompt", Message: sysMsg}); err != nil {
				a.recordPersistenceError(err)
			}
		}
		return
	}
	if (*messages)[0].Role == "system" {
		if forceUpdate || (*messages)[0].Content == "" {
			if (*messages)[0].Content != currentSysPrompt {
				(*messages)[0].Content = currentSysPrompt
				sysMsg := (*messages)[0]
				a.MessagesMu.Unlock()
				if sessionID != "" && a.HasMessages(sessionID) {
					if err := a.AppendEntry(sessionID, session.Record{Type: "prompt", Message: sysMsg}); err != nil {
						a.recordPersistenceError(err)
					}
				}
				return
			}
		}
		a.MessagesMu.Unlock()
		return
	}
	a.MessagesMu.Unlock()
}

func (a *Agent) GetWorkspaceRoot() string {
	return a.WorkspaceRoot
}

func (a *Agent) GetActiveSkills() []tool.Skill {
	if a == nil {
		return nil
	}
	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	out := make([]tool.Skill, len(a.ActiveSkills))
	copy(out, a.ActiveSkills)
	return out
}

func (a *Agent) HasLoadedSkills() bool {
	if a == nil {
		return false
	}
	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	return a.ActiveSkills != nil
}

func (a *Agent) SetActiveSkills(skills []tool.Skill) {
	if a == nil {
		return
	}
	cloned := make([]tool.Skill, len(skills))
	copy(cloned, skills)
	a.stateMu.Lock()
	changed := len(a.ActiveSkills) != len(cloned)
	if !changed {
		for i := range cloned {
			if a.ActiveSkills[i] != cloned[i] {
				changed = true
				break
			}
		}
	}
	a.ActiveSkills = cloned
	if changed {
		a.ForceSystemPromptUpdate = true
	}
	a.stateMu.Unlock()
}

// SetSkillWarnings records non-fatal skill discovery warnings so interactive
// commands can display them inside the chat scroll region instead of raw stderr.
func (a *Agent) SetSkillWarnings(warnings []string) {
	if a == nil {
		return
	}
	cloned := make([]string, len(warnings))
	copy(cloned, warnings)
	a.stateMu.Lock()
	a.skillWarnings = cloned
	a.stateMu.Unlock()
}

// SkillWarnings returns a copy of the latest non-fatal skill discovery warnings.
func (a *Agent) SkillWarnings() []string {
	if a == nil {
		return nil
	}
	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	if len(a.skillWarnings) == 0 {
		return nil
	}
	out := make([]string, len(a.skillWarnings))
	copy(out, a.skillWarnings)
	return out
}

func (a *Agent) SessionMessagesSnapshot() ([]db.Message, bool) {
	if a == nil || a.SessionMessages == nil {
		return nil, false
	}
	return a.SessionMessages(), true
}

func (a *Agent) ConfiguredSkillDirs() []string {
	if a == nil {
		return nil
	}
	a.LLMProviderMu.RLock()
	cfg := a.Config
	a.LLMProviderMu.RUnlock()
	return a.skillDirsForConfig(cfg)
}

func (a *Agent) skillDirsForConfig(cfg *config.Config) []string {
	if a == nil || cfg == nil {
		return nil
	}
	dirs := skills.SearchDirsForWorkspace(cfg.SkillsDir, a.WorkspaceRoot, cfg.ProjectResources)
	for _, raw := range cfg.SkillDirectories {
		dirs = append(dirs, skills.ResolveDir(raw))
	}
	return a.allowedResourceDirs(cfg, dirs)
}

func (a *Agent) ReloadSkills() []tool.Skill {
	skills, _ := a.ReloadSkillsChecked()
	return skills
}

func (a *Agent) ReloadSkillsChecked() ([]tool.Skill, error) {
	if a == nil {
		return nil, nil
	}
	a.LLMProviderMu.RLock()
	cfg := a.Config
	a.LLMProviderMu.RUnlock()
	if cfg == nil {
		return a.GetActiveSkills(), nil
	}
	dirs := a.skillDirsForConfig(cfg)
	if len(dirs) == 0 {
		a.SetActiveSkills(nil)
		a.SetSkillWarnings(nil)
		return nil, nil
	}
	loadedSkills, warnings, err := skills.LoadFromDirsCaptured(dirs...)
	if err != nil {
		return a.GetActiveSkills(), err
	}
	a.SetActiveSkills(loadedSkills)
	a.SetSkillWarnings(warnings)
	return a.GetActiveSkills(), nil
}

func (a *Agent) estimateTurnContext(messages []db.Message, allowlist []string) (int, int) {
	promptTokens, _, _ := a.GetGlobalTokenUsage(messages, allowlist)
	return promptTokens, a.GetEffectiveContextLimit(promptTokens)
}

func (a *Agent) AskUser(question string, options []tool.AskUserOption, recommended string) (string, error) {
	if a == nil {
		return "", fmt.Errorf("agent is unavailable")
	}
	mode := strings.ToLower(strings.TrimSpace(a.LiveSettings().AskUserMode))
	if mode == "disabled" {
		return "", fmt.Errorf("ask_user tool is disabled by configuration")
	}
	if a.Inquirer == nil && mode == "auto_recommended" {
		normalized, _ := tool.ResolveAskUserRecommendation(options, recommended)
		for _, option := range normalized {
			if option.Recommended {
				return fmt.Sprintf("Automatically selected %q by configuration. No user replied.", option.Label), nil
			}
		}
		return "", fmt.Errorf("auto_recommended requires a recommended option")
	}
	return a.askUserInteractively(question, options, recommended)
}

// Approval questions require a live answer regardless of the ask_user mode.
func (a *Agent) askUserInteractively(question string, options []tool.AskUserOption, recommended string) (string, error) {
	options, recommended = tool.ResolveAskUserRecommendation(options, recommended)
	if a.Inquirer != nil {
		return a.Inquirer(question, options, recommended)
	}
	if a.UI == nil {
		return "", fmt.Errorf("no interactive input is available to answer this question")
	}

	optStrings := make([]string, 0, len(options))
	for _, opt := range options {
		optStrings = append(optStrings, opt.Label)
	}

	w := a.CurrentWriter()
	if w == nil {
		w = os.Stdout
	} else {
		w = GetScreenWriter(w)
	}
	theme := a.CurrentTheme()

	if loader := a.currentLoader(); loader != nil {
		loader.Pause()
		defer loader.Resume()
	}

	if rich, ok := a.UI.(RichQuestionPresenter); ok {
		return rich.AskUserOptionsQuestion(w, theme, question, options, recommended)
	}
	return a.UI.AskUserQuestion(w, theme, question, optStrings, recommended)
}

func (a *Agent) IsPersistentBashEnabled() bool {
	if a == nil {
		return true
	}
	a.LLMProviderMu.RLock()
	defer a.LLMProviderMu.RUnlock()
	if a.Config == nil {
		return true
	}
	return a.Config.PersistentBash
}

func (a *Agent) IsStrictSyntaxEnabled() bool {
	if a == nil {
		return false
	}
	a.LLMProviderMu.RLock()
	defer a.LLMProviderMu.RUnlock()
	return a.Config != nil && a.Config.StrictSyntax
}

func (a *Agent) IsAtomicWritesEnabled() bool {
	if a == nil {
		return true
	}
	a.LLMProviderMu.RLock()
	defer a.LLMProviderMu.RUnlock()
	if a.Config == nil {
		return true
	}
	return a.Config.AtomicWrites
}

func (a *Agent) ReloadPlugins() error { return a.ReloadPluginsContext(a.Context()) }

// ReloadPluginsContext cancels plugin discovery before replacing active tools.
func (a *Agent) ReloadPluginsContext(ctx context.Context) error {
	if a == nil || a.Registry == nil {
		return fmt.Errorf("agent is unavailable")
	}
	a.LLMProviderMu.RLock()
	cfg := a.Config
	a.LLMProviderMu.RUnlock()
	if cfg != nil && !cfg.LocalPlugins {
		return fmt.Errorf("local plugins are disabled for this workspace (run with trust to enable)")
	}

	staged := tool.NewToolRegistry()
	for _, dir := range a.pluginDirsForConfig(cfg) {
		if err := tool.RegisterPluginsContext(ctx, staged, dir); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	a.Registry.ReplacePrefix("plugin__", staged.GetAllExecutors())
	a.markSystemPromptDirty()
	return nil
}

// IsShellExecutionAllowed gates shell and background tasks on persistent,
// explicit workspace trust. A cwd restriction is not a process sandbox.
func (a *Agent) IsShellExecutionAllowed() bool {
	return a != nil && a.ConfigPath != "" && a.WorkspaceRoot != "" &&
		config.WorkspaceTrusted(a.ConfigPath, a.WorkspaceRoot)
}

func (a *Agent) GetShellTimeout() time.Duration {
	if a != nil {
		a.LLMProviderMu.RLock()
		defer a.LLMProviderMu.RUnlock()
		if a.Config != nil && a.Config.ShellTimeout > 0 {
			return time.Duration(a.Config.ShellTimeout) * time.Second
		}
	}
	return 120 * time.Second
}
