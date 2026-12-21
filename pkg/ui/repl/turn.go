package repl

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/gni/loop/pkg/agent"
	"github.com/gni/loop/pkg/db"
	"github.com/gni/loop/pkg/resources"
	"github.com/gni/loop/pkg/ui"
	"github.com/gni/loop/pkg/ui/commands"
	"github.com/gni/loop/pkg/ui/interceptor"
	"github.com/gni/loop/pkg/ui/render"
	"github.com/gni/loop/pkg/ui/render/chrome"
	"github.com/gni/loop/pkg/ui/style"
)

func renderTurnPromptHeader(
	w io.Writer,
	a *agent.Agent,
	theme style.UITheme,
	promptPrefix, line string,
	fromQueue bool,
	kiReader *interceptor.KeyInterceptorReader,
) {
	width, _ := ui.GetTerminalSize()
	live := a.LiveSettings()
	branch := ""
	if live.ShowGitBranch {
		branch = ui.CachedGitBranch()
	}
	effort := live.ReasoningEffort
	if !live.ShowReasoningBadge {
		effort = "hidden"
	}
	fmt.Fprint(w, chrome.FormatPromptSeparatorWithAuto(live.ShowThinking, effort, live.ShowAutoBadge, live.AutoApprove, theme, width, branch))

	promptStyle := style.NewStyle().Foreground(theme.Primary).Bold(true)
	textStyle := style.NewStyle().Foreground(theme.Text)
	if fromQueue {
		remaining := 0
		if kiReader != nil {
			remaining = kiReader.QueueLen()
		}
		queueInfo := " [from queue]"
		if remaining > 0 {
			queueInfo = fmt.Sprintf(" [from queue - %d remaining]", remaining)
		}
		queueBadge := style.NewStyle().Foreground(theme.Highlight).Bold(true).Render(queueInfo)
		fmt.Fprintf(w, "%s%s%s\n", promptStyle.Render(promptPrefix), textStyle.Render(style.SanitizeTerminalText(line)), queueBadge)
	} else {
		fmt.Fprintf(w, "%s%s\n", promptStyle.Render(promptPrefix), textStyle.Render(style.SanitizeTerminalText(line)))
	}

	divider := style.ActivityDivider(theme)
	fmt.Fprintln(w, divider)
}

func executeREPLTurn(
	a *agent.Agent,
	ppWriter *ui.PromptPreservingWriter,
	messages *[]db.Message,
	line string,
	allowedTools []string,
	theme style.UITheme,
	currentSessionID string,
	fd int,
	kiReader *interceptor.KeyInterceptorReader,
	attachmentSource *string,
	preExpanded bool,
	fromQueue bool,
) {
	parent := kiReader.InputContext
	if parent == nil {
		parent = context.Background()
	}
	ui.GetUI().StateMu.Lock()
	ui.GetUI().LastStatsText = ""
	ui.GetUI().LiveSpinnerFrame = ""
	ui.GetUI().LiveStatsText = ""
	ui.GetUI().StateMu.Unlock()

	stopTabTitle := ui.StartRunningTabTitle(os.Stderr, a, currentSessionID, "", line)
	defer stopTabTitle()
	ctx, cancel := context.WithCancel(parent)
	if attachmentSource != nil {
		ctx = resources.WithAttachmentSource(ctx, line, *attachmentSource)
	}
	if preExpanded {
		ctx = resources.WithPreExpandedPrompt(ctx, line)
	}
	ui.GetUI().SetActiveCancel(cancel)
	if !fromQueue {
		kiReader.ResetTypeAhead()
	}

	// During nonstop execution, ordinary queued prompts steer the next model
	// turn. Slash commands, help aliases, and manual shell commands remain
	// local commands and are never sent to the model.
	previousInput := a.NextInput
	nostopEnabled := false
	if cfgSnapshot, cfgErr := a.Configuration(); cfgErr == nil && cfgSnapshot != nil {
		nostopEnabled = cfgSnapshot.Nostop.Enabled()
	}
	if nostopEnabled && kiReader != nil {
		a.NextInput = func() []db.Message {
			if previousInput != nil {
				if input := previousInput(); len(input) > 0 {
					return input
				}
			}
			directCommands := false
			if cfgSnapshot, cfgErr := a.Configuration(); cfgErr == nil && cfgSnapshot != nil {
				directCommands = cfgSnapshot.DirectCommands
			}
			next, ok := kiReader.DequeuePromptIf(func(candidate interceptor.PromptInput) bool {
				source, _ := interceptor.PastedInputSource(candidate.Text, candidate.Pastes)
				trimmedSource := strings.TrimSpace(source)
				if strings.HasPrefix(trimmedSource, "/") || commands.IsHelpCommand(trimmedSource) || commands.IsBuiltinSlashCommand(strings.TrimSpace(candidate.Text)) {
					return false
				}
				if isManual, _ := parseManualCommand(source, directCommands); isManual {
					return false
				}
				return true
			})
			if !ok {
				return nil
			}
			source, pasted := interceptor.PastedInputSource(next.Text, next.Pastes)
			expanded := interceptor.ExpandPromptCodeBlocks(next.Text, next.CodeBlocks)
			if kiReader.Hist != nil && shouldRecordSessionHistory(expanded) {
				kiReader.Hist.Add(expanded)
			}
			attachSource := expanded
			if pasted {
				attachSource = source
			}
			msg := db.Message{Role: "user", Content: expanded}
			if attached, attachBlocks, attachErr := resources.AttachmentsContext(ctx, attachSource, a.GetWorkspaceRoot(), a.SafePath); attachErr == nil {
				msg.Content += strings.TrimPrefix(attached, attachSource)
				msg.ContentBlocks = attachBlocks
			}
			kiReader.NotifyQueueChanged()
			ui.UpdateRunningTabTitlePrompt(expanded)
			live := a.LiveSettings()
			liveTheme := style.ResolveConfiguredTheme(live.Theme, live.SyntaxTheme)
			if a.OnStepBoundary != nil {
				a.OnStepBoundary(ppWriter.EnsureActivityGap)
			} else {
				ppWriter.EnsureActivityGap()
			}
			renderTurnPromptHeader(ppWriter, a, liveTheme, ui.GetPromptSymbol(nil), expanded, true, kiReader)
			return []db.Message{msg}
		}
		defer func() { a.NextInput = previousInput }()
	}

	restore, err := ui.SetNonCanonical(fd)
	if err != nil {
		fmt.Fprintf(ppWriter, "warning: could not set non-canonical terminal mode: %v\n", err)
	}
	defer func() {
		ui.GetUI().WaitModalClosed()
		if err == nil && restore != nil {
			restore()
		}
		cancel()
		ui.GetUI().StateMu.Lock()
		ui.GetUI().ActiveCancelFunc = nil
		ui.GetUI().StateMu.Unlock()
	}()

	if a.RunSession != nil {
		if _, runErr := a.RunSession(ctx, ppWriter, messages, line, allowedTools, theme, currentSessionID); runErr != nil && ctx.Err() == nil {
			recorded := false
			if messages != nil {
				for i := len(*messages) - 1; i >= 0; i-- {
					msg := (*messages)[i]
					if msg.Role != "error" {
						break
					}
					if msg.Content == runErr.Error() {
						recorded = true
						break
					}
				}
			}
			if !recorded {
				ppWriter.EnsureNewline()
				render.RenderFailure(ppWriter, runErr.Error(), a.LiveSettings().CollapseResults, theme)
			}
			width, _ := ui.GetTerminalSize()
			summary := style.SanitizeSingleLine(runErr.Error())
			prefix := "Request failed: "
			if !recorded {
				prefix = "Could not send prompt: "
			}
			label := style.TruncateCells(prefix+summary, max(1, width-1))
			ui.DrawStaticStatsLine(os.Stderr, theme, "", style.NewStyle().Foreground(theme.Error).Render(label))
		}
	} else {
		a.RunAgentLoop(ctx, ppWriter, messages, line, allowedTools, theme, false, currentSessionID)
	}

	wasCancelled := ctx.Err() != nil
	if wasCancelled {
		ui.GetUI().StateMu.Lock()
		// Ctrl+C can arrive as SIGINT in noncanonical mode rather than as
		// an input byte. Apply the same cleanup as the keyboard dispatcher.
		ui.GetUI().State.QueuedPromptsCount = 0
		ui.GetUI().StateMu.Unlock()
		kiReader.ResetTypeAhead()
		cleared := kiReader.ClearQueue()
		kiReader.NotifyQueueChanged()
		if cleared > 0 {
			live := a.LiveSettings()
			liveTheme := style.ResolveConfiguredTheme(live.Theme, live.SyntaxTheme)
			qStyle := style.NewStyle().Foreground(liveTheme.TextMuted).Italic(true)
			fmt.Fprintf(ppWriter, "\n%s\n", qStyle.Render(fmt.Sprintf("[queue cleared: %d item(s)]", cleared)))
		}
		ui.DrawStaticStatsLine(os.Stderr, theme, "", "")
		kiReader.Drain()
	}
}
