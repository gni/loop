package render

import (
	"fmt"
	"io"
	"strings"
	"time"

	"loop/pkg/agent"
	"loop/pkg/config"
	"loop/pkg/db"
	"loop/pkg/domain/evidence"
	"loop/pkg/domain/message"
	"loop/pkg/domain/task"
	domaintool "loop/pkg/domain/tool"
	"loop/pkg/ui/render/markdown"
	"loop/pkg/ui/render/syntax"
	"loop/pkg/ui/style"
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
	case "grep", "find_files", "search_symbols", "search_tools":
		return "↳ searching…"
	case "list_directory", "list_subagents", "list_mcp_resources", "list_mcp_resource_templates":
		return "↳ listing…"
	case "web_fetch":
		return "↳ fetching…"
	case "todo":
		return "↳ updating plan…"
	default:
		return "↳ running…"
	}
}

func extractBacktickCommandAndOutput(content, prefix string) (string, string, bool) {
	if !strings.HasPrefix(content, prefix) {
		return "", "", false
	}
	_, after, ok := strings.Cut(content, "`")
	if !ok {
		return "", "", false
	}
	rest := after
	before, _, ok := strings.Cut(rest, "`")
	if !ok {
		return "", "", false
	}
	cmdStr := before
	var output string
	if _, after, ok := strings.Cut(rest, "\n"); ok {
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

func renderToolTitleLine(w io.Writer, toolName, argsJSON string, status ToolRenderStatus, theme style.UITheme, bashSyntaxColor, collapse bool) {
	symbol := RenderToolSymbol(toolName, status, theme)
	path := ExtractToolTarget(toolName, argsJSON)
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

	var lastRole, lastUserPrompt string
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
			lastUserPrompt = msg.Content
			if cmdStr, output, ok := extractBacktickCommandAndOutput(msg.Content, "[user manually executed slash command: `"); ok {
				if lastRole != "" && lastRole != "tool" {
					fmt.Fprintln(w)
				}
				printPromptDivider(w, borderStyle)
				fmt.Fprintf(w, "%s%s\n", promptStyle.Render("▹ "), textStyle.Render(cmdStr))
				if output != "" {
					fmt.Fprint(w, output)
				}
				lastRole = "user"
				continue
			}

			if cmdStr, output, ok := extractBacktickCommandAndOutput(msg.Content, "[user manually executed local shell command: `"); ok {
				if lastRole != "" {
					fmt.Fprintln(w)
				}
				rawCmdLines := strings.Split(strings.ReplaceAll(strings.ReplaceAll(cmdStr, "\r\n", "\n"), "\r", "\n"), "\n")
				trimmedOut := strings.TrimRight(output, "\r\n")
				hasHiddenOut := trimmedOut != "" && !manualShellHasError(trimmedOut) && ManualShellOutputLineCount(trimmedOut) > 0
				collapsible := len(rawCmdLines) > 1 || hasHiddenOut
				shellID := fmt.Sprintf("shell:%d", i)
				itemCollapse := collapse
				if collapsible {
					itemCollapse = effectiveCollapse(collapse, shellID, hooks.CollapseOverrides)
					notifyCollapsible(hooks, shellID, itemCollapse, CollapsibleStart)
				}
				hiddenCmdLines := 0
				if itemCollapse && len(rawCmdLines) > 1 {
					hiddenCmdLines = len(rawCmdLines) - 1
					rawCmdLines = rawCmdLines[:1]
				}
				cmdSuffix := ""
				if hiddenCmdLines > 0 {
					unit := "lines"
					if hiddenCmdLines == 1 {
						unit = "line"
					}
					cmdSuffix = style.NewStyle().Foreground(theme.TextMuted).Italic(true).Render(fmt.Sprintf(" (+%d %s)", hiddenCmdLines, unit))
				}
				if bashSyntaxColor {
					cmdLines := syntax.HighlightBashCommandLines(rawCmdLines, theme)
					for idx, styled := range cmdLines {
						if idx == 0 {
							fmt.Fprintf(w, "%s%s%s\n", promptStyle.Render("▹ !"), styled, cmdSuffix)
						} else {
							fmt.Fprintf(w, "   %s\n", styled)
						}
					}
				} else {
					for idx, raw := range rawCmdLines {
						if idx == 0 {
							fmt.Fprintf(w, "%s%s%s\n", promptStyle.Render("▹ !"), textStyle.Render(raw), cmdSuffix)
						} else {
							fmt.Fprintf(w, "   %s\n", textStyle.Render(raw))
						}
					}
				}
				if collapsible {
					notifyCollapsible(hooks, shellID, itemCollapse, CollapsibleHeaderEnd)
				}
				if output != "" {
					if itemCollapse && trimmedOut != "" && !manualShellHasError(trimmedOut) {
						if count := ManualShellOutputLineCount(trimmedOut); count > 0 {
							RenderCollapsedNotice(w, count, theme)
						}
					} else if bashSyntaxColor {
						renderManualShellHistoryOutput(w, cmdStr, output, theme)
					} else {
						fmt.Fprint(w, output)
					}
				}
				if collapsible {
					notifyCollapsible(hooks, shellID, itemCollapse, CollapsibleEnd)
				}
				lastRole = "user"
				continue
			}

			if strings.HasPrefix(msg.Content, "System Event: Background task ") || strings.HasPrefix(msg.Content, "Background task ") {
				if lastRole != "" {
					fmt.Fprintln(w)
				}
				fmt.Fprintf(w, "%s\n", style.NewStyle().Foreground(theme.TextMuted).Italic(true).Render("✦ "+msg.Content))
				lastRole = "system_event"
				continue
			}

			if lastRole != "" {
				spacing.EnsureActivityGap()
			}
			printPromptDivider(w, borderStyle)
			fmt.Fprintf(w, "%s%s\n", promptStyle.Render("▹ "), textStyle.Render(msg.Content))

		case "assistant":
			reasoningVisible := cfg != nil && cfg.ShowThinking && strings.TrimSpace(msg.ReasoningContent) != ""
			if cfg != nil {
				effort := strings.ToLower(strings.TrimSpace(cfg.ReasoningEffort))
				reasoningVisible = reasoningVisible && effort != "off" && effort != "none"
			}
			onlyProgress := len(msg.ToolCalls) > 0 && strings.TrimSpace(msg.Content) == "" && !reasoningVisible
			for _, tc := range msg.ToolCalls {
				if tc.Function.Name != "task_state" {
					onlyProgress = false
				}
			}
			if onlyProgress {
				continue
			}
			if lastRole == "tool" {
				for range style.ActivityGapLines {
					fmt.Fprintln(w)
				}
			}
			fmt.Fprintln(w, style.ActivityDivider(theme))

			hasPrintedAnything := false
			if reasoningVisible {
				cleanReasoning := agent.StripEchoedPrompt(msg.ReasoningContent, lastUserPrompt)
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
					if toolName == "task_state" && !isError && !task.ShowProgressNotice(toolMsg.Content, argsJSON) {
						continue
					}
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
					if toolName != "task_state" {
						renderToolTitleLine(w, toolName, argsJSON, status, theme, bashSyntaxColor, itemCollapse)
					}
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

				if tc.Function.Name == "task_state" {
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
				renderToolTitleLine(w, tc.Function.Name, tc.Function.Arguments, ToolStatusPending, theme, bashSyntaxColor, collapse)

				if isActiveTail {
					runningStyle := style.NewStyle().Foreground(theme.TextMuted).Italic(true)
					fmt.Fprintln(w, runningStyle.Render(RunningToolStatusLabel(tc.Function.Name)))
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
			if toolName == "task_state" && !isError && !task.ShowProgressNotice(msg.Content, argsJSON) {
				continue
			}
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
			if toolName != "task_state" {
				renderToolTitleLine(w, toolName, argsJSON, status, theme, bashSyntaxColor, itemCollapse)
			}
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
	for _, line := range strings.Split(trimmed, "\n") {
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

func manualShellHasError(output string) bool {
	for _, line := range strings.Split(output, "\n") {
		if strings.TrimSpace(line) == "error:" {
			return true
		}
	}
	return false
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
