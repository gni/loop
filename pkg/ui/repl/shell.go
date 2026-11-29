package repl

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"golang.org/x/term"

	"loop/pkg/agent"
	"loop/pkg/agent/tool"
	"loop/pkg/db"
	"loop/pkg/domain/output"
	"loop/pkg/process"
	"loop/pkg/ui"
	"loop/pkg/ui/interceptor"
	"loop/pkg/ui/render"
	"loop/pkg/ui/style"
)

const maxManualCommandCaptureBytes = 512 << 10

func sanitizedCommandOutput(buffer *process.Buffer) string {
	out := output.PlainShellText(tool.SanitizeUTF8([]byte(buffer.String())))
	if buffer.Overflow {
		out += "\n...[output truncated]..."
	}
	return out
}

func manualCommandMessage(a *agent.Agent, command, output, sessionID string) db.Message {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(a.Context()), 2*time.Second)
	defer cancel()
	preview, path, shortened := tool.SpillToolOutputContext(ctx, a, sessionID, db.NewUUID(), "bash", output, a.GetToolOutputByteLimit())
	if shortened && path == "" {
		preview = output
	}
	return db.Message{
		Role: "user", ContextKind: "shell", SpillPath: path,
		Content: fmt.Sprintf("[user manually executed local shell command: `%s`]\n%s", command, preview),
	}
}

func parseManualCommand(line string, enabled bool) (bool, string) {
	line = strings.TrimLeft(line, " \t")
	if after, ok := strings.CutPrefix(line, "!"); ok {
		return true, strings.TrimLeft(after, " \t")
	}
	if !enabled {
		return false, ""
	}
	parts := strings.Fields(line)
	if len(parts) > 0 && (parts[0] == "ls" || parts[0] == "cd") {
		return true, line
	}
	return false, ""
}

func (shell *manualShell) execute(
	cmdStr string,
	line string,
	promptPrefix string,
	a *agent.Agent,
	ppWriter *ui.PromptPreservingWriter,
	messages *[]db.Message,
	currentSessionID string,
	kiReader *interceptor.KeyInterceptorReader,
	theme style.UITheme,
) {
	if strings.TrimSpace(cmdStr) == "" {
		fmt.Fprintln(ppWriter, "enter a command after !")
		return
	}
	target, isPureCd, directoryErr := directoryCommand(cmdStr)

	liveSettings := a.LiveSettings()
	bashSyntaxColor := liveSettings.BashSyntaxColor
	collapseResults := liveSettings.CollapseResults
	promptStyle := style.NewStyle().Foreground(theme.Primary).Bold(true)
	ppWriter.BeginScrollEntry()
	if strings.HasPrefix(strings.TrimLeft(line, " \t"), "!") {
		cleaned := strings.ReplaceAll(strings.ReplaceAll(cmdStr, "\r\n", "\n"), "\r", "\n")
		rawLines := strings.Split(cleaned, "\n")
		hiddenCmdLines := 0
		if collapseResults && len(rawLines) > 1 {
			hiddenCmdLines = len(rawLines) - 1
			rawLines = rawLines[:1]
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
			highlighted := render.HighlightBashCommandLines(rawLines, theme)
			for idx, styled := range highlighted {
				if idx == 0 {
					fmt.Fprintf(ppWriter, "%s%s%s\n", promptStyle.Render(promptPrefix+"!"), styled, cmdSuffix)
				} else {
					fmt.Fprintf(ppWriter, "   %s\n", styled)
				}
			}
		} else {
			for idx, raw := range rawLines {
				if idx == 0 {
					fmt.Fprintf(ppWriter, "%s%s%s\n", promptStyle.Render(promptPrefix+"!"), raw, cmdSuffix)
				} else {
					fmt.Fprintf(ppWriter, "   %s\n", raw)
				}
			}
		}
	} else {
		fmt.Fprintf(ppWriter, "%s%s\n", promptStyle.Render(promptPrefix), line)
	}

	if isPureCd {
		if directoryErr != nil {
			fmt.Fprintf(ppWriter, "cd: %v\n", directoryErr)
			return
		}
		directory, err := shell.changeDirectory(target)
		if err != nil {
			fmt.Fprintf(ppWriter, "cd: %v\n", err)
			return
		}
		fmt.Fprintf(ppWriter, "changed directory to: %s\n", directory)
		contextMsg := fmt.Sprintf("[user changed the shell directory for manual commands to: `%s`]", directory)
		msg := db.Message{Role: "user", ContextKind: "shell", Content: contextMsg}
		if err := a.AppendInteractiveMessage(messages, currentSessionID, msg); err != nil {
			fmt.Fprintf(ppWriter, "could not save command history: %v\n", err)
		}
		return
	}

	if !a.IsShellExecutionAllowed() {
		fmt.Fprintln(ppWriter, "shell execution requires a trusted workspace; command not run")
		return
	}

	ctx, cancel := context.WithCancel(a.Context())
	ui.GetUI().SetActiveCancel(cancel)
	if kiReader != nil {
		kiReader.ActiveTurn.Store(true)
	}
	ui.TerminalMu.Lock()
	ui.DrawConsoleStaticControlsLocked(os.Stderr, a, kiReader, true)
	ui.TerminalMu.Unlock()
	defer func() {
		wasCancelled := ctx.Err() != nil
		cancel()
		ui.GetUI().SetActiveCancel(nil)
		if kiReader != nil {
			if wasCancelled {
				kiReader.ResetTypeAhead()
				cleared := kiReader.ClearQueue()
				kiReader.NotifyQueueChanged()
				if cleared > 0 {
					qStyle := style.NewStyle().Foreground(theme.TextMuted).Italic(true)
					fmt.Fprintf(ppWriter, "\n%s\n", qStyle.Render(fmt.Sprintf("[queue cleared: %d item(s)]", cleared)))
				}
				kiReader.Drain()
			}
			kiReader.ActiveTurn.Store(false)
		}
	}()

	fd := int(os.Stdin.Fd())
	if term.IsTerminal(fd) {
		restore, err := ui.SetNonCanonical(fd)
		if err != nil {
			fmt.Fprintf(ppWriter, "terminal: %v\n", err)
			return
		}
		if restore != nil {
			defer func() {
				ui.GetUI().WaitModalClosed()
				restore()
			}()
		}
	}

	shellExec, shellArgs, _ := process.ShellCommandArgs(cmdStr)
	cmd := exec.CommandContext(ctx, shellExec, shellArgs...)
	process.SetupProcessGroup(cmd)
	cmd.WaitDelay = 2 * time.Second
	cmd.Dir = shell.directory
	cmd.Env = append(cmd.Environ(), "LC_ALL=C", "LANG=C.UTF-8")
	for key, value := range a.GetExecutionEnv() {
		cmd.Env = append(cmd.Env, key+"="+value)
	}
	stdout := &process.Buffer{Limit: maxManualCommandCaptureBytes, TailBytes: 64 << 10}
	stderr := &process.Buffer{Limit: maxManualCommandCaptureBytes, TailBytes: 64 << 10}
	var outWriter io.Writer = stdout
	var errWriter io.Writer = stderr
	if !collapseResults {
		cw := interceptor.CRNLWriter{W: ppWriter}
		var console io.Writer = cw
		if bashSyntaxColor {
			console = render.NewShellOutputWriter(cw, cmdStr, theme)
		}
		outWriter = io.MultiWriter(stdout, process.BestEffortWriter{Writer: interceptor.NewSafeShellOutputWriter(console)})
		errWriter = io.MultiWriter(stderr, process.BestEffortWriter{Writer: interceptor.NewSafeShellOutputWriter(console)})
	}
	stopIndicator := startManualCommandIndicator(theme, a.LiveSettings().ShowMicroseconds)
	wait, err := process.StartCapture(cmd, outWriter, errWriter)
	if err == nil {
		err = wait()
	}
	stopIndicator()

	if a.FileObservations != nil {
		a.FileObservations.ForgetAll()
	}

	output := sanitizedCommandOutput(stdout)
	errOutput := sanitizedCommandOutput(stderr)

	if err != nil {
		fmt.Fprintf(ppWriter, "command failed: %v\n", err)
	}

	var combined string
	if output != "" {
		combined += fmt.Sprintf("stdout:\n%s\n", output)
	}
	if errOutput != "" {
		combined += fmt.Sprintf("stderr:\n%s\n", errOutput)
	}
	if err != nil {
		combined += fmt.Sprintf("error:\n%v\n", err)
	}
	if combined == "" {
		combined = "(command completed with no output)"
	}
	if collapseResults && err == nil {
		trimmedOut := strings.TrimRight(combined, "\r\n")
		if trimmedOut != "" {
			render.RenderCollapsedNotice(ppWriter, len(strings.Split(trimmedOut, "\n")), theme)
		}
	}

	msg := manualCommandMessage(a, cmdStr, combined, currentSessionID)
	if err := a.AppendInteractiveMessage(messages, currentSessionID, msg); err != nil {
		fmt.Fprintf(ppWriter, "could not save command history: %v\n", err)
	}

	ppWriter.EnsureNewline()
}

func startManualCommandIndicator(theme style.UITheme, showMicroseconds bool) func() {
	start := time.Now()
	stop := make(chan struct{})
	stopped := make(chan struct{})
	elapsedText := func() string {
		return style.NewStyle().Foreground(theme.Border).Render(fmt.Sprintf("shell (%s)", style.FormatElapsedDuration(time.Since(start), showMicroseconds)))
	}
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(style.ActivitySpinnerInterval)
		defer ticker.Stop()
		frame := 0
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				ui.DrawStaticStatsLine(os.Stderr, theme, style.ActivitySpinnerFrame(theme, frame), elapsedText())
				frame++
			}
		}
	}()
	return func() {
		close(stop)
		<-stopped
		doneMark := style.ActivitySpinnerIdle(theme) + " "
		ui.DrawStaticStatsLine(os.Stderr, theme, "", doneMark+elapsedText())
	}
}
