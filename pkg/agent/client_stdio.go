package agent

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"loop/pkg/process"
)

const maxMCPStdioLineBytes = 8 << 20

func readBoundedMCPStdioLine(reader *bufio.Reader) (string, bool, error) {
	var buf []byte
	tooLong := false
	for {
		chunk, err := reader.ReadSlice('\n')
		if !tooLong {
			if len(buf)+len(chunk) > maxMCPStdioLineBytes {
				tooLong = true
				buf = nil
			} else if len(chunk) > 0 {
				buf = append(buf, chunk...)
			}
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		if err != nil {
			if errors.Is(err, io.EOF) && (len(buf) > 0 || tooLong) {
				return string(buf), tooLong, io.EOF
			}
			return "", tooLong, err
		}
		return string(buf), tooLong, nil
	}
}

func (c *mcpClient) startStdio() error {
	ctx, cancel := c.context(), c.cancel

	cmd := exec.CommandContext(ctx, c.config.Command, c.config.Args...)
	process.SetupProcessGroup(cmd)
	cmd.WaitDelay = 2 * time.Second
	cmd.Env = process.FilteredEnv(c.config.Env)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return err
	}
	stdout, stdoutWriter, err := os.Pipe()
	if err != nil {
		_ = stdin.Close()
		cancel()
		return err
	}
	stderr, stderrWriter, err := os.Pipe()
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		_ = stdoutWriter.Close()
		cancel()
		return err
	}
	cmd.Stdout, cmd.Stderr = stdoutWriter, stderrWriter

	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		_ = stdoutWriter.Close()
		_ = stderr.Close()
		_ = stderrWriter.Close()
		cancel()
		return fmt.Errorf("failed to start MCP server '%s': %w", c.name, err)
	}
	_ = stdoutWriter.Close()
	_ = stderrWriter.Close()

	c.writeMu.Lock()
	c.stdin = stdin
	c.writeMu.Unlock()

	processDone := make(chan struct{})
	c.requestMu.Lock()
	if c.closed {
		c.requestMu.Unlock()
		c.writeMu.Lock()
		if c.stdin == stdin {
			_ = c.stdin.Close()
			c.stdin = nil
		}
		c.writeMu.Unlock()
		_ = process.KillProcessGroup(cmd)
		_ = stdout.Close()
		_ = stderr.Close()
		_ = cmd.Wait()
		cancel()
		return fmt.Errorf("MCP server '%s' connection closed during startup", c.name)
	}
	c.cmd = cmd
	c.processDone = processDone
	c.requestMu.Unlock()

	go c.drainStdioStderr(stderr)

	stdoutDone := make(chan struct{})
	go func() {
		defer close(stdoutDone)
		defer stdout.Close()
		defer c.failPendingRequests()
		defer func() { _ = process.KillProcessGroup(cmd) }()
		reader := bufio.NewReaderSize(stdout, 64<<10)
		for {
			rawLine, tooLong, err := readBoundedMCPStdioLine(reader)
			if tooLong {
				mcpLog("stdio message for '%s' exceeded %d bytes; closing stream\n", c.name, maxMCPStdioLineBytes)
				break
			}
			if line := strings.TrimSpace(rawLine); line != "" && (strings.HasPrefix(line, "{") || strings.HasPrefix(line, "[")) {
				mcpLog("[MCP Rx] bytes=%d [payload omitted]\n", len(line))
				c.handleMessage(line)
			}
			if err != nil {
				if !errors.Is(err, io.EOF) {
					mcpLog("stdio stream error for '%s': %v\n", c.name, err)
				} else {
					mcpLog("stdio stream closed for '%s'\n", c.name)
				}
				break
			}
		}
	}()
	go func() {
		// Observe the command independently of inherited output pipes. A child
		// holding stdout open must not hide a dead server or survive its exit.
		_ = cmd.Wait()
		_ = process.KillProcessGroup(cmd)
		select {
		case <-stdoutDone:
		case <-time.After(cmd.WaitDelay):
			_ = stdout.Close()
			<-stdoutDone
		}
		_ = stderr.Close()
		close(processDone)
	}()

	return c.completeHandshake()
}

func (c *mcpClient) drainStdioStderr(stderr io.ReadCloser) {
	defer stderr.Close()
	reader := bufio.NewReaderSize(stderr, 16*1024)
	lineBytes := 0
	for {
		chunk, err := reader.ReadSlice('\n')
		lineBytes += len(chunk)
		if err == bufio.ErrBufferFull {
			continue
		}
		if lineBytes > 0 {
			n := lineBytes
			if len(chunk) > 0 && chunk[len(chunk)-1] == '\n' {
				n--
			}
			mcpLog("[MCP Stderr %s] bytes=%d [content omitted]\n", c.name, n)
			lineBytes = 0
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				mcpLog("stdio stderr drain stopped for '%s': %v\n", c.name, err)
			}
			return
		}
	}
}

func (c *mcpClient) sendStdio(data string) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if c.stdin == nil {
		return fmt.Errorf("stdio transport not started")
	}
	if _, err := io.WriteString(c.stdin, data+"\n"); err != nil {
		return err
	}
	if f, ok := c.stdin.(interface{ Flush() error }); ok {
		return f.Flush()
	}
	return nil
}
