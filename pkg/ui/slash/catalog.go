// Package slash describes the terminal commands shared by dispatch, help and completion.
package slash

import (
	"slices"

	"github.com/gni/loop/pkg/ui/style"
)

type Item struct {
	Name, Args, Description string
	TakesArgs, HasSubs      bool
	aliases                 []string
}

// AcceptText fills the prompt when the command requires an argument.
func (item Item) AcceptText() string {
	if item.TakesArgs {
		return item.Name + " "
	}
	return item.Name
}

// TabText also leaves room to select optional subcommands.
func (item Item) TabText() string {
	if item.HasSubs {
		return item.Name + " "
	}
	return item.AcceptText()
}

var builtins = []Item{
	{Name: "/config", Args: "[show|set <key> <value>]", Description: "everyday settings and preferences", HasSubs: true},
	{Name: "/theme", Args: "[name|next|prev|list]", Description: "switch, cycle, or list UI color themes", HasSubs: true, aliases: []string{"/themes"}},
	{Name: "/skills", Args: "[list|load <name>|reload]", Description: "list, load, or reload skills", HasSubs: true, aliases: []string{"/skill"}},
	{Name: "/provider", Description: "manage AI endpoints, keys, and models", HasSubs: true, aliases: []string{"/providers", "/p"}},
	{Name: "/model", Args: "[name|find|list|price]", Description: "view, discover, switch model, or configure per-model pricing", HasSubs: true},
	{Name: "/price", Description: "configure per-model token prices and currency for cost tracking", HasSubs: true, aliases: []string{"/pricing"}},
	{Name: "/session", Args: "[list|new|load|branch|rename|clear]", Description: "manage persistent conversation sessions", HasSubs: true, aliases: []string{"/sessions"}},
	{Name: "/resume", Args: "[id]", Description: "filter and resume a previous conversation"},
	{Name: "/new", Description: "start a new conversation session"},
	{Name: "/clear", Description: "clear conversation history and start fresh", aliases: []string{"/rewind", "/clean", "/reset"}},
	{Name: "/compact", Args: "[focus]", Description: "compress history to reclaim context tokens (/compress)", aliases: []string{"/compress"}},
	{Name: "/context", Args: "[auto|off|<limit>]", Description: "view or configure context window limit", HasSubs: true, aliases: []string{"/ctx"}},
	{Name: "/tools", Args: "[list|enable|disable|toggle|reset]", Description: "manage and toggle available tools", HasSubs: true, aliases: []string{"/tool"}},
	{Name: "/agent", Description: "manage subagents (sequential/parallel, endpoints, tokens, skills, profiles)", HasSubs: true, aliases: []string{"/agents"}},
	{Name: "/subagents", Description: "inspect live and recent subagent runs", aliases: []string{"/subagent"}},
	{Name: "/mcp", Args: "[list|add|enable|disable|remove|tools]", Description: "manage MCP servers", HasSubs: true, aliases: []string{"/mcps"}},
	{Name: "/thinking", Args: "[level]", Description: "view or set reasoning effort from off to max", HasSubs: true, aliases: []string{"/reasoning", "/effort"}},
	{Name: "/guided", Args: "[on|off|status|plan|approve]", Description: "guide a task through exploration, planning, and execution", HasSubs: true, aliases: []string{"/guide"}},
	{Name: "/plan", Description: "show the current plan and progress"},
	{Name: "/nostop", Args: "[<mode> <seconds>|off|status]", Description: "configure eco, balanced, or continuous pacing (/loop)", HasSubs: true, aliases: []string{"/loop"}},
	{Name: "/task", Args: "[list|view|stream|kill|remove|clear]", Description: "manage background tasks (/ps, /status, /kill)", HasSubs: true, aliases: []string{"/tasks"}},
	{Name: "/changes", Args: "[diff]", Description: "review git working tree changes", HasSubs: true},
	{Name: "/attach", Args: "<path|list|clear>", Description: "attach an image or file to your next prompt (or use @path inline)", TakesArgs: true, HasSubs: true},
	{Name: "/undo", Description: "revert the last conversational turn"},
	{Name: "/rollback", Args: "[list|status|back|redo|to <#id|latest>]", Description: "switch files between per-turn native write/edit backups", HasSubs: true},
	{Name: "/branch", Args: "[entry_id]", Description: "list or switch active branch in session history"},
	{Name: "/fork", Args: "[id]", Description: "fork conversation into a new session", aliases: []string{"/clone"}},
	{Name: "/rename", Args: "<name>", Description: "rename current conversation session", TakesArgs: true, aliases: []string{"/name"}},
	{Name: "/find", Args: "<text>|next|prev|clear", Description: "search conversation including older history", TakesArgs: true, HasSubs: true},
	{Name: "/latest", Description: "return to the latest output"},
	{Name: "/tokens", Description: "display token utilization and cost stats", aliases: []string{"/stats", "/token", "/usage", "/cost"}},
	{Name: "/queue", Args: "[list|undo|clear]", Description: "view, undo, or clear queued prompts", HasSubs: true, aliases: []string{"/queues"}},
	{Name: "/toggle", Description: "toggle tool output or use /collapse and /expand"},
	{Name: "/doctor", Args: "[offline]", Description: "check settings, provider connection, and tools", HasSubs: true},
	{Name: "/plugins", Description: "list registered custom tool plugins", aliases: []string{"/plugin"}},
	{Name: "/extensions", Description: "list custom slash command extensions", aliases: []string{"/extension"}},
	{Name: "/reload", Description: "hot-reload plugins and extensions"},
	{Name: "/debug", Args: "[status|on|off|payloads]", Description: "configure debug log file and payload recording", HasSubs: true},
	{Name: "/crypt", Args: "[status|auth|seal|lock]", Description: "post-quantum hybrid encryption and vault", HasSubs: true},
	{Name: "/hotkeys", Description: "display interactive keyboard shortcuts", aliases: []string{"/keys"}},
	{Name: "/help", Description: "display the command reference", aliases: []string{"/h", "/commands", "/?"}},
	{Name: "/exit", Description: "exit loop cleanly", aliases: []string{"/quit"}},
}

// Shortcuts have their own argument handling, but stay out of the main menu.
var shortcuts = []Item{
	{Name: "/collapse", Description: "collapse tool output"},
	{Name: "/expand", Description: "expand tool output"},
	{Name: "/auto", Args: "[on|off]", Description: "toggle auto-approval for tool calls"},
	{Name: "/set", Args: "<key> <value>", Description: "set a configuration value", TakesArgs: true},
	{Name: "/kill", Args: "[id]", Description: "stop a background task", HasSubs: true, aliases: []string{"/stop", "/stop_task", "/task_kill", "/taskkill", "/task_stop", "/taskstop"}},
	{Name: "/status", Args: "[id]", Description: "inspect a background task", HasSubs: true, aliases: []string{"/get_task_status", "/task_status", "/taskstatus", "/task_view", "/taskview"}},
	{Name: "/ps", Args: "[id]", Description: "list tasks or inspect a task", HasSubs: true},
	{Name: "/task_list", Description: "list background tasks", aliases: []string{"/tasklist"}},
	{Name: "/task_clear", Description: "clear finished tasks", aliases: []string{"/taskclear"}},
}

var byName = func() map[string]Item {
	names := make(map[string]Item)
	for _, group := range [][]Item{builtins, shortcuts} {
		for _, item := range group {
			names[item.Name] = item
			for _, alias := range item.aliases {
				names[alias] = item
			}
		}
	}
	return names
}()

// Builtin returns the canonical command for a name or alias, or "" for add-ons.
func Builtin(name string) string { return byName[name].Name }

// Builtins returns the primary commands in menu and help order.
func Builtins() []Item { return slices.Clone(builtins) }

func builtinSubcommands(cmd string) []Item {
	switch cmd {
	case "/config":
		items := []Item{
			{Name: "/config", Description: "open interactive settings menu"},
			{Name: "/config show", Description: "print current settings", HasSubs: true},
			{Name: "/config set", Args: "<key> <value>", Description: "set a configuration value", TakesArgs: true, HasSubs: true},
		}
		for _, category := range []string{"general", "appearance", "behavior", "context", "tools", "agents", "security", "crypt", "limits"} {
			items = append(items,
				Item{Name: "/config " + category, Description: "edit " + category + " settings"},
				Item{Name: "/config show " + category, Description: "print " + category + " settings"},
			)
		}
		return items
	case "/attach":
		return []Item{
			{Name: "/attach", Args: "<path>", Description: "attach a workspace file or image for the next prompt", TakesArgs: true},
			{Name: "/attach list", Description: "show attachments staged for the next prompt"},
			{Name: "/attach clear", Description: "clear all staged attachments"},
		}
	case "/theme":
		items := []Item{
			{Name: "/theme", Description: "list available UI themes"},
			{Name: "/theme next", Description: "cycle to the next UI theme"},
			{Name: "/theme prev", Description: "cycle to the previous UI theme"},
			{Name: "/theme list", Description: "list all themes with color swatches"},
		}
		for _, name := range style.GetThemeNames() {
			items = append(items, Item{
				Name:        "/theme " + name,
				Description: style.ThemeDescription(name),
			})
		}
		return items
	case "/skills":
		return []Item{
			{Name: "/skills", Description: "list available skills"},
			{Name: "/skills list", Description: "print available skills"},
			{Name: "/skills load", Args: "<name>", Description: "load a skill into context", HasSubs: true},
			{Name: "/skills reload", Description: "reload skills from disk"},
		}
	case "/provider":
		return []Item{
			{Name: "/provider", Description: "open interactive provider editor"},
			{Name: "/provider list", Description: "list configured provider profiles"},
			{Name: "/provider select", Args: "<name>", Description: "switch active provider profile", TakesArgs: true, HasSubs: true},
			{Name: "/provider add", Args: "<name> <endpoint>", Description: "add a new provider profile", TakesArgs: true},
			{Name: "/provider model", Args: "<name>", Description: "set model for active provider", TakesArgs: true},
			{Name: "/provider timeout", Args: "<sec>", Description: "set HTTP timeout for active provider", TakesArgs: true},
			{Name: "/provider remove", Args: "<name>", Description: "remove a saved provider profile", TakesArgs: true, HasSubs: true},
		}
	case "/model":
		return []Item{
			{Name: "/model", Description: "show current model or open session model picker"},
			{Name: "/model find", Args: "[filter]", Description: "discover available models from the active remote API"},
			{Name: "/model list", Args: "[filter]", Description: "list models discovered for this session"},
			{Name: "/model clear", Description: "clear discovered session models"},
			{Name: "/model set", Args: "<name>", Description: "switch active AI model explicitly", TakesArgs: true, HasSubs: true},
			{Name: "/model price", Args: "[model in out]", Description: "configure per-1M-token prices interactively or via args", HasSubs: true},
		}
	case "/price":
		return []Item{
			{Name: "/price", Description: "open interactive model pricing configurator"},
			{Name: "/price currency", Args: "<$|€|£|¥|code>", Description: "set display currency ($, €, £, ¥, or custom code)", HasSubs: true},
			{Name: "/price list", Description: "show all configured model prices"},
			{Name: "/price remove", Args: "[model]", Description: "pick or remove a saved model price", HasSubs: true},
		}
	case "/session":
		return []Item{
			{Name: "/session list", Description: "list saved conversation sessions"},
			{Name: "/session new", Description: "start a new conversation session"},
			{Name: "/session load", Args: "[id]", Description: "pick or load a saved session", HasSubs: true},
			{Name: "/session branch", Args: "[entry_id]", Description: "list or switch to another branch entry"},
			{Name: "/session rename", Args: "<name>", Description: "rename current session", TakesArgs: true},
			{Name: "/session clear", Description: "clear current session history"},
		}
	case "/agent":
		return []Item{
			{Name: "/agent", Description: "open interactive agent & subagent configurator"},
			{Name: "/agent list", Description: "show active agent, orchestration settings, profiles, and recent runs"},
			{Name: "/agent switch", Args: "[name|default]", Description: "pick or switch the active main agent profile", HasSubs: true},
			{Name: "/agent mode", Args: "[sequential|parallel]", Description: "pick or switch sequential (Ansible) vs parallel mode", HasSubs: true},
			{Name: "/agent mode sequential", Description: "Ansible turn-by-turn mode (one subagent at a time)"},
			{Name: "/agent mode parallel", Description: "parallel batch mode (multiple visible concurrent subagents)"},
			{Name: "/agent add", Args: "[name kind prompt]", Description: "create a reusable subagent profile interactively or via args"},
			{Name: "/agent endpoint", Args: "[profile url|provider|clear]", Description: "connect a subagent to an endpoint URL or saved provider interactively", HasSubs: true},
			{Name: "/agent remove", Args: "[name]", Description: "pick or delete a saved subagent profile", HasSubs: true},
			{Name: "/agent runs", Description: "inspect recent subagent runs"},
			{Name: "/agent inspect", Args: "[run_id]", Description: "pick or inspect a subagent run transcript", HasSubs: true},
		}
	case "/tools":
		return []Item{
			{Name: "/tools", Description: "open interactive tools menu"},
			{Name: "/tools list", Description: "list all tools and their enabled status"},
			{Name: "/tools toggle", Args: "<name>", Description: "toggle a tool on or off", TakesArgs: true, HasSubs: true},
			{Name: "/tools enable", Args: "<name|all>", Description: "enable a specific tool or all tools", TakesArgs: true, HasSubs: true},
			{Name: "/tools disable", Args: "<name>", Description: "disable a specific tool", TakesArgs: true, HasSubs: true},
			{Name: "/tools reset", Description: "restore default tool availability"},
		}
	case "/mcp":
		return []Item{
			{Name: "/mcp list", Description: "list MCP servers"},
			{Name: "/mcp add", Args: "<name> <url>", Description: "add an MCP server", TakesArgs: true},
			{Name: "/mcp enable", Args: "[name]", Description: "enable MCP or a specific server", HasSubs: true},
			{Name: "/mcp disable", Args: "[name]", Description: "disable MCP or a specific server", HasSubs: true},
			{Name: "/mcp remove", Args: "<name>", Description: "remove an MCP server", TakesArgs: true, HasSubs: true},
			{Name: "/mcp tools", Description: "list available MCP tools"},
		}
	case "/thinking":
		return []Item{
			{Name: "/thinking off", Description: "disable model reasoning"},
			{Name: "/thinking minimal", Description: "minimal reasoning budget"},
			{Name: "/thinking low", Description: "light reasoning budget"},
			{Name: "/thinking medium", Description: "balanced reasoning budget"},
			{Name: "/thinking high", Description: "deep reasoning budget"},
			{Name: "/thinking xhigh", Description: "extra high reasoning budget"},
			{Name: "/thinking max", Description: "maximum reasoning budget"},
		}
	case "/guided":
		return []Item{
			{Name: "/guided on", Description: "enable guided mode"},
			{Name: "/guided off", Description: "disable guided mode"},
			{Name: "/guided status", Description: "inspect current guided mode phase"},
			{Name: "/guided plan", Description: "show the current plan and progress"},
			{Name: "/guided approve", Description: "approve plan and proceed to execution"},
		}
	case "/nostop":
		return []Item{
			{Name: "/nostop setup", Description: "configure pacing interactively"},
			{Name: "/nostop eco", Args: "<sec>", Description: "eco pacing with pause interval", TakesArgs: true},
			{Name: "/nostop balanced", Args: "<sec>", Description: "balanced pacing with pause interval", TakesArgs: true},
			{Name: "/nostop continuous", Args: "<sec>", Description: "continuous pacing with pause interval", TakesArgs: true},
			{Name: "/nostop status", Description: "show current nonstop settings"},
			{Name: "/nostop off", Description: "disable nonstop mode"},
		}
	case "/task":
		return []Item{
			{Name: "/task list", Description: "list running and finished background tasks"},
			{Name: "/task view", Args: "<id>", Description: "inspect output of a background task", TakesArgs: true, HasSubs: true},
			{Name: "/task stream", Args: "<id>", Description: "follow live output of a background task", TakesArgs: true, HasSubs: true},
			{Name: "/task kill", Args: "<id>", Description: "terminate a running background task", TakesArgs: true, HasSubs: true},
			{Name: "/task remove", Args: "<id>", Description: "remove a finished task entry", TakesArgs: true, HasSubs: true},
			{Name: "/task clear", Description: "clear all finished background tasks"},
		}
	case "/context":
		return []Item{
			{Name: "/context", Description: "show current context window settings"},
			{Name: "/context auto", Description: "enable adaptive context window scaling"},
			{Name: "/context off", Description: "disable adaptive context window scaling"},
		}
	case "/find":
		return []Item{
			{Name: "/find next", Description: "jump to next search match"},
			{Name: "/find prev", Description: "jump to previous search match"},
			{Name: "/find clear", Description: "clear active search highlights"},
		}
	case "/changes":
		return []Item{
			{Name: "/changes", Description: "show git working tree status"},
			{Name: "/changes diff", Description: "show unified diff of working tree changes"},
		}
	case "/doctor":
		return []Item{
			{Name: "/doctor", Description: "run full environment and provider diagnostics"},
			{Name: "/doctor offline", Description: "run local diagnostics without network calls"},
		}
	case "/debug":
		return []Item{
			{Name: "/debug", Description: "show debug log status"},
			{Name: "/debug on", Args: "[path]", Description: "enable debug_log_file (default: loop_debug.log)", TakesArgs: true},
			{Name: "/debug off", Description: "disable debug_log_file"},
			{Name: "/debug payloads on", Description: "record full API wire JSON and payloads in debug_log_file"},
			{Name: "/debug payloads off", Description: "switch debug_log_file back to metadata-only mode"},
		}
	case "/crypt":
		return []Item{
			{Name: "/crypt status", Description: "show PQC suite, vault status, sealed files, and observed TLS PQC handshakes"},
			{Name: "/crypt auth", Description: "run live hybrid Ed25519 + FIPS 204 ML-DSA challenge-response check"},
			{Name: "/crypt seal", Description: "encrypt plaintext auth.json, providers.json, and mcp.json"},
			{Name: "/crypt lock", Description: "lock PQC vault and wipe decrypted private keys from RAM"},
		}
	case "/rollback":
		return []Item{
			{Name: "/rollback list", Description: "show backup timeline and current HEAD"},
			{Name: "/rollback status", Description: "show current HEAD position"},
			{Name: "/rollback back", Description: "step HEAD backward one turn"},
			{Name: "/rollback redo", Description: "step HEAD forward one turn"},
			{Name: "/rollback to", Args: "<#id|latest>", Description: "switch HEAD directly to a backup state", TakesArgs: true},
			{Name: "/rollback --force", Description: "overwrite files even if modified outside Loop"},
		}
	case "/queue":
		return []Item{
			{Name: "/queue list", Description: "view queued prompts"},
			{Name: "/queue undo", Description: "remove the newest queued prompt"},
			{Name: "/queue clear", Description: "clear all queued prompts"},
		}
	default:
		return nil
	}
}
