package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"loop/pkg/agent/tool"
	filetool "loop/pkg/agent/tool/file"
	"loop/pkg/db"
	"loop/pkg/domain/evidence"
	"loop/pkg/domain/message"
	"loop/pkg/domain/task"
)

var (
	editDiffRow       = regexp.MustCompile(`(?m)^\x1b\[(?:31|32)m[0-9]+ +[+-] `)
	editDiffDeleteRow = regexp.MustCompile(`^\x1b\[31m[0-9]+ +- `)
	editDiffInsertRow = regexp.MustCompile(`^\x1b\[32m[0-9]+ +\+ `)
)

func parseEditDiffLineChanges(diffBody string) *evidence.LineChanges {
	if strings.HasPrefix(diffBody, "Diff exceeds display limits.") ||
		strings.Contains(diffBody, "Diff display truncated.") ||
		strings.Contains(diffBody, "[Showing ") ||
		strings.Contains(diffBody, "[Output truncated") ||
		strings.Contains(diffBody, "[Truncated]") {
		return nil
	}
	var stats evidence.LineChanges
	var delCount, insCount int
	sawChange := false
	flush := func() {
		if delCount == 0 && insCount == 0 {
			return
		}
		modified := min(delCount, insCount)
		stats.Modified += modified
		stats.Added += insCount - modified
		stats.Deleted += delCount - modified
		delCount, insCount = 0, 0
	}
	for line := range strings.SplitSeq(diffBody, "\n") {
		switch {
		case editDiffDeleteRow.MatchString(line):
			delCount++
			sawChange = true
		case editDiffInsertRow.MatchString(line):
			insCount++
			sawChange = true
		case line == `\ No newline at end of file`:
			continue
		default:
			flush()
		}
	}
	flush()
	if !sawChange {
		return nil
	}
	return &stats
}

func formatEditSuccessMessage(path string, stats *evidence.LineChanges) string {
	trimmed := strings.TrimSpace(path)
	if stats == nil {
		if trimmed != "" {
			return trimmed + " ok"
		}
		return "ok"
	}
	if trimmed != "" {
		return fmt.Sprintf("%s (~%d +%d -%d)", trimmed, stats.Modified, stats.Added, stats.Deleted)
	}
	return fmt.Sprintf("ok (~%d +%d -%d)", stats.Modified, stats.Added, stats.Deleted)
}

func inferenceMessages(ctx context.Context, messages []db.Message) []db.Message {
	messages = compactRuntimeMessages(messages)
	messages = taskContextMessages(ctx, messages)
	return taskInstructionMessages(ctx, messages)
}

// compactRuntimeMessages applies pure per-message inference formatting without
// retroactively mutating earlier turns, preserving prompt KV-cache prefixes.
// Saved messages, execution evidence, errors and the terminal transcript remain intact.
func compactRuntimeMessages(messages []db.Message) []db.Message {
	matches := message.MatchToolResults(messages)
	out := make([]db.Message, 0, len(messages))
	for i, msg := range messages {
		if msg.Role != "tool" {
			out = append(out, msg)
			continue
		}
		originalContent := msg.Content
		call := matches[i].Call
		name := tool.NormalizeName(msg.Name)
		if name == "" {
			name = tool.NormalizeName(call.Function.Name)
		}
		if !msg.IsError {
			switch name {
			case "edit":
				observed := msg.Evidence
				if observed != nil && observed.Kind == "file" && observed.Outcome == evidence.Succeeded && observed.Changed != nil && *observed.Changed && !historicalToolFailed(msg) {
					// An after-tool hook may replace the diff with its own
					// feedback. Preserve that output for the model.
					if !editDiffRow.MatchString(msg.Content) && !strings.HasPrefix(msg.Content, "Diff exceeds display limits.") && !strings.HasPrefix(msg.Content, "Diff display truncated.") && msg.Content != "(no output)" {
						break
					}
					// The diff stays in saved/UI history. The model already has
					// the replacement arguments; retain confirmation with line
					// change counts and any notices appended after the diff rows.
					body, notice, hasNotice := strings.Cut(msg.Content, "\n\n[")
					stats := observed.LineChanges
					if stats == nil {
						stats = parseEditDiffLineChanges(body)
					}
					path := filetool.ExtractFilePath(call.Function.Arguments)
					if path == "" {
						path = observed.Target
					}
					msg.Content = formatEditSuccessMessage(path, stats)
					if hasNotice {
						msg.Content += "\n\n[" + notice
					}
				}
			case "task_state":
				var args struct {
					Action string `json:"action"`
				}
				_ = json.Unmarshal([]byte(call.Function.Arguments), &args)
				var raw struct {
					task.State
					Verification   json.RawMessage `json:"verification"`
					Advisory       string          `json:"advisory"`
					StepsCompleted int             `json:"steps_completed"`
					StepsTotal     int             `json:"steps_total"`
					Pending        int             `json:"pending"`
				}
				if task.DecodeProgressReport(msg.Content, &raw) == nil && raw.Status != "" {
					var report task.Report
					if raw.Objective != "" || len(raw.Observations) > 0 || raw.ID != "" {
						_ = json.Unmarshal(raw.Verification, &raw.State.Verification)
						report = task.ProgressReport(&raw.State, args.Action != "update")
						report.Advisory = raw.Advisory
					} else {
						var verStr string
						if json.Unmarshal(raw.Verification, &verStr) != nil {
							var verObj task.Verification
							if json.Unmarshal(raw.Verification, &verObj) == nil {
								verStr = verObj.Stage
							}
						}
						report = task.Report{
							Advisory:       raw.Advisory,
							Status:         raw.Status,
							Summary:        raw.Summary,
							Remaining:      raw.Remaining,
							Plan:           raw.Plan,
							StepsCompleted: raw.StepsCompleted,
							StepsTotal:     raw.StepsTotal,
							Pending:        raw.Pending,
							Verification:   verStr,
						}
						if args.Action == "update" {
							report.Summary, report.Plan, report.Remaining = "", nil, nil
						}
					}
					if encoded, err := json.Marshal(report); err == nil {
						msg.Content = string(encoded)
					}
				}
			case "todo":
				var args struct {
					Action   string          `json:"action"`
					TaskID   string          `json:"task_id"`
					Status   string          `json:"status"`
					Task     string          `json:"task"`
					Markdown string          `json:"markdown"`
					Tasks    json.RawMessage `json:"tasks"`
				}
				parsed := json.Unmarshal([]byte(call.Function.Arguments), &args) == nil
				mutates := args.Markdown != "" || len(args.Tasks) > 0 || args.Action == "add" || args.Action == "remove" || args.TaskID != "" || args.Status != "" || args.Task != ""
				if parsed && mutates && args.Action != "list" && args.Action != "get" && args.Action != "show" && args.Action != "view" && args.Action != "read" {
					if strings.HasPrefix(msg.Content, "Updated todo plan:") {
						msg.Content, _, _ = strings.Cut(msg.Content, "\n")
					}
				}
			}
		}
		// MCP results often contain a joined text body and the same text in
		// content blocks. Keep unique text and all non-text blocks, including images.
		if msg.Content != "" && len(msg.ContentBlocks) > 0 {
			var blocks []message.ContentBlock
			for _, block := range msg.ContentBlocks {
				if block.Type == "text" && block.Text != "" && (strings.Contains(originalContent, block.Text) || strings.Contains(msg.Content, block.Text)) {
					continue
				}
				blocks = append(blocks, block)
			}
			msg.ContentBlocks = blocks
		}
		out = append(out, msg)
	}
	return out
}
