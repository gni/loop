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

	"github.com/gni/loop/pkg/agent"
	"github.com/gni/loop/pkg/agent/tool"
	filetool "github.com/gni/loop/pkg/agent/tool/file"
	"github.com/gni/loop/pkg/db"
	"github.com/gni/loop/pkg/domain/output"
	"github.com/gni/loop/pkg/process"
	"github.com/gni/loop/pkg/ui"
	"github.com/gni/loop/pkg/ui/interceptor"
	"github.com/gni/loop/pkg/ui/render/syntax"
	"github.com/gni/loop/pkg/ui/style"
)

const maxManualCommandCaptureBytes = 512 << 10

func sanitizedCommandOutput(buffer *process.Buffer) string {
	out := output.PlainShellText(filetool.SanitizeUTF8([]byte(buffer.String())))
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
	promptStyle := style.NewStyle().Foreground(theme.Primary).Bold(true)
	if strings.HasPrefix(strings.TrimLeft(line, " \t"), "!") {
		cleaned := strings.ReplaceAll(strings.ReplaceAll(cmdStr, "\r\n", "\n"), "\r", "\n")
		rawLines := strings.Split(cleaned, "\n")
		if bashSyntaxColor {
			highlighted := syntax.HighlightBashCommandLines(rawLines, theme)
			for idx, styled := range highlighted {
				if idx == 0 {
					fmt.Fprintf(ppWriter, "%s%s\n", promptStyle.Render(promptPrefix+"!"), styled)
				} else {
					fmt.Fprintf(ppWriter, "   %s\n", styled)
				}
			}
		} else {
			for idx, raw := range rawLines {
				safeRaw := style.SanitizeTerminalText(raw)
				if idx == 0 {
					fmt.Fprintf(ppWriter, "%s%s\n", promptStyle.Render(promptPrefix+"!"), safeRaw)
				} else {
					fmt.Fprintf(ppWriter, "   %s\n", safeRaw)
				}
			}
		}
	} else {
		fmt.Fprintf(ppWriter, "%s%s\n", promptStyle.Render(promptPrefix), style.SanitizeTerminalText(line))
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
	extraEnv := map[string]string{
		"LC_ALL": "C",
		"LANG":   "C.UTF-8",
	}
	for key, value := range a.GetExecutionEnv() {
		extraEnv[key] = value
	}
	cmd.Env = process.FilteredEnv(extraEnv)
	stdout := &process.Buffer{Limit: maxManualCommandCaptureBytes, TailBytes: 64 << 10}
	stderr := &process.Buffer{Limit: maxManualCommandCaptureBytes, TailBytes: 64 << 10}
	cw := interceptor.CRNLWriter{W: ppWriter}
	var console io.Writer = cw
	if bashSyntaxColor {
		console = syntax.NewShellOutputWriter(cw, cmdStr, theme)
	}
	outWriter := io.MultiWriter(stdout, process.BestEffortWriter{Writer: interceptor.NewSafeShellOutputWriter(console)})
	errWriter := io.MultiWriter(stderr, process.BestEffortWriter{Writer: interceptor.NewSafeShellOutputWriter(console)})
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
		ppWriter.EnsureNewline()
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
		ui.DrawStaticStatsLine(os.Stderr, theme, "", "")
	}
}
