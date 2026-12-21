package render

import (
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/gni/loop/pkg/agent"
	"github.com/gni/loop/pkg/config"
	"github.com/gni/loop/pkg/db"
	"github.com/gni/loop/pkg/domain/evidence"
	"github.com/gni/loop/pkg/domain/message"
	domaintool "github.com/gni/loop/pkg/domain/tool"
	"github.com/gni/loop/pkg/ui/render/markdown"
	"github.com/gni/loop/pkg/ui/render/syntax"
	"github.com/gni/loop/pkg/ui/style"
)

// CollapsiblePhase marks row boundaries for an individually toggleable block.
type CollapsiblePhase uint8

const (
	CollapsibleStart CollapsiblePhase = iota
	CollapsibleHeaderEnd
	CollapsibleFooterStart
	CollapsibleEnd
)

// CollapsibleSpan records the 0-based row bounds [StartRow, EndRow) of one
// collapsible element within a rendered turn.
type CollapsibleSpan struct {
	ID          string
	StartRow    int
	HeaderEnd   int
	FooterStart int
	EndRow      int
	Collapsed   bool
}

type HistoryRenderHooks struct {
	RenderMarkdown       func(w io.Writer, content string, theme style.UITheme)
	RenderReasoning      func(w io.Writer, content string, theme style.UITheme)
	RenderError          func(w io.Writer, content string, theme style.UITheme)
	ActiveToolCallIDs    map[string]bool
	LiveToolStatuses     map[string]string
	CollapseOverrides    map[string]bool
	OnCollapsibleSection func(id string, collapsed bool, phase CollapsiblePhase)
}

func effectiveCollapse(globalCollapse bool, id string, overrides map[string]bool) bool {
	if overrides != nil {
		if override, ok := overrides[id]; ok {
			return override
		}
	}
	return globalCollapse
}

func notifyCollapsible(hooks HistoryRenderHooks, id string, collapsed bool, phase CollapsiblePhase) {
	if hooks.OnCollapsibleSection != nil && id != "" {
		hooks.OnCollapsibleSection(id, collapsed, phase)
	}
}

// RunningToolStatusLabel returns a compact per-tool running label shown
// directly beneath a tool call's header while it executes in parallel.
func RunningToolStatusLabel(toolName string) string {
	switch domaintool.NormalizeName(toolName) {
	case "read":
		return "↳ reading…"
	case "edit":
		return "↳ editing…"
	case "write":
		return "↳ writing…"
	case "grep", "find_files", "search_tools":
		return "↳ searching…"
	case "list_directory", "list_mcp_resources", "list_mcp_resource_templates":
		return "↳ listing…"
	case "todo":
		return "↳ updating plan…"
	case "subagent":
		return "↳ running subagent…"
	case "inspect_subagent":
		return "↳ inspecting subagent…"
	default:
		return "↳ running…"
	}
}

func extractBacktickCommandAndOutput(content, prefix string) (string, string, bool) {
	rest, ok := strings.CutPrefix(content, prefix)
	if !ok {
		return "", "", false
	}
	cmdStr, afterClosing, ok := strings.Cut(rest, "`]")
	if !ok {
		cmdStr, afterClosing, ok = strings.Cut(rest, "`")
		if !ok {
			return "", "", false
		}
	}
	var output string
	if _, after, ok := strings.Cut(afterClosing, "\n"); ok {
		output = after
	}
	return cmdStr, output, true
}

func printPromptDivider(w io.Writer, borderStyle style.Style) {
	termW := markdown.RenderWidth(w)
	prefix := "─── prompt "
	available := max(1, termW-1)
	if available <= style.CellWidth(prefix) {
		fmt.Fprintln(w, borderStyle.Render(style.TruncateCells(prefix, available)))
		return
	}
	dashesCount := max(available-style.CellWidth(prefix), 1)
	fmt.Fprintln(w, borderStyle.Render(prefix+strings.Repeat("─", dashesCount)))
}

func renderActiveSubagentCard(w io.Writer, argsJSON, liveStatus string, collapse bool, theme style.UITheme) {
	normalize := func(s string) string {
		s = strings.ReplaceAll(s, "\r\n", "\n")
		s = strings.ReplaceAll(s, "\r", "\n")
		return strings.ReplaceAll(s, "\t", "  ")
	}

	custom := strings.TrimSpace(normalize(liveStatus))
	first, rest, _ := strings.Cut(custom, "\n")
	statusLine := strings.TrimSpace(first)
	if statusLine == "" {
		statusLine = RunningToolStatusLabel("subagent")
	}

	var bodyLines []string
	if rest != "" {
		for line := range strings.SplitSeq(rest, "\n") {
			if trimmed := strings.TrimSpace(line); trimmed != "" {
				bodyLines = append(bodyLines, trimmed)
			}
		}
	}

	statusTag := "running"
	if strings.Contains(strings.ToLower(statusLine), "queued") {
		statusTag = "queued"
	}

	title := "◈ subagent"
	if target := strings.TrimSpace(normalize(ExtractToolTarget("subagent", argsJSON))); target != "" {
		target = strings.ReplaceAll(target, "\n", " ")
		title += " · " + target
	}

	borderStyle := style.NewStyle().Foreground(theme.Border)
	titleStyle := style.NewStyle().Foreground(theme.Secondary).Bold(true)
	tagStyle := style.NewStyle().Foreground(theme.Secondary)
	if statusTag == "queued" {
		tagStyle = style.NewStyle().Foreground(theme.TextMuted)
	}
	statusStyle := style.NewStyle().Foreground(theme.TextMuted).Italic(true)
	toolTraceStyle := style.NewStyle().Foreground(theme.Secondary)
	reasoningStyle := style.NewStyle().Foreground(theme.TextMuted).Italic(true)
	textStyle := style.NewStyle().Foreground(theme.Text)
	hintStyle := style.NewStyle().Foreground(theme.TextMuted)

	lineStyle := func(line string) style.Style {
		switch {
		case strings.HasPrefix(line, "→ "):
			return toolTraceStyle
		case strings.HasPrefix(line, "⋯ "):
			return reasoningStyle
		default:
			return textStyle
		}
	}

	termW := markdown.RenderWidth(w)
	indent := "  "
	cardW := termW - 3
	if cardW < 24 {
		avail := max(1, termW-2)
		fmt.Fprintln(w, indent+titleStyle.Render(style.TruncateCells(title+" ("+statusTag+")", avail)))
		fmt.Fprintln(w, indent+statusStyle.Render(style.TruncateCells(statusLine, avail)))
		if !collapse && len(bodyLines) > 0 {
			bar := borderStyle.Render("│ ")
			bodyAvail := max(1, avail-2)
			for _, line := range bodyLines {
				fmt.Fprintln(w, indent+bar+lineStyle(line).Render(style.TruncateCells(line, bodyAvail)))
			}
		}
		return
	}

	innerW := cardW - 4
	writeRow := func(plain string, s style.Style) {
		truncated := style.TruncateCells(plain, innerW)
		pad := max(0, innerW-style.CellWidth(truncated))
		fmt.Fprintln(w, indent+borderStyle.Render("│ ")+s.Render(truncated)+strings.Repeat(" ", pad)+borderStyle.Render(" │"))
	}
	writeBottom := func(hint string) {
		hint = strings.TrimSpace(hint)
		hintW := style.CellWidth(hint)
		if hint == "" || cardW-6-hintW < 2 {
			fmt.Fprintln(w, indent+borderStyle.Render("╰"+strings.Repeat("─", max(1, cardW-2))+"╯"))
			return
		}
		fill := cardW - 5 - hintW
		fmt.Fprintln(w, indent+borderStyle.Render("╰"+strings.Repeat("─", fill)+" ")+hintStyle.Render(hint)+borderStyle.Render(" ─╯"))
	}

	// Top border with distinct secondary subagent badge and live state tag.
	tagW := style.CellWidth(statusTag)
	if maxTitle := cardW - 9 - tagW; maxTitle >= 6 {
		truncTitle := style.TruncateCells(title, maxTitle)
		fill := max(1, cardW-8-style.CellWidth(truncTitle)-tagW)
		fmt.Fprintln(
			w,
			indent+
				borderStyle.Render("╭─ ")+
				titleStyle.Render(truncTitle)+
				borderStyle.Render(" "+strings.Repeat("─", fill)+" ")+
				tagStyle.Render(statusTag)+
				borderStyle.Render(" ─╮"),
		)
	} else {
		maxTitle := max(1, cardW-6)
		truncTitle := style.TruncateCells(title, maxTitle)
		fill := cardW - 6 - style.CellWidth(truncTitle)
		if fill <= 0 {
			fmt.Fprintln(w, indent+borderStyle.Render("╭─ ")+titleStyle.Render(truncTitle)+borderStyle.Render(" ─╮"))
		} else {
			fmt.Fprintln(w, indent+borderStyle.Render("╭─ ")+titleStyle.Render(truncTitle)+borderStyle.Render(" "+strings.Repeat("─", fill)+"─╮"))
		}
	}

	if collapse {
		writeRow(statusLine, statusStyle)
		if len(bodyLines) > 0 {
			writeBottom("Ctrl+O expand")
		} else {
			writeBottom("")
		}
		return
	}

	expandedStatus := strings.TrimSpace(strings.TrimPrefix(statusLine, "↳ "))
	if expandedStatus == "" {
		expandedStatus = statusLine
	}
	writeRow(expandedStatus, statusStyle)
	if len(bodyLines) > 0 {
		fmt.Fprintln(w, indent+borderStyle.Render("├"+strings.Repeat("─", max(1, cardW-2))+"┤"))
		for _, line := range bodyLines {
			writeRow(line, lineStyle(line))
		}
		writeBottom("Ctrl+O collapse")
		return
	}
	writeBottom("")
}

func renderToolTitleLine(w io.Writer, toolName, argsJSON string, status ToolRenderStatus, theme style.UITheme, bashSyntaxColor, collapse bool) {
	normName := domaintool.NormalizeName(toolName)
	symbol := RenderToolSymbol(toolName, status, theme)
	path := ExtractToolTarget(toolName, argsJSON)
	if normName == "ask_user" {
		path = ""
	}
	if toolName == "bash" || IsCommandLikeTool(toolName) {
		fmt.Fprintln(w, FormatBashCommandLineWithOptions(symbol, path, theme, bashSyntaxColor, collapse))
	} else {
		fmt.Fprintln(w, FormatToolTitleForWidth(symbol, toolName, path, theme, markdown.RenderWidth(w)))
	}
}

func PrintSessionHistory(
	w io.Writer,
	messages []db.Message,
	theme style.UITheme,
	cfg *config.Config,
	isGenerating bool,
	collapseResults bool,
	hooks HistoryRenderHooks,
) {
	if hooks.RenderMarkdown == nil {
		if cfg != nil && !cfg.MarkdownRender {
			hooks.RenderMarkdown = markdown.RenderRawMarkdownContent
		} else {
			hooks.RenderMarkdown = markdown.RenderMarkdownContent
		}
	}
	if hooks.RenderReasoning == nil {
		if cfg != nil && !cfg.MarkdownRender {
			hooks.RenderReasoning = markdown.RenderRawReasoningContent
		} else {
			hooks.RenderReasoning = markdown.RenderReasoningMarkdownContent
		}
	}
	customErrorRenderer := hooks.RenderError
	if hooks.RenderError == nil {
		hooks.RenderError = func(w io.Writer, message string, theme style.UITheme) {
			RenderFailure(w, message, collapseResults, theme)
		}
	}

	borderStyle := style.NewStyle().Foreground(theme.Border)
	promptStyle := style.NewStyle().Foreground(theme.Primary).Bold(true)
	textStyle := style.NewStyle().Foreground(theme.Text)
	spacing := agent.NewNewlineCounterWriter(w)
	w = spacing

	collapse := collapseResults || (cfg != nil && cfg.CollapseResults)
	bashSyntaxColor := cfg == nil || cfg.BashSyntaxColor

	var lastRole string
	matches := message.MatchToolResults(messages)
	responseMsgIndex := make(map[[2]int]int, len(matches))
	renderedToolMsgs := make(map[int]bool, len(matches))
	displayedResults := make(map[string]int)
	for toolMsgIdx, match := range matches {
		key := [2]int{match.AssistantIndex, match.CallIndex}
		if _, exists := responseMsgIndex[key]; !exists {
			responseMsgIndex[key] = toolMsgIdx
		}
	}
	for i, msg := range messages {
		if msg.Role != "tool" {
			clear(displayedResults)
		}
		if msg.IsContextSummary() {
			fmt.Fprintln(w, style.NewStyle().Foreground(theme.TextMuted).Italic(true).Render("[earlier conversation compressed; summary retained for the agent]"))
			fmt.Fprintln(w, agent.CompressionSummaryPreview(msg.Content))
			fmt.Fprintln(w)
			continue
		}
		if msg.IsInternalContext() {
			continue
		}

		switch msg.Role {
		case "user":
			if cmdStr, output, ok := extractBacktickCommandAndOutput(msg.Content, message.ManualSlashCommandPrefix+" `"); ok {
				if lastRole != "" && lastRole != "tool" {
					fmt.Fprintln(w)
				}
				printPromptDivider(w, borderStyle)
				fmt.Fprintf(w, "%s%s\n", promptStyle.Render("▹ "), textStyle.Render(style.SanitizeTerminalText(cmdStr)))
				if output != "" {
					fmt.Fprint(w, style.SanitizeTerminalText(output))
					if !strings.HasSuffix(output, "\n") {
						fmt.Fprintln(w)
					}
				}
				lastRole = "user"
				continue
			}

			if cmdStr, output, ok := extractBacktickCommandAndOutput(msg.Content, "[user manually executed local shell command: `"); ok {
				if lastRole != "" {
					fmt.Fprintln(w)
				}
				safeCmd := style.SanitizeTerminalText(cmdStr)
				rawCmdLines := strings.Split(strings.ReplaceAll(strings.ReplaceAll(safeCmd, "\r\n", "\n"), "\r", "\n"), "\n")
				if bashSyntaxColor {
					cmdLines := syntax.HighlightBashCommandLines(rawCmdLines, theme)
					for idx, styled := range cmdLines {
						if idx == 0 {
							fmt.Fprintf(w, "%s%s\n", promptStyle.Render("▹ !"), styled)
						} else {
							fmt.Fprintf(w, "   %s\n", styled)
						}
					}
				} else {
					for idx, raw := range rawCmdLines {
						if idx == 0 {
							fmt.Fprintf(w, "%s%s\n", promptStyle.Render("▹ !"), textStyle.Render(raw))
						} else {
							fmt.Fprintf(w, "   %s\n", textStyle.Render(raw))
						}
					}
				}
				if output != "" {
					if bashSyntaxColor {
						renderManualShellHistoryOutput(w, safeCmd, style.SanitizeTerminalText(output), theme)
					} else {
						fmt.Fprint(w, style.SanitizeTerminalText(output))
					}
					if !strings.HasSuffix(output, "\n") {
						fmt.Fprintln(w)
					}
				}
				lastRole = "user"
				continue
			}

			if strings.HasPrefix(msg.Content, "System Event: Background task ") || strings.HasPrefix(msg.Content, "Background task ") {
				if lastRole != "" {
					fmt.Fprintln(w)
				}
				fmt.Fprintf(w, "%s\n", style.NewStyle().Foreground(theme.TextMuted).Italic(true).Render("✦ "+style.SanitizeTerminalText(msg.Content)))
				lastRole = "system_event"
				continue
			}

			if lastRole != "" {
				spacing.EnsureActivityGap()
			}
			printPromptDivider(w, borderStyle)
			fmt.Fprintf(w, "%s%s\n", promptStyle.Render("▹ "), textStyle.Render(style.SanitizeTerminalText(msg.Content)))

		case "assistant":
			reasoningVisible := cfg != nil && cfg.ShowThinking && strings.TrimSpace(msg.ReasoningContent) != ""
			if cfg != nil {
				effort := strings.ToLower(strings.TrimSpace(cfg.ReasoningEffort))
				reasoningVisible = reasoningVisible && effort != "off" && effort != "none"
			}
			if lastRole == "tool" {
				for range style.ActivityGapLines {
					fmt.Fprintln(w)
				}
			}
			fmt.Fprintln(w, style.ActivityDivider(theme))

			hasPrintedAnything := false
			if reasoningVisible {
				cleanReasoning := msg.ReasoningContent
				if strings.TrimSpace(cleanReasoning) != "" {
					effort := strings.ToLower(strings.TrimSpace(cfg.ReasoningEffort))
					if cfg.ShowThinking && effort != "off" && effort != "none" {
						thoughtID := fmt.Sprintf("thought:%d", i)
						itemCollapse := effectiveCollapse(collapse, thoughtID, hooks.CollapseOverrides)
						notifyCollapsible(hooks, thoughtID, itemCollapse, CollapsibleStart)
						if itemCollapse {
							fmt.Fprintln(w, FormatThinkingSummary(theme, msg.ReasoningDuration, false, ThinkingLineCount(cleanReasoning), cfg.ShowMicroseconds))
							notifyCollapsible(hooks, thoughtID, itemCollapse, CollapsibleHeaderEnd)
						} else {
							hooks.RenderReasoning(w, strings.Trim(cleanReasoning, "\r\n"), theme)
							fmt.Fprintln(w)
							notifyCollapsible(hooks, thoughtID, itemCollapse, CollapsibleFooterStart)
							labelStyle := style.NewStyle().Foreground(theme.TextMuted).Italic(true)
							if msg.ReasoningDuration > 0 {
								fmt.Fprintf(w, "%s\n", labelStyle.Render("thought ("+style.FormatElapsedDuration(time.Duration(msg.ReasoningDuration*float64(time.Second)), cfg.ShowMicroseconds)+")"))
							} else {
								fmt.Fprintf(w, "%s\n", labelStyle.Render("thought"))
							}
						}
						notifyCollapsible(hooks, thoughtID, itemCollapse, CollapsibleEnd)
						hasPrintedAnything = true
					}
				}
			}

			assistantContent := msg.Content
			if strings.TrimSpace(assistantContent) != "" {
				if hasPrintedAnything {
					fmt.Fprintln(w)
				}
				hooks.RenderMarkdown(w, strings.Trim(assistantContent, "\r\n"), theme)
				fmt.Fprintln(w)
				hasPrintedAnything = true
			} else if hasPrintedAnything && len(msg.ToolCalls) > 0 {
				fmt.Fprintln(w)
			}

			isActiveTail := isGenerating
			if isActiveTail {
				for k := i + 1; k < len(messages); k++ {
					if messages[k].IsInternalContext() {
						continue
					}
					match, ok := matches[k]
					if messages[k].Role != "tool" || !ok || match.AssistantIndex != i {
						isActiveTail = false
						break
					}
				}
			}

			renderedToolBlockCount := 0
			for callIndex, tc := range msg.ToolCalls {
				toolMsgIdx, responded := responseMsgIndex[[2]int{i, callIndex}]
				if responded {
					renderedToolMsgs[toolMsgIdx] = true
					toolMsg := messages[toolMsgIdx]
					if toolMsg.ToolCallID != "" {
						displayedResults[toolMsg.ToolCallID] = toolMsgIdx
					}
					toolName := tc.Function.Name
					if toolName == "" {
						toolName = toolMsg.Name
					}
					argsJSON := tc.Function.Arguments
					lowerContent := strings.ToLower(toolMsg.Content)
					isError := toolMsg.IsError ||
						(toolName == "bash" && strings.HasPrefix(toolMsg.Content, "[Command Failed: ")) ||
						(toolName != "read" && toolName != "grep" && strings.HasPrefix(lowerContent, "error:"))
					if renderedToolBlockCount > 0 || (hasPrintedAnything && strings.TrimSpace(assistantContent) != "") {
						for range style.ActivityGapLines {
							fmt.Fprintln(w)
						}
					}
					status := ToolStatusSuccess
					if isError {
						status = ToolStatusError
					}
					toolID := fmt.Sprintf("tool:%d:%d", i, callIndex)
					collapsible := toolOutputIsCollapsible(toolName, argsJSON, toolMsg.Content, isError)
					itemCollapse := collapse
					if collapsible {
						itemCollapse = effectiveCollapse(collapse, toolID, hooks.CollapseOverrides)
						notifyCollapsible(hooks, toolID, itemCollapse, CollapsibleStart)
					}
					renderToolTitleLine(w, toolName, argsJSON, status, theme, bashSyntaxColor, itemCollapse)
					if collapsible {
						notifyCollapsible(hooks, toolID, itemCollapse, CollapsibleHeaderEnd)
					}
					RenderToolOutputWithStats(w, toolMsg.Content, isError, itemCollapse, theme, toolName, argsJSON, false, bashSyntaxColor, messageLineChanges(toolMsg))
					if collapsible {
						notifyCollapsible(hooks, toolID, itemCollapse, CollapsibleEnd)
					}
					renderedToolBlockCount++
					continue
				}

				if isActiveTail && len(hooks.ActiveToolCallIDs) > 0 && !hooks.ActiveToolCallIDs[tc.ID] {
					continue
				}

				if renderedToolBlockCount > 0 || (hasPrintedAnything && strings.TrimSpace(assistantContent) != "") {
					for range style.ActivityGapLines {
						fmt.Fprintln(w)
					}
				}
				if isActiveTail && domaintool.NormalizeName(tc.Function.Name) == "subagent" {
					renderActiveSubagentCard(w, tc.Function.Arguments, hooks.LiveToolStatuses[tc.ID], collapse, theme)
					renderedToolBlockCount++
					continue
				}
				renderToolTitleLine(w, tc.Function.Name, tc.Function.Arguments, ToolStatusPending, theme, bashSyntaxColor, collapse)

				if isActiveTail {
					runningStyle := style.NewStyle().Foreground(theme.TextMuted).Italic(true)
					label := RunningToolStatusLabel(tc.Function.Name)
					if custom := strings.TrimSpace(hooks.LiveToolStatuses[tc.ID]); custom != "" {
						first, rest, hasRest := strings.Cut(custom, "\n")
						fmt.Fprintln(w, runningStyle.Render("  "+strings.TrimSpace(first)))
						if hasRest && !collapse {
							bar := style.NewStyle().Foreground(theme.Border).Render("  │ ")
							textStyle := style.NewStyle().Foreground(theme.TextMuted)
							maxCells := max(20, markdown.RenderWidth(w)-6)
							for line := range strings.SplitSeq(rest, "\n") {
								trimmed := strings.TrimSpace(line)
								if trimmed == "" {
									continue
								}
								if markdown.RenderWidth(w) > 0 {
									trimmed = style.TruncateCells(trimmed, maxCells)
								}
								fmt.Fprintln(w, bar+textStyle.Render(trimmed))
							}
						}
					} else {
						fmt.Fprintln(w, runningStyle.Render(label))
					}
				} else {
					if len(tc.Function.Arguments) > 0 && IsWriteLikeTool(tc.Function.Name) {
						RenderToolOutputWithOptions(w, "", false, collapse, theme, tc.Function.Name, tc.Function.Arguments, false, bashSyntaxColor)
					}
					fmt.Fprintln(w, style.NewStyle().Foreground(theme.Error).Italic(true).Render("  [operation cancelled]"))
				}
				renderedToolBlockCount++
			}
			if renderedToolBlockCount > 0 {
				lastRole = "tool"
				continue
			}

		case "tool":
			if renderedToolMsgs[i] {
				continue
			}
			var toolName, argsJSON string
			if match, ok := matches[i]; ok {
				toolName = match.Call.Function.Name
				argsJSON = match.Call.Function.Arguments
				displayedResults[msg.ToolCallID] = i
			} else if previous, exists := displayedResults[msg.ToolCallID]; exists {
				// Identical saved acknowledgements are one result. Preserve
				// differing output or execution evidence, even with the same ID.
				if equal, err := message.EqualPersisted(messages[previous], msg); err == nil && equal {
					continue
				}
			}
			if toolName == "" {
				toolName = msg.Name
			}

			lowerContent := strings.ToLower(msg.Content)
			isError := msg.IsError ||
				(toolName == "bash" && strings.HasPrefix(msg.Content, "[Command Failed: ")) ||
				(toolName != "read" && toolName != "grep" && strings.HasPrefix(lowerContent, "error:"))
			status := ToolStatusSuccess
			if isError {
				status = ToolStatusError
			}

			if lastRole == "tool" || (lastRole == "assistant" && i > 0 && strings.TrimSpace(messages[i-1].Content) != "") {
				for range style.ActivityGapLines {
					fmt.Fprintln(w)
				}
			}
			toolID := fmt.Sprintf("tool:%d", i)
			collapsible := toolOutputIsCollapsible(toolName, argsJSON, msg.Content, isError)
			itemCollapse := collapse
			if collapsible {
				itemCollapse = effectiveCollapse(collapse, toolID, hooks.CollapseOverrides)
				notifyCollapsible(hooks, toolID, itemCollapse, CollapsibleStart)
			}
			renderToolTitleLine(w, toolName, argsJSON, status, theme, bashSyntaxColor, itemCollapse)
			if collapsible {
				notifyCollapsible(hooks, toolID, itemCollapse, CollapsibleHeaderEnd)
			}
			RenderToolOutputWithStats(w, msg.Content, isError, itemCollapse, theme, toolName, argsJSON, false, bashSyntaxColor, messageLineChanges(msg))
			if collapsible {
				notifyCollapsible(hooks, toolID, itemCollapse, CollapsibleEnd)
			}

		case "error":
			if lastRole != "" {
				fmt.Fprintln(w)
			}
			errorID := fmt.Sprintf("error:%d", i)
			collapsible := strings.TrimSpace(msg.Content) != ""
			itemCollapse := collapse
			if collapsible {
				itemCollapse = effectiveCollapse(collapse, errorID, hooks.CollapseOverrides)
				notifyCollapsible(hooks, errorID, itemCollapse, CollapsibleStart)
			}
			if customErrorRenderer != nil {
				customErrorRenderer(w, msg.Content, theme)
			} else {
				RenderFailure(w, msg.Content, itemCollapse, theme)
			}
			if collapsible {
				notifyCollapsible(hooks, errorID, itemCollapse, CollapsibleEnd)
			}
		}
		lastRole = msg.Role
	}
}

func messageLineChanges(msg db.Message) *evidence.LineChanges {
	if msg.Evidence == nil {
		return nil
	}
	return msg.Evidence.LineChanges
}

// ManualShellOutputLineCount returns the number of actual command output lines
// in a stored manual shell transcript, excluding synthetic section headers.
func ManualShellOutputLineCount(output string) int {
	trimmed := strings.TrimRight(output, "\r\n")
	if trimmed == "" {
		return 0
	}
	count := 0
	for line := range strings.SplitSeq(trimmed, "\n") {
		switch strings.TrimSpace(line) {
		case "stdout:", "stderr:", "error:":
			continue
		}
		count++
	}
	if count == 0 {
		return len(strings.Split(trimmed, "\n"))
	}
	return count
}

func renderManualShellHistoryOutput(w io.Writer, cmdStr, output string, theme style.UITheme) {
	if rest, ok := strings.CutPrefix(output, "stdout:\n"); ok {
		fmt.Fprintln(w, style.NewStyle().Foreground(theme.TextMuted).Render("stdout:"))
		sw := syntax.NewShellOutputWriter(w, cmdStr, theme)
		_, _ = io.WriteString(sw, rest)
		return
	}
	sw := syntax.NewShellOutputWriter(w, cmdStr, theme)
	_, _ = io.WriteString(sw, output)
}
