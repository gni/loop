package cmd

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"loop/pkg/config"
)

var (
	configPath              string
	endpoint                string
	modelName               string
	autoYes                 bool
	guidedModeFlag          bool
	showThinking            bool
	showTokens              bool
	allowedToolsStr         string
	disabledToolsStr        string
	sessionIDFlag           string
	maxStepsFlag            int
	resumeSession           bool
	reasoningEffortFlag     string
	contextLimitFlag        int
	directCommandsFlag      bool
	maxCompletionTokensFlag int
	compactPrompt           bool
	debugFileFlag           string
	debugPayloadsFlag       bool
	pqcFlag                 bool
	pqcUpperFlag            bool
	pqcStrictFlag           bool
	pqcPassphraseEnvFlag    string
	pqcTOTPFlag             string
	maxSubagentDepthFlag    int
	timeoutFlag             int
	recapIntervalFlag       int
	nostopModeFlag          string
	nostopIntervalFlag      int
)

func resolveWorkspaceTrust(cmd *cobra.Command, workspace string) bool {
	if cmd != nil && cmd.Flags().Changed("trust") {
		return trustProject
	}
	if ignoreProject {
		return false
	}
	return config.WorkspaceTrusted(configPath, workspace)
}

func applyFlagOverrides(cmd *cobra.Command, cfg *config.Config) {
	if cmd.Flags().Changed("nostop") {
		cfg.Nostop = config.NostopConfig{Mode: strings.ToLower(strings.TrimSpace(nostopModeFlag))}
	}
	if cmd.Flags().Changed("nostop-interval") {
		seconds := nostopIntervalFlag
		cfg.Nostop.IntervalSeconds = &seconds
	}

	if cmd.Flags().Changed("endpoint") {
		cfg.Endpoint = endpoint
	}
	if cmd.Flags().Changed("model") {
		cfg.Model = modelName
	}
	if cmd.Flags().Changed("yes") {
		cfg.AutoApprove = autoYes
		if autoYes {
			cfg.GuidedMode = false
		}
	}
	if cmd.Flags().Changed("guided") {
		cfg.GuidedMode = guidedModeFlag
		if guidedModeFlag {
			cfg.AutoApprove = false
			cfg.ParallelToolCalls = false
		}
	}
	if cmd.Flags().Changed("thinking") {
		cfg.ShowThinking = showThinking
	}
	if cmd.Flags().Changed("tokens") {
		cfg.ShowTokens = showTokens
	}
	if cmd.Flags().Changed("steps") {
		cfg.MaxReasoningSteps = maxStepsFlag
	}
	if cmd.Flags().Changed("recap") {
		cfg.RecapInterval = recapIntervalFlag
		cfg.Recap = recapIntervalFlag > 0
	}
	if cmd.Flags().Changed("reasoning") {
		if normalized, err := config.ParseReasoningEffort(reasoningEffortFlag); err == nil {
			cfg.ReasoningEffort = normalized
		} else {
			cfg.ReasoningEffort = reasoningEffortFlag
		}
	}
	if cmd.Flags().Changed("context-limit") {
		cfg.ContextWindowLimit = contextLimitFlag
	}
	if cmd.Flags().Changed("direct") {
		cfg.DirectCommands = directCommandsFlag
	}
	if cmd.Flags().Changed("max-completion-tokens") {
		cfg.MaxCompletionTokens = maxCompletionTokensFlag
	}
	if cmd.Flags().Changed("compact") {
		cfg.CompactPrompt = compactPrompt
	}
	if cmd.Flags().Changed("debug-file") {
		cfg.DebugLogFile = debugFileFlag
	}
	if cmd.Flags().Changed("debug-payloads") {
		cfg.DebugLogPayloads = debugPayloadsFlag
	}
	if pqcFlag || pqcUpperFlag {
		cfg.Crypt.Enabled = true
	}
	if pqcStrictFlag {
		cfg.Crypt.Enabled = true
		cfg.Crypt.StrictTLS = true
	}
	if cmd.Flags().Changed("max-subagent-depth") {
		cfg.MaxSubagentDepth = maxSubagentDepthFlag
	}
	if cmd.Flags().Changed("timeout") {
		cfg.Timeout = timeoutFlag
	}
	if cmd.Flags().Changed("disable-tools") || cmd.Flags().Changed("disabled-tools") {
		cfg.DisabledTools = parseAllowedTools(disabledToolsStr)
	}
}

func parseAllowedTools(toolsStr string) []string {
	if strings.EqualFold(strings.TrimSpace(toolsStr), "none") || strings.EqualFold(strings.TrimSpace(toolsStr), "empty") {
		return []string{}
	}
	return config.ParseToolList(toolsStr)
}

func initRootFlags(cmd *cobra.Command) {
	defaultConfig := config.DefaultConfigPath()
	cmd.PersistentFlags().StringVar(&outputMode, "mode", "text", "Output interface: text, json, rpc")
	cmd.PersistentFlags().BoolVarP(&printOnce, "print", "p", false, "Print the final answer and exit")
	cmd.PersistentFlags().BoolVar(&noSession, "no-session", false, "Keep this conversation in memory")
	cmd.PersistentFlags().BoolVar(&noTools, "no-tools", false, "Disable every tool for this run")
	cmd.PersistentFlags().BoolVar(&trustProject, "trust", false, "Load project resources for this run")
	cmd.PersistentFlags().BoolVar(&ignoreProject, "no-trust", false, "Ignore executable project resources")
	cmd.PersistentFlags().StringVar(&sessionName, "name", "", "Session display name")
	cmd.SetHelpCommand(&cobra.Command{Use: "no-help-command", Hidden: true})
	cmd.PersistentFlags().StringVar(&configPath, "config", defaultConfig, "Path to config JSON file")
	cmd.PersistentFlags().StringVar(&endpoint, "endpoint", "", "Override llama.cpp or OpenAI server URL")
	cmd.PersistentFlags().StringVar(&modelName, "model", "", "Override model name")
	cmd.PersistentFlags().BoolVarP(&autoYes, "yes", "y", false, "Auto-approve all tool execution prompts without asking")
	cmd.PersistentFlags().BoolVarP(&guidedModeFlag, "guided", "g", false, "Enable guided mode: require exploration, plan approval, diff previews, and step-by-step confirmation")
	cmd.PersistentFlags().BoolVar(&showThinking, "thinking", false, "Show streaming LLM thinking/reasoning process")
	cmd.PersistentFlags().BoolVarP(&showTokens, "tokens", "t", false, "Show token usage metrics under each LLM response")
	cmd.PersistentFlags().StringVar(&allowedToolsStr, "tools", "", "Comma-separated list of allowed tools (leave empty for all)")
	cmd.PersistentFlags().StringVar(&disabledToolsStr, "disable-tools", "", "Comma-separated list of disabled tools (e.g. bash,edit)")
	cmd.PersistentFlags().StringVar(&disabledToolsStr, "disabled-tools", "", "Comma-separated list of disabled tools (alias for --disable-tools)")
	cmd.PersistentFlags().StringVarP(&sessionIDFlag, "session", "s", "", "Resume a specific persistent conversation session ID")
	cmd.PersistentFlags().BoolVarP(&resumeSession, "resume", "r", false, "Resume the latest conversation session instead of starting a new one")
	cmd.PersistentFlags().StringVar(&reasoningEffortFlag, "reasoning", "", "Override LLM reasoning effort (e.g. low, medium, high)")
	cmd.PersistentFlags().IntVar(&maxStepsFlag, "steps", 0, "Override maximum reasoning steps limit (e.g. 30)")
	cmd.PersistentFlags().IntVar(&contextLimitFlag, "context-limit", 0, fmt.Sprintf("Override context window limit (default: %d)", config.DefaultContextWindowLimit))
	cmd.PersistentFlags().IntVar(&maxCompletionTokensFlag, "max-completion-tokens", 0, fmt.Sprintf("Override maximum completion/output tokens limit (default: %d)", config.DefaultMaxCompletionTokens))
	cmd.PersistentFlags().BoolVar(&directCommandsFlag, "direct", false, "Enable direct execution of local shell commands (default: true in config)")
	cmd.PersistentFlags().BoolVar(&compactPrompt, "compact", false, "Enable highly compressed system instructions for smaller models")
	cmd.PersistentFlags().StringVar(&debugFileFlag, "debug-file", "", "Path to debug execution log file (disabled by default; also LOOP_DEBUG_FILE)")
	cmd.PersistentFlags().BoolVar(&debugPayloadsFlag, "debug-payloads", false, "Include exact API wire JSON payloads (auth redacted), responses, and tool outputs in debug log")
	cmd.PersistentFlags().BoolVar(&pqcFlag, "pqc", false, "Enable post-quantum hybrid cryptography, PQC TLS 1.3, and encrypted vault unlock")
	cmd.PersistentFlags().BoolVar(&pqcUpperFlag, "PQC", false, "Alias for --pqc")
	_ = cmd.PersistentFlags().MarkHidden("PQC")
	cmd.PersistentFlags().BoolVar(&pqcStrictFlag, "pqc-strict", false, "Enforce PQC-only TLS 1.3 key exchange (reject classical fallback on non-loopback endpoints)")
	cmd.PersistentFlags().StringVar(&pqcPassphraseEnvFlag, "pqc-passphrase-env", "LOOP_PQC_PASSPHRASE", "Environment variable providing PQC vault passphrase for non-interactive unlock")
	cmd.PersistentFlags().StringVar(&pqcTOTPFlag, "pqc-totp", "", "Authenticator TOTP or recovery code for non-interactive PQC unlock (or LOOP_PQC_TOTP)")
	cmd.PersistentFlags().IntVar(&maxSubagentDepthFlag, "max-subagent-depth", 0, "Maximum subagent nesting depth (default: 0, leaf subagents cannot spawn further subagents)")
	cmd.PersistentFlags().IntVar(&timeoutFlag, "timeout", 0, "Override LLM request timeout in seconds (default: 120)")
	cmd.PersistentFlags().StringVar(&nostopModeFlag, "nostop", "", "Nonstop pacing: eco, balanced, continuous (require --nostop-interval), or off")
	cmd.PersistentFlags().IntVar(&nostopIntervalFlag, "nostop-interval", 0, "Required pause in seconds for nostop; zero allowed only in continuous mode")
	cmd.PersistentFlags().IntVar(&recapIntervalFlag, "recap", 5, "Inject a turn/token recap into the agent history every N reasoning steps (negative disables)")
}
