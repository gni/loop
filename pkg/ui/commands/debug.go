package commands

import (
	"bytes"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/gni/loop/pkg/agent"
	"github.com/gni/loop/pkg/config"
	"github.com/gni/loop/pkg/resources"
)

func handleDebugCommand(a *agent.Agent, parts []string, w io.Writer) {
	if a == nil {
		fmt.Fprintln(w, "agent is unavailable.")
		return
	}
	if len(parts) < 2 {
		renderDebugStatus(a, w)
		return
	}

	switch strings.ToLower(strings.TrimSpace(parts[1])) {
	case "status":
		renderDebugStatus(a, w)
	case "on", "enable":
		target := ""
		if len(parts) >= 3 {
			target = strings.TrimSpace(strings.Join(parts[2:], " "))
		}
		if target == "" {
			target = filepath.Join(a.WorkspaceRoot, "loop_debug.log")
		} else if !filepath.IsAbs(target) && a.WorkspaceRoot != "" {
			target = filepath.Join(a.WorkspaceRoot, target)
		}
		if _, err := a.SafePath(target); err != nil {
			if absTarget, absErr := filepath.Abs(target); absErr != nil {
				fmt.Fprintf(w, "invalid debug log path: %v\n", err)
				return
			} else if resolved, resErr := resources.ResolveExistingAncestorSymlinks(filepath.Clean(absTarget), target); resErr != nil {
				fmt.Fprintf(w, "invalid debug log path: %v\n", resErr)
				return
			} else if protErr := resources.CheckProtectedRuntimePath(resolved, a.ConfigPath); protErr != nil {
				fmt.Fprintf(w, "debug log path rejected: %v\n", protErr)
				return
			} else if !resources.SamePath(filepath.Clean(absTarget), resolved) {
				fmt.Fprintf(w, "debug log path rejected: symlink destinations outside workspace are not allowed\n")
				return
			} else {
				target = resolved
			}
		}
		handleDebugFileUpdate(a, target, w)
	case "off", "disable":
		handleDebugFileUpdate(a, "", w)
	case "payloads", "payload":
		if len(parts) < 3 {
			fmt.Fprintf(w, "debug_log_payloads is currently %s. usage: /debug payloads on|off\n", onOffLabel(a.DebugLogPayloadsEnabled()))
			return
		}
		enabled, err := config.ParseBoolValue(parts[2])
		if err != nil {
			fmt.Fprintln(w, "usage: /debug payloads on|off")
			return
		}
		handleDebugPayloadsUpdate(a, enabled, w)
	default:
		fmt.Fprintln(w, "usage: /debug [status | on [path] | off | payloads on|off]")
	}
}

// HandleActiveTurnDebugCommand toggles debug logging while a turn is running.
func HandleActiveTurnDebugCommand(a *agent.Agent, parts []string) (string, bool) {
	if a == nil || len(parts) < 2 {
		return "", false
	}
	switch strings.ToLower(strings.TrimSpace(parts[1])) {
	case "on", "enable", "off", "disable", "payloads", "payload":
		var buf bytes.Buffer
		handleDebugCommand(a, parts, &buf)
		first, _, _ := strings.Cut(strings.TrimSpace(buf.String()), "\n")
		if first != "" {
			return first, true
		}
		return "debug command applied", true
	default:
		return "", false
	}
}

func onOffLabel(v bool) string {
	if v {
		return "on"
	}
	return "off"
}

func renderDebugStatus(a *agent.Agent, w io.Writer) {
	path := a.GetDebugLogPath()
	if path == "" {
		fmt.Fprintln(w, "debug_log_file:     off")
	} else {
		fmt.Fprintf(w, "debug_log_file:     %s\n", path)
	}
	fmt.Fprintf(w, "debug_log_payloads: %s\n", onOffLabel(a.DebugLogPayloadsEnabled()))
	fmt.Fprintln(w, "commands: /debug on [path] | /debug off | /debug payloads on|off")
}

func handleDebugFileUpdate(a *agent.Agent, target string, w io.Writer) {
	next, err := a.Configuration()
	if err != nil {
		fmt.Fprintln(w, err)
		return
	}
	next.DebugLogFile = target
	if err := a.UpdateConfig(next); !agent.ConfigApplied(err) {
		fmt.Fprintf(w, "failed to update debug_log_file: %v\n", err)
		return
	}
	_ = saveConfigUpdate(a, w)
	if target == "" {
		fmt.Fprintln(w, "debug log disabled.")
		return
	}
	mode := "metadata-only"
	if a.DebugLogPayloadsEnabled() {
		mode = "full API wire JSON + payloads"
	}
	fmt.Fprintf(w, "debug log enabled: %s (%s)\n", a.GetDebugLogPath(), mode)
}

func handleDebugPayloadsUpdate(a *agent.Agent, enabled bool, w io.Writer) {
	next, err := a.Configuration()
	if err != nil {
		fmt.Fprintln(w, err)
		return
	}
	next.DebugLogPayloads = enabled
	if _, _, err := a.ApplyLiveConfigFields(next); err != nil {
		fmt.Fprintf(w, "failed to update debug_log_payloads: %v\n", err)
		return
	}
	_ = saveConfigUpdate(a, w)
	fmt.Fprintf(w, "debug_log_payloads set to %s (auth headers are always redacted).\n", onOffLabel(enabled))
}
