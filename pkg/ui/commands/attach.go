package commands

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/gni/loop/pkg/agent"
	domaintool "github.com/gni/loop/pkg/domain/tool"
	"github.com/gni/loop/pkg/resources"
	"github.com/gni/loop/pkg/ui/interceptor"
	"github.com/gni/loop/pkg/ui/style"
)

func displayAttachmentPath(workspace, resolved string) string {
	if workspace != "" {
		if rel, err := filepath.Rel(workspace, resolved); err == nil && rel != "" && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return filepath.ToSlash(rel)
		}
	}
	return resolved
}

func handleAttachCommand(a *agent.Agent, rawArgs string, theme style.UITheme, w io.Writer, kiReader *interceptor.KeyInterceptorReader) {
	if a == nil {
		fmt.Fprintln(w, "agent is unavailable.")
		return
	}
	args, err := domaintool.SplitCommandArgs(rawArgs)
	if err != nil {
		fmt.Fprintf(w, "error: %v\n", err)
		return
	}

	muted := style.NewStyle().Foreground(theme.TextMuted)
	warnStyle := style.NewStyle().Foreground(theme.Warning)
	okStyle := style.NewStyle().Foreground(theme.Success)

	if len(args) == 0 || strings.EqualFold(args[0], "list") {
		staged := a.StagedAttachments()
		if len(staged) == 0 {
			fmt.Fprintln(w, muted.Render("no attachments staged. use /attach <path> or mention @path inline in any prompt."))
			return
		}
		fmt.Fprintf(w, "staged attachments (%d) for next prompt:\n", len(staged))
		for i, att := range staged {
			kind := att.Block.Type
			if att.Block.MimeType != "" {
				kind = att.Block.MimeType
			}
			fmt.Fprintf(w, "  %d. %s (%s, %s)\n", i+1, displayAttachmentPath(a.GetWorkspaceRoot(), att.Path), kind, style.FormatBytes(att.Size))
		}
		return
	}

	if strings.EqualFold(args[0], "clear") {
		cleared := a.ClearStagedAttachments()
		if cleared == 0 {
			fmt.Fprintln(w, muted.Render("no staged attachments to clear."))
			return
		}
		fmt.Fprintf(w, "cleared %d staged attachment(s).\n", cleared)
		return
	}

	ctx := commandContext(a, kiReader)
	if ctx == nil {
		ctx = context.Background()
	}
	attachedImages := false
	for _, rawPath := range args {
		rawPath = strings.TrimPrefix(strings.TrimSpace(rawPath), "@")
		if rawPath == "" {
			continue
		}
		resolved, block, size, loadErr := resources.LoadAttachment(ctx, rawPath, a.GetWorkspaceRoot(), a.SafePath, 0)
		if loadErr != nil {
			fmt.Fprintf(w, "error attaching %s: %v\n", rawPath, loadErr)
			continue
		}
		if stageErr := a.StageAttachment(agent.StagedAttachment{
			Path:  resolved,
			Size:  size,
			Block: block,
		}); stageErr != nil {
			fmt.Fprintf(w, "error staging %s: %v\n", rawPath, stageErr)
			continue
		}
		displayPath := displayAttachmentPath(a.GetWorkspaceRoot(), resolved)
		if block.Type == "image" {
			attachedImages = true
			fmt.Fprintf(w, "%s %s (%s, %s); will be sent with your next prompt.\n",
				okStyle.Render("attached image:"), displayPath, block.MimeType, style.FormatBytes(size))
		} else {
			fmt.Fprintf(w, "%s %s (%s); will be sent with your next prompt.\n",
				okStyle.Render("attached file:"), displayPath, style.FormatBytes(size))
		}
	}
	if attachedImages {
		if supported, known := a.ProviderVisionSupport(); known && !supported {
			fmt.Fprintln(w, warnStyle.Render("warning: active model/provider does not advertise image input support."))
		}
	}
}
