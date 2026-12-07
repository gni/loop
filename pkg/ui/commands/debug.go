package commands

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"loop/pkg/agent"
	"loop/pkg/config"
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

	sub := strings.ToLower(strings.TrimSpace(parts[1]))
	switch sub {
	case "status":
		renderDebugStatus(a, w)
	case "list", "ls":
		renderWireExchangeList(a, w)
	case "last", "json", "request", "api":
		mode := ""
		if len(parts) >= 3 {
			mode = strings.ToLower(strings.TrimSpace(parts[2]))
		}
		ex, ok := a.LastWireExchange()
		if !ok {
			fmt.Fprintln(w, "no API requests captured yet in this session. Send a prompt first, then run /debug last.")
			return
		}
		renderWireExchange(w, ex, mode)
	case "show":
		if len(parts) < 3 {
			fmt.Fprintln(w, "usage: /debug show <id> [meta|messages|tools|raw]")
			return
		}
		id, err := strconv.Atoi(strings.TrimSpace(parts[2]))
		if err != nil || id <= 0 {
			fmt.Fprintf(w, "invalid request id %q; run /debug list to see captured IDs.\n", parts[2])
			return
		}
		ex, ok := a.WireExchangeByID(id)
		if !ok {
			fmt.Fprintf(w, "request #%d not found in memory; run /debug list to see retained requests.\n", id)
			return
		}
		mode := ""
		if len(parts) >= 4 {
			mode = strings.ToLower(strings.TrimSpace(parts[3]))
		}
		renderWireExchange(w, ex, mode)
	case "save", "dump":
		handleDebugSave(a, parts[2:], w)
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
		fmt.Fprintln(w, "usage: /debug [status | list | last [meta|messages|tools|raw] | show <id> [mode] | save [path] [raw] | on [path] | off | payloads on|off]")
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
	payloadsOn := a.DebugLogPayloadsEnabled()
	if path == "" {
		fmt.Fprintln(w, "debug log file: disabled")
	} else {
		info, err := os.Stat(path)
		sizeStr := "not created yet"
		if err == nil {
			sizeStr = fmt.Sprintf("%d bytes", info.Size())
		}
		mode := "metadata-only (payloads omitted)"
		if payloadsOn {
			mode = "full API wire JSON + payloads (auth headers redacted)"
		}
		fmt.Fprintf(w, "debug log file: %s (%s)\n", path, sizeStr)
		fmt.Fprintf(w, "debug log mode: %s\n", mode)
	}

	exchanges := a.WireExchanges()
	if len(exchanges) == 0 {
		fmt.Fprintln(w, "in-memory wire capture: 0 API requests recorded yet")
	} else {
		last := exchanges[len(exchanges)-1]
		fmt.Fprintf(w, "in-memory wire capture: %d recent API request(s); latest #%d %s %s (api=%s status=%d bytes=%d duration=%v)\n",
			len(exchanges), last.ID, last.Method, last.URL, last.API, last.StatusCode, len(last.Body), last.Duration.Round(time.Millisecond))
	}
	fmt.Fprintln(w, "commands:")
	fmt.Fprintln(w, "  /debug last [meta|messages|tools|raw]  inspect exact wire JSON sent to the API endpoint")
	fmt.Fprintln(w, "  /debug list | /debug show <id> [mode]  list or inspect recent captured API requests")
	fmt.Fprintln(w, "  /debug save [path] [raw]               write exact last wire JSON to a file (default: last_api_request.json)")
	fmt.Fprintln(w, "  /debug on [path] | /debug off          enable or disable debug_log_file")
	fmt.Fprintln(w, "  /debug payloads on|off                 toggle full wire JSON & payload logging in debug_log_file")
}

func renderWireExchangeList(a *agent.Agent, w io.Writer) {
	exchanges := a.WireExchanges()
	if len(exchanges) == 0 {
		fmt.Fprintln(w, "no API requests captured yet in this session.")
		return
	}
	fmt.Fprintf(w, "recent API wire requests (%d retained in memory):\n", len(exchanges))
	for _, ex := range exchanges {
		status := "pending"
		if ex.StatusCode > 0 {
			status = fmt.Sprintf("HTTP %d", ex.StatusCode)
		} else if ex.Error != "" {
			status = "error"
		}
		fmt.Fprintf(w, "  #%d [%s] %s %s  api=%s model=%s  %s  %d bytes  %v\n",
			ex.ID, ex.Timestamp.Format("15:04:05"), ex.Method, ex.URL, ex.API, ex.Model, status, len(ex.Body), ex.Duration.Round(time.Millisecond))
	}
	fmt.Fprintln(w, "tip: run /debug show <id> [meta|messages|tools|raw] or /debug last")
}

func renderWireExchange(w io.Writer, ex agent.WireExchange, mode string) {
	if mode == "raw" {
		fmt.Fprintln(w, string(bytes.TrimSpace(ex.Body)))
		return
	}

	fmt.Fprintf(w, "API Wire Request #%d (%s)\n", ex.ID, ex.Timestamp.Format("2006-01-02 15:04:05.000"))
	fmt.Fprintf(w, "  %s %s\n", ex.Method, ex.URL)
	fmt.Fprintf(w, "  api=%s  model=%s  body=%d bytes", ex.API, ex.Model, len(ex.Body))
	if ex.StatusCode > 0 {
		fmt.Fprintf(w, "  status=HTTP %d", ex.StatusCode)
	}
	if ex.Duration > 0 {
		fmt.Fprintf(w, "  duration=%v", ex.Duration.Round(time.Millisecond))
	}
	fmt.Fprintln(w)
	if ex.Error != "" {
		fmt.Fprintf(w, "  error=%s\n", ex.Error)
	}
	if len(ex.Headers) > 0 {
		keys := make([]string, 0, len(ex.Headers))
		for k := range ex.Headers {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		fmt.Fprintln(w, "Headers (auth redacted):")
		for _, k := range keys {
			fmt.Fprintf(w, "  %s: %s\n", k, ex.Headers[k])
		}
	}

	switch mode {
	case "meta", "summary":
		renderWirePayloadSummary(w, ex.Body)
	case "messages", "msgs":
		renderWirePayloadField(w, ex.Body, "messages", "input", "contents")
	case "tools":
		renderWirePayloadField(w, ex.Body, "tools")
	case "", "full", "pretty", "json":
		fmt.Fprintln(w, "Body JSON:")
		fmt.Fprintln(w, formatPrettyJSON(ex.Body))
	default:
		fmt.Fprintf(w, "unknown mode %q (use meta, messages, tools, raw, or omit for full JSON)\n", mode)
		return
	}

	if strings.TrimSpace(ex.ErrorBody) != "" {
		fmt.Fprintln(w, "Server Error Body:")
		fmt.Fprintln(w, formatPrettyJSON([]byte(ex.ErrorBody)))
	}
}

func renderWirePayloadSummary(w io.Writer, body []byte) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil {
		fmt.Fprintf(w, "Payload summary unavailable (invalid JSON: %v)\n", err)
		return
	}
	keys := make([]string, 0, len(top))
	for k := range top {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	fmt.Fprintln(w, "Top-level JSON fields:")
	for _, k := range keys {
		raw := bytes.TrimSpace(top[k])
		if len(raw) > 0 && raw[0] == '[' {
			var arr []json.RawMessage
			if json.Unmarshal(raw, &arr) == nil {
				fmt.Fprintf(w, "  %s: array[%d] (%d bytes)\n", k, len(arr), len(raw))
				continue
			}
		}
		if len(raw) > 0 && raw[0] == '{' {
			var obj map[string]json.RawMessage
			if json.Unmarshal(raw, &obj) == nil {
				fmt.Fprintf(w, "  %s: object{%d keys} (%d bytes)\n", k, len(obj), len(raw))
				continue
			}
		}
		preview := string(raw)
		if len(preview) > 120 {
			preview = preview[:117] + "..."
		}
		fmt.Fprintf(w, "  %s: %s\n", k, preview)
	}
}

func renderWirePayloadField(w io.Writer, body []byte, candidates ...string) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil {
		fmt.Fprintf(w, "invalid wire JSON: %v\n", err)
		return
	}
	for _, key := range candidates {
		if raw, ok := top[key]; ok {
			fmt.Fprintf(w, "%s:\n%s\n", key, formatPrettyJSON(raw))
			return
		}
	}
	fmt.Fprintf(w, "field %s not present in this request payload.\n", strings.Join(candidates, "/"))
}

func formatPrettyJSON(raw []byte) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return ""
	}
	var buf bytes.Buffer
	if err := json.Indent(&buf, trimmed, "", "  "); err == nil {
		return buf.String()
	}
	return string(trimmed)
}

func handleDebugSave(a *agent.Agent, args []string, w io.Writer) {
	ex, ok := a.LastWireExchange()
	if !ok {
		fmt.Fprintln(w, "no API requests captured yet in this session.")
		return
	}
	rawMode := false
	relPath := ""
	for _, arg := range args {
		if strings.EqualFold(arg, "raw") || strings.EqualFold(arg, "--raw") {
			rawMode = true
			continue
		}
		if relPath == "" {
			relPath = arg
		}
	}
	if relPath == "" {
		relPath = "last_api_request.json"
	}
	target, err := a.SafePath(relPath)
	if err != nil {
		fmt.Fprintf(w, "cannot save debug payload to %q: %v\n", relPath, err)
		return
	}
	var payload []byte
	if rawMode {
		payload = append(bytes.TrimSpace(ex.Body), '\n')
	} else {
		payload = append([]byte(formatPrettyJSON(ex.Body)), '\n')
	}
	if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
		fmt.Fprintf(w, "failed to create directory: %v\n", err)
		return
	}
	if err := os.WriteFile(target, payload, 0600); err != nil {
		fmt.Fprintf(w, "failed to write %s: %v\n", target, err)
		return
	}
	fmt.Fprintf(w, "saved API wire request #%d (%s %s) to %s (%d bytes)\n", ex.ID, ex.Method, ex.URL, target, len(payload))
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
	if !a.DebugLogPayloadsEnabled() {
		fmt.Fprintln(w, "tip: run /debug payloads on to record exact API wire JSON requests in this file.")
	}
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
	if enabled && a.GetDebugLogPath() == "" {
		fmt.Fprintln(w, "note: debug_log_file is currently disabled. Run /debug on [path] to also write wire JSON to disk (or use /debug last to inspect in memory).")
	}
}
