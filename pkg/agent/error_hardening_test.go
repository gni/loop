package agent

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
)

func TestReadBoundedMCPStdioLine(t *testing.T) {
	normal, tooLong, err := readBoundedMCPStdioLine(bufio.NewReader(strings.NewReader("{\"ok\":true}\n")))
	if err != nil || tooLong || normal != "{\"ok\":true}\n" {
		t.Fatalf("normal = (%q, %v, %v)", normal, tooLong, err)
	}

	oversized := strings.Repeat("a", maxMCPStdioLineBytes+128) + "\nnext\n"
	r := bufio.NewReader(strings.NewReader(oversized))
	line, tooLong, err := readBoundedMCPStdioLine(r)
	if err != nil || !tooLong || line != "" {
		t.Fatalf("oversized = (len=%d, tooLong=%v, err=%v), want (0, true, nil)", len(line), tooLong, err)
	}
	next, tooLong, err := readBoundedMCPStdioLine(r)
	if err != nil || tooLong || next != "next\n" {
		t.Fatalf("following line = (%q, %v, %v), want (\"next\\n\", false, nil)", next, tooLong, err)
	}
}

func TestToolProgressBufferCapsDiskBytes(t *testing.T) {
	var buf toolProgressBuffer
	defer buf.close()

	chunk := bytes.Repeat([]byte("x"), 1<<20) // 1 MiB
	for range 18 {
		buf.append(chunk)
	}
	snap := buf.snapshot()
	defer snap.Close()

	data, err := io.ReadAll(snap)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if int64(len(data)) > toolProgressMaxDiskBytes {
		t.Fatalf("snapshot returned %d bytes, exceeding disk cap %d", len(data), toolProgressMaxDiskBytes)
	}
	if buf.diskBytes > toolProgressMaxDiskBytes {
		t.Fatalf("diskBytes = %d, exceeding cap %d", buf.diskBytes, toolProgressMaxDiskBytes)
	}
}

func TestGuidedPlanAbortedErrorIsMatchable(t *testing.T) {
	wrapped := fmt.Errorf("plan execution: %w", errGuidedPlanAborted)
	if !errors.Is(wrapped, errGuidedPlanAborted) {
		t.Fatalf("expected errors.Is to match wrapped errGuidedPlanAborted")
	}
}
